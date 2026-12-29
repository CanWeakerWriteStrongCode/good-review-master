package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"
)

type sentReply struct {
	channel, workspaceID, groupID, text, replyTo, mention string
}

func Test平台Reply事件有序分发到应用层渠道回调(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open state: %v", err)
	}
	// worker 在 store 关闭后因 database is closed 自动退出。
	defer func() { _ = st.Close() }()

	// 1) 预置一条历史 reply，验证启动基线（MaxPlatformSessionEventID）不会重投历史回复。
	svc := platformsession.NewService(platformsession.Options{
		Store:         st,
		Provider:      platformsandbox.NewLocalProcessProvider(t.TempDir()),
		DefaultTenant: "default",
		DefaultApp:    "good-review",
	})
	sess, _, err := svc.CreateSession(ctx, "default", "good-review", "qq:bot_1:888", platformsession.CreateSessionOptions{Metadata: map[string]any{
		"channel": "qq", "channel_workspace_id": "bot_1", "channel_group_id": "888",
	}})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess, ok, err := st.GetPlatformSession(ctx, sess.ID)
	if err != nil || !ok {
		t.Fatalf("GetPlatformSession: ok=%v err=%v", ok, err)
	}
	plainSess, _, err := svc.CreateSession(ctx, "default", "default", "generic-web-session", platformsession.CreateSessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession(plain): %v", err)
	}
	r1, _, err := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "hi"}, "rk1")
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	r2, _, err := svc.CreateRun(ctx, "default", plainSess.ID, map[string]any{"message": "hi"}, "rk2")
	if err != nil {
		t.Fatalf("CreateRun(plain): %v", err)
	}

	// 历史事件（分发器启动前写入）不应被消费。
	if err := svc.HandleBridgeEvent(ctx, platformsession.BridgeEvent{SessionID: sess.ID, RunID: r1.ID, Type: platformsession.EventTypeReply, Text: "历史回复"}); err != nil {
		t.Fatalf("历史 reply: %v", err)
	}

	srv := &Server{}
	var mu sync.Mutex
	var sent []sentReply
	srv.SetChannelReplySender(func(_ context.Context, channel, ws, group, text, replyTo, mention string) error {
		mu.Lock()
		defer mu.Unlock()
		if text == "触发投递失败" {
			return errors.New("模拟出站失败")
		}
		sent = append(sent, sentReply{channel, ws, group, text, replyTo, mention})
		return nil
	})
	srv.startPlatformReplyDispatcher(svc, st)

	// 启动后写入的事件：普通回复 → 非渠道绑定会话回复（跳过）→ 投递失败回复（跳过不阻塞）→ 终态后回复。
	if err := svc.HandleBridgeEvent(ctx, platformsession.BridgeEvent{
		SessionID: sess.ID, RunID: r1.ID, Type: platformsession.EventTypeReply, Text: "第一条回复",
		Payload: map[string]any{"reply_to": "m101", "mention": "u7"},
	}); err != nil {
		t.Fatalf("reply1: %v", err)
	}
	if err := svc.HandleBridgeEvent(ctx, platformsession.BridgeEvent{
		SessionID: plainSess.ID, RunID: r2.ID, Type: platformsession.EventTypeReply, Text: "纯 API 会话回复不投递外部渠道",
	}); err != nil {
		t.Fatalf("plain reply: %v", err)
	}
	if err := svc.HandleBridgeEvent(ctx, platformsession.BridgeEvent{
		SessionID: sess.ID, RunID: r1.ID, Type: platformsession.EventTypeReply, Text: "触发投递失败",
	}); err != nil {
		t.Fatalf("reply fail: %v", err)
	}
	if err := svc.HandleBridgeEvent(ctx, platformsession.BridgeEvent{SessionID: sess.ID, RunID: r1.ID, Type: "run.completed", Text: "done"}); err != nil {
		t.Fatalf("run.completed: %v", err)
	}
	if err := svc.HandleBridgeEvent(ctx, platformsession.BridgeEvent{
		SessionID: sess.ID, RunID: r1.ID, Type: platformsession.EventTypeReply, Text: "终态后的第二条回复",
	}); err != nil {
		t.Fatalf("reply after terminal: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(sent)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("投递条数 = %d，期望 2（历史回复与非渠道会话回复均应跳过，失败条不应阻塞）：%+v", len(sent), sent)
	}
	want0 := sentReply{"qq", "bot_1", "888", "第一条回复", "m101", "u7"}
	if sent[0] != want0 {
		t.Fatalf("第一条投递 = %+v，期望 %+v", sent[0], want0)
	}
	want1 := sentReply{"qq", "bot_1", "888", "终态后的第二条回复", "", ""}
	if sent[1] != want1 {
		t.Fatalf("第二条投递 = %+v，期望 %+v", sent[1], want1)
	}
}

func TestDeliverPlatformReplyEvent无回调时安全跳过(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open state: %v", err)
	}
	defer func() { _ = st.Close() }()
	sess, _, err := st.CreatePlatformSession(ctx, state.PlatformSession{
		ID: "sess_nosender", TenantID: "default", AppID: "good-review", SessionKey: "k-nosender",
		Status: state.PlatformSessionReady, MetadataJSON: `{"channel":"qq","channel_workspace_id":"w","channel_group_id":"g"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev, err := st.AppendPlatformSessionEvent(ctx, sess.ID, "run_x", platformsession.EventTypeReply, `{"text":"hello"}`)
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{}
	// 未注册 sender 时不 panic。
	srv.deliverPlatformReplyEvent(st, ev)
}
