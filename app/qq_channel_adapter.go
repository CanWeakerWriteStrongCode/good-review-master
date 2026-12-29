package app

import (
	"context"
	"fmt"
	"strings"

	"good-review-master/config"
	"good-review-master/onebot"
	platformsession "good-review-master/platform/session"
	"good-review-master/speech"
	"good-review-master/state"
	"good-review-master/workspace"
)

// qqChannelName 是 QQ 渠道标识（对应 Run input.channel、会话 metadata.channel 等协议字段）。
const qqChannelName = "qq"

// qqChannelAdapter 是 QQ（OneBot）渠道适配器：把 onebot 群事件转换为通用渠道任务载荷，
// 并提供 QQ 窗口的会话映射键、绑定元数据与幂等键。
type qqChannelAdapter struct {
	obClient *onebot.Client
	store    *state.Store
}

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

// Send 实现 ChannelAdapter.Send：把短引用 m<id> / u<id> 在当前 (workspace, group) 内解析回 QQ 平台 ID 后发送。
func (a qqChannelAdapter) Send(_ context.Context, out ChannelOutbound) error {
	text := strings.TrimSpace(out.Text)
	if text == "" || strings.TrimSpace(out.GroupID) == "" {
		return fmt.Errorf("回复内容与群号不能为空")
	}
	if a.obClient == nil {
		return fmt.Errorf("OneBot 客户端未初始化")
	}
	client := a.obClient.For(out.WorkspaceID)
	if client == nil || client.Base() == "" {
		return fmt.Errorf("该账号没有配置出站地址")
	}
	replyTo := strings.TrimSpace(out.ReplyTo)
	mention := strings.TrimSpace(out.Mention)
	if st := a.store; st != nil {
		// 引用/成员短号解析失败时不丢弃整条正文，降级为不带引用/不 @ 发送。
		if replyTo != "" && state.HasRefPrefix(replyTo, state.RefMessage) {
			if msgID, ok, err := st.MessageByRef(replyTo, out.WorkspaceID, out.GroupID); err == nil && ok {
				replyTo = msgID
			} else {
				replyTo = ""
			}
		}
		if mention != "" && state.HasRefPrefix(mention, state.RefMember) {
			if userID, ok, err := st.MemberByRef(mention, out.WorkspaceID, out.GroupID); err == nil && ok {
				mention = userID
			} else {
				mention = ""
			}
		}
	}
	if replyTo != "" || mention != "" {
		return client.SendGroupReplyE(out.GroupID, replyTo, mention, text)
	}
	return client.SendGroupMessageE(out.GroupID, text)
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
// 沙箱环境注入都由通用 channelTaskBridge 完成。群内回复由沙箱插件写成平台 reply 事件流
// 再交由 qqChannelAdapter.Send 投递（任务台账经 /internal/tasks/* 同步，使用会话级 pst_ 短期令牌）。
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
