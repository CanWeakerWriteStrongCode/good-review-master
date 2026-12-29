package harness

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"good-review-master/logutil"
	"good-review-master/plugins"

	"gopkg.in/yaml.v3"
)

// TestMain 初始化日志：Manager.Run 会写日志，不初始化会空指针。
func TestMain(m *testing.M) {
	logutil.SetupLogger()
	code := m.Run()
	logutil.Close()
	os.Exit(code)
}

// copyPluginTo 把插件的三个源文件复制到目标目录（模拟已安装到 profile 的副本）。
func copyPluginTo(t *testing.T, srcDir, dstDir string) {
	t.Helper()
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"package.json", "cordis.patch.yml", "index.js"} {
		data, err := os.ReadFile(filepath.Join(srcDir, name))
		if err != nil {
			t.Fatalf("读取插件文件 %s：%v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, name), data, 0o644); err != nil {
			t.Fatalf("写入插件文件 %s：%v", name, err)
		}
	}
}

// setupCurrentProfile 构造一个已安装当前版本插件的 dsh profile 目录。
func setupCurrentProfile(t *testing.T, dshHome, profile, pluginDir string) string {
	t.Helper()
	profileDir := ProfileDir(dshHome, profile)
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"dependencies":{"dsh-good-review-superagent":"link:/tmp/plugin"},"dsh":{"profile":{"bundles":["@deepseek-ai/dsh-base","dsh-good-review-superagent"]}}}`
	if err := os.WriteFile(filepath.Join(profileDir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	copyPluginTo(t, pluginDir, filepath.Join(profileDir, "node_modules", plugins.SuperagentName))
	return profileDir
}

// TestRun复用已在线插件 已有最新版本的 harness 在线时直接复用，不再拉起新进程。
func TestRun复用已在线插件(t *testing.T) {
	workDir := t.TempDir()
	dshHome := t.TempDir()
	pluginDir, err := ResolvePluginDir(workDir, "")
	if err != nil {
		t.Fatalf("ResolvePluginDir: %v", err)
	}
	fingerprint, err := plugins.FingerprintDir(pluginDir)
	if err != nil {
		t.Fatalf("FingerprintDir: %v", err)
	}
	setupCurrentProfile(t, dshHome, "web", pluginDir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/channel/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"plugin":"superagent","build":"` + fingerprint + `"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	m := New(Options{
		Enabled:    true,
		AutoStart:  true,
		WebPort:    17090,
		PluginURL:  srv.URL,
		WorkDir:    workDir,
		ExeDir:     t.TempDir(),
		DSHHome:    dshHome,
		NpxCommand: "npx-must-not-run",
	})
	done := make(chan struct{})
	go func() {
		m.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("检测到插件在线后应立刻返回，不应拉起新进程")
	}
	m.mu.Lock()
	cmd := m.cmd
	m.mu.Unlock()
	if cmd != nil {
		t.Fatalf("复用已有实例时不应创建子进程：%+v", cmd)
	}
}

// TestRun旧版在线插件直接复用不重启 在线插件指纹与当前源码不一致时也不自动停掉/更新，
// 直接复用现有实例（保留长期会话和项目工作区亲和性）；需要更新插件时由手动脚本重启。
func TestRun旧版在线插件直接复用不重启(t *testing.T) {
	workDir := t.TempDir()
	dshHome := t.TempDir()
	pluginDir, err := ResolvePluginDir(workDir, "")
	if err != nil {
		t.Fatalf("ResolvePluginDir: %v", err)
	}
	setupCurrentProfile(t, dshHome, "web", pluginDir)

	shutdownCalled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channel/health":
			_, _ = w.Write([]byte(`{"ok":true,"plugin":"superagent","build":"old-build"}`))
		case "/channel/shutdown":
			select {
			case shutdownCalled <- struct{}{}:
			default:
			}
			http.Error(w, "must not shutdown", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := New(Options{
		Enabled:        true,
		AutoStart:      true,
		WebPort:        17090,
		PluginURL:      srv.URL,
		WorkDir:        workDir,
		ExeDir:         t.TempDir(),
		DSHHome:        dshHome,
		NpxCommand:     "npx-must-not-run",
		HarnessToken:   "ht",
		PortalWait:     50 * time.Millisecond,
		InstallTimeout: 3 * time.Second,
	})
	done := make(chan struct{})
	go func() {
		m.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("检测到旧版插件在线后应立刻复用返回，不应更新或重启")
	}
	select {
	case <-shutdownCalled:
		t.Fatal("在线实例不应被自动停止")
	default:
	}
	m.mu.Lock()
	cmd := m.cmd
	m.mu.Unlock()
	if cmd != nil {
		t.Fatalf("复用旧版在线实例时不应创建子进程：%+v", cmd)
	}
}

// TestProfilePluginCurrent链接安装目录 覆盖 pnpm link 把 node_modules/<包名> 建成
// 符号链接 / Windows junction 的情况：Lstat 不跟随链接，曾被误判为「插件目录为空」，
// 导致更名后明明装好了却报「profile 里的插件仍不是当前版本」，harness 不拉起。
func TestProfilePluginCurrent链接安装目录(t *testing.T) {
	workDir := t.TempDir()
	source, err := ResolvePluginDir(workDir, "")
	if err != nil {
		t.Fatalf("ResolvePluginDir: %v", err)
	}
	profileDir := ProfileDir(t.TempDir(), "web")
	if err := os.MkdirAll(filepath.Join(profileDir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"dependencies":{"dsh-good-review-superagent":"link:/tmp/plugin"},"dsh":{"profile":{"bundles":["@deepseek-ai/dsh-base","dsh-good-review-superagent"]}}}`
	if err := os.WriteFile(filepath.Join(profileDir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(profileDir, "node_modules", plugins.SuperagentName)
	if err := os.Symlink(source, link); err != nil {
		if runtime.GOOS != "windows" {
			t.Skipf("当前环境不允许创建目录符号链接：%v", err)
		}
		if out, jerr := exec.Command("cmd", "/c", "mklink", "/J", link, source).CombinedOutput(); jerr != nil {
			t.Skipf("当前环境既不能创建符号链接也不能创建 junction：%v / %v / %s", err, jerr, out)
		}
	}
	if !ProfilePluginCurrent(profileDir, source) {
		t.Fatal("链接安装目录内容一致时应判定为当前版本")
	}
}

// TestProfilePluginCurrent检测内容变化 profile 里安装的插件内容与源码不一致时应判定为过期。
func TestProfilePluginCurrent检测内容变化(t *testing.T) {
	workDir := t.TempDir()
	source, err := ResolvePluginDir(workDir, "")
	if err != nil {
		t.Fatalf("ResolvePluginDir: %v", err)
	}
	profileDir := setupCurrentProfile(t, t.TempDir(), "web", source)
	if !ProfilePluginCurrent(profileDir, source) {
		t.Fatal("内容一致时应判定为当前版本")
	}
	// 源码发生变化：profile 里的副本还是旧的 → 需要更新。
	indexPath := filepath.Join(source, "index.js")
	original, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, append(original, []byte("\n// changed\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if ProfilePluginCurrent(profileDir, source) {
		t.Fatal("源码内容变化后应判定为过期，需要自动更新")
	}
	if err := os.WriteFile(indexPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if !ProfilePluginCurrent(profileDir, source) {
		t.Fatal("恢复源码内容后应重新判定为当前版本")
	}
}

func TestBuildRuntimePatch(t *testing.T) {
	data, err := BuildRuntimePatch("http://127.0.0.1:9070/v1", "qwen3.8-27b", "medium", 32000)
	if err != nil {
		t.Fatalf("BuildRuntimePatch: %v", err)
	}
	text := string(data)
	if strings.Contains(text, "sk-") {
		t.Fatalf("补丁不应包含密钥：%s", text)
	}
	var docs []map[string]any
	if err := yaml.Unmarshal(data, &docs); err != nil {
		t.Fatalf("补丁 YAML 解析失败：%v\n%s", err, text)
	}
	if len(docs) != 3 {
		t.Fatalf("补丁应有 3 项，实际 %d：%s", len(docs), text)
	}

	insert, ok := docs[0]["insert"].([]any)
	if !ok || len(insert) != 1 {
		t.Fatalf("第一项应为 insert：%v", docs[0])
	}
	row := insert[0].(map[string]any)
	if row["name"] != "@deepseek-ai/dsh-llm-pi-ai/provider" {
		t.Fatalf("provider 行 name = %v", row["name"])
	}
	cfg := row["config"].(map[string]any)
	if cfg["provider"] != RuntimeProviderID || cfg["apiKeyEnv"] != RuntimeAPIKeyEnv ||
		cfg["api"] != "openai-completions" || cfg["baseURL"] != "http://127.0.0.1:9070/v1" {
		t.Fatalf("provider 配置不对：%v", cfg)
	}
	models := cfg["models"].([]any)
	if len(models) != 1 || models[0].(map[string]any)["id"] != "qwen3.8-27b" {
		t.Fatalf("models 不对：%v", models)
	}
	modelCfg := models[0].(map[string]any)
	if modelCfg["contextWindow"] != 32000 {
		t.Fatalf("contextWindow 应同步为 32000：%v", modelCfg)
	}
	if modelCfg["maxTokens"] != 8000 {
		t.Fatalf("maxTokens 应取窗口的 1/4（8000）：%v", modelCfg)
	}
	efforts := modelCfg["reasoningEfforts"].(map[string]any)
	for _, level := range []string{"off", "low", "medium", "high", "xhigh"} {
		if _, ok := efforts[level]; !ok {
			t.Fatalf("reasoningEfforts 缺少 %s：%v", level, efforts)
		}
	}

	if docs[1]["id"] != "agent-default-model" || docs[1]["name"] != "@deepseek-ai/dsh-agent-default-model" {
		t.Fatalf("第二项应覆写 agent-default-model：%v", docs[1])
	}
	def := docs[1]["config"].(map[string]any)
	if def["provider"] != RuntimeProviderID || def["model"] != "qwen3.8-27b" || def["reasoningEffort"] != "medium" {
		t.Fatalf("默认模型配置不对：%v", def)
	}

	if docs[2]["id"] != "compaction-basic" || docs[2]["name"] != "@deepseek-ai/dsh-compaction-basic" {
		t.Fatalf("第三项应覆写 compaction-basic：%v", docs[2])
	}
	compactCfg := docs[2]["config"].(map[string]any)
	policies := compactCfg["modelPolicies"].([]any)
	if len(policies) != 1 {
		t.Fatalf("compaction modelPolicies 应有 1 项：%v", compactCfg)
	}
	policy := policies[0].(map[string]any)
	if policy["provider"] != RuntimeProviderID || policy["model"] != "qwen3.8-27b" {
		t.Fatalf("compaction 策略路由不对：%v", policy)
	}
	// W=32000 O=8000 B=4000 => pressureBudget=20000 > retain(3840)，阈值合法。
	if policy["headroomTokens"] != 4000 || policy["maxTokens"] != 4000 {
		t.Fatalf("compaction 策略应为 headroomTokens=4000 / maxTokens=4000：%v", policy)
	}
}

func TestBuildRuntimePatchEmptyReasoningAndMissingFields(t *testing.T) {
	data, err := BuildRuntimePatch("http://localhost:9000/v1", "m1", "", 0)
	if err != nil {
		t.Fatalf("BuildRuntimePatch: %v", err)
	}
	var docs []map[string]any
	if err := yaml.Unmarshal(data, &docs); err != nil {
		t.Fatalf("YAML 解析失败：%v", err)
	}
	def := docs[1]["config"].(map[string]any)
	if _, exists := def["reasoningEffort"]; exists {
		t.Fatalf("空思考档位不应写入 reasoningEffort：%v", def)
	}
	// contextWindow 未配置（<=0）时不写 contextWindow/maxTokens，交给 DSH 默认值。
	cfg := docs[0]["insert"].([]any)[0].(map[string]any)["config"].(map[string]any)
	modelCfg := cfg["models"].([]any)[0].(map[string]any)
	if _, exists := modelCfg["contextWindow"]; exists {
		t.Fatalf("contextWindow<=0 时不应写入 contextWindow：%v", modelCfg)
	}
	if _, exists := modelCfg["maxTokens"]; exists {
		t.Fatalf("contextWindow<=0 时不应写入 maxTokens：%v", modelCfg)
	}
	if len(docs) != 2 {
		t.Fatalf("contextWindow<=0 时不应追加 compaction 策略，实际 %d 项：%v", len(docs), docs)
	}
	if _, err := BuildRuntimePatch("", "m1", "medium", 32000); err == nil {
		t.Fatal("api_base 为空应报错")
	}
	if _, err := BuildRuntimePatch("http://x/v1", "", "medium", 32000); err == nil {
		t.Fatal("model_name 为空应报错")
	}
}

func TestNewSandboxMode默认按平台(t *testing.T) {
	m := New(Options{WorkDir: t.TempDir(), ExeDir: t.TempDir()})
	want := "workspace-write"
	if runtime.GOOS == "windows" {
		want = "danger-full-access"
	}
	if m.opts.SandboxMode != want {
		t.Fatalf("当前平台（%s）默认 SandboxMode 应为 %s，实际 %q", runtime.GOOS, want, m.opts.SandboxMode)
	}
}

func TestBuildEnv(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"HARNESS_HUB_LLM_API_KEY=old",
		"XCX1_API_KEY=old",
		"UNRELATED=1",
	}
	env := BuildEnv(base, EnvOptions{
		APIKey:       "sk-new",
		WebPort:      17090,
		HarnessToken: "ht",
		PluginURL:    "http://127.0.0.1:19399",
		SessionDir:   `D:\tmp\sessions`,
		MCPURL:       "http://127.0.0.1:19100/mcp",
		MCPToken:     "mt",
		AgentPreset:  "minimal",
		OutboxFile:   `D:\tmp\harness\superagent-outbox.json`,
		PluginBuild:  "fp1234567890abcd",
		SandboxMode:  "danger-full-access",
	})
	want := map[string]string{
		"PATH":                       "/usr/bin",
		"UNRELATED":                  "1",
		"HARNESS_HUB_LLM_API_KEY":    "sk-new",
		"HARNESS_HUB_URL":            "http://127.0.0.1:17090",
		"HARNESS_HUB_INTERNAL_TOKEN": "ht",
		"HARNESS_HUB_PLUGIN_PORT":    "19399",
		"HARNESS_HUB_SESSION_CWD":    `D:\tmp\sessions`,
		"HARNESS_HUB_MCP_URL":        "http://127.0.0.1:19100/mcp",
		"HARNESS_HUB_MCP_TOKEN":      "mt",
		"HARNESS_HUB_AGENT_PRESET":   "minimal",
		"HARNESS_HUB_OUTBOX_FILE":    `D:\tmp\harness\superagent-outbox.json`,
		"HARNESS_HUB_PLUGIN_BUILD":   "fp1234567890abcd",
		"XCX1_API_KEY":               "sk-new",
		"DEEPSEEK_API_KEY":           "sk-new",
		"DSH_PERMISSION_MODE":        "danger-full-access",
	}
	got := map[string]string{}
	dupes := map[string]int{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		got[k] = v
		dupes[k]++
		if dupes[k] > 1 {
			t.Fatalf("环境变量 %s 重复出现", k)
		}
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %q，期望 %q", k, got[k], v)
		}
	}
}

func TestPluginPortFromURL(t *testing.T) {
	cases := map[string]string{
		"http://127.0.0.1:19300":  "19300",
		"http://127.0.0.1:19400/": "19400",
		"":                        "19300",
		"http://127.0.0.1":        "19300",
	}
	for input, want := range cases {
		if got := PluginPortFromURL(input); got != want {
			t.Errorf("PluginPortFromURL(%q) = %q，期望 %q", input, got, want)
		}
	}
}

func writeProfileFixture(t *testing.T, dir, manifest string, withNodeModule bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if withNodeModule {
		nm := filepath.Join(dir, "node_modules", "dsh-good-review-superagent")
		if err := os.MkdirAll(nm, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nm, "package.json"), []byte(`{"name":"dsh-good-review-superagent"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPluginsToRemoveFromProfile(t *testing.T) {
	manifest := profileManifest{
		Dependencies: map[string]string{
			plugins.SuperagentName: "link:/tmp/new",
			"dsh-superagent":       "link:/tmp/old",
		},
	}
	manifest.Dsh.Profile.Bundles = []string{"@deepseek-ai/dsh-base", plugins.SuperagentName, "dsh-superagent", "dsh-qq-superagent"}
	got := pluginsToRemoveFromProfile(manifest, true)
	want := []string{plugins.SuperagentName, "dsh-qq-superagent", "dsh-superagent"}
	if len(got) != len(want) {
		t.Fatalf("待卸载插件 = %v，期望 %v", got, want)
	}
	sort.Strings(got)
	sort.Strings(want)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("待卸载插件 = %v，期望 %v", got, want)
		}
	}
	if onlyLegacy := pluginsToRemoveFromProfile(manifest, false); len(onlyLegacy) != 2 || onlyLegacy[0] != "dsh-qq-superagent" || onlyLegacy[1] != "dsh-superagent" {
		t.Fatalf("只清旧包名时应只返回旧名，实际 %v", onlyLegacy)
	}
}

func TestProfileHasPlugin(t *testing.T) {
	full := `{"dependencies":{"dsh-good-review-superagent":"link:/tmp/plugin"},"dsh":{"profile":{"bundles":["@deepseek-ai/dsh-base","dsh-good-review-superagent"]}}}`
	noBundle := `{"dependencies":{"dsh-good-review-superagent":"link:/tmp/plugin"},"dsh":{"profile":{"bundles":["@deepseek-ai/dsh-base"]}}}`
	noDep := `{"dependencies":{},"dsh":{"profile":{"bundles":["dsh-good-review-superagent"]}}}`

	dir := t.TempDir()
	writeProfileFixture(t, dir, full, false)
	if ProfileHasPlugin(dir) {
		t.Fatal("node_modules 缺包时不应视为已安装")
	}
	writeProfileFixture(t, dir, full, true)
	if !ProfileHasPlugin(dir) {
		t.Fatal("依赖、bundles、node_modules 都在时应视为已安装")
	}

	dir2 := t.TempDir()
	writeProfileFixture(t, dir2, noBundle, true)
	if ProfileHasPlugin(dir2) {
		t.Fatal("bundles 未包含插件时不应视为已安装")
	}

	dir3 := t.TempDir()
	writeProfileFixture(t, dir3, noDep, true)
	if ProfileHasPlugin(dir3) {
		t.Fatal("依赖未声明时不应视为已安装")
	}
}

func TestResolvePluginDirPrefersWorkspace(t *testing.T) {
	work := t.TempDir()
	plugin := filepath.Join(work, "plugins", "superagent")
	if err := os.MkdirAll(plugin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"package.json", "cordis.patch.yml", "index.js"} {
		if err := os.WriteFile(filepath.Join(plugin, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ResolvePluginDir(work, filepath.Join(work, "dist"))
	if err != nil {
		t.Fatalf("ResolvePluginDir: %v", err)
	}
	if got != plugin {
		t.Fatalf("应优先使用工作目录下的插件，实际 %q", got)
	}
}

func TestResolvePluginDirFallsBackToEmbedded(t *testing.T) {
	work := t.TempDir()
	got, err := ResolvePluginDir(work, "")
	if err != nil {
		t.Fatalf("ResolvePluginDir: %v", err)
	}
	if !strings.HasPrefix(got, work) {
		t.Fatalf("内嵌插件应释放到工作目录下，实际 %q", got)
	}
	data, err := os.ReadFile(filepath.Join(got, "index.js"))
	if err != nil || len(data) == 0 || !strings.Contains(string(data), "superagent") {
		t.Fatalf("释放的插件 index.js 不完整：err=%v len=%d", err, len(data))
	}
}

func TestPluginInstallSpec(t *testing.T) {
	work := t.TempDir()
	inside := filepath.Join(work, "plugins", "superagent")
	if got := PluginInstallSpec(work, inside); got != "./plugins/superagent" {
		t.Fatalf("工作目录内应使用相对路径，实际 %q", got)
	}
	outside := filepath.Join(t.TempDir(), "plugin")
	got := PluginInstallSpec(work, outside)
	if !strings.HasPrefix(got, "link:") || strings.Contains(got, `\`) {
		t.Fatalf("工作目录外应使用 link: 正斜杠路径，实际 %q", got)
	}
}
