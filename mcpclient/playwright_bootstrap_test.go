package mcpclient

import (
	"os"
	"path/filepath"
	"testing"

	"good-review-master/config"
)

// 只有 stdio 拉起的 open-websearch 才需要 Playwright 模块，其它服务/远端服务不装
func TestServerNeedsPlaywright(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.MCPServerConf
		want bool
	}{
		{"典型 npx 配置", config.MCPServerConf{Transport: "stdio", Command: "cmd", Args: []string{"/c", "npx", "-y", "open-websearch@latest"}}, true},
		{"大小写不敏感", config.MCPServerConf{Transport: "stdio", Command: "npx", Args: []string{"OPEN-WEBSEARCH"}}, true},
		{"其它 stdio 服务", config.MCPServerConf{Transport: "stdio", Command: "uvx", Args: []string{"duckduckgo-mcp-server"}}, false},
		{"http 远端不装", config.MCPServerConf{Transport: "http", URL: "https://example.com/mcp", Command: "open-websearch"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := serverNeedsPlaywright(tc.cfg); got != tc.want {
				t.Fatalf("期望 %v，得到 %v", tc.want, got)
			}
		})
	}
}

// 目录里必须有锁定版本的 playwright-core 才算就绪；版本不符或内容损坏都触发重装
func TestPlaywrightInstalled(t *testing.T) {
	dir := t.TempDir()
	if playwrightInstalled(dir) {
		t.Fatal("空目录不应判定为已安装")
	}

	modDir := filepath.Join(dir, "node_modules", "playwright-core")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pkgPath := filepath.Join(modDir, "package.json")

	write := func(content string) {
		if err := os.WriteFile(pkgPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write(`{"version":"` + playwrightCoreVersion + `"}`)
	if !playwrightInstalled(dir) {
		t.Fatal("锁定版本应判定为已安装")
	}

	write(`{"version":"0.0.1"}`)
	if playwrightInstalled(dir) {
		t.Fatal("版本不符不应判定为已安装")
	}

	write(`not json`)
	if playwrightInstalled(dir) {
		t.Fatal("损坏的 package.json 不应判定为已安装")
	}
}

// 托管目录就绪时，open-websearch 子进程要拿到 PLAYWRIGHT_MODULE_PATH；用户显式配置优先
func TestStdioEnv_注入Playwright模块路径(t *testing.T) {
	t.Setenv("PLAYWRIGHT_MODULE_PATH", "")

	m := newTestManager()
	m.playwrightDir = `C:\managed\playwright`

	websearch := config.MCPServerConf{Name: "open-websearch", Transport: "stdio",
		Command: "cmd", Args: []string{"/c", "npx", "-y", "open-websearch@latest"}}

	t.Run("默认注入", func(t *testing.T) {
		env := (&serverConn{cfg: websearch, mgr: m}).stdioEnv()
		if !envHas(env, "PLAYWRIGHT_MODULE_PATH="+m.playwrightDir) {
			t.Fatalf("未注入托管模块路径: %v", env)
		}
	})

	t.Run("配置里显式指定时不覆盖", func(t *testing.T) {
		cfg := websearch
		cfg.Env = map[string]string{"PLAYWRIGHT_MODULE_PATH": `D:\custom\playwright`}
		env := (&serverConn{cfg: cfg, mgr: m}).stdioEnv()
		if envHas(env, "PLAYWRIGHT_MODULE_PATH="+m.playwrightDir) {
			t.Fatalf("不应覆盖用户配置: %v", env)
		}
		if !envHas(env, `PLAYWRIGHT_MODULE_PATH=D:\custom\playwright`) {
			t.Fatalf("用户配置丢失: %v", env)
		}
	})

	t.Run("其它服务不注入", func(t *testing.T) {
		cfg := config.MCPServerConf{Name: "other", Transport: "stdio", Command: "uvx", Args: []string{"weather"}}
		env := (&serverConn{cfg: cfg, mgr: m}).stdioEnv()
		if envHas(env, "PLAYWRIGHT_MODULE_PATH="+m.playwrightDir) {
			t.Fatalf("非 open-websearch 服务不应注入: %v", env)
		}
	})
}

func envHas(env []string, want string) bool {
	for _, e := range env {
		if e == want {
			return true
		}
	}
	return false
}
