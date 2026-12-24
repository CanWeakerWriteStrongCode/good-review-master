package harness

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGoSDK会话Run与SSE客户端(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hk_test123" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","type":"auth_error","message":"bad key","request_id":"r1"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"data":{"id":"s1","session_key":"g:1","status":"ready"},"request_id":"r2"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions/s1":
			_, _ = w.Write([]byte(`{"data":{"id":"s1","session_key":"g:1","status":"idle"},"request_id":"r3"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/s1/runs":
			if r.Header.Get("Idempotency-Key") != "idem-1" || r.URL.Query().Get("wait") != "true" {
				t.Errorf("run 请求头/query 异常: %v %s", r.Header, r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"data":{"id":"run1","session_id":"s1","status":"completed","result_json":"{\"text\":\"ok\"}"},"request_id":"r4"}`))
		case r.URL.Path == "/v1/sessions/s1/events":
			if r.Header.Get("Last-Event-ID") != "5" {
				t.Errorf("SSE 未带 Last-Event-ID=5: %q", r.Header.Get("Last-Event-ID"))
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("id: 6\nevent: message.delta\ndata: {\"seq\":6,\"type\":\"message.delta\",\"run_id\":\"run1\",\"data\":{\"text\":\"hi\"}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "hk_test123", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := c.CreateSession(ctx, "g:1", nil)
	if err != nil || sess.ID != "s1" {
		t.Fatalf("CreateSession = %+v err=%v", sess, err)
	}
	if got, err := c.GetSession(ctx, "s1"); err != nil || got.Status != "idle" {
		t.Fatalf("GetSession = %+v err=%v", got, err)
	}
	run, err := c.CreateRun(ctx, "s1", "你好", "idem-1", true)
	if err != nil || run.Status != "completed" {
		t.Fatalf("CreateRun = %+v err=%v", run, err)
	}

	// 错误信封解析
	cBad := NewClient(srv.URL+"/v1", "wrong", nil)
	_, err = cBad.CreateSession(ctx, "x", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || apiErr.Code != "UNAUTHORIZED" {
		t.Fatalf("APIError 解析失败: %v", err)
	}

	// SSE 事件解析
	ch, stop, err := c.StreamEvents(ctx, "s1", 5, "")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("SSE channel 提前关闭")
		}
		if ev.Seq != 6 || ev.Type != "message.delta" || ev.ID != "6" || !strings.Contains(string(ev.Data), "hi") {
			t.Fatalf("SSE 事件字段解析错误: %+v data=%s", ev, string(ev.Data))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("超时未收到 SSE 事件")
	}
}

func TestGoSDKEventsJSON字段对齐(t *testing.T) {
	raw := `{"seq":3,"type":"run.completed","run_id":"r9","data":{"text":"done"},"created_at":123}`
	var ev Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Seq != 3 || ev.Type != "run.completed" || ev.RunID != "r9" || ev.CreatedAt != 123 {
		t.Fatalf("Event 字段不匹配: %+v", ev)
	}
}
