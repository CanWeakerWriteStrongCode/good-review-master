package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	sessionpkg "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

func registerSessionRoutes(auth *gin.RouterGroup, defaultTenant, defaultApp string, svc SessionServiceAPI) {
	auth.POST("/sessions", requireScope("sessions:write"), func(c *gin.Context) {
		tenantID, appID := scopeOf(c, defaultTenant, defaultApp)
		var req struct {
			SessionKey  string         `json:"session_key"`
			ExternalRef string         `json:"external_ref"`
			TemplateID  string         `json:"template_id"`
			Metadata    map[string]any `json:"metadata"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", "请求体不是合法 JSON")
			return
		}
		row, created, err := svc.CreateSession(c.Request.Context(), tenantID, appID, req.SessionKey, sessionpkg.CreateSessionOptions{
			ExternalRef: req.ExternalRef, TemplateID: req.TemplateID, Metadata: req.Metadata,
		})
		if err != nil {
			writeSessionError(c, err)
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeData(c, status, row)
	})

	auth.GET("/sessions/:id", requireScope("sessions:read"), func(c *gin.Context) {
		tenantID, _ := scopeOf(c, defaultTenant, defaultApp)
		row, err := svc.GetSession(c.Request.Context(), tenantID, c.Param("id"))
		if err != nil {
			writeSessionError(c, err)
			return
		}
		writeOK(c, row)
	})

	auth.DELETE("/sessions/:id", requireScope("sessions:write"), func(c *gin.Context) {
		tenantID, _ := scopeOf(c, defaultTenant, defaultApp)
		row, err := svc.StopSession(c.Request.Context(), tenantID, c.Param("id"))
		if err != nil {
			writeSessionError(c, err)
			return
		}
		writeOK(c, row)
	})

	auth.POST("/sessions/:id/runs", requireScope("runs:write"), func(c *gin.Context) {
		tenantID, _ := scopeOf(c, defaultTenant, defaultApp)
		var body map[string]any
		if err := c.ShouldBindJSON(&body); err != nil {
			writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", "请求体必须是 JSON 对象")
			return
		}
		input := body
		if nested, ok := body["input"].(map[string]any); ok {
			input = nested
		}
		idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
		if idemKey == "" {
			if v, ok := body["idempotency_key"].(string); ok {
				idemKey = strings.TrimSpace(v)
			}
		}
		row, created, err := svc.CreateRun(c.Request.Context(), tenantID, c.Param("id"), input, idemKey)
		if err != nil {
			writeSessionError(c, err)
			return
		}
		if strings.EqualFold(c.Query("wait"), "true") {
			waitCtx, cancel := contextWithWaitTimeout(c, c.Query("timeout_sec"))
			defer cancel()
			row, _ = svc.WaitRun(waitCtx, tenantID, row.ID)
		}
		status := http.StatusAccepted
		if !created {
			status = http.StatusOK
		}
		writeData(c, status, row)
	})

	auth.GET("/runs/:id", requireScope("sessions:read"), func(c *gin.Context) {
		tenantID, _ := scopeOf(c, defaultTenant, defaultApp)
		row, err := svc.GetRun(c.Request.Context(), tenantID, c.Param("id"))
		if err != nil {
			writeSessionError(c, err)
			return
		}
		writeOK(c, row)
	})

	auth.POST("/runs/:id/cancel", requireScope("runs:write"), func(c *gin.Context) {
		tenantID, _ := scopeOf(c, defaultTenant, defaultApp)
		row, err := svc.CancelRun(c.Request.Context(), tenantID, c.Param("id"))
		if err != nil {
			writeSessionError(c, err)
			return
		}
		writeOK(c, row)
	})

	auth.GET("/sessions/:id/events", requireScope("sessions:read"), func(c *gin.Context) {
		tenantID, _ := scopeOf(c, defaultTenant, defaultApp)
		sessionID := c.Param("id")
		// 先确认会话存在且属于当前租户，避免 SSE 长连接后才 404。
		if _, err := svc.GetSession(c.Request.Context(), tenantID, sessionID); err != nil {
			writeSessionError(c, err)
			return
		}
		runFilter := strings.TrimSpace(c.Query("run_id"))
		var lastSeq int64
		if v := strings.TrimSpace(c.GetHeader("Last-Event-ID")); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
				lastSeq = n
			}
		} else if v := strings.TrimSpace(c.Query("after_seq")); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
				lastSeq = n
			}
		}

		// 先订阅再回放，避免回放结束与订阅之间漏事件；重复 seq 用 lastSeq 去重。
		ch, cancel := svc.SubscribeEvents(sessionID)
		defer cancel()

		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		c.Status(http.StatusOK)
		_, _ = fmt.Fprint(c.Writer, ": connected\n\n")
		c.Writer.Flush()

		rc := http.NewResponseController(c.Writer)
		writeEvent := func(ev state.PlatformSessionEvent) error {
			if ev.Seq <= lastSeq {
				return nil
			}
			if runFilter != "" && ev.RunID != runFilter {
				lastSeq = ev.Seq
				return nil
			}
			var payload any
			if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err != nil {
				payload = map[string]any{"raw": ev.PayloadJSON}
			}
			frame := map[string]any{
				"seq":        ev.Seq,
				"type":       ev.Type,
				"run_id":     ev.RunID,
				"data":       payload,
				"created_at": ev.CreatedAt,
			}
			b, err := json.Marshal(frame)
			if err != nil {
				return err
			}
			_ = rc.SetWriteDeadline(time.Now().Add(60 * time.Second))
			if _, err := fmt.Fprintf(c.Writer, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, b); err != nil {
				return err
			}
			lastSeq = ev.Seq
			c.Writer.Flush()
			return nil
		}

		// 分页回放存量事件（大批量历史也一次补齐）。
		for {
			batch, err := svc.ListEvents(c.Request.Context(), tenantID, sessionID, lastSeq, runFilter, 500)
			if err != nil {
				return
			}
			for _, ev := range batch {
				// runFilter 过滤时仍推进 lastSeq，避免死循环重读同一条非匹配事件。
				if err := writeEvent(ev); err != nil {
					return
				}
				if ev.Seq > lastSeq {
					lastSeq = ev.Seq
				}
			}
			if len(batch) < 500 {
				break
			}
		}

		heartbeat := time.NewTicker(15 * time.Second)
		defer heartbeat.Stop()
		for {
			select {
			case <-c.Request.Context().Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				if err := writeEvent(ev); err != nil {
					return
				}
			case <-heartbeat.C:
				_ = rc.SetWriteDeadline(time.Now().Add(60 * time.Second))
				_, _ = fmt.Fprint(c.Writer, ": ping\n\n")
				c.Writer.Flush()
			}
		}
	})
}

func contextWithWaitTimeout(c *gin.Context, timeoutSecRaw string) (context.Context, context.CancelFunc) {
	sec := 60
	if v, err := strconv.Atoi(strings.TrimSpace(timeoutSecRaw)); err == nil && v > 0 && v <= 120 {
		sec = v
	}
	return context.WithTimeout(c.Request.Context(), time.Duration(sec)*time.Second)
}

func writeSessionError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, sessionpkg.ErrNotFound):
		writeError(c, http.StatusNotFound, "NOT_FOUND", "not_found", "资源不存在")
	case errors.Is(err, sessionpkg.ErrInvalidInput):
		writeError(c, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_request", strings.TrimSpace(strings.TrimPrefix(err.Error(), sessionpkg.ErrInvalidInput.Error()+": ")))
	case errors.Is(err, sessionpkg.ErrSessionClosed):
		writeError(c, http.StatusConflict, "SESSION_CLOSED", "invalid_request", "会话已停止，无法继续创建 Run")
	default:
		var qe *state.PlatformQuotaExceededError
		if errors.As(err, &qe) {
			writeError(c, http.StatusTooManyRequests, "QUOTA_EXCEEDED", "rate_limit_error", qe.Error())
			return
		}
		var se *state.PlatformScopeInactiveError
		if errors.As(err, &se) {
			writeError(c, http.StatusForbidden, "SCOPE_INACTIVE", "forbidden", se.Error())
			return
		}
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "server_error", "平台内部错误")
	}
}
