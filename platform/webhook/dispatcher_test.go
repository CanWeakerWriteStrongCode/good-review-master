package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"good-review-master/internal/testutil"
	"good-review-master/platform/secret"
	"good-review-master/state"
)

func TestWebhook签名投递与指数退避重试(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	broker, err := secret.New("wh-test-key")
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(st, broker)

	type received struct {
		eventID, sig, typ string
		body              []byte
	}
	flakyCalls := atomic.Int32{}
	gotCh := make(chan received, 32)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		item := received{
			eventID: r.Header.Get("X-Platform-Event-ID"),
			sig:     r.Header.Get("X-Platform-Signature-256"),
			typ:     r.Header.Get("X-Platform-Event"),
			body:    buf.Bytes(),
		}
		gotCh <- item
		if r.URL.Path == "/flaky" {
			n := flakyCalls.Add(1)
			if n <= 2 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	createdFlaky, err := mgr.Create(ctx, "default", "app1", srv.URL+"/flaky", []string{"run.completed"})
	if err != nil {
		t.Fatal(err)
	}
	// 另一个订阅只关心 run.failed，本次事件不应触发它。
	_, err = mgr.Create(ctx, "default", "app1", srv.URL+"/only-fail", []string{"run.failed"})
	if err != nil {
		t.Fatal(err)
	}
	// 另一个租户/另一个 App 的订阅不应收到。
	_, err = mgr.Create(ctx, "default", "other-app", srv.URL+"/other-app", []string{"*"})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := st.CreatePlatformSession(ctx, state.PlatformSession{
		ID: "sess_wh1", TenantID: "default", AppID: "app1", SessionKey: "k", Status: state.PlatformSessionIdle,
	}); err != nil {
		t.Fatal(err)
	}

	disp := NewDispatcher(st, broker, DispatcherOptions{
		RetryDelays: []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond},
		Workers:     2,
	})
	defer disp.Close()

	payloadJSON, _ := json.Marshal(map[string]any{"text": "done"})
	disp.HandleEvent(state.PlatformSessionEvent{
		SessionID: "sess_wh1", RunID: "run_1", Seq: 9, Type: "run.completed", PayloadJSON: string(payloadJSON),
	})

	// 期望收到 3 次（2 次 500 + 第 3 次 200），且 event_id 一致、HMAC 签名全部正确。
	events := make([]received, 0, 3)
	timeout := time.After(5 * time.Second)
	for len(events) < 3 {
		select {
		case e := <-gotCh:
			events = append(events, e)
		case <-timeout:
			t.Fatalf("5s 内仅收到 %d 次投递，期望重试到第 3 次成功", len(events))
		}
	}
	// 再稍等确认 other-app / only-fail 没有额外请求混入。
	time.Sleep(100 * time.Millisecond)
	select {
	case extra := <-gotCh:
		t.Fatalf("收到了不应投递的请求: %+v", extra)
	default:
	}

	firstID := events[0].eventID
	for i, e := range events {
		if e.typ != "run.completed" || e.eventID != firstID {
			t.Fatalf("第 %d 次重试事件类型或 event_id 不一致: %+v", i, e)
		}
		if !VerifySignature([]byte(createdFlaky.Secret), e.body, e.sig) {
			t.Fatalf("第 %d 次投递签名验证失败", i)
		}
		var p EventPayload
		if err := json.Unmarshal(e.body, &p); err != nil || p.SessionID != "sess_wh1" || p.Type != "run.completed" {
			t.Fatalf("投递 payload 不正确: %+v err=%v", p, err)
		}
	}
	if flakyCalls.Load() != 3 {
		t.Fatalf("flaky 接收方调用次数 = %d, want 3", flakyCalls.Load())
	}
}
