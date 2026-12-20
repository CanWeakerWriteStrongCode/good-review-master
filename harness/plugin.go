package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"good-review-master/logutil"
	"good-review-master/plugins"
)

const defaultDshSpec = "@deepseek-ai/dsh@latest"

type profileManifest struct {
	Dependencies map[string]string `json:"dependencies"`
	Dsh          struct {
		Profile struct {
			Bundles []string `json:"bundles"`
		} `json:"profile"`
	} `json:"dsh"`
}

// DefaultDSHHome 返回 dsh 的配置根目录：$DSH_HOME 优先，否则 ~/.dsh。
func DefaultDSHHome() string {
	if custom := strings.TrimSpace(os.Getenv("DSH_HOME")); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(".", ".dsh")
	}
	return filepath.Join(home, ".dsh")
}

// ProfileDir 返回某个 profile 的目录（$DSH_HOME/profiles/<name>）。
func ProfileDir(dshHome, profile string) string {
	return filepath.Join(dshHome, "profiles", profile)
}

// ReadProfileManifest 读取 profile 的 package.json。
func ReadProfileManifest(profileDir string) (profileManifest, error) {
	var manifest profileManifest
	data, err := os.ReadFile(filepath.Join(profileDir, "package.json"))
	if err != nil {
		return manifest, err
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, fmt.Errorf("解析 profile package.json 失败：%w", err)
	}
	return manifest, nil
}

// ProfileHasPlugin 判断 profile 是否已经声明并安装了 superagent 插件
// （依赖、bundles 层、node_modules 里的包三者都要在；缺任一项都触发一次 dsh plugin add）。
func ProfileHasPlugin(profileDir string) bool {
	manifest, err := ReadProfileManifest(profileDir)
	if err != nil {
		return false
	}
	if _, ok := manifest.Dependencies[plugins.SuperagentName]; !ok {
		return false
	}
	inBundles := false
	for _, name := range manifest.Dsh.Profile.Bundles {
		if name == plugins.SuperagentName {
			inBundles = true
			break
		}
	}
	if !inBundles {
		return false
	}
	_, err = os.Stat(filepath.Join(profileDir, "node_modules", plugins.SuperagentName, "package.json"))
	return err == nil
}

// profileDirReady 在 ProfileHasPlugin 基础上再确认插件目录内容可读（用于指纹比对）。
func profileDirReady(profileDir string) bool {
	return ProfileHasPlugin(profileDir)
}

// ResolvePluginDir 找插件源码目录：优先工作目录/可执行文件旁的 plugins/superagent，
// 都不存在时把内嵌的插件落到 data/harness-plugin/superagent，保证脱离仓库也能安装。
func ResolvePluginDir(workDir, exeDir string) (string, error) {
	candidates := make([]string, 0, 4)
	if workDir != "" {
		candidates = append(candidates, filepath.Join(workDir, "plugins", "superagent"))
	}
	if exeDir != "" {
		candidates = append(candidates,
			filepath.Join(exeDir, "plugins", "superagent"),
			filepath.Join(filepath.Dir(exeDir), "plugins", "superagent"),
		)
	}
	for _, dir := range candidates {
		if pluginDirValid(dir) {
			return dir, nil
		}
	}
	base := workDir
	if base == "" {
		base = exeDir
	}
	if base == "" {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("定位插件目录失败：%w", err)
		}
	}
	target := filepath.Join(base, "data", "harness-plugin", "superagent")
	if err := plugins.MaterializeSuperagent(target); err != nil {
		return "", fmt.Errorf("释放内嵌 harness 插件失败：%w", err)
	}
	if !pluginDirValid(target) {
		return "", errors.New("内嵌 harness 插件释放后文件不完整")
	}
	return target, nil
}

func pluginDirValid(dir string) bool {
	for _, name := range []string{"package.json", "cordis.patch.yml", "index.js"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.IsDir() {
			return false
		}
	}
	return true
}

// PluginInstallSpec 生成传给 dsh plugin add 的插件路径参数。
// 目录在工作目录内时用相对路径（已在真实 profile 上验证过的写法），否则退化为 link: 绝对路径。
func PluginInstallSpec(workDir, pluginDir string) string {
	if rel, err := filepath.Rel(workDir, pluginDir); err == nil && !filepath.IsAbs(rel) &&
		!strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && rel != ".." {
		return "./" + filepath.ToSlash(rel)
	}
	return plugins.NormalizePathSpec(pluginDir)
}

func defaultNpxCommand() string {
	if runtime.GOOS == "windows" {
		if path, err := exec.LookPath("npx.cmd"); err == nil {
			return path
		}
		return "npx.cmd"
	}
	if path, err := exec.LookPath("npx"); err == nil {
		return path
	}
	return "npx"
}

// ProfilePluginCurrent 判断 profile 里安装的插件是否就是当前源码（与 pluginDir 内容一致）。
// 包已声明且 node_modules 已安装，还要内容指纹一致，才是最新版本。
func ProfilePluginCurrent(profileDir, pluginDir string) bool {
	if !profileDirReady(profileDir) {
		return false
	}
	sourceFingerprint, err := plugins.FingerprintDir(pluginDir)
	if err != nil {
		return false
	}
	installedFingerprint, err := plugins.FingerprintDir(filepath.Join(profileDir, "node_modules", plugins.SuperagentName))
	if err != nil {
		return false
	}
	return sourceFingerprint == installedFingerprint
}

// pluginsToRemoveFromProfile 返回需要先卸载的插件包名：当前包已声明但内容过期时移除当前包，
// 旧包名（含更名前的 dsh-superagent / dsh-qq-superagent）一律移除，避免新旧插件同时挂载。
func pluginsToRemoveFromProfile(manifest profileManifest, removeCurrent bool) []string {
	names := make([]string, 0, 3)
	declared := make(map[string]bool, len(manifest.Dependencies)+len(manifest.Dsh.Profile.Bundles))
	for name := range manifest.Dependencies {
		declared[name] = true
	}
	for _, name := range manifest.Dsh.Profile.Bundles {
		declared[name] = true
	}
	if removeCurrent && declared[plugins.SuperagentName] {
		names = append(names, plugins.SuperagentName)
	}
	for _, legacy := range plugins.LegacySuperagentNames {
		if legacy != plugins.SuperagentName && declared[legacy] {
			names = append(names, legacy)
		}
	}
	return names
}

// EnsurePlugin 确保 superagent 插件已安装进指定 dsh profile，且内容是最新版本。
// 未安装或已安装内容与当前源码不一致（旧链接路径 / 过期复制副本）时自动重装。
func (m *Manager) EnsurePlugin(ctx context.Context, pluginDir string) error {
	profileDir := ProfileDir(m.opts.DSHHome, m.opts.Profile)
	if ProfilePluginCurrent(profileDir, pluginDir) {
		return nil
	}
	if err := os.MkdirAll(m.opts.RuntimeDir, 0o755); err != nil {
		return fmt.Errorf("创建 harness 运行目录失败：%w", err)
	}
	// profile 里已声明旧版插件/旧包名时先卸载，避免 pnpm 留下失效链接或新旧插件同时挂载。
	if manifest, err := ReadProfileManifest(profileDir); err == nil {
		for _, name := range pluginsToRemoveFromProfile(manifest, true) {
			logutil.Info("检测到 harness 插件不是最新版本，先卸载旧版本", "profile", m.opts.Profile, "package", name)
			if err := m.runDshPluginCommand(ctx, "remove", name); err != nil {
				logutil.Warn("卸载旧 harness 插件失败，继续尝试覆盖安装", "profile", m.opts.Profile, "package", name, "err", err)
			}
		}
	}
	spec := PluginInstallSpec(m.opts.WorkDir, pluginDir)
	logutil.Info("安装 harness 插件到 dsh profile", "profile", m.opts.Profile, "spec", spec, "plugin_dir", pluginDir)
	if err := m.runDshPluginCommand(ctx, "add", spec); err != nil {
		return err
	}
	if !ProfilePluginCurrent(profileDir, pluginDir) {
		return errors.New("harness 插件安装命令已结束，但 profile 里的插件仍不是当前版本")
	}
	logutil.Info("harness 插件已更新到最新版本", "profile", m.opts.Profile)
	return nil
}

// runDshPluginCommand 执行 `dsh plugin --profile <p> <action> <target>`，输出写入 harness 日志。
func (m *Manager) runDshPluginCommand(ctx context.Context, action, target string) error {
	args := []string{"--yes", m.opts.DshSpec, "plugin", "--profile", m.opts.Profile, action, target}
	installCtx, cancel := context.WithTimeout(ctx, m.opts.InstallTimeout)
	defer cancel()
	cmd := exec.CommandContext(installCtx, m.opts.NpxCommand, args...)
	cmd.Dir = m.opts.WorkDir
	cmd.Env = os.Environ()
	logFile, err := m.openLogFile()
	if err != nil {
		logutil.Warn("打开 harness 日志文件失败，安装输出只写入日志系统", "err", err)
	}
	defer func() {
		if logFile != nil {
			_ = logFile.Close()
		}
	}()

	var sink io.Writer = &lineLogWriter{prefix: "[harness install] "}
	if logFile != nil {
		sink = io.MultiWriter(logFile, sink)
	}
	cmd.Stdout = sink
	cmd.Stderr = sink
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("harness 插件 %s 失败：%w（详见 log/harness.log）", action, err)
	}
	return nil
}

// lineLogWriter 把子进程的每一行输出转发到日志系统（Debug 级别，避免刷屏）。
type lineLogWriter struct {
	prefix string
}

func (w *lineLogWriter) Write(p []byte) (int, error) {
	text := strings.TrimSpace(string(p))
	if text != "" {
		for _, line := range strings.Split(text, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				logutil.Debug(w.prefix + trimmed)
			}
		}
	}
	return len(p), nil
}
