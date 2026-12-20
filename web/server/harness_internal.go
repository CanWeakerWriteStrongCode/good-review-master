package server

import (
	"errors"
	"net/http"
	"strings"

	"good-review-master/logutil"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// registerHarnessInternalRoutes 注册供 harness 插件回调的内部接口（/internal/*）。
// 只接受回环 + Bearer harness_token；token 为空时拒绝所有请求，避免裸奔。
func (s *Server) registerHarnessInternalRoutes(engine *gin.Engine) {
	g := engine.Group("/internal")
	g.Use(func(c *gin.Context) {
		token := strings.TrimSpace(s.cfg().HarnessToken)
		if token == "" {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "harness_token 未配置"})
			return
		}
		if strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ") != token {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	})
	g.GET("/qq/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	g.GET("/qq/sessions", s.handleInternalQQSessions)
	g.POST("/qq/session", s.handleInternalQQSessionSave)
	g.GET("/qq/settings", s.handleInternalQQSettings)
	g.POST("/qq/send", s.handleInternalQQSend)
	g.POST("/tasks/sync", s.handleInternalTaskSync)
	g.POST("/tasks/event", s.handleInternalTaskEvent)
	g.GET("/tasks/get", s.handleInternalTaskGet)
	g.GET("/tasks/list", s.handleInternalTaskList)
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
}

func (s *Server) handleInternalQQSessions(c *gin.Context) {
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
		item := internalSessionRow{WorkspaceID: row.WorkspaceID, GroupID: row.GroupID, SessionID: row.HarnessSessionID}
		if s.workspaces != nil {
			if ws, ok := s.workspaces.ByID(row.WorkspaceID); ok {
				item.WorkspaceName = ws.Name()
				item.GroupName = ws.GroupName(row.GroupID)
			}
		}
		if pg, ok, _ := st.ProjectOfGroup(row.WorkspaceID, row.GroupID); ok {
			item.ProjectID = pg.ProjectID
			if p, ok, _ := st.GetProject(pg.ProjectID); ok {
				item.ProjectName = p.Name
			}
		}
		out = append(out, item)
	}
	c.JSON(http.StatusOK, gin.H{"sessions": out})
}

func (s *Server) handleInternalQQSessionSave(c *gin.Context) {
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
	if err := st.SetHarnessSession(req.WorkspaceID, req.GroupID, req.SessionID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) handleInternalQQSettings(c *gin.Context) {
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
	settings, err := st.EnsureGroupSettings(wsID, groupID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	resp := gin.H{
		"workspace_id":       wsID,
		"group_id":           groupID,
		"chat_enabled":       settings.ChatEnabled == 1,
		"task_enabled":       settings.TaskEnabled == 1,
		"command_admins":     settings.CommandAdminsList(),
		"harness_session_id": settings.HarnessSessionID,
		"project_id":         "",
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
		resp["dispatch_admins"] = pg.DispatchAdminsList()
		if p, ok, _ := st.GetProject(pg.ProjectID); ok {
			resp["project_name"] = p.Name
		}
	}
	c.JSON(http.StatusOK, resp)
}

func (s *Server) handleInternalQQSend(c *gin.Context) {
	var req struct {
		WorkspaceID string `json:"workspace_id"`
		GroupID     string `json:"group_id"`
		Text        string `json:"text"`
		ReplyTo     string `json:"reply_to"`
		MentionUser string `json:"mention_user_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.GroupID) == "" || strings.TrimSpace(req.Text) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "group_id 与 text 必填"})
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
	var in state.Task
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if strings.TrimSpace(in.TaskID) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "task_id 必填"})
		return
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
	_ = st.AppendTaskEvent(task.TaskID, "sync", `{"status":"`+task.Status+`"}`)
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
	if err := st.AppendTaskEvent(req.TaskID, req.Kind, req.Detail); err != nil {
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
	taskID := strings.TrimSpace(c.Query("task_id"))
	task, ok, err := st.GetTask(taskID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "任务不存在"})
		return
	}
	artifacts, _ := st.ListTaskArtifacts(taskID)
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
	rows, err := st.ListTasks(filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"tasks": rows})
}
