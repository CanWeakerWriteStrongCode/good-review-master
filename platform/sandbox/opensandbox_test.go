package sandbox

import (
	"context"
	"errors"
	"testing"
	"time"

	opensandbox "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
)

func TestOpenSandboxBuildCreateOptions(t *testing.T) {
	p := NewOpenSandboxProvider(OpenSandboxConfig{
		Domain:       "localhost:8080",
		Protocol:     "http",
		APIKey:       "test-key",
		DefaultImage: "alpine:latest",
		DefaultTTL:   20 * time.Minute,
	})

	opts := p.buildCreateOptions(SandboxSpec{})
	if opts.Image != "alpine:latest" {
		t.Fatalf("Image = %q, want alpine:latest", opts.Image)
	}
	if opts.TimeoutSeconds == nil || *opts.TimeoutSeconds != 1200 {
		t.Fatalf("TimeoutSeconds = %v, want 1200", opts.TimeoutSeconds)
	}
	if opts.ResourceLimits != nil {
		t.Fatalf("ResourceLimits = %v, want nil (SDK 默认)", opts.ResourceLimits)
	}

	opts = p.buildCreateOptions(SandboxSpec{
		Image:        "custom:1.0",
		Entrypoint:   []string{"/bin/sh"},
		Env:          map[string]string{"A": "b"},
		Resources:    SandboxResources{CPU: "1", Memory: "512Mi"},
		TTL:          2 * time.Minute,
		Metadata:     map[string]string{"k": "v"},
		SessionKey:   "tenant/app/s1",
		WorkspaceDir: "/workspace",
	})
	if opts.Image != "custom:1.0" || opts.TimeoutSeconds == nil || *opts.TimeoutSeconds != 120 {
		t.Fatalf("unexpected opts: %+v", opts)
	}
	if opts.ResourceLimits["cpu"] != "1" || opts.ResourceLimits["memory"] != "512Mi" {
		t.Fatalf("ResourceLimits = %v", opts.ResourceLimits)
	}
	if opts.Env["A"] != "b" || opts.Metadata["k"] != "v" || len(opts.Entrypoint) != 1 {
		t.Fatalf("passthrough mismatch: %+v", opts)
	}
}

func TestMapState(t *testing.T) {
	cases := map[string]string{
		"Pending":       "pending",
		"Running":       "running",
		"Pausing":       "paused",
		"Paused":        "paused",
		"Stopping":      "stopping",
		"Terminated":    "stopped",
		"Failed":        "failed",
		"SomethingElse": "unknown",
	}
	for in, want := range cases {
		if got := mapState(opensandbox.SandboxState(in)); got != want {
			t.Errorf("mapState(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenSandboxLogsUnsupported(t *testing.T) {
	p := NewOpenSandboxProvider(OpenSandboxConfig{})
	if _, err := p.Logs(context.Background(), "id", 100); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Logs err = %v, want ErrUnsupported", err)
	}
}

func TestP5构建出站白名单NetworkPolicy(t *testing.T) {
	p := NewOpenSandboxProvider(OpenSandboxConfig{Domain: "localhost:8080"})
	opts := p.buildCreateOptions(SandboxSpec{Image: "img:1", Network: SandboxNetwork{EgressAllow: []string{"example.com", " *.foo.com ", "10.0.0.0/8", "example.com", ""}}})
	if opts.NetworkPolicy == nil || opts.NetworkPolicy.DefaultAction != "deny" {
		t.Fatalf("非空 EgressAllow 应生成 deny 默认策略: %+v", opts.NetworkPolicy)
	}
	if len(opts.NetworkPolicy.Egress) != 3 {
		t.Fatalf("去重去空后规则数应为 3，实际 %d", len(opts.NetworkPolicy.Egress))
	}
	for _, r := range opts.NetworkPolicy.Egress {
		if r.Action != "allow" {
			t.Fatalf("规则动作应为 allow: %+v", r)
		}
	}
	emptyOpts := p.buildCreateOptions(SandboxSpec{Image: "img:1"})
	if emptyOpts.NetworkPolicy != nil {
		t.Fatalf("空 EgressAllow 不应生成 NetworkPolicy（保持沙箱默认网络）: %+v", emptyOpts.NetworkPolicy)
	}
}

func TestP5未配白名单时不自动开启网络限制(t *testing.T) {
	p := NewOpenSandboxProvider(OpenSandboxConfig{Domain: "localhost:8080"})
	opts := p.buildCreateOptions(SandboxSpec{Image: "img:1", Env: map[string]string{"GOOD_REVIEW_URL": "http://172.17.0.1:17091"}})
	if opts.NetworkPolicy != nil {
		t.Fatalf("未配 EgressAllow 时不应开启 NetworkPolicy，实际 %+v", opts.NetworkPolicy)
	}
	// 配了白名单时自动附带 GOOD_REVIEW_URL 主机
	opts2 := p.buildCreateOptions(SandboxSpec{Image: "img:1", Env: map[string]string{"GOOD_REVIEW_URL": "http://172.17.0.1:17091"}, Network: SandboxNetwork{EgressAllow: []string{"api.example.com"}}})
	if opts2.NetworkPolicy == nil || len(opts2.NetworkPolicy.Egress) != 2 {
		t.Fatalf("配白名单时应自动附带回调主机规则，实际 %+v", opts2.NetworkPolicy)
	}
}
