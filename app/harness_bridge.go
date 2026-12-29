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

// recentChatLimit 随任务指令带给 super agent 的群聊上文条数：本条指令之前的最近 20 条。
const recentChatLimit = 20

// recentChatAttachment 群聊上文里一条消息的图片/文件摘要（短号 + 文件名）。
type recentChatAttachment struct {
	Kind string `json:"kind"` // image / file
	Ref  string `json:"ref"`
	Name string `json:"name,omitempty"`
}

// recentChatMessage 随 /channel/inbound 发给 super agent 的一条群聊上文。
// 字段与插件 index.js 的 formatRecentMessages 对应；只含短号，不带平台长 ID。
type recentChatMessage struct {
	MsgID       string                 `json:"msg_id"`
	Sender      string                 `json:"sender"`
	SenderRef   string                 `json:"sender_ref,omitempty"`
	TS          int64                  `json:"ts"`
	Content     string                 `json:"content"`
	ReplyTo     string                 `json:"reply_to,omitempty"`
	Attachments []recentChatAttachment `json:"attachments,omitempty"`
}

// recentGroupChat 读取本条任务指令之前的最近 recentChatLimit 条群聊（时间升序）。
// 优先按当前消息行号取严格早于它的消息；当前消息尚未落库（没有行号）时退回取最近 N 条。
// 正文里的 @昵称(openid) 换成成员短号 u<id>，与 super agent 聊天记录/工具入参保持同一套短号。
func recentGroupChat(st *state.Store, projectID, workspaceID, groupID, currentMsgRef string) []recentChatMessage {
	if st == nil {
		return nil
	}
	var rows []state.ProjectMessage
	loaded := false
	if rowID, ok := state.ParseRef(currentMsgRef, state.RefMessage); ok {
		_, before, _, found, err := st.ProjectMessageContext(projectID, workspaceID, groupID, rowID, recentChatLimit, 0)
		if err != nil {
			logutil.Warn("读取任务指令前的群聊上文失败", "group", groupID, "err", err)
		} else if found {
			rows = before
			loaded = true
		}
	}
	if !loaded {
		latest, err := st.SearchProjectMessages(projectID, workspaceID, groupID, state.ProjectMessageFilter{Limit: recentChatLimit})
		if err != nil {
			logutil.Warn("读取最近群聊失败", "group", groupID, "err", err)
			return nil
		}
		for i := len(latest) - 1; i >= 0; i-- {
			if currentMsgRef != "" && latest[i].MsgRef == currentMsgRef {
				continue
			}
			rows = append(rows, latest[i])
		}
	}
	if len(rows) == 0 {
		return nil
	}

	userIDs := make([]string, 0, len(rows))
	keys := make([]state.MessageKey, 0, len(rows))
	for _, row := range rows {
		if row.UserID != "" {
			userIDs = append(userIDs, row.UserID)
		}
		keys = append(keys, state.MessageKey{WorkspaceID: row.WorkspaceID, GroupID: row.GroupID, MessageID: row.MessageID})
	}
	shortIDs := st.Scope(workspaceID).LookupMemberShortIDs(groupID, userIDs)
	rewriteMentions := func(content string) string {
		for openid, short := range shortIDs {
			if openid == "" || short == "" || openid == short {
				continue
			}
			content = strings.ReplaceAll(content, "("+openid+")", "("+short+")")
		}
		return content
	}
	filesByKey, err := st.ProjectMessageFiles(projectID, workspaceID, groupID, keys)
	if err != nil {
		logutil.Warn("读取群聊上文附件失败", "group", groupID, "err", err)
	}
	imagesByKey, err := st.ProjectMessageImages(projectID, workspaceID, groupID, keys)
	if err != nil {
		logutil.Warn("读取群聊上文图片失败", "group", groupID, "err", err)
	}

	out := make([]recentChatMessage, 0, len(rows))
	for _, row := range rows {
		key := state.MessageKey{WorkspaceID: row.WorkspaceID, GroupID: row.GroupID, MessageID: row.MessageID}
		var attachments []recentChatAttachment
		for _, img := range imagesByKey[key] {
			attachments = append(attachments, recentChatAttachment{Kind: "image", Ref: img.ImageRef(), Name: strings.TrimSpace(img.FileName)})
		}
		for _, f := range filesByKey[key] {
			attachments = append(attachments, recentChatAttachment{Kind: "file", Ref: state.FormatRef(state.RefFile, f.ID), Name: strings.TrimSpace(f.FileName)})
		}
		out = append(out, recentChatMessage{
			MsgID:       row.MsgRef,
			Sender:      row.SenderName,
			SenderRef:   shortIDs[row.UserID],
			TS:          row.TS,
			Content:     rewriteMentions(row.Content),
			ReplyTo:     row.ReplyTo,
			Attachments: attachments,
		})
	}
	return out
}

// newHarnessTaskBridge 返回 Go → harness 插件的任务指令投递函数。
//
// 门控在这里集中做：群必须开启 task_enabled 且映射到活跃项目；写操作（#新建任务 /
// #修改任务 / #开始任务 / #取消任务）校验派活管理员，读操作（#项目查询）对群成员开放。
// 指令原文（含 <文档名> 与意见）原样带给 super agent，Go 不预匹配/不改写。
func newHarnessTaskBridge(cfg config.Snapshot, workspaces *workspace.Manager) speech.TaskBridgeFunc {
	client := &http.Client{Timeout: 10 * time.Second}
	return func(ctx context.Context, workspaceID string, event onebot.Event, groupID, command, text string) error {
		if !cfg().AppHarness.Enabled {
			return fmt.Errorf("harness 对接未启用（config.yaml harness.enabled）")
		}
		payload, err := buildQQChannelPayload(workspaces, workspaceID, event, groupID, command, text)
		if err != nil {
			return err
		}
		body, _ := json.Marshal(payload)
		url := strings.TrimRight(cfg().AppHarness.PluginURL, "/") + "/channel/inbound"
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

// buildQQChannelPayload 构造 QQ 渠道任务指令的插件入参（/channel/inbound 与平台 channel_task Run 共用），
// 集中做群 task_enabled、项目映射与派活管理员权限校验，并附上模型短引用与最近群聊上下文。
func buildQQChannelPayload(workspaces *workspace.Manager, workspaceID string, event onebot.Event, groupID, command, text string) (map[string]any, error) {
	st := workspaces.StateStore()
	if st == nil {
		return nil, fmt.Errorf("state.db 不可用")
	}
	settings, err := st.EnsureGroupSettings(workspaceID, groupID)
	if err != nil {
		return nil, err
	}
	if settings.TaskEnabled != 1 {
		return nil, fmt.Errorf("本群未开启任务功能")
	}
	pg, ok, err := st.ProjectOfGroup(workspaceID, groupID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("本群还没有关联项目，无法处理任务")
	}
	dispatchAllowed := policy.CanDispatch(pg.DispatchAdminsList(), event.UserID)
	if command != speech.KeywordTaskQuery && !dispatchAllowed {
		return nil, fmt.Errorf("你没有本群的派活权限")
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
	msgRef := st.MessageRef(workspaceID, groupID, event.MessageID)
	requesterMemberID, err := st.EnsureMemberRow(workspaceID, groupID, event.UserID, requesterName)
	if err != nil {
		return nil, err
	}
	requesterRef := state.FormatRef(state.RefMember, requesterMemberID)
	// 把本条任务指令之前的最近 20 条群聊一并带给 super agent，供它理解语境后再派子 Agent。
	recentMessages := recentGroupChat(st, pg.ProjectID, workspaceID, groupID, msgRef)
	payload := map[string]any{
		"channel":           qqChannelName,
		"workspace_id":      workspaceID,
		"group_id":          groupID,
		"project_id":        pg.ProjectID,
		"command":           command,
		"text":              text,
		"requester_id":      requesterMemberID,
		"requester_name":    requesterName,
		"dispatch_allowed":  dispatchAllowed,
		"source_message_id": event.MessageID,
		"source_ts":         int64(event.Time),
		// 短引用
		"root_id":       state.RootRef(settings.ID),
		"workspace_ref": workspaceRef,
		"group_ref":     groupRef,
		"project_ref":   projectRef,
		"requester_ref": requesterRef,
		"msg_ref":       msgRef,
	}
	if len(recentMessages) > 0 {
		payload["recent_messages"] = recentMessages
	}
	return payload, nil
}
