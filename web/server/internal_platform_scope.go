package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// 平台沙箱短期令牌（pst_）访问 /internal/* 时绑定的渠道窗口范围。
// 全局 harness_token 访问时不设置该键，表示全量权限；pst_ 访问则只能操作绑定渠道窗口的资源。
const ctxKeyPlatformChannelBinding = "internal_platform_channel_binding"

type platformChannelBinding struct {
	Channel     string
	SessionID   string
	WorkspaceID string
	GroupID     string
	ProjectID   string
}

// authorizeHarnessInternal 校验 /internal/* 的 Bearer 凭证：
// 全局 harness_token 全权限；pst_ 会话短期令牌要求绑定渠道窗口元数据，通过后在 gin context 记录其窗口范围。
func (s *Server) authorizeHarnessInternal(c *gin.Context) bool {
	raw := strings.TrimSpace(strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer "))
	if raw == "" {
		return false
	}
	if expected := strings.TrimSpace(s.cfg().HarnessToken); expected != "" && raw == expected {
		return true
	}
	b, ok := s.platformChannelBindingForToken(c.Request.Context(), raw)
	if !ok {
		return false
	}
	c.Set(ctxKeyPlatformChannelBinding, b)
	return true
}

// platformChannelBindingForToken 校验会话短期 pst_ 令牌签名、会话状态与渠道窗口绑定元数据。
func (s *Server) platformChannelBindingForToken(ctx context.Context, raw string) (platformChannelBinding, bool) {
	if !strings.HasPrefix(raw, "pst_") || !s.cfg().Platform.Enabled {
		return platformChannelBinding{}, false
	}
	st := s.platformStoreRef()
	if st == nil {
		return platformChannelBinding{}, false
	}
	svc := s.getPlatformService(st)
	sid, ok := svc.SessionIDFromInternalToken(raw)
	if !ok || !svc.VerifyInternalToken(raw, sid) {
		return platformChannelBinding{}, false
	}
	sess, ok, err := st.GetPlatformSession(ctx, sid)
	if err != nil || !ok || sess.Status == state.PlatformSessionStopped {
		return platformChannelBinding{}, false
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(sess.MetadataJSON), &meta)
	b := platformChannelBinding{
		Channel:     strings.TrimSpace(asString(meta["channel"])),
		SessionID:   sid,
		WorkspaceID: strings.TrimSpace(asString(meta["channel_workspace_id"])),
		GroupID:     strings.TrimSpace(asString(meta["channel_group_id"])),
		ProjectID:   strings.TrimSpace(asString(meta["channel_project_id"])),
	}
	if b.WorkspaceID == "" || b.GroupID == "" {
		// 非渠道绑定的普通平台会话不开放群资源与群知识接口。
		return platformChannelBinding{}, false
	}
	return b, true
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatInt(int64(t), 10)
	default:
		return ""
	}
}

func (s *Server) platformBindingFromCtx(c *gin.Context) (platformChannelBinding, bool) {
	v, ok := c.Get(ctxKeyPlatformChannelBinding)
	if !ok {
		return platformChannelBinding{}, false
	}
	b, ok := v.(platformChannelBinding)
	return b, ok
}

// denyIfGroupOutsideBinding 非平台令牌（全局 token）直接放行；平台令牌要求 workspace_id 与 group_id 严格等于绑定群。
func (s *Server) denyIfGroupOutsideBinding(c *gin.Context, workspaceID, groupID string) bool {
	b, ok := s.platformBindingFromCtx(c)
	if !ok {
		return false
	}
	if workspaceID != b.WorkspaceID || groupID != b.GroupID {
		c.JSON(http.StatusForbidden, gin.H{"error": "平台短期令牌仅允许访问所属群窗口的资源"})
		return true
	}
	return false
}

func (s *Server) denyIfTaskOutsideBinding(c *gin.Context, task state.Task) bool {
	b, ok := s.platformBindingFromCtx(c)
	if !ok {
		return false
	}
	if task.WorkspaceID != b.WorkspaceID || task.GroupID != b.GroupID {
		c.JSON(http.StatusForbidden, gin.H{"error": "任务不属于当前平台会话绑定的群窗口"})
		return true
	}
	return false
}

// scopeMatchesPlatformBinding 校验知识/MCP scope（r<id> 根会话短号或 t<id> 任务短号）属于绑定群窗口。
func (s *Server) scopeMatchesPlatformBinding(c *gin.Context, st *state.Store, scope string) bool {
	b, ok := s.platformBindingFromCtx(c)
	if !ok {
		return true
	}
	return scopeAllowedForBinding(c.Request.Context(), st, b, scope)
}

func scopeAllowedForBinding(ctx context.Context, st *state.Store, b platformChannelBinding, scope string) bool {
	if st == nil {
		return false
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return false
	}
	if id, isRef := state.ParseRef(scope, state.RefRoot); isRef {
		row, found, err := st.GetGroupSettingsByID(ctx, id)
		return err == nil && found && row.WorkspaceID == b.WorkspaceID && row.GroupID == b.GroupID && state.RootRef(row.ID) == scope
	}
	if task, found, err := st.ResolveTaskRef(scope); err == nil && found {
		return task.WorkspaceID == b.WorkspaceID && task.GroupID == b.GroupID
	}
	return false
}
