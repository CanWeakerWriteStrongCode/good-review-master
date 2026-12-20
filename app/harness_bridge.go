package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"good-review-master/config"
	"good-review-master/logutil"
	"good-review-master/onebot"
	"good-review-master/policy"
	"good-review-master/speech"
	"good-review-master/state"
	"good-review-master/workspace"
)

// newHarnessTaskBridge 返回 Go → harness 插件的任务指令投递函数。
//
// 门控在这里集中做：群必须开启 task_enabled 且映射到活跃项目；写操作（#新建任务 /
// #修改任务 / #开始任务 / #取消任务）校验派活管理员，读操作（#项目查询）对群成员开放。
// 指令原文（含 <文档名> 与意见）原样带给 super agent，Go 不预匹配/不改写。
func newHarnessTaskBridge(cfg config.Snapshot, workspaces *workspace.Manager) speech.TaskBridgeFunc {
	client := &http.Client{Timeout: 10 * time.Second}
	return func(ctx context.Context, workspaceID string, event onebot.Event, groupID, command, text string) error {
		if !cfg().Harness.Enabled {
			return fmt.Errorf("harness 对接未启用（config.yaml harness.enabled）")
		}
		st := workspaces.StateStore()
		if st == nil {
			return fmt.Errorf("state.db 不可用")
		}
		settings, err := st.EnsureGroupSettings(workspaceID, groupID)
		if err != nil {
			return err
		}
		if settings.TaskEnabled != 1 {
			return fmt.Errorf("本群未开启任务功能")
		}
		pg, ok, err := st.ProjectOfGroup(workspaceID, groupID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("本群还没有关联项目，无法处理任务")
		}
		dispatchAllowed := policy.CanDispatch(pg.DispatchAdminsList(), event.UserID)
		if command != speech.KeywordTaskQuery && !dispatchAllowed {
			return fmt.Errorf("你没有本群的派活权限")
		}
		requesterName := event.UserID
		if event.Sender != nil && strings.TrimSpace(event.Sender.Nickname) != "" {
			requesterName = strings.TrimSpace(event.Sender.Nickname)
		}
		// 模型侧短引用（计划 5.8）：插件拼根会话提示词用短号，长 ID 只走内部契约。
		workspaceRef := st.WorkspaceRef(workspaceID)
		if workspaceRef == "" {
			workspaceRef = workspaceID
		}
		groupRef := st.GroupRef(workspaceID, groupID)
		if groupRef == "" {
			groupRef = groupID
		}
		projectRef := st.ProjectRef(pg.ProjectID)
		if projectRef == "" {
			projectRef = pg.ProjectID
		}
		payload := map[string]any{
			"workspace_id":      workspaceID,
			"group_id":          groupID,
			"project_id":        pg.ProjectID,
			"command":           command,
			"text":              text,
			"requester_id":      event.UserID,
			"requester_name":    requesterName,
			"dispatch_allowed":  dispatchAllowed,
			"source_message_id": event.MessageID,
			// 短引用
			"root_id":       state.RootRef(settings.ID),
			"workspace_ref": workspaceRef,
			"group_ref":     groupRef,
			"project_ref":   projectRef,
			"requester_ref": st.EnsureMemberRef(workspaceID, groupID, event.UserID, requesterName),
			"msg_ref":       st.MessageRef(workspaceID, groupID, event.MessageID),
		}
		body, _ := json.Marshal(payload)
		url := strings.TrimRight(cfg().Harness.PluginURL, "/") + "/qq/inbound"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if token := strings.TrimSpace(cfg().HarnessToken); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			logutil.Warn("harness 插件不可达，任务指令投递失败", "group", groupID, "command", command, "err", err)
			return fmt.Errorf("%w（%v）", speech.ErrSubAgentDown, err)
		}
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 500 {
			logutil.Warn("harness 插件内部错误，子代理可能已退出", "group", groupID, "command", command,
				"status", resp.StatusCode, "body", strings.TrimSpace(string(msg)))
			return fmt.Errorf("%w（HTTP %d）", speech.ErrSubAgentDown, resp.StatusCode)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("harness 插件返回 HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		return nil
	}
}
