package server

// platform_reply_dispatch.go：平台 reply 事件 → 应用层渠道投递。
//
// 沙箱内插件不直接调宿主的发群接口（如 QQ OneBot），而是把要发给用户的文本作为通用会话事件
// reply（type=reply，payload 带 text / reply_to / mention 短引用）写入平台事件流。
// 本分发器按事件自增 id 顺序读取 reply 事件，查出会话 metadata 里的渠道绑定（channel / workspace_id / group_id），
// 交给应用层注册的 ChannelReplySender 投递。平台层只存通用事件，不感知具体渠道协议。
//
// 顺序与幂等：
//   - 单 worker 按 platform_session_events.id 升序顺序消费（事件 seq 内有序，reply 又先于同轮 run.completed 上报）；
//   - 启动基线取当前最大事件 id，进程重启不会把历史回复再发一遍；
//   - 单条投递失败只记日志并推进游标，不阻塞后续回复（避免一条目标异常卡死整个队列）。

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"good-review-master/logutil"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"
)

// ChannelReplySender 是应用层注册的渠道回复投递回调。
// channel 来自会话 metadata.channel；workspaceID/groupID 来自 metadata 的渠道窗口绑定；
// replyToRef / mentionRef 为模型侧短引用（m<消息号> / u<成员号>，由渠道适配器解析成平台 ID，也可原样透传非短号值）。
type ChannelReplySender func(ctx context.Context, channel, workspaceID, groupID, text, replyToRef, mentionRef string) error

// SetChannelReplySender 注册应用层渠道回复投递回调（应由 app 层在启动阶段设置）。
func (s *Server) SetChannelReplySender(fn ChannelReplySender) {
	s.platformReplyMu.Lock()
	defer s.platformReplyMu.Unlock()
	s.channelReplySender = fn
}

func (s *Server) getChannelReplySender() ChannelReplySender {
	s.platformReplyMu.RLock()
	defer s.platformReplyMu.RUnlock()
	return s.channelReplySender
}

// startPlatformReplyDispatcher 在平台会话服务首次创建时启动一次回复事件消费循环。
func (s *Server) startPlatformReplyDispatcher(svc *platformsession.Service, st *state.Store) {
	if svc == nil || st == nil {
		return
	}
	s.platformReplyOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		lastID, err := st.MaxPlatformSessionEventID(ctx)
		cancel()
		if err != nil {
			logutil.Warn("回复事件消费基线读取失败，按 0 起步", "err", err)
			lastID = 0
		}
		cursor := &platformReplyCursor{id: lastID}
		wake := make(chan struct{}, 1)
		svc.AddEventListener(func(ev state.PlatformSessionEvent) {
			if ev.Type != platformsession.EventTypeReply {
				return
			}
			select {
			case wake <- struct{}{}:
			default:
			}
		})
		go s.runPlatformReplyWorker(st, cursor, wake)
		logutil.Info("平台 reply 事件消费分发器已启动", "baseline_event_id", lastID)
	})
}

type platformReplyCursor struct {
	id int64
}

func (s *Server) runPlatformReplyWorker(st *state.Store, cursor *platformReplyCursor, wake <-chan struct{}) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	drain := func() bool {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			rows, err := st.ListPlatformSessionEventsAfterID(ctx, cursor.id, platformsession.EventTypeReply, 100)
			cancel()
			if err != nil {
				if strings.Contains(err.Error(), "database is closed") {
					return false
				}
				logutil.Warn("读取平台 reply 事件失败，稍后重试", "err", err)
				return true
			}
			if len(rows) == 0 {
				return true
			}
			for _, row := range rows {
				s.deliverPlatformReplyEvent(st, row)
				cursor.id = row.ID
			}
			if len(rows) < 100 {
				return true
			}
		}
	}
	for {
		select {
		case <-wake:
		case <-ticker.C:
		}
		if !drain() {
			return
		}
	}
}

// deliverPlatformReplyEvent 处理单条 reply 事件（独立成方法便于单元测试）。
func (s *Server) deliverPlatformReplyEvent(st *state.Store, row state.PlatformSessionEvent) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	sess, ok, err := st.GetPlatformSession(ctx, row.SessionID)
	if err != nil || !ok {
		logutil.Warn("reply 事件对应会话不存在，跳过投递", "event_id", row.ID, "session_id", row.SessionID, "err", err)
		return
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(sess.MetadataJSON), &meta)
	channel := metaString(meta, "channel")
	workspaceID := metaString(meta, "channel_workspace_id")
	groupID := metaString(meta, "channel_group_id")
	// 非渠道绑定的通用平台会话：reply 只留在平台事件流里供调用方自行订阅，应用层不做外部投递。
	if channel == "" || workspaceID == "" || groupID == "" {
		return
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(row.PayloadJSON), &payload)
	text, _ := payload["text"].(string)
	if strings.TrimSpace(text) == "" {
		return
	}
	replyTo, _ := payload["reply_to"].(string)
	mention, _ := payload["mention"].(string)

	sender := s.getChannelReplySender()
	if sender == nil {
		logutil.Warn("未注册渠道回复投递回调，reply 事件仅保留在事件流中", "event_id", row.ID, "channel", channel)
		return
	}
	if err := sender(ctx, channel, workspaceID, groupID, text, replyTo, mention); err != nil {
		logutil.Warn("渠道回复投递失败", "event_id", row.ID, "channel", channel, "group", groupID, "err", err)
		return
	}
	logutil.Debug("渠道回复已投递", "event_id", row.ID, "channel", channel, "group", groupID)
}

func metaString(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	s, _ := meta[key].(string)
	return strings.TrimSpace(s)
}
