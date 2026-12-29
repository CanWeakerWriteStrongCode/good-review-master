package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func Test平台回调路径白名单精确匹配(t *testing.T) {
	cases := map[string]bool{
		"/internal/platform/events":     true,
		"/internal/platform/runs/claim": true,
		"/internal/x/platform/events":   false,
		"/v1/platform/events":           false,
		"/internal/platform/events/":    false,
		"/internal/platform/claims":     false,
		"/internal/channel/send":        false,
	}
	for p, want := range cases {
		if got := isPlatformCallbackBypassPath(p); got != want {
			t.Errorf("isPlatformCallbackBypassPath(%q) = %v，期望 %v", p, got, want)
		}
	}
}

func TestInternalChannelSend优先走应用层渠道发送回调(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{} // 不设 obClient：证明走的是注册的渠道适配器出口而非 OneBot 直连。
	type callArgs struct{ channel, ws, group, text, replyTo, mention string }
	var calls []callArgs
	var nextErr error
	s.SetChannelReplySender(func(_ context.Context, channel, ws, group, text, replyTo, mention string) error {
		calls = append(calls, callArgs{channel, ws, group, text, replyTo, mention})
		return nextErr
	})

	engine := gin.New()
	engine.POST("/internal/channel/send", s.handleInternalChannelSend)
	post := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/internal/channel/send", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}

	if rec := post(map[string]any{"workspace_id": "bot1", "group_id": "g1", "text": "hi", "reply_to": "MID_1", "mention_user_id": "UID_1"}); rec.Code != http.StatusOK {
		t.Fatalf("默认 QQ 渠道发送应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if rec := post(map[string]any{"channel": "wecom", "workspace_id": "bot2", "group_id": "g2", "text": "hi2", "mention": "MEN"}); rec.Code != http.StatusOK {
		t.Fatalf("显式渠道发送应 200，实际 %d", rec.Code)
	}
	if len(calls) != 2 {
		t.Fatalf("回调调用次数 = %d，期望 2", len(calls))
	}
	if calls[0] != (callArgs{"qq", "bot1", "g1", "hi", "MID_1", "UID_1"}) {
		t.Fatalf("第 1 次回调参数不对: %+v", calls[0])
	}
	if calls[1] != (callArgs{"wecom", "bot2", "g2", "hi2", "", "MEN"}) {
		t.Fatalf("第 2 次回调参数不对: %+v", calls[1])
	}

	// 发送失败必须返回 502（业务失败），保证插件 isSendBusinessFailure 不会把它丢进离线队列重试。
	nextErr = errors.New("OneBot 出站超时")
	rec := post(map[string]any{"workspace_id": "bot1", "group_id": "g1", "text": "fail"})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "OneBot 出站超时") {
		t.Fatalf("发送失败应 502 并透传原因，实际 %d：%s", rec.Code, rec.Body.String())
	}
	nextErr = nil

	// 跨群越权仍先于回调拦截。
	engine2 := gin.New()
	engine2.Use(func(c *gin.Context) {
		c.Set(ctxKeyPlatformChannelBinding, platformChannelBinding{Channel: "qq", WorkspaceID: "bot1", GroupID: "g1"})
		c.Next()
	})
	engine2.POST("/internal/channel/send", s.handleInternalChannelSend)
	raw, _ := json.Marshal(map[string]any{"workspace_id": "bot1", "group_id": "g_other", "text": "越权"})
	req := httptest.NewRequest(http.MethodPost, "/internal/channel/send", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	engine2.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("越权发送应 403，实际 %d", rec2.Code)
	}
	if len(calls) != 3 {
		t.Fatalf("越权请求不应触发回调，回调次数 = %d，期望 3", len(calls))
	}
}
