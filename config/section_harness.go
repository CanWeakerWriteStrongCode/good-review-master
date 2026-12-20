package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// harnessSection 与 DeepSeek harness（mindleap harness）对接的开关与地址（config.yaml 的 harness 段）。
//
// 插件（plugins/superagent）装在 harness 里，harness 通过内嵌 MCP 读平台的项目知识，
// 并通过回环 HTTP 回调 Go 的内部接口。密钥（harness_token）放 secret.yaml。
type harnessSection struct {
	Enabled bool `yaml:"enabled"`
	// AutoStart 主程序启动时自动安装插件并拉起 DeepSeek harness（默认 true，仅 enabled=true 时生效）。
	AutoStart *bool `yaml:"auto_start"`
	// Profile 启动的 dsh profile 名（默认 web）。
	Profile string `yaml:"profile"`
	// AgentPreset 根会话/子代理使用的 agent preset（默认 minimal：工具少、上下文占用小）。
	AgentPreset string `yaml:"agent_preset"`
	// MCPListenAddr 内嵌 MCP 固定监听地址（harness 需要稳定地址配置 mcp-client）。
	// 空 = 仅本机随机端口（只给 Go 自己的聊天 agent 用）。
	MCPListenAddr string `yaml:"mcp_listen_addr"`
	// PluginURL harness 插件（superagent）的回环 HTTP 入口，Go 通过 /qq/inbound 投递任务指令。
	PluginURL string `yaml:"plugin_url"`
	// SandboxMode 注入 DSH_PERMISSION_MODE 的会话沙箱模式（read-only/workspace-write/danger-full-access）。
	// DSH 的 workspace-write 沙箱在 Windows 上要给工作区目录写 ACL（SACL 完整性标签），
	// 需要 SeSecurityPrivilege——未提权的主程序拉起 DSH 时必然 ACCESS_DENIED，pwsh 工具全部不可用。
	// 因此默认 danger-full-access（approval=never，无人值守也不弹审批）；本机部署可控，要更严可改回。
	SandboxMode string `yaml:"sandbox_mode"`
}

const (
	defaultHarnessProfile       = "web"
	defaultHarnessAgentPreset   = "minimal"
	defaultHarnessMCPListenAddr = "127.0.0.1:19100"
	defaultHarnessPluginURL     = "http://127.0.0.1:19300"
	defaultHarnessSandboxMode   = "danger-full-access"
)

// harnessSandboxModes 是 DSH 支持的会话沙箱模式（DSH_PERMISSION_MODE）。
var harnessSandboxModes = map[string]bool{
	"read-only":          true,
	"workspace-write":    true,
	"danger-full-access": true,
}

func (s *harnessSection) Name() string { return "harness" }

func (s *harnessSection) Unmarshal(document *yaml.Node) error {
	return decodeSection(document, s.Name(), s)
}

func (s *harnessSection) SetDefaults() {
	if s.AutoStart == nil {
		v := true
		s.AutoStart = &v
	}
	s.Profile = strings.TrimSpace(s.Profile)
	if s.Profile == "" {
		s.Profile = defaultHarnessProfile
	}
	s.AgentPreset = strings.TrimSpace(s.AgentPreset)
	if s.AgentPreset == "" {
		s.AgentPreset = defaultHarnessAgentPreset
	}
	s.MCPListenAddr = strings.TrimSpace(s.MCPListenAddr)
	if s.MCPListenAddr == "" {
		s.MCPListenAddr = defaultHarnessMCPListenAddr
	}
	s.PluginURL = strings.TrimRight(strings.TrimSpace(s.PluginURL), "/")
	if s.PluginURL == "" {
		s.PluginURL = defaultHarnessPluginURL
	}
	s.SandboxMode = strings.TrimSpace(s.SandboxMode)
	if s.SandboxMode == "" {
		s.SandboxMode = defaultHarnessSandboxMode
	}
}

func (s *harnessSection) Validate() error {
	if s.MCPListenAddr != "" && !strings.Contains(s.MCPListenAddr, ":") {
		return fmt.Errorf("harness.mcp_listen_addr 必须是 host:port（当前 %q）", s.MCPListenAddr)
	}
	if strings.ContainsAny(s.Profile, `/\`) {
		return fmt.Errorf("harness.profile 不能包含路径分隔符（当前 %q）", s.Profile)
	}
	if !harnessSandboxModes[s.SandboxMode] {
		return fmt.Errorf("harness.sandbox_mode 只能是 read-only/workspace-write/danger-full-access（当前 %q）", s.SandboxMode)
	}
	return nil
}

func (s *harnessSection) convert() HarnessConf {
	autoStart := true
	if s.AutoStart != nil {
		autoStart = *s.AutoStart
	}
	return HarnessConf{
		Enabled:       s.Enabled,
		AutoStart:     autoStart,
		Profile:       s.Profile,
		AgentPreset:   s.AgentPreset,
		MCPListenAddr: s.MCPListenAddr,
		PluginURL:     s.PluginURL,
		SandboxMode:   s.SandboxMode,
	}
}
