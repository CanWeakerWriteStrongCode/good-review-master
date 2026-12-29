package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"good-review-master/logutil"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// registerHarnessInternalRoutes 注册供 harness 插件回调的内部接口（/internal/*）。
// /internal/channel/* 是通讯平台渠道业务接口（当前对应 QQ 群窗口：会话映射、群配置、发群消息）；
// 其余接口只接受回环 + Bearer harness_token 或绑定会话的 pst_ 短期令牌；token 为空时拒绝所有请求，避免裸奔。
func (s *Server) registerHarnessInternalRoutes(engine *gin.Engine) {
	g := engine.Group("/internal")
	g.Use(func(c *gin.Context) {
		// 平台会话事件回传与 Run 领取允许使用「全局 harness_token 或沙箱短期令牌（pst_）」，
		// 具体校验在对应 handler 内完成（需读取请求体中的 session_id 核对绑定）。
		p := c.Request.URL.Path
		if isPlatformCallbackBypassPath(p) {
			c.Next()
			return
		}
		if !s.authorizeHarnessInternal(c) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	})
	g.GET("/channel/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	g.GET("/channel/sessions", s.handleInternalChannelSessions)
	g.POST("/channel/session", s.handleInternalChannelSessionSave)
	g.GET("/channel/settings", s.handleInternalChannelSettings)
	g.POST("/channel/send", s.handleInternalChannelSend)
	g.POST("/tasks/sync", s.handleInternalTaskSync)
	g.POST("/tasks/event", s.handleInternalTaskEvent)
	g.GET("/tasks/get", s.handleInternalTaskGet)
	g.GET("/tasks/list", s.handleInternalTaskList)
	g.POST("/knowledge/doc/download", s.handleInternalDocDownload)
	g.POST("/knowledge/repo/proxy-url", s.handleInternalRepoProxyURL)
	g.POST("/knowledge/repo/branches", s.handleInternalRepoBranches)
	g.GET("/knowledge/group-manifest", s.handleInternalGroupManifest)
	g.GET("/knowledge/group-file", s.handleInternalGroupFile)
	g.POST("/platform/events", s.handleInternalPlatformEvent)
	g.POST("/platform/runs/claim", s.handleInternalPlatformClaimRun)
}

// isPlatformCallbackBypassPath 标记跳过统一 authorizeHarnessInternal 的中间件路径：
// 仅限这两个精确路径，由 handler 内部自行做全局 token 或 pst_ 会话绑定校验；用精确匹配防止同后缀路径误绕过。
func isPlatformCallbackBypassPath(p string) bool {
	return p == "/internal/platform/events" || p == "/internal/platform/runs/claim"
}

func (s *Server) harnessStore() *state.Store {
	if s.workspaces == nil {
		return nil
	}
	return s.workspaces.StateStore()
}

type internalSessionRow struct {
	WorkspaceID   string `json:"workspace_id"`
	GroupID       string `json:"group_id"`
	SessionID     string `json:"session_id"`
	ProjectID     string `json:"project_id,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
	GroupName     string `json:"group_name,omitempty"`
	ProjectName   string `json:"project_name,omitempty"`
	// 模型侧短引用（计划 5.8）：插件恢复映射后拼提示词用。
	RootID       string `json:"root_id,omitempty"`
	WorkspaceRef string `json:"workspace_ref,omitempty"`
	GroupRef     string `json:"group_ref,omitempty"`
	ProjectRef   string `json:"project_ref,omitempty"`
}

func (s *Server) handleInternalChannelSessions(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	rows, err := st.ListGroupSettings("")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	out := make([]internalSessionRow, 0)
	for _, row := range rows {
		if strings.TrimSpace(row.HarnessSessionID) == "" {
			continue
		}
		item := internalSessionRow{
			WorkspaceID: row.WorkspaceID, GroupID: row.GroupID, SessionID: row.HarnessSessionID,
			RootID:       state.RootRef(row.ID),
			WorkspaceRef: st.WorkspaceRef(row.WorkspaceID), GroupRef: st.GroupRef(row.WorkspaceID, row.GroupID),
		}
		if s.workspaces != nil {
			if ws, ok := s.workspaces.ByID(row.WorkspaceID); ok {
				item.WorkspaceName = ws.Name()
				item.GroupName = ws.GroupName(row.GroupID)
			}
		}
		if pg, ok, _ := st.ProjectOfGroup(row.WorkspaceID, row.GroupID); ok {
			item.ProjectID = pg.ProjectID
			item.ProjectRef = st.ProjectRef(pg.ProjectID)
			if p, ok, _ := st.GetProject(pg.ProjectID); ok {
				item.ProjectName = p.Name
			}
		}
		if b, isPlatform := s.platformBindingFromCtx(c); isPlatform && (row.WorkspaceID != b.WorkspaceID || row.GroupID != b.GroupID) {
			continue
		}
		out = append(out, item)
	}
	c.JSON(http.StatusOK, gin.H{"sessions": out})
}

func (s *Server) handleInternalChannelSessionSave(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	var req struct {
		WorkspaceID string `json:"workspace_id"`
		GroupID     string `json:"group_id"`
		SessionID   string `json:"session_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.WorkspaceID == "" || req.GroupID == "" || req.SessionID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace_id、group_id、session_id 必填"})
		return
	}
	if s.denyIfGroupOutsideBinding(c, req.WorkspaceID, req.GroupID) {
		return
	}
	if err := st.SetHarnessSession(req.WorkspaceID, req.GroupID, req.SessionID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleInternalChannelSettings(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	wsID := strings.TrimSpace(c.Query("workspace_id"))
	groupID := strings.TrimSpace(c.Query("group_id"))
	if wsID == "" || groupID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace_id 与 group_id 必填"})
		return
	}
	if s.denyIfGroupOutsideBinding(c, wsID, groupID) {
		return
	}
	settings, err := st.EnsureGroupSettings(wsID, groupID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	wsRef := st.WorkspaceRef(wsID)
	if wsRef == "" {
		wsRef = wsID
	}
	groupRef := st.GroupRef(wsID, groupID)
	if groupRef == "" {
		groupRef = groupID
	}
	resp := gin.H{
		"workspace_id":       wsID,
		"group_id":           groupID,
		"chat_enabled":       settings.ChatEnabled == 1,
		"task_enabled":       settings.TaskEnabled == 1,
		"command_admins":     settings.CommandAdminsList(),
		"harness_session_id": settings.HarnessSessionID,
		"root_id":            state.RootRef(settings.ID),
		"workspace_ref":      wsRef,
		"group_ref":          groupRef,
		"project_id":         "",
		"project_ref":        "",
		"dispatch_admins":    []string{},
		"project_name":       "",
	}
	if s.workspaces != nil {
		if ws, ok := s.workspaces.ByID(wsID); ok {
			resp["workspace_name"] = ws.Name()
			resp["group_name"] = ws.GroupName(groupID)
		}
	}
	if pg, ok, err := st.ProjectOfGroup(wsID, groupID); err == nil && ok {
		resp["project_id"] = pg.ProjectID
		resp["project_ref"] = st.ProjectRef(pg.ProjectID)
		resp["dispatch_admins"] = pg.DispatchAdminsList()
		if p, ok, _ := st.GetProject(pg.ProjectID); ok {
			resp["project_name"] = p.Name
		}
	}
	c.JSON(http.StatusOK, resp)
}

func (s *Server) handleInternalChannelSend(c *gin.Context) {
	var req struct {
		WorkspaceID string `json:"workspace_id"`
		GroupID     string `json:"group_id"`
		Channel     string `json:"channel"`
		Text        string `json:"text"`
		ReplyTo     string `json:"reply_to"`
		MentionUser string `json:"mention_user_id"`
		// Mention 模型侧短引用：u<members.id>（@ 指定成员）或 none；requester 由插件换成 mention_user_id。
		Mention string `json:"mention"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.GroupID) == "" || strings.TrimSpace(req.Text) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "group_id 与 text 必填"})
		return
	}
	if s.denyIfGroupOutsideBinding(c, req.WorkspaceID, req.GroupID) {
		return
	}
	// 模型侧短号换回平台 ID（计划 5.8）：m<id> → 平台 message_id，u<id> → 平台 user_id；
	// 都限定在当前 (workspace_id, group_id) 内解析，别群的消息/成员直接拒绝。
	if st := s.harnessStore(); st != nil {
		if ref := strings.TrimSpace(req.ReplyTo); ref != "" && state.HasRefPrefix(ref, state.RefMessage) {
			if _, isRef := state.ParseRef(ref, state.RefMessage); isRef {
				msgID, ok, err := st.MessageByRef(ref, req.WorkspaceID, req.GroupID)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
				if !ok {
					c.JSON(http.StatusBadRequest, gin.H{"error": "引用的消息不存在或不属于本群（reply_to 应为 m<消息号>）"})
					return
				}
				req.ReplyTo = msgID
			}
		}
		if ref := strings.TrimSpace(req.Mention); ref != "" && state.HasRefPrefix(ref, state.RefMember) {
			if _, isRef := state.ParseRef(ref, state.RefMember); isRef {
				userID, ok, err := st.MemberByRef(ref, req.WorkspaceID, req.GroupID)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
					return
				}
				if !ok {
					c.JSON(http.StatusBadRequest, gin.H{"error": "要 @ 的成员不存在或不在本群（mention 应为 u<成员号>）"})
					return
				}
				req.MentionUser = userID
			}
		}
	}
	// 优先走应用层注册的渠道发送适配器（app.Start 注册的 ChannelReplySender → ChannelAdapter.Send），
	// 这样本地模式与平台模式在 Go 侧共用同一个渠道投递出口；未注册时（如独立 web/server 单元测试）回退旧 OneBot 直发。
	mention := strings.TrimSpace(req.MentionUser)
	if mention == "" {
		mention = strings.TrimSpace(req.Mention)
	}
	if sender := s.getChannelReplySender(); sender != nil {
		channel := strings.TrimSpace(req.Channel)
		if channel == "" {
			channel = "qq"
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
		err := sender(ctx, channel, req.WorkspaceID, req.GroupID, req.Text, req.ReplyTo, mention)
		cancel()
		if err != nil {
			logutil.Warn("harness 渠道消息发送失败", "channel", channel, "group", req.GroupID, "err", err)
			// 502 表示业务发送失败，插件据此直接报错给模型而不进离线补发队列。
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	if s.obClient == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "OneBot 客户端未初始化"})
		return
	}
	// 根 Client 没有绑定账号地址，必须按 workspace_id 取 For() 视图（账号覆盖或全局 im.api_base），
	// 否则 sendMessageE 会因 base 为空直接报「该账号没有配置出站地址」。
	client := s.obClient.For(req.WorkspaceID)
	if client == nil || client.Base() == "" {
		c.JSON(http.StatusBadGateway, gin.H{"error": "该账号没有配置出站地址"})
		return
	}
	var err error
	if req.ReplyTo != "" || req.MentionUser != "" {
		err = client.SendGroupReplyE(req.GroupID, req.ReplyTo, req.MentionUser, req.Text)
	} else {
		err = client.SendGroupMessageE(req.GroupID, req.Text)
	}
	if err != nil {
		logutil.Warn("harness 发群消息失败", "group", req.GroupID, "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleInternalTaskSync(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	var req struct {
		state.Task
		TaskRef string `json:"task_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	in := req.Task
	// 不带 task_id = 先建任务（按来源幂等建行或返回已有任务），返回的 id / mcp_scope 给插件拼提示词。
	// 带短号（t12 / 12）= 更新已有任务，先解析成 tasks.id；查不到直接 404，不新建。
	ref := strings.TrimSpace(req.TaskRef)
	if ref != "" {
		id, ok := state.ParseRef(ref, state.RefTask)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "task_id 无效：" + ref})
			return
		}
		in.ID = id
		existing, found, err := st.GetTask(in.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if !found {
			c.JSON(http.StatusNotFound, gin.H{"error": "任务不存在：" + ref})
			return
		}
		if s.denyIfTaskOutsideBinding(c, existing) {
			return
		}
	}
	if _, isPlatform := s.platformBindingFromCtx(c); isPlatform && in.ID == 0 {
		if s.denyIfGroupOutsideBinding(c, in.WorkspaceID, in.GroupID) {
			return
		}
	}
	task, err := st.UpsertTaskFromHarness(in)
	if err != nil {
		if errors.Is(err, state.ErrTaskSourceConflict) {
			existing, ok, _ := st.TaskBySource(in.WorkspaceID, in.GroupID, in.SourceMessageID)
			payload := gin.H{"error": err.Error()}
			if ok {
				payload["existing_task"] = existing
			}
			c.JSON(http.StatusConflict, payload)
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	_ = st.AppendTaskEvent(task.ID, "sync", `{"status":"`+task.Status+`"}`)
	c.JSON(http.StatusOK, gin.H{"task": task})
}

func (s *Server) handleInternalTaskEvent(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	var req struct {
		TaskID string `json:"task_id"`
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.TaskID == "" || req.Kind == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "task_id 与 kind 必填"})
		return
	}
	taskID, ok := state.ParseRef(strings.TrimSpace(req.TaskID), state.RefTask)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "task_id 无效：" + req.TaskID})
		return
	}
	t, found, err := st.GetTask(taskID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "任务不存在：" + req.TaskID})
		return
	}
	if s.denyIfTaskOutsideBinding(c, t) {
		return
	}
	if err := st.AppendTaskEvent(taskID, req.Kind, req.Detail); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleInternalTaskGet(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	taskRef := strings.TrimSpace(c.Query("task_id"))
	if taskRef == "" {
		taskRef = strings.TrimSpace(c.Query("id"))
	}
	task, ok, err := st.ResolveTaskRef(taskRef)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "任务不存在"})
		return
	}
	if s.denyIfTaskOutsideBinding(c, task) {
		return
	}
	artifacts, _ := st.ListTaskArtifacts(task.ID)
	c.JSON(http.StatusOK, gin.H{"task": task, "artifacts": artifacts})
}

func (s *Server) handleInternalTaskList(c *gin.Context) {
	st := s.harnessStore()
	if st == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "state 未初始化"})
		return
	}
	filter := state.TaskFilter{
		WorkspaceID: strings.TrimSpace(c.Query("workspace_id")),
		GroupID:     strings.TrimSpace(c.Query("group_id")),
	}
	if status := strings.TrimSpace(c.Query("status")); status != "" {
		filter.Statuses = []string{status}
	}
	if b, isPlatform := s.platformBindingFromCtx(c); isPlatform {
		if filter.WorkspaceID == "" {
			filter.WorkspaceID = b.WorkspaceID
		}
		if filter.GroupID == "" {
			filter.GroupID = b.GroupID
		}
		if s.denyIfGroupOutsideBinding(c, filter.WorkspaceID, filter.GroupID) {
			return
		}
	}
	rows, err := st.ListTasks(filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"tasks": rows})
}
