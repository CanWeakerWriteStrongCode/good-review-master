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
