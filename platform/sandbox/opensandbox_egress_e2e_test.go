package sandbox

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestP5OpenSandbox出站白名单 验证 OpenSandbox egress sidecar 对模板 EgressAllow 的执行效果。
// 运行方式（需先构建好 good-review/harness-sandbox:latest 或指定含 curl 的镜像）：
//
//	OPENSANDBOX_E2E=1 OPENSANDBOX_DOMAIN=localhost:8080 OPENSANDBOX_PROTOCOL=http \
//	OPENSANDBOX_API_KEY=<key> go test ./platform/sandbox -run TestP5OpenSandbox出站白名单 -v -count=1
func TestP5OpenSandbox出站白名单(t *testing.T) {
	if os.Getenv("OPENSANDBOX_E2E") != "1" {
		t.Skip("set OPENSANDBOX_E2E=1 to run OpenSandbox egress policy e2e")
	}
	image := strings.TrimSpace(os.Getenv("OPENSANDBOX_EGRESS_IMAGE"))
	if image == "" {
		image = "good-review/harness-sandbox:latest"
	}

	p := NewOpenSandboxProvider(OpenSandboxConfig{
		Domain:   os.Getenv("OPENSANDBOX_DOMAIN"),
		Protocol: os.Getenv("OPENSANDBOX_PROTOCOL"),
		APIKey:   os.Getenv("OPENSANDBOX_API_KEY"),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	handle, err := p.Start(ctx, SandboxSpec{
		SessionKey: "e2e/egress-policy",
		Image:      image,
		TTL:        5 * time.Minute,
		Network:    SandboxNetwork{EgressAllow: []string{"registry.npmmirror.com"}},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		_ = p.Stop(context.Background(), handle.ID)
	}()

	// 给 egress sidecar 就绪留一点时间（Start 在 server 侧通常会等 readiness，这里重试一次即可）。
	var allowedOK bool
	for attempt := 0; attempt < 3; attempt++ {
		res, execErr := p.Exec(ctx, handle.ID, []string{
			"curl", "-sS", "-o", "/tmp/allowed.out", "-w", "%{http_code}", "--max-time", "20",
			"https://registry.npmmirror.com/pnpm",
		})
		t.Logf("allowed target attempt %d: exit=%d stdout=%q stderr=%q err=%v", attempt+1, res.ExitCode, strings.TrimSpace(res.Stdout), strings.TrimSpace(res.Stderr), execErr)
		if res.ExitCode == 0 && strings.TrimSpace(res.Stdout) == "200" {
			allowedOK = true
			break
		}
		time.Sleep(3 * time.Second)
	}
	if !allowedOK {
		t.Fatal("白名单内域名 registry.npmmirror.com 访问失败")
	}

	// 白名单外域名必须被拒绝（非 0 退出码或非 200 HTTP 状态）。
	res, execErr := p.Exec(ctx, handle.ID, []string{
		"curl", "-sS", "-o", "/tmp/blocked.out", "-w", "%{http_code}", "--max-time", "15",
		"https://www.baidu.com/",
	})
	t.Logf("blocked target result: exit=%d stdout=%q stderr=%q err=%v", res.ExitCode, strings.TrimSpace(res.Stdout), strings.TrimSpace(res.Stderr), execErr)
	if res.ExitCode == 0 && strings.TrimSpace(res.Stdout) == "200" {
		t.Fatal("白名单外域名 www.baidu.com 竟然返回了 200，出站白名单未生效")
	}
}
