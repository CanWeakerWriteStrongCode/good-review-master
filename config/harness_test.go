package config

import (
	"strings"
	"testing"
)

func TestHarness默认值(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
harness:
  enabled: true
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.Harness
	if !h.Enabled || !h.AutoStart {
		t.Fatalf("enabled 与默认 auto_start 应为 true：%+v", h)
	}
	if h.Profile != "web" {
		t.Fatalf("默认 profile 应为 web，实际 %q", h.Profile)
	}
	if h.AgentPreset != "minimal" {
		t.Fatalf("默认 agent_preset 应为 minimal，实际 %q", h.AgentPreset)
	}
	if h.MCPListenAddr != "127.0.0.1:19100" {
		t.Fatalf("默认 mcp_listen_addr 不对：%q", h.MCPListenAddr)
	}
	if h.PluginURL != "http://127.0.0.1:19300" {
		t.Fatalf("默认 plugin_url 不对：%q", h.PluginURL)
	}
	if h.SandboxMode != "danger-full-access" {
		t.Fatalf("默认 sandbox_mode 应为 danger-full-access，实际 %q", h.SandboxMode)
	}
}

func TestHarness显式配置(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
harness:
  enabled: true
  auto_start: false
  profile: "dev"
  agent_preset: "standard"
  mcp_listen_addr: "127.0.0.1:19200"
  plugin_url: "http://127.0.0.1:19400/"
  sandbox_mode: "workspace-write"
`, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	h := cfg.Harness
	if !h.Enabled || h.AutoStart {
		t.Fatalf("显式 auto_start=false 应生效：%+v", h)
	}
	if h.Profile != "dev" || h.AgentPreset != "standard" || h.MCPListenAddr != "127.0.0.1:19200" || h.PluginURL != "http://127.0.0.1:19400" || h.SandboxMode != "workspace-write" {
		t.Fatalf("显式 harness 配置未生效：%+v", h)
	}
}

func TestHarnessProfile校验(t *testing.T) {
	_, err := loadWith(t, baseConfig+`
harness:
  enabled: true
  profile: "../evil"
`, "")
	if err == nil || !strings.Contains(err.Error(), "harness.profile") {
		t.Fatalf("带路径分隔符的 profile 应被拒绝，实际 err=%v", err)
	}
}

func TestHarnessSandboxMode校验(t *testing.T) {
	_, err := loadWith(t, baseConfig+`
harness:
  enabled: true
  sandbox_mode: "unsafe"
`, "")
	if err == nil || !strings.Contains(err.Error(), "harness.sandbox_mode") {
		t.Fatalf("非法 sandbox_mode 应被拒绝，实际 err=%v", err)
	}
}
