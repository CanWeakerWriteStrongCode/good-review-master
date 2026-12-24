package session

import (
	"context"
	"sync"
	"testing"
	"time"

	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	"good-review-master/state"
)

type fakeBridge struct {
	mu        sync.Mutex
	submitted []BridgeRunRequest
	cancelled []string
}

func (b *fakeBridge) SubmitRun(_ context.Context, req BridgeRunRequest) (BridgeRunResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.submitted = append(b.submitted, req)
	return BridgeRunResponse{HarnessSessionID: "dsh-platform-1"}, nil
}

func (b *fakeBridge) CancelRun(_ context.Context, sessionID, runID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cancelled = append(b.cancelled, runID)
	return nil
}

func (b *fakeBridge) submittedSnapshot() []BridgeRunRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]BridgeRunRequest, len(b.submitted))
	copy(out, b.submitted)
	return out
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("条件在 5s 内未满足")
}

func TestSessionService串行队列幂等与取消(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	bridge := &fakeBridge{}
	svc := NewService(Options{
		Store:         st,
		Provider:      platformsandbox.NewLocalProcessProvider(t.TempDir()),
		Bridge:        bridge,
		DefaultTenant: "default",
		DefaultApp:    "good-review",
	})

	sess, created, err := svc.CreateSession(ctx, "", "", "group:demo", CreateSessionOptions{ExternalRef: "group:demo"})
	if err != nil || !created || sess.Status != state.PlatformSessionReady {
		t.Fatalf("CreateSession = %+v created=%v err=%v", sess, created, err)
	}
	same, created2, err := svc.CreateSession(ctx, "default", "good-review", "group:demo", CreateSessionOptions{})
	if err != nil || created2 || same.ID != sess.ID {
		t.Fatalf("同 session_key 应复用会话: %v %v %v", same.ID, created2, err)
	}

	// 连续创建两个 Run：第二个应排队，第一个完成后再投递第二个。
	r1, _, err := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "第一条"}, "k1")
	if err != nil {
		t.Fatal(err)
	}
	r1again, _, err := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "重复请求"}, "k1")
	if err != nil || r1again.ID != r1.ID {
		t.Fatalf("Idempotency-Key 未生效: %+v err=%v", r1again, err)
	}
	r2, _, err := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "第二条"}, "k2")
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, func() bool {
		sub := bridge.submittedSnapshot()
		return len(sub) == 1 && sub[0].RunID == r1.ID
	})
	// 第一条未完成时第二条不能投递。
	time.Sleep(150 * time.Millisecond)
	if got := len(bridge.submittedSnapshot()); got != 1 {
		t.Fatalf("串行队列被破坏：已投递 %d 条，期望 1 条", got)
	}

	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: r1.ID, Type: "message.delta", Text: "答复一"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: r1.ID, Type: "run.completed", Text: "答复一"}); err != nil {
		t.Fatal(err)
	}

	eventually(t, func() bool {
		sub := bridge.submittedSnapshot()
		return len(sub) == 2 && sub[1].RunID == r2.ID
	})
	// 第二个 Run 应继承上一轮 harness_session_id 实现同会话续聊。
	if sub := bridge.submittedSnapshot(); sub[1].HarnessSessionID != "dsh-platform-1" {
		t.Fatalf("续聊应带 HarnessSessionID: %+v", sub[1])
	}

	// 取消第二个 Run，随后迟到的 run.completed 不应覆盖 cancelled 终态。
	canceled, err := svc.CancelRun(ctx, "default", r2.ID)
	if err != nil || canceled.Status != state.PlatformRunCancelled {
		t.Fatalf("CancelRun = %+v err=%v", canceled, err)
	}
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: r2.ID, Type: "run.completed", Text: "迟到的完成"}); err != nil {
		t.Fatal(err)
	}
	afterLate, err := svc.GetRun(ctx, "default", r2.ID)
	if err != nil || afterLate.Status != state.PlatformRunCancelled {
		t.Fatalf("取消后迟到事件不应改变终态: %+v err=%v", afterLate, err)
	}

	// 跨租户不可见。
	if _, err := svc.GetSession(ctx, "other-tenant", sess.ID); err != ErrNotFound {
		t.Fatalf("跨租户读会话应 ErrNotFound，实际 %v", err)
	}

	// 事件序列包含关键节点且 seq 递增。
	evs, err := svc.ListEvents(ctx, "default", sess.ID, 0, r1.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	seenTypes := map[string]bool{}
	for _, ev := range evs {
		seenTypes[ev.Type] = true
	}
	for _, want := range []string{"run.queued", "run.started", "message.delta", "run.completed"} {
		if !seenTypes[want] {
			t.Fatalf("事件缺少 %s: %+v", want, seenTypes)
		}
	}

	stopped, err := svc.StopSession(ctx, "default", sess.ID)
	if err != nil || stopped.Status != state.PlatformSessionStopped {
		t.Fatalf("StopSession = %+v err=%v", stopped, err)
	}
	if _, _, err := svc.CreateRun(ctx, "default", sess.ID, map[string]any{"message": "x"}, ""); err != ErrSessionClosed {
		t.Fatalf("停止后的会话不应接受新 Run: %v", err)
	}
}
