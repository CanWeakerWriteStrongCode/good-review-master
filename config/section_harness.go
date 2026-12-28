package config

import (
	"fmt"
	"runtime"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"good-review-master/logutil"
)

// harnessSection 与 DeepSeek harness（mindleap harness）对接的开关与地址。
//
// 规范位置为 config.yaml 的 platform.harness 段（含 platform.harness.local 子段）；
// 旧的顶层 harness 段仍兼容读取，但已废弃。内部仍统一落到本结构体，
// 供 Config.Harness 透传给 app/web 层，避免业务侧引用大改。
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
	// PluginURL harness 插件（superagent）的回环 HTTP 入口，Go 通过 /channel/inbound 投递任务指令。
	PluginURL string `yaml:"plugin_url"`
	// SandboxMode 注入 DSH_PERMISSION_MODE 的会话沙箱模式（read-only/workspace-write/danger-full-access），
	// 按运行平台分别配置：
	//   sandbox_mode:
	//     windows: "danger-full-access"
	//     linux: "workspace-write"
	// 同时兼容旧的单值写法（同时作用于 Windows 与 Linux）。
	SandboxMode harnessSandboxModeSection `yaml:"sandbox_mode"`
	// WorkspaceRoot harness 项目工作区根目录（默认 data/superagent-sessions，相对路径按程序工作目录解析）。
	// 下按群窗口分 projects/<workspace_id>/<project_id>/<group_ref>/（会话 cwd），
	// 每个窗口内含 code/、output/ 与 knowledge/（Go 同步的资料区，只读约定）；
	// 与插件 GOOD_REVIEW_SESSION_CWD 使用同一根目录约定；上线后应保持固定，改动后旧会话 cwd 不会自动跟随。
	WorkspaceRoot string `yaml:"workspace_root"`
}

const (
	defaultHarnessProfile            = "web"
	defaultHarnessAgentPreset        = "minimal"
	defaultHarnessMCPListenAddr      = "127.0.0.1:19100"
	defaultHarnessPluginURL          = "http://127.0.0.1:19300"
	defaultHarnessSandboxModeWindows = "danger-full-access"
	defaultHarnessSandboxModeLinux   = "workspace-write"
	defaultHarnessWorkspaceRoot      = "data/superagent-sessions"
)

// harnessSandboxModes 是 DSH 支持的会话沙箱模式（DSH_PERMISSION_MODE）。
var harnessSandboxModes = map[string]bool{
	"read-only":          true,
	"workspace-write":    true,
	"danger-full-access": true,
}

// harnessSandboxModeSection 是 platform.harness.local.sandbox_mode 的平台分支配置。
// DSH 的 workspace-write 沙箱在 Windows 上要给工作区目录写 ACL（SACL 完整性标签），
// 需要 SeSecurityPrivilege——未提权的主程序拉起 DSH 时必然 ACCESS_DENIED，pwsh 工具全部不可用，
// 因此 Windows 默认 danger-full-access；Linux 默认 workspace-write。
type harnessSandboxModeSection struct {
	Windows string `yaml:"windows"`
	Linux   string `yaml:"linux"`
}

// UnmarshalYAML 既接受映射写法（windows/linux），也兼容旧的单值写法。
func (m *harnessSandboxModeSection) UnmarshalYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.ScalarNode {
		var value string
		if err := node.Decode(&value); err != nil {
			return err
		}
		value = strings.TrimSpace(value)
		m.Windows = value
		m.Linux = value
		return nil
	}
	type plain harnessSandboxModeSection
	var parsed plain
	if err := node.Decode(&parsed); err != nil {
		return err
	}
	*m = harnessSandboxModeSection(parsed)
	return nil
}

// forGOOS 返回指定平台生效的沙箱模式；非 Windows（Linux/macOS 等）统一取 linux 配置。
func (m harnessSandboxModeSection) forGOOS(goos string) string {
	if goos == "windows" {
		return m.Windows
	}
	return m.Linux
}

func (s *harnessSection) Name() string { return "harness" }

// platformHarnessSection 是 platform.harness 的 YAML 形态（两种 runtime 模式共用 DSH 对接项）。
type platformHarnessSection struct {
	Enabled       bool   `yaml:"enabled"`
	AgentPreset   string `yaml:"agent_preset"`
	MCPListenAddr string `yaml:"mcp_listen_addr"`
	WorkspaceRoot string `yaml:"workspace_root"`
	// Local 仅 runtime=local（本机单 DSH 进程）生效的配置。
	Local platformHarnessLocalSection `yaml:"local"`
}

// platformHarnessLocalSection 是 platform.harness.local 的 YAML 形态。
type platformHarnessLocalSection struct {
	AutoStart   *bool                     `yaml:"auto_start"`
	Profile     string                    `yaml:"profile"`
	PluginURL   string                    `yaml:"plugin_url"`
	SandboxMode harnessSandboxModeSection `yaml:"sandbox_mode"`
}

var legacyHarnessWarnOnce sync.Once

// Unmarshal 优先读取 platform.harness（规范位置）；缺失时回退读取顶层 harness（旧写法，兼容）。
func (s *harnessSection) Unmarshal(document *yaml.Node) error {
	platformNode := topLevelValue(document, "platform")
	if nested := topLevelValue(platformNode, "harness"); nested != nil {
		if topLevelValue(document, "harness") != nil {
			logutil.Warn("config.yaml 同时存在 platform.harness 与顶层 harness，已优先使用 platform.harness（顶层 harness 已废弃）")
		}
		var parsed platformHarnessSection
		if err := nested.Decode(&parsed); err != nil {
			return err
		}
		s.applyPlatformHarness(parsed)
		return nil
	}
	if topLevelValue(document, "harness") == nil {
		return nil
	}
	legacyHarnessWarnOnce.Do(func() {
		logutil.Warn("config.yaml 顶层 harness 段已废弃，请迁移到 platform.harness（本机单 DSH 专用项放 platform.harness.local）")
	})
	return decodeSection(document, "harness", s)
}

// applyPlatformHarness 把嵌套形态摊平到内部统一结构体（共用项 + local 子段）。
func (s *harnessSection) applyPlatformHarness(p platformHarnessSection) {
	s.Enabled = p.Enabled
	s.AgentPreset = p.AgentPreset
	s.MCPListenAddr = p.MCPListenAddr
	s.WorkspaceRoot = p.WorkspaceRoot
	s.AutoStart = p.Local.AutoStart
	s.Profile = p.Local.Profile
	s.PluginURL = p.Local.PluginURL
	s.SandboxMode = p.Local.SandboxMode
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
	s.SandboxMode.Windows = strings.TrimSpace(s.SandboxMode.Windows)
	if s.SandboxMode.Windows == "" {
		s.SandboxMode.Windows = defaultHarnessSandboxModeWindows
	}
	s.SandboxMode.Linux = strings.TrimSpace(s.SandboxMode.Linux)
	if s.SandboxMode.Linux == "" {
		s.SandboxMode.Linux = defaultHarnessSandboxModeLinux
	}
	s.WorkspaceRoot = strings.TrimSpace(s.WorkspaceRoot)
	if s.WorkspaceRoot == "" {
		s.WorkspaceRoot = defaultHarnessWorkspaceRoot
	}
}

func (s *harnessSection) Validate() error {
	if s.MCPListenAddr != "" && !strings.Contains(s.MCPListenAddr, ":") {
		return fmt.Errorf("platform.harness.mcp_listen_addr 必须是 host:port（当前 %q）", s.MCPListenAddr)
	}
	if strings.ContainsAny(s.Profile, `/\`) {
		return fmt.Errorf("platform.harness.local.profile（原 harness.profile）不能包含路径分隔符（当前 %q）", s.Profile)
	}
	if !harnessSandboxModes[s.SandboxMode.Windows] {
		return fmt.Errorf("platform.harness.local.sandbox_mode.windows（原 harness.sandbox_mode.windows）只能是 read-only/workspace-write/danger-full-access（当前 %q）", s.SandboxMode.Windows)
	}
	if !harnessSandboxModes[s.SandboxMode.Linux] {
		return fmt.Errorf("platform.harness.local.sandbox_mode.linux（原 harness.sandbox_mode.linux）只能是 read-only/workspace-write/danger-full-access（当前 %q）", s.SandboxMode.Linux)
	}
	if strings.ContainsAny(s.WorkspaceRoot, "\x00\r\n") {
		return fmt.Errorf("platform.harness.workspace_root 不能包含控制字符")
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
		SandboxMode:   s.SandboxMode.forGOOS(runtime.GOOS),
		WorkspaceRoot: s.WorkspaceRoot,
	}
}
