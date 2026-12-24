package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestOpenSandboxSmoke 端到端冒烟测试：连接真实的 OpenSandbox server。
// 启用方式：
//
//	OPENSANDBOX_E2E=1 OPENSANDBOX_DOMAIN=localhost:8080 OPENSANDBOX_API_KEY=<key> \
//	  go test ./platform/sandbox -run TestOpenSandboxSmoke -v -count=1
//
// 未设置 OPENSANDBOX_E2E=1 时自动跳过，不影响常规单测与 CI。
func TestOpenSandboxSmoke(t *testing.T) {
	if os.Getenv("OPENSANDBOX_E2E") != "1" {
		t.Skip("set OPENSANDBOX_E2E=1 to run OpenSandbox smoke test")
	}

	p := NewOpenSandboxProvider(OpenSandboxConfig{
		Domain:   os.Getenv("OPENSANDBOX_DOMAIN"),
		Protocol: os.Getenv("OPENSANDBOX_PROTOCOL"),
		APIKey:   os.Getenv("OPENSANDBOX_API_KEY"),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	handle, err := p.Start(ctx, SandboxSpec{
		SessionKey:   "smoke/platform-sandbox",
		Image:        "alpine:latest",
		WorkspaceDir: "/workspace/smoke",
		Env:          map[string]string{"SMOKE_TOKEN": "hello-smoke"},
		TTL:          5 * time.Minute,
		Metadata:     map[string]string{"test": "platform-sandbox-smoke"},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Logf("started sandbox %s (endpoint=%s)", handle.ID, handle.Endpoint)
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer stopCancel()
		if err := p.Stop(stopCtx, handle.ID); err != nil {
			t.Logf("cleanup Stop failed: %v", err)
		}
	}()

	st, err := p.Status(ctx, handle.ID)
	if err != nil || st.State != "running" {
		t.Fatalf("Status after Start = %+v, err=%v; want running", st, err)
	}

	// 1) argv 执行 + 环境变量注入
	res, err := p.Exec(ctx, handle.ID, []string{"sh", "-c", `printf '%s' "$SMOKE_TOKEN" > /workspace/smoke/result.txt; cat /workspace/smoke/result.txt`})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec write failed: exit=%d err=%v stderr=%s", res.ExitCode, err, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "hello-smoke") {
		t.Fatalf("Exec stdout = %q, want hello-smoke", res.Stdout)
	}

	// 2) 非零退出码通过 ExecResult 返回，不作为 Go error
	res, err = p.Exec(ctx, handle.ID, []string{"sh", "-c", "exit 7"})
	if err != nil || res.ExitCode != 7 {
		t.Fatalf("Exec exit 7: got exit=%d err=%v, want exit=7 err=nil", res.ExitCode, err)
	}

	// 3) CopyIn（含多级目录自动创建）与 Exec 读取
	localIn := filepath.Join(t.TempDir(), "input.txt")
	const wantIn = "platform-copy-in-内容"
	if err := os.WriteFile(localIn, []byte(wantIn), 0o644); err != nil {
		t.Fatal(err)
	}
	remoteIn := "/workspace/smoke/sub/dir/copied.txt"
	if err := p.CopyIn(ctx, handle.ID, localIn, remoteIn); err != nil {
		t.Fatalf("CopyIn failed: %v", err)
	}
	res, err = p.Exec(ctx, handle.ID, []string{"cat", remoteIn})
	if err != nil || res.ExitCode != 0 || strings.TrimRight(res.Stdout, "\r\n") != wantIn {
		t.Fatalf("Exec cat CopyIn file: stdout=%q exit=%d err=%v", res.Stdout, res.ExitCode, err)
	}

	// 4) CopyOut 拉回本地
	localOut := filepath.Join(t.TempDir(), "artifacts", "result.txt")
	if err := p.CopyOut(ctx, handle.ID, "/workspace/smoke/result.txt", localOut); err != nil {
		t.Fatalf("CopyOut failed: %v", err)
	}
	gotOut, err := os.ReadFile(localOut)
	if err != nil || string(gotOut) != "hello-smoke" {
		t.Fatalf("CopyOut content = %q, err=%v, want hello-smoke", string(gotOut), err)
	}

	// 5) 可选能力明确返回 ErrUnsupported
	if _, err := p.Logs(ctx, handle.ID, 50); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Logs err = %v, want ErrUnsupported", err)
	}

	// 6) Stop 回收，确认状态转为 stopped
	if err := p.Stop(ctx, handle.ID); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		st, err := p.Status(ctx, handle.ID)
		if err == nil && st.State == "stopped" {
			t.Log("sandbox stopped cleanly")
			return
		}
		time.Sleep(1 * time.Second)
	}
	st, _ = p.Status(context.Background(), handle.ID)
	t.Fatalf("sandbox not stopped after Stop: %+v", st)
}
