package app

import (
	"context"
	"fmt"
	"strings"

	"good-review-master/config"
	"good-review-master/onebot"
	platformsession "good-review-master/platform/session"
	"good-review-master/speech"
	"good-review-master/workspace"
)

// qqChannelName 是 QQ 渠道标识（对应 Run input.channel、会话 metadata.channel 等协议字段）。
const qqChannelName = "qq"

// qqChannelAdapter 是 QQ（OneBot）渠道适配器：把 onebot 群事件转换为通用渠道任务载荷，
// 并提供 QQ 窗口的会话映射键、绑定元数据与幂等键。
type qqChannelAdapter struct{}

func (qqChannelAdapter) Name() string { return qqChannelName }

func (qqChannelAdapter) WindowKey(workspaceID, groupID string) string {
	return ChannelWindowKey(qqChannelName, workspaceID, groupID)
}

func (qqChannelAdapter) SessionKey(workspaceID, groupID string, ts int64) string {
	return fmt.Sprintf("%s:%d", ChannelWindowKey(qqChannelName, workspaceID, groupID), ts)
}

func (qqChannelAdapter) BindingMetadata(payload map[string]any) map[string]any {
	workspaceID := channelPayloadString(payload, "workspace_id")
	groupID := channelPayloadString(payload, "group_id")
	return map[string]any{
		"channel":              qqChannelName,
		"channel_window_key":   ChannelWindowKey(qqChannelName, workspaceID, groupID),
		"channel_workspace_id": workspaceID,
		"channel_group_id":     groupID,
		"channel_project_id":   channelPayloadString(payload, "project_id"),
		"channel_root_id":      channelPayloadString(payload, "root_id"),
	}
}

func (qqChannelAdapter) IdempotencyKey(payload map[string]any) string {
	if src := channelPayloadString(payload, "source_message_id"); src != "" {
		return "qqmsg-" + src
	}
	return ""
}

func channelPayloadString(payload map[string]any, key string) string {
	v, ok := payload[key]
	if !ok || v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

// newQQChannelTaskBridge 把 QQ 群任务指令桥接到平台 Session（OpenSandbox 远程沙箱内的完整 Super Agent）。
//
// QQ 侧只负责把 onebot 群事件转换为渠道载荷；会话映射、沙箱启动、Run 投递、看门狗与
// 沙箱环境注入都由通用 channelTaskBridge 完成。群内回复与任务状态流转由沙箱内插件
// 通过 /internal/channel/*、/internal/tasks/* 完成（使用会话级 pst_ 短期令牌）。
func newQQChannelTaskBridge(
	cfg config.Snapshot,
	workspaces *workspace.Manager,
	getSvc func() (*platformsession.Service, error),
) speech.TaskBridgeFunc {
	bridge := newChannelTaskBridge(qqChannelAdapter{}, cfg, workspaces, getSvc)
	return func(ctx context.Context, workspaceID string, event onebot.Event, groupID, command, text string) error {
		payload, err := buildQQChannelPayload(workspaces, workspaceID, event, groupID, command, text)
		if err != nil {
			return err
		}
		return bridge.Submit(ctx, ChannelInboundTask{
			Channel:     qqChannelName,
			WorkspaceID: workspaceID,
			GroupID:     groupID,
			Command:     command,
			Text:        text,
			Payload:     payload,
		})
	}
}
