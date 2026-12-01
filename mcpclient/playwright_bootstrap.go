package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"good-review-master/config"
	"good-review-master/logutil"
)

// playwrightCoreVersion 锁定 playwright-core 版本：这是启动期自动执行的第三方安装，
// 必须可复现，避免上游发版悄悄改变行为或体积。
const playwrightCoreVersion = "1.65.2"

// playwrightInstallTimeout 首次自动安装的硬上限。失败不影响机器人启动：
// request/auto 档抓取照常可用，只是 browser 渲染不可用。
const playwrightInstallTimeout = 90 * time.Second

// PreparePlaywright 按需准备 open-websearch 的 Playwright 客户端模块，必须在 MCP.Start 之前调用。
//
// 背景：open-websearch 的 renderMode=browser 硬依赖能 require 到的 playwright/playwright-core，
// 且没有回落；它只认 PLAYWRIGHT_MODULE_PATH 或装在自己旁边的模块，npx 的临时目录不算数
// （实测 npx -p 拉下来的包对 require 不可见）。所以这里用系统 npm 把 playwright-core
// 装进本应用的固定目录，再把路径通过环境变量指给子进程。
//
// 只装「遥控器」不装 Chromium（约 14MB）：Windows 上 open-websearch 直接驱动系统 Edge/Chrome。
// 仅在配置了 open-websearch（stdio）时才做；已装好时只做毫秒级检查。
func (m *Manager) PreparePlaywright(ctx context.Context) {
	if !m.cfg.Enabled || !m.needManagedPlaywright() {
		return
	}

	dir, err := playwrightModuleDir()
	if err != nil {
		logutil.Warn("无法确定 Playwright 客户端安装目录，browser 渲染不可用", "err", err)
		return
	}
	// PLAYWRIGHT_MODULE_PATH 必须指到包目录本身（open-websearch 直接 require 该路径），
	// 指向 --prefix 根目录会找不到模块。
	moduleDir := filepath.Join(dir, "node_modules", "playwright-core")
	if playwrightInstalled(dir) {
		m.playwrightDir = moduleDir
		logutil.Info("Playwright 客户端已就绪（open-websearch browser 档可用）", "目录", dir, "版本", playwrightCoreVersion)
		return
	}

	logutil.Info("Playwright 客户端缺失，开始自动安装（playwright-core，约 14MB，仅首次）", "目录", dir, "版本", playwrightCoreVersion)
	installCtx, cancel := context.WithTimeout(ctx, playwrightInstallTimeout)
	defer cancel()
	if err := installPlaywrightCore(installCtx, dir); err != nil {
		logutil.Warn("Playwright 客户端自动安装失败，browser 渲染不可用（request/auto 抓取不受影响）", "err", err)
		return
	}
	m.playwrightDir = moduleDir

	browser := systemBrowserPath()
	if browser == "" {
		logutil.Warn("未检测到系统 Chrome/Edge：browser 渲染仍需配置 PLAYWRIGHT_EXECUTABLE_PATH 或手动安装浏览器",
			"提示", "npx playwright install chromium")
		return
	}
	logutil.Info("Playwright 客户端安装完成", "目录", dir, "系统浏览器", browser)
}

// needManagedPlaywright 只有「配置了 open-websearch 且没有自行指定模块路径」时才需要托管安装。
// 用户显式配置（服务 env 或父进程环境）视为自备，不重复下载。
func (m *Manager) needManagedPlaywright() bool {
	if os.Getenv("PLAYWRIGHT_MODULE_PATH") != "" {
		return false
	}
	for _, s := range m.cfg.Servers {
		if serverNeedsPlaywright(s) && s.Env["PLAYWRIGHT_MODULE_PATH"] == "" {
			return true
		}
	}
	return false
}

// serverNeedsPlaywright 判断某个 MCP 服务是不是 open-websearch（只有它需要 Playwright 模块）
func serverNeedsPlaywright(s config.MCPServerConf) bool {
	if s.Transport != "stdio" {
		return false
	}
	return strings.Contains(strings.ToLower(s.Command+" "+strings.Join(s.Args, " ")), "open-websearch")
}

// playwrightModuleDir 托管目录放在用户缓存下，不污染项目目录，也不动全局 node_modules。
func playwrightModuleDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "good-review", "mcp", "playwright"), nil
}

// playwrightInstalled 目录里存在锁定版本的 playwright-core 才算就绪；
// 版本不符时返回 false，让下一次启动重新安装（锁定版本，避免行为漂移）。
func playwrightInstalled(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "node_modules", "playwright-core", "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return false
	}
	return pkg.Version == playwrightCoreVersion
}

// installPlaywrightCore 调系统 npm 把 playwright-core 装进托管目录。
// Windows 下 npm 是 npm.cmd，必须经 cmd /c 转发（与 npx 拉起 MCP 服务的处理一致）。
func installPlaywrightCore(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建安装目录失败: %w", err)
	}
	name := "npm"
	args := []string{"install", "playwright-core@" + playwrightCoreVersion,
		"--prefix", dir, "--save-exact", "--no-audit", "--no-fund", "--loglevel=error"}
	if runtime.GOOS == "windows" {
		name = "cmd"
		args = append([]string{"/c", "npm"}, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("npm install 失败: %w（输出: %s）", err, tailText(string(out), 500))
	}
	return nil
}

// systemBrowserPath 探测系统安装的 Chromium 系浏览器（open-websearch 在 Windows 上直接驱动它）。
// 只用于日志提示，不参与启动决策。
func systemBrowserPath() string {
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		candidates = []string{
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		}
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			candidates = append(candidates, filepath.Join(local, "Google", "Chrome", "Application", "chrome.exe"))
		}
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	default:
		candidates = []string{"/usr/bin/google-chrome", "/usr/bin/chromium-browser", "/usr/bin/chromium", "/usr/bin/microsoft-edge"}
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// tailText 取末尾 max 个字符用于错误日志（npm 输出可能很长，只保留结尾的报错）
func tailText(s string, max int) string {
	runes := []rune(strings.TrimSpace(s))
	if max <= 0 || len(runes) <= max {
		return string(runes)
	}
	return "…" + string(runes[len(runes)-max:])
}
