// Package harness 负责在 good-review 启动时自动拉起 DeepSeek harness（dsh web profile）：
// 首次自动把 superagent 插件装进 profile，注入项目 API key / MCP 地址与 token /
// 内部回调 token，并用运行时 patch 把项目配置的 LLM 网关与模型挂进 harness。
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"good-review-master/logutil"
	"good-review-master/plugins"
)

// Options 是自动启动 harness 的全部输入。
type Options struct {
	Enabled   bool
	AutoStart bool
	Profile   string // dsh profile 名，默认 web

	WorkDir    string // 工作目录（插件相对路径、data/log 的基准）
	ExeDir     string // 可执行文件目录（插件回退查找用）
	DSHHome    string // dsh 配置根目录；空 = $DSH_HOME 或 ~/.dsh
	NpxCommand string // npx 可执行文件；空 = 自动查找
	DshSpec    string // dsh 包说明符；默认 @deepseek-ai/dsh@latest

	PluginURL     string
	WebPort       int
	MCPListenAddr string
	HarnessToken  string
	McpToken      string

	APIKey          string
	APIBase         string
	ModelName       string
	ReasoningEffort string
	ContextWindow   int    // 模型上下文窗口（token 总数），写进 runtime.patch.yml 的 contextWindow
	AgentPreset     string // 根会话/子代理使用的 agent preset（默认 minimal）
	SandboxMode     string // 会话沙箱模式，注入 DSH_PERMISSION_MODE（Windows 默认 danger-full-access，Linux 默认 workspace-write）

	SessionDir string // 根会话/子会话工作目录
	RuntimeDir string // 运行时 patch 文件目录
	LogPath    string // harness 子进程输出日志

	InstallTimeout time.Duration
	HealthTimeout  time.Duration
	PortalWait     time.Duration
	StopTimeout    time.Duration
}

// Manager 管理自动启动的 harness 子进程生命周期。
type Manager struct {
	opts Options

	mu       sync.Mutex
	cmd      *exec.Cmd
	exited   chan struct{}
	own      bool
	killOnce sync.Once

	// ensureMu 串行化 Ensure（后台自动拉起与 LocalBackend.Start 并发调用时避免重复拉起）。
	ensureMu sync.Mutex
}

// New 构造 Manager 并补齐默认值。
func New(opts Options) *Manager {
	if strings.TrimSpace(opts.Profile) == "" {
		opts.Profile = "web"
	}
	if strings.TrimSpace(opts.DSHHome) == "" {
		opts.DSHHome = DefaultDSHHome()
	}
	if strings.TrimSpace(opts.WorkDir) == "" {
		if wd, err := os.Getwd(); err == nil {
			opts.WorkDir = wd
		}
	}
	if strings.TrimSpace(opts.ExeDir) == "" {
		if exe, err := os.Executable(); err == nil {
			opts.ExeDir = filepath.Dir(exe)
		}
	}
	if strings.TrimSpace(opts.NpxCommand) == "" {
		opts.NpxCommand = defaultNpxCommand()
	}
	if strings.TrimSpace(opts.DshSpec) == "" {
		opts.DshSpec = defaultDshSpec
	}
	if strings.TrimSpace(opts.AgentPreset) == "" {
		opts.AgentPreset = "minimal"
	}
	if strings.TrimSpace(opts.SandboxMode) == "" {
		// 与 config 的默认值保持一致：Windows 上 workspace-write 要写 SACL 完整性标签，
		// 需要 SeSecurityPrivilege，未提权进程拉起 DSH 时 pwsh 工具会全部报 SANDBOX_PREPARATION_FAILED；
		// 非 Windows（Linux 等）默认开启 workspace-write。
		if runtime.GOOS == "windows" {
			opts.SandboxMode = "danger-full-access"
		} else {
			opts.SandboxMode = "workspace-write"
		}
	}
	if strings.TrimSpace(opts.SessionDir) == "" {
		opts.SessionDir = ResolveWorkspaceRoot(opts.WorkDir, "")
	}
	if strings.TrimSpace(opts.RuntimeDir) == "" {
		opts.RuntimeDir = filepath.Join(opts.WorkDir, "data", "harness")
	}
	if strings.TrimSpace(opts.LogPath) == "" {
		opts.LogPath = filepath.Join(opts.WorkDir, "log", "harness.log")
	}
	if opts.InstallTimeout <= 0 {
		opts.InstallTimeout = 10 * time.Minute
	}
	if opts.HealthTimeout <= 0 {
		opts.HealthTimeout = 5 * time.Minute
	}
	if opts.PortalWait <= 0 {
		opts.PortalWait = 15 * time.Second
	}
	if opts.StopTimeout <= 0 {
		opts.StopTimeout = 5 * time.Second
	}
	return &Manager{opts: opts}
}

// Run 在后台运行：若已有 harness 在线则直接复用，不比较插件指纹也不自动重启（避免打断长期会话/工作区亲和性）；
// 只有不在线时才定位插件、按需安装/更新 profile 里的插件、写运行时 patch、拉起 dsh 并等待插件端口就绪。
// 需要更新插件时运行 restart_harness.bat（等价 scripts/start_harness.ps1 -Restart）手动重启。
// 阻塞直到 ctx 结束或子进程退出；由 App.Start 以 goroutine 调用。
func (m *Manager) Run(ctx context.Context) {
	if m == nil || !m.opts.Enabled || !m.opts.AutoStart {
		return
	}
	if err := m.Ensure(ctx); err != nil {
		logutil.Error("自动启动 DeepSeek harness 失败", "err", err)
		return
	}
	m.mu.Lock()
	exited := m.exited
	m.mu.Unlock()
	if exited == nil {
		// 复用了外部已在线实例（不是本进程拉起的），无需等待。
		return
	}
	<-ctx.Done()
	// 主程序退出时保留 harness 继续运行（已脱离父进程/进程组），下次启动检测到插件在线会直接复用。
	logutil.Info("主程序退出，保留 DeepSeek harness 继续运行（下次启动将复用）",
		"profile", m.opts.Profile, "plugin_url", m.opts.PluginURL)
}

// Ensure 确保本地 DeepSeek harness 在线：已有在线实例直接复用；不在线时安装/更新插件、
// 写运行时 patch、拉起 dsh 并等待插件端口就绪。可重复、并发调用（内部串行化）；
// 不阻塞等待子进程退出（子进程已脱离父进程/进程组，主程序退出后仍保留）。
// ctx 仅用于安装与等待就绪阶段，取消不会杀掉已拉起的子进程。
func (m *Manager) Ensure(ctx context.Context) error {
	if m == nil || !m.opts.Enabled || !m.opts.AutoStart {
		return nil
	}
	if m.opts.WebPort <= 0 {
		return fmt.Errorf("Web 面板未启用（web_port<=0），无法自动启动 DeepSeek harness（内部回调接口不可用）")
	}
	m.ensureMu.Lock()
	defer m.ensureMu.Unlock()

	// 在线实例一律复用：即使插件指纹不是当前源码也不自动停掉重启，保留在途会话和项目工作区亲和性。
	if health, online := m.probeHealth(ctx); online {
		logutil.Info("检测到 DeepSeek harness 已在线，直接复用（不自动更新插件；更新插件请运行 restart_harness.bat）",
			"url", m.opts.PluginURL, "plugin", health.Plugin, "online_build", health.Build)
		return nil
	}

	// 本进程此前已拉起且子进程仍在运行（可能仍在启动中）：只需等待插件就绪。
	m.mu.Lock()
	existingExited := m.exited
	m.mu.Unlock()
	if existingExited != nil {
		select {
		case <-existingExited:
			// 子进程已退出，继续走重新拉起流程。
		default:
			if !m.waitPluginReady(ctx, existingExited) {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("等待已拉起的 DeepSeek harness 插件就绪超时或子进程已退出（url=%s log=%s）", m.opts.PluginURL, m.opts.LogPath)
			}
			logutil.Info("DeepSeek harness 已就绪", "plugin_url", m.opts.PluginURL, "profile", m.opts.Profile)
			return nil
		}
	}

	pluginDir, err := ResolvePluginDir(m.opts.WorkDir, m.opts.ExeDir)
	if err != nil {
		return fmt.Errorf("定位插件失败: %w", err)
	}
	fingerprint, err := plugins.FingerprintDir(pluginDir)
	if err != nil {
		logutil.Warn("计算 harness 插件内容指纹失败，将视为需要更新", "dir", pluginDir, "err", err)
		fingerprint = ""
	}

	// 等 Go Web 先监听，插件启动时的映射恢复才能一次成功。
	m.waitForPortal(ctx)

	if err := m.EnsurePlugin(ctx, pluginDir); err != nil {
		return fmt.Errorf("插件安装或更新失败: %w", err)
	}

	if err := os.MkdirAll(m.opts.SessionDir, 0o755); err != nil {
		return fmt.Errorf("创建 harness 会话目录 %s 失败: %w", m.opts.SessionDir, err)
	}
	if err := os.MkdirAll(m.opts.RuntimeDir, 0o755); err != nil {
		return fmt.Errorf("创建 harness 运行目录 %s 失败: %w", m.opts.RuntimeDir, err)
	}

	patchPath := filepath.Join(m.opts.RuntimeDir, "runtime.patch.yml")
	if patch, err := BuildRuntimePatch(m.opts.APIBase, m.opts.ModelName, m.opts.ReasoningEffort, m.opts.ContextWindow); err != nil {
		logutil.Warn("生成 harness 模型注入配置失败，将使用 profile 默认模型", "err", err)
	} else if err := os.WriteFile(patchPath, patch, 0o644); err != nil {
		logutil.Warn("写入 harness 运行时 patch 失败，将使用 profile 默认模型", "path", patchPath, "err", err)
	}

	args := []string{"--yes", m.opts.DshSpec, "--profile", m.opts.Profile}
	if _, err := os.Stat(patchPath); err == nil {
		args = append(args, "--patch", patchPath)
	}
	args = append(args, "--no-open")

	cmd := exec.Command(m.opts.NpxCommand, args...)
	cmd.Dir = m.opts.WorkDir
	cmd.Env = BuildEnv(os.Environ(), EnvOptions{
		APIKey:       m.opts.APIKey,
		WebPort:      m.opts.WebPort,
		HarnessToken: m.opts.HarnessToken,
		PluginURL:    m.opts.PluginURL,
		SessionDir:   m.opts.SessionDir,
		MCPURL:       "http://" + m.opts.MCPListenAddr + "/mcp",
		MCPToken:     m.opts.McpToken,
		AgentPreset:  m.opts.AgentPreset,
		SandboxMode:  m.opts.SandboxMode,
		OutboxFile:   filepath.Join(m.opts.RuntimeDir, "superagent-outbox.json"),
		PluginBuild:  fingerprint,
	})
	prepareCommand(cmd)

	logFile, err := openAppendFile(m.opts.LogPath)
	if err != nil {
		logutil.Warn("打开 harness 日志文件失败，子进程输出只进入日志系统", "path", m.opts.LogPath, "err", err)
	}
	var sink io.Writer = &lineLogWriter{prefix: "[harness] "}
	if logFile != nil {
		sink = io.MultiWriter(logFile, sink)
	}
	cmd.Stdout = sink
	cmd.Stderr = sink

	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return fmt.Errorf("启动 DeepSeek harness 失败（command=%s）: %w", m.opts.NpxCommand, err)
	}
	exited := make(chan struct{})
	m.mu.Lock()
	m.cmd = cmd
	m.exited = exited
	m.own = true
	m.mu.Unlock()

	logutil.Info("已拉起 DeepSeek harness，等待插件就绪",
		"profile", m.opts.Profile, "plugin_url", m.opts.PluginURL, "patch", patchPath, "sandbox_mode", m.opts.SandboxMode)

	go func() {
		waitErr := cmd.Wait()
		close(exited)
		if logFile != nil {
			_ = logFile.Close()
		}
		if ctx.Err() == nil {
			if waitErr != nil {
				logutil.Error("DeepSeek harness 异常退出", "err", waitErr, "log", m.opts.LogPath)
			} else {
				logutil.Warn("DeepSeek harness 已退出", "log", m.opts.LogPath)
			}
		}
	}()

	if !m.waitPluginReady(ctx, exited) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("等待 DeepSeek harness 插件就绪超时或子进程已退出（url=%s log=%s）", m.opts.PluginURL, m.opts.LogPath)
	}
	logutil.Info("DeepSeek harness 已就绪", "plugin_url", m.opts.PluginURL, "profile", m.opts.Profile)
	return nil
}

// Stop 主动停止由本进程拉起的 harness（不会动用户自己启动的实例）。可重复调用。
// 正常关闭主程序时不调用：harness 会被保留供下次启动复用。
func (m *Manager) Stop(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	cmd := m.cmd
	exited := m.exited
	own := m.own
	m.mu.Unlock()
	if cmd == nil || cmd.Process == nil || !own {
		return
	}
	m.killOnce.Do(func() {
		logutil.Info("正在停止自动启动的 DeepSeek harness", "pid", cmd.Process.Pid)
		if err := killProcessTree(cmd); err != nil {
			logutil.Warn("结束 DeepSeek harness 进程树失败", "err", err)
		}
	})
	if exited != nil {
		select {
		case <-exited:
		case <-ctx.Done():
			logutil.Warn("等待 DeepSeek harness 退出超时")
		}
	}
}

// pluginHealth 是插件 /channel/health 的响应。build 是启动时注入的插件内容指纹（旧版插件没有该字段）。
type pluginHealth struct {
	OK     bool   `json:"ok"`
	Plugin string `json:"plugin"`
	Build  string `json:"build"`
}

// probeHealth 探测插件 HTTP 健康接口并解析响应；200 且是合法 JSON 才算在线。
func (m *Manager) probeHealth(ctx context.Context) (pluginHealth, bool) {
	url := strings.TrimRight(m.opts.PluginURL, "/") + "/channel/health"
	reqCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return pluginHealth{}, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return pluginHealth{}, false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return pluginHealth{}, false
	}
	var health pluginHealth
	if err := json.Unmarshal(body, &health); err != nil {
		return pluginHealth{}, false
	}
	return health, true
}

// pluginOnline 探测插件 HTTP 健康接口（GET <plugin_url>/channel/health）。
func (m *Manager) pluginOnline(ctx context.Context) bool {
	_, ok := m.probeHealth(ctx)
	return ok
}

func (m *Manager) waitForPortal(ctx context.Context) {
	deadline := time.Now().Add(m.opts.PortalWait)
	addr := fmt.Sprintf("127.0.0.1:%d", m.opts.WebPort)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func (m *Manager) waitPluginReady(ctx context.Context, exited <-chan struct{}) bool {
	deadline := time.NewTimer(m.opts.HealthTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		if m.pluginOnline(ctx) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-exited:
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}
}

func (m *Manager) openLogFile() (*os.File, error) {
	return openAppendFile(m.opts.LogPath)
}

func openAppendFile(path string) (*os.File, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("日志路径为空")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}
