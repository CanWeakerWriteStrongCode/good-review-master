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
	// 凭据保险柜模式下即使 EgressAllow 为空也固定 defaultAction=deny。
	emptyOpts := p.buildCreateOptions(SandboxSpec{Image: "img:1"})
	if emptyOpts.NetworkPolicy == nil || emptyOpts.NetworkPolicy.DefaultAction != "deny" {
		t.Fatalf("空 EgressAllow 也应生成 deny 策略: %+v", emptyOpts.NetworkPolicy)
	}
}

func Test凭据代理模式自动放行回连与MCP主机(t *testing.T) {
	p := NewOpenSandboxProvider(OpenSandboxConfig{Domain: "localhost:8080"})
	opts := p.buildCreateOptions(SandboxSpec{Image: "img:1", Env: map[string]string{
		"HARNESS_HUB_URL":     "http://172.17.0.1:17091",
		"HARNESS_HUB_MCP_URL": "http://172.17.0.2:19100/mcp",
	}})
	if opts.NetworkPolicy == nil || opts.NetworkPolicy.DefaultAction != "deny" {
		t.Fatalf("默认应为 deny 策略: %+v", opts.NetworkPolicy)
	}
	if len(opts.NetworkPolicy.Egress) != 2 {
		t.Fatalf("应自动放行平台回连与 MCP 两台主机，实际 %+v", opts.NetworkPolicy.Egress)
	}
	// 同主机时去重，配白名单时合并去重。
	opts2 := p.buildCreateOptions(SandboxSpec{Image: "img:1", Env: map[string]string{"HARNESS_HUB_URL": "http://172.17.0.1:17091"}, Network: SandboxNetwork{EgressAllow: []string{"api.example.com"}}})
	if opts2.NetworkPolicy == nil || len(opts2.NetworkPolicy.Egress) != 2 {
		t.Fatalf("配白名单时应自动附带回调主机规则，实际 %+v", opts2.NetworkPolicy)
	}
}
