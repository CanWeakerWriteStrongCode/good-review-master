package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHarnessctl基础命令(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/sessions" {
			_, _ = w.Write([]byte(`{"data":{"id":"sess_1","status":"ready"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"id":"run_1","status":"completed"}}`))
	}))
	defer srv.Close()

	var out bytes.Buffer
	if err := run([]string{"session", "create", "--base-url", srv.URL + "/v1", "--token", "hk_x", "--key", "g1"}, &out); err != nil {
		t.Fatalf("session create: %v", err)
	}
	if !strings.Contains(out.String(), `"id": "sess_1"`) {
		t.Fatalf("输出不含 session id: %s", out.String())
	}

	out.Reset()
	if err := run([]string{"session", "run", "--base-url", srv.URL + "/v1", "--token", "hk_x", "--id", "sess_1", "--message", "hi", "--wait"}, &out); err != nil {
		t.Fatalf("session run: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "completed"`) {
		t.Fatalf("输出不含 run 状态: %s", out.String())
	}
}
