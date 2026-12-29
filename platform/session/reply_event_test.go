package session

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	"good-review-master/state"
)

func Test平台Reply事件写入事件流且允许终态后上报(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	svc := NewService(Options{
		Store:         st,
		Provider:      platformsandbox.NewLocalProcessProvider(t.TempDir()),
		Bridge:        &fakeBridge{},
		DefaultTenant: "default",
		DefaultApp:    "good-review",
	})

	sess, _, err := svc.CreateSession(ctx, "default", "good-review", "reply-test-group", CreateSessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	other, _, err := svc.CreateSession(ctx, "default", "good-review", "reply-test-other", CreateSessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession(other): %v", err)
	}
	run, _, err := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "执行任务"}, "reply-k1")
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	otherRun, _, err := svc.CreateRun(ctx, "default", other.ID, map[string]any{"message": "另一个会话"}, "reply-k2")
	if err != nil {
		t.Fatalf("CreateRun(other): %v", err)
	}

	// 空文本（含 payload.text 也为空）应拒绝且不落库。
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: run.ID, Type: EventTypeReply, Text: "  "}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("空文本 reply 期望 ErrInvalidInput，实际 %v", err)
	}
	// run_id 不属于该 session 时应拒绝。
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: otherRun.ID, Type: EventTypeReply, Text: "越权"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨会话 reply 期望 ErrNotFound，实际 %v", err)
	}

	// Run 终态前上报的回复。
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{
		SessionID: sess.ID, RunID: run.ID, Type: EventTypeReply,
		Payload: map[string]any{"text": "主动阶段回复", "reply_to": "m10", "mention": "u2"},
	}); err != nil {
		t.Fatalf("终态前 reply 失败: %v", err)
	}
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: run.ID, Type: "run.completed", Text: "首轮结果"}); err != nil {
		t.Fatalf("run.completed: %v", err)
	}
	// Run 已进入终态后（如子代理异步汇报轮次）仍允许写入 reply，且不得修改 Run 终态。
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{
		SessionID: sess.ID, RunID: run.ID, Type: EventTypeReply, Text: "子代理异步汇报",
	}); err != nil {
		t.Fatalf("终态后 reply 失败: %v", err)
	}
	// 普通迟到状态事件仍被忽略，不能覆盖终态。
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: run.ID, Type: "run.failed", Error: "迟到失败"}); err != nil {
		t.Fatalf("迟到 run.failed: %v", err)
	}

	gotRun, ok, err := st.GetPlatformRun(ctx, run.ID)
	if err != nil || !ok {
		t.Fatalf("GetPlatformRun: ok=%v err=%v", ok, err)
	}
	if gotRun.Status != state.PlatformRunCompleted {
		t.Fatalf("Run 终态被 reply 或迟到事件改变: %+v", gotRun)
	}

	events, err := st.ListPlatformSessionEvents(ctx, sess.ID, 0, "", 50)
	if err != nil {
		t.Fatalf("ListPlatformSessionEvents: %v", err)
	}
	var replies []state.PlatformSessionEvent
	for _, ev := range events {
		if ev.Type == EventTypeReply {
			replies = append(replies, ev)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("reply 事件数 = %d，期望 2（%v）", len(replies), events)
	}
	if replies[1].Seq <= replies[0].Seq {
		t.Fatalf("reply seq 未递增: %+v", replies)
	}
	var p0, p1 map[string]any
	_ = json.Unmarshal([]byte(replies[0].PayloadJSON), &p0)
	_ = json.Unmarshal([]byte(replies[1].PayloadJSON), &p1)
	if p0["text"] != "主动阶段回复" || p0["reply_to"] != "m10" || p0["mention"] != "u2" {
		t.Fatalf("第一条 reply payload 不符合预期: %+v", p0)
	}
	if p1["text"] != "子代理异步汇报" {
		t.Fatalf("终态后 reply payload 不符合预期: %+v", p1)
	}
	if replies[0].ID == 0 || replies[1].ID <= replies[0].ID {
		t.Fatalf("事件自增 id 异常: %d, %d", replies[0].ID, replies[1].ID)
	}

	// 游标查询：只返回 afterID 之后的 reply 事件，按 id 升序。
	baseID := replies[0].ID
	after, err := st.ListPlatformSessionEventsAfterID(ctx, baseID, EventTypeReply, 100)
	if err != nil {
		t.Fatalf("ListPlatformSessionEventsAfterID: %v", err)
	}
	if len(after) != 1 || after[0].ID != replies[1].ID {
		t.Fatalf("afterID 游标结果不符合预期: %+v", after)
	}
	maxID, err := st.MaxPlatformSessionEventID(ctx)
	if err != nil || maxID < replies[1].ID {
		t.Fatalf("MaxPlatformSessionEventID = %d err=%v，期望 >= %d", maxID, err, replies[1].ID)
	}
}
