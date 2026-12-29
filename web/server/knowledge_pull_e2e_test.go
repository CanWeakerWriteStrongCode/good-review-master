package server

import (
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"good-review-master/knowledge"
	"good-review-master/secretbox"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

// 全链路：真数据库 + 真 Go 接口（含 /gitproxy 代理）+ 真插件 JS + 真 git。
// 验证沙箱侧可以直接用原生 git clone/fetch/checkout/merge/push 经代理操作项目代码仓库。
func Test插件经Git代理原生克隆提交推送全链路(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("未找到 node，跳过插件端到端集成测试")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("未找到 git")
	}

	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, ".dsh", "profiles", "node_modules"),
	}
	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	candidates = append(candidates, filepath.Join(repoRoot, "plugins", "superagent", "node_modules"))
	var dshModules string
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, "@deepseek-ai", "dsh-llm")); err == nil {
			dshModules = dir
			break
		}
	}
	if dshModules == "" {
		t.Skip("未找到 @deepseek-ai/dsh-llm 运行依赖目录，跳过 Node 插件集成测试")
	}

	env := newAdminTestEnv(t)
	st := env.server.harnessStore()

	// 1) 准备本地 bare 远端仓库：main 3 次提交，feature-x 多一个文件
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v 失败：%v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun(src, "init", "-b", "main")
	gitRun(src, "config", "user.email", "t@t")
	gitRun(src, "config", "user.name", "t")
	for i := 0; i < 3; i++ {
		_ = os.WriteFile(filepath.Join(src, "README.md"), []byte("base "+strings.Repeat("a", i+1)), 0o644)
		gitRun(src, "add", ".")
		gitRun(src, "commit", "-m", "base commit")
	}
	gitRun(src, "checkout", "-b", "feature-x")
	_ = os.WriteFile(filepath.Join(src, "feature.txt"), []byte("feature content"), 0o644)
	gitRun(src, "add", ".")
	gitRun(src, "commit", "-m", "feature base commit")
	gitRun(src, "checkout", "main")
	origin := filepath.Join(base, "origin.git")
	gitRun(base, "clone", "--bare", src, origin)
	gitRun(origin, "symbolic-ref", "HEAD", "refs/heads/main")
	repoURL := "file:///" + filepath.ToSlash(origin)

	// 2) 种项目、群映射与根会话绑定，并配置加密后的 repo_url
	p, err := st.SaveProject(state.Project{ProjectID: "proj_git_it", Name: "git集成", Status: state.ProjectStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_git_it", "ws1", "g_git_it", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHarnessSession("ws1", "g_git_it", "root-sess-e2e"); err != nil {
		t.Fatal(err)
	}
	encKc, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{RepoURL: repoURL, RepoRef: "main"}, secretbox.DeriveKey("test-credential-key"))
	if err != nil {
		t.Fatal(err)
	}
	rawKc, _ := json.Marshal(encKc)
	p.Knowledge = string(rawKc)
	if _, err := st.SaveProject(p); err != nil {
		t.Fatal(err)
	}

	// 3) 启动真实 HTTP 服务（挂真实 registerHarnessInternalRoutes + registerGitProxyRoute + 真实 knowledge.Service）
	svc := knowledge.New(st, env.server.cfg)
	env.server.pullKnowledgeSvc = svc

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	env.server.registerHarnessInternalRoutes(engine)
	env.server.registerGitProxyRoute(engine)
	ts := httptest.NewServer(engine)
	defer ts.Close()

	// 4) 把当前仓库插件复制到 DSH node_modules 下的临时包里运行，复用其 @deepseek-ai 依赖解析
	pkgDir, err := os.MkdirTemp(dshModules, "_gr_itest_pkg_")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(pkgDir) })
	for _, name := range []string{"index.js", "package.json"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "plugins", "superagent", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sessionRoot := filepath.Join(base, "sessions")
	_ = os.MkdirAll(sessionRoot, 0o755)
	outboxFile := filepath.Join(base, "outbox.json")

	scriptPath := filepath.Join(base, "e2e.mjs")
	script := `
import fs from 'node:fs'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { pathToFileURL } from 'node:url'

const git = (cwd, args) => execFileSync('git', args, { cwd, encoding: 'utf8' }).trim()
const tools = new Map()
const ctx = {
  logger: { info() {}, warn() {}, debug() {}, error() {} },
  effect(fn) { return fn() },
  get() { return undefined },
  systemPrompt: { section() {} },
  tools: { register(tool) { tools.set(tool.name, tool) } },
}
const mod = await import(pathToFileURL(process.env.PKG_INDEX).href)
mod.apply(ctx)
await new Promise(r => setTimeout(r, 800))

const exec = { agent: { id: 'root-sess-e2e' } }
const call = async (name, args) => JSON.parse(await tools.get(name).execute(args, exec))

// 1) 列远端分支（Go 端 ls-remote）
const bl = await call('list_project_branches', {})
if (!bl.branches.some(b => b.name === 'main') || !bl.branches.some(b => b.name === 'feature-x')) {
  throw new Error('分支列表不符合预期: ' + JSON.stringify(bl))
}
console.log('PASS list_project_branches (main, feature-x present)')

// 2) 经 git 代理首次克隆 feature-x，并顺带 fetch main
const p1 = await call('pull_project_code', { branch: 'feature-x', extra_branches: ['main'] })
if (p1.branch !== 'feature-x' || !fs.existsSync(path.join(p1.abs_path, 'feature.txt'))) {
  throw new Error('经代理克隆不符合预期: ' + JSON.stringify(p1))
}
const remoteUrl = git(p1.abs_path, ['remote', 'get-url', 'origin'])
if (!remoteUrl.includes('/gitproxy/repo')) throw new Error('origin 应为 git 代理地址，实际: ' + remoteUrl)
git(p1.abs_path, ['rev-parse', '--verify', 'refs/remotes/origin/main'])
console.log('PASS pull_project_code clone via git proxy (origin=proxy, extra branch fetched)')

// 3) 未提交本地修改时 refresh 拉取被拒并保留本地文件
fs.writeFileSync(path.join(p1.abs_path, 'README.md'), 'AI uncommitted edit')
let protectedOk = false
try {
  await call('pull_project_code', { branch: 'main', refresh: true })
} catch (e) {
  protectedOk = String(e?.message || e).includes('未提交的本地修改')
}
if (!protectedOk || fs.readFileSync(path.join(p1.abs_path, 'README.md'), 'utf8') !== 'AI uncommitted edit') {
  throw new Error('未提交修改保护未生效')
}
console.log('PASS dirty worktree protection (local edit preserved)')

// 4) 本地已有分支直接 checkout（from_cache=true，不联网）
git(p1.abs_path, ['checkout', '--', 'README.md'])
git(p1.abs_path, ['branch', 'local-only'])
const p2 = await call('pull_project_code', { branch: 'local-only' })
if (p2.branch !== 'local-only' || p2.from_cache !== true) {
  throw new Error('本地切分支复用不符合预期: ' + JSON.stringify(p2))
}
console.log('PASS local branch checkout without network')

// 5) 原生 git 操作：建分支、提交、直接 git push 经代理回远端
git(p1.abs_path, ['checkout', '-b', 'feat/ai-native'])
fs.writeFileSync(path.join(p1.abs_path, 'native.txt'), 'native git push via proxy')
git(p1.abs_path, ['add', '.'])
git(p1.abs_path, ['commit', '-m', 'native commit via proxy'])
git(p1.abs_path, ['push', 'origin', 'feat/ai-native'])
console.log('PASS native git push via proxy (no plugin tool needed)')

// 6) push_project_code 工具等价于原生 git push
git(p1.abs_path, ['checkout', '-b', 'feat/ai-tool'])
fs.writeFileSync(path.join(p1.abs_path, 'tool.txt'), 'push tool via proxy')
git(p1.abs_path, ['add', '.'])
git(p1.abs_path, ['commit', '-m', 'tool commit via proxy'])
const push1 = await call('push_project_code', { branch: 'feat/ai-tool' })
if (push1.pushed !== true || push1.commit === '') throw new Error('push_project_code 未成功: ' + JSON.stringify(push1))
console.log('PASS push_project_code wrapper OK')

// 7) 非快进拒绝：从远端基线另造分叉提交，原生 git push 应被拒绝
git(p1.abs_path, ['reset', '--hard', 'refs/remotes/origin/feat/ai-tool~1'])
fs.writeFileSync(path.join(p1.abs_path, 'diverge.txt'), 'diverge')
git(p1.abs_path, ['add', '.'])
git(p1.abs_path, ['commit', '-m', 'divergent commit'])
let conflictRejected = false
try {
  git(p1.abs_path, ['push', 'origin', 'feat/ai-tool'])
} catch (e) {
  const m = String(e?.message || e)
  conflictRejected = m.includes('rejected') || m.includes('non-fast-forward') || m.includes('fetch first')
}
if (!conflictRejected) throw new Error('非快进推送应被拒绝但未拒绝')
console.log('PASS non-fast-forward push rejected cleanly')

process.exit(0)
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}

	freeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := freeLn.Addr().(*net.TCPAddr).Port
	_ = freeLn.Close()

	cmd := exec.Command("node", scriptPath)
	cmd.Env = append(os.Environ(),
		"PKG_INDEX="+filepath.ToSlash(filepath.Join(pkgDir, "index.js")),
		"HARNESS_HUB_URL="+ts.URL,
		"HARNESS_HUB_INTERNAL_TOKEN=test-harness-token",
		"HARNESS_HUB_SESSION_CWD="+sessionRoot,
		"HARNESS_HUB_OUTBOX_FILE="+outboxFile,
		"HARNESS_HUB_PLUGIN_PORT="+strconv.Itoa(freePort),
	)
	out, err := cmd.CombinedOutput()
	t.Logf("Node 插件全链路输出:\n%s", out)
	if err != nil {
		t.Fatalf("插件经 Git 代理集成测试失败：%v", err)
	}

	// 8) Go 侧确认远端 bare 仓库确实收到了两个分支的提交
	for _, ref := range []string{"refs/heads/feat/ai-native", "refs/heads/feat/ai-tool"} {
		cmd := exec.Command("git", "--git-dir", origin, "rev-parse", "--verify", ref)
		if sha, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(sha)) == "" {
			t.Fatalf("远端未收到 %s：%v %s", ref, err, sha)
		}
	}
}
