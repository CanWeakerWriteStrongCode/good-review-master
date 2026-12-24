package state

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"good-review-master/internal/testutil"
)

func Test平台会话Run与事件落库(t *testing.T) {
	cfg := testutil.Database(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	if err := st.EnsurePlatformDefaults("default", "good-review"); err != nil {
		t.Fatal(err)
	}

	sess, created, err := st.CreatePlatformSession(ctx, PlatformSession{
		ID: "sess_1", TenantID: "default", AppID: "good-review", SessionKey: "k1", Status: PlatformSessionCreating,
	})
	if err != nil || !created || sess.Status != PlatformSessionCreating {
		t.Fatalf("CreatePlatformSession = %+v created=%v err=%v", sess, created, err)
	}
	again, created2, err := st.CreatePlatformSession(ctx, PlatformSession{
		ID: "sess_2", TenantID: "default", AppID: "good-review", SessionKey: "k1", Status: PlatformSessionReady,
	})
	if err != nil || created2 || again.ID != "sess_1" {
		t.Fatalf("幂等创建应复用 sess_1: %+v created=%v err=%v", again, created2, err)
	}
	updated, err := st.UpdatePlatformSessionFields(ctx, "sess_1", map[string]any{"status": PlatformSessionReady, "workspace_dir": "/tmp/ws"})
	if err != nil || updated.Status != PlatformSessionReady || updated.WorkspaceDir != "/tmp/ws" {
		t.Fatalf("UpdatePlatformSessionFields = %+v err=%v", updated, err)
	}

	r1, c1, err := st.CreatePlatformRun(ctx, PlatformRun{ID: "run_1", SessionID: "sess_1", Status: PlatformRunQueued, InputJSON: `{"message":"hi"}`, IdempotencyKey: "idem-1"})
	if err != nil || !c1 {
		t.Fatalf("CreatePlatformRun r1: %+v %v %v", r1, c1, err)
	}
	r1dup, c2, err := st.CreatePlatformRun(ctx, PlatformRun{ID: "run_other", SessionID: "sess_1", Status: PlatformRunQueued, InputJSON: `{"message":"other"}`, IdempotencyKey: "idem-1"})
	if err != nil || c2 || r1dup.ID != "run_1" {
		t.Fatalf("Run 幂等键应复用 run_1: %+v created=%v err=%v", r1dup, c2, err)
	}

	// 并发写事件：seq 必须唯一且连续无空洞。
	const workers = 8
	const perWorker = 5
	var wg sync.WaitGroup
	errCh := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				_, err := st.AppendPlatformSessionEvent(ctx, "sess_1", "run_1", "message.delta", fmt.Sprintf(`{"w":%d,"j":%d}`, id, j))
				if err != nil {
					errCh <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发 AppendPlatformSessionEvent 失败: %v", err)
	}

	evs, err := st.ListPlatformSessionEvents(ctx, "sess_1", 0, "run_1", 100)
	if err != nil || len(evs) != workers*perWorker {
		t.Fatalf("事件条数 = %d, err=%v, want %d", len(evs), err, workers*perWorker)
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			t.Fatalf("第 %d 条事件 seq = %d，期望 %d（seq 不连续或重复）", i, ev.Seq, i+1)
		}
	}
	partial, err := st.ListPlatformSessionEvents(ctx, "sess_1", 30, "run_1", 100)
	if err != nil || len(partial) != 10 || partial[0].Seq != 31 {
		t.Fatalf("after_seq 续传结果异常: len=%d err=%v", len(partial), err)
	}
}
