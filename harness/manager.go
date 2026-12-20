// Package harness 负责在 good-review 启动时自动拉起 DeepSeek harness（dsh web profile）：
// 首次自动把 superagent 插件装进 profile，注入项目 API key / MCP 地址与 token /
// 内部回调 token，并用运行时 patch 把项目配置的 LLM 网关与模型挂进 harness。
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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
	SandboxMode     string // 会话沙箱模式，注入 DSH_PERMISSION_MODE（默认 danger-full-access）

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
		// workspace-write 的 Windows ACL 沙箱要写 SACL 完整性标签，需要 SeSecurityPrivilege，
		// 未提权的进程拉起 DSH 时 pwsh 工具会全部报 SANDBOX_PREPARATION_FAILED；默认关沙箱。
		opts.SandboxMode = "danger-full-access"
	}
	if strings.TrimSpace(opts.SessionDir) == "" {
		opts.SessionDir = filepath.Join(opts.WorkDir, "data", "superagent-sessions")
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

// Run 在后台运行：定位插件并算指纹 → 检查在线实例是否最新（旧则停掉）→ 安装/更新插件 →
// 写运行时 patch → 拉起 dsh → 等待插件端口就绪。阻塞直到 ctx 结束或子进程退出；由 App.Start 以 goroutine 调用。
func (m *Manager) Run(ctx context.Context) {
	if m == nil || !m.opts.Enabled || !m.opts.AutoStart {
		return
	}
	if m.opts.WebPort <= 0 {
		logutil.Warn("Web 面板未启用，跳过自动启动 DeepSeek harness（内部回调接口不可用）")
		return
	}

	pluginDir, err := ResolvePluginDir(m.opts.WorkDir, m.opts.ExeDir)
	if err != nil {
		logutil.Error("自动启动 DeepSeek harness 失败：定位插件失败", "err", err)
		return
	}
	fingerprint, err := plugins.FingerprintDir(pluginDir)
	if err != nil {
		logutil.Warn("计算 harness 插件内容指纹失败，将视为需要更新", "dir", pluginDir, "err", err)
		fingerprint = ""
	}

	if health, online := m.probeHealth(ctx); online {
		if health.Plugin == plugins.SuperagentPlugin && fingerprint != "" && health.Build == fingerprint {
			logutil.Info("检测到 DeepSeek harness 插件已在线且为最新版本，复用现有实例",
				"url", m.opts.PluginURL, "build", fingerprint)
			// 顺便确认 profile 里安装的插件也是最新源码；不一致时更新 profile（不影响当前在线实例）。
			if err := m.EnsurePlugin(ctx, pluginDir); err != nil {
				logutil.Warn("同步 dsh profile 里的插件版本失败（在线实例仍可用）", "err", err)
			}
			return
		}
		logutil.Info("检测到在线 DeepSeek harness 插件不是最新版本，自动更新并重启",
			"url", m.opts.PluginURL, "online_plugin", health.Plugin, "online_build", health.Build, "current_build", fingerprint)
		if err := m.shutdownStale(ctx); err != nil {
			logutil.Error("停止旧版 DeepSeek harness 失败，无法自动更新插件", "err", err)
			return
		}
	}

	// 等 Go Web 先监听，插件启动时的映射恢复才能一次成功。
	m.waitForPortal(ctx)

	if err := m.EnsurePlugin(ctx, pluginDir); err != nil {
		logutil.Error("自动启动 DeepSeek harness 失败：插件安装或更新失败", "err", err)
		return
	}

	if err := os.MkdirAll(m.opts.SessionDir, 0o755); err != nil {
		logutil.Error("创建 harness 会话目录失败", "dir", m.opts.SessionDir, "err", err)
		return
	}
	if err := os.MkdirAll(m.opts.RuntimeDir, 0o755); err != nil {
		logutil.Error("创建 harness 运行目录失败", "dir", m.opts.RuntimeDir, "err", err)
		return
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
		logutil.Error("启动 DeepSeek harness 失败", "command", m.opts.NpxCommand, "err", err)
		return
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
		if ctx.Err() == nil {
			logutil.Warn("等待 DeepSeek harness 插件就绪超时或子进程已退出", "url", m.opts.PluginURL, "log", m.opts.LogPath)
		}
	} else {
		logutil.Info("DeepSeek harness 已就绪", "plugin_url", m.opts.PluginURL, "profile", m.opts.Profile)
	}

	<-ctx.Done()
	// 主程序退出时保留 harness 继续运行（已脱离父进程/进程组），下次启动检测到插件在线会直接复用。
	logutil.Info("主程序退出，保留 DeepSeek harness 继续运行（下次启动将复用）",
		"profile", m.opts.Profile, "plugin_url", m.opts.PluginURL)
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

// pluginHealth 是插件 /qq/health 的响应。build 是启动时注入的插件内容指纹（旧版插件没有该字段）。
type pluginHealth struct {
	OK     bool   `json:"ok"`
	Plugin string `json:"plugin"`
	Build  string `json:"build"`
}

// probeHealth 探测插件 HTTP 健康接口并解析响应；200 且是合法 JSON 才算在线。
func (m *Manager) probeHealth(ctx context.Context) (pluginHealth, bool) {
	url := strings.TrimRight(m.opts.PluginURL, "/") + "/qq/health"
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

// pluginOnline 探测插件 HTTP 健康接口（GET <plugin_url>/qq/health）。
func (m *Manager) pluginOnline(ctx context.Context) bool {
	_, ok := m.probeHealth(ctx)
	return ok
}

// shutdownStale 停掉不是最新版的在线 harness 实例：先请求插件自关，失败再按监听端口结束进程。
func (m *Manager) shutdownStale(ctx context.Context) error {
	if m.requestPluginShutdown(ctx) {
		if m.waitPluginOffline(ctx, 10*time.Second) {
			return nil
		}
		logutil.Warn("在线插件收到关闭请求后未退出，改为按端口结束进程", "port", PluginPortFromURL(m.opts.PluginURL))
	}
	port := PluginPortFromURL(m.opts.PluginURL)
	if err := killListenPort(port); err != nil {
		return fmt.Errorf("结束旧版 harness 插件进程失败：%w", err)
	}
	if !m.waitPluginOffline(ctx, 10*time.Second) {
		return errors.New("旧版 harness 插件进程仍未退出")
	}
	return nil
}

// requestPluginShutdown 调插件 POST /qq/shutdown（带 harness_token）。
func (m *Manager) requestPluginShutdown(ctx context.Context) bool {
	url := strings.TrimRight(m.opts.PluginURL, "/") + "/qq/shutdown"
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, nil)
	if err != nil {
		return false
	}
	if token := strings.TrimSpace(m.opts.HarnessToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// waitPluginOffline 轮询等待插件接口不可用（进程退出）。
func (m *Manager) waitPluginOffline(ctx context.Context, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		if !m.pluginOnline(ctx) {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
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
