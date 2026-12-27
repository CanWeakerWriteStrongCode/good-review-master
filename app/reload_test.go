package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/config/store"
)

const watcherTestConfig = `
im:
  api_base: "http://127.0.0.1:6199"
bot:
  proactive_enabled: false
runtime:
  llm_send_count: 3
  llm_timeout_sec: 20
  max_msg_rune: 500
  web_port: 9090
  web_username: "admin"
llm:
  provider: "openai"
  api_base: "https://api.example.com"
  model_name: "test-model"
  temperature: 1.0
  top_p: 0.95
`

const watcherTestSecret = `
llm_api_key: "sk-test"
web_password: "123456"
im_token: "im-token"
`

// TestConfigWatcher只提示不替换快照 验证主配置监听器发现文件变化后不会替换运行时快照：
// 配置快照在启动时固定，运行期改 config.yaml 只打日志提示重启，避免"半新半旧"的不一致状态。
func TestConfigWatcher只提示不替换快照(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	secretPath := filepath.Join(dir, "secret.yaml")
	if err := os.WriteFile(cfgPath, []byte(watcherTestConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte(watcherTestSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	sources := config.Sources{Config: cfgPath, Secret: secretPath}
	initial, err := config.Load(sources)
	if err != nil {
		t.Fatalf("初始配置加载失败：%v", err)
	}
	st := store.NewStore(initial)

	watcher := newConfigWatcher(sources, 20*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = watcher.Run(ctx) }()

	// 等监听循环启动后修改配置（换模型名，文件大小与 mtime 都会变）
	time.Sleep(60 * time.Millisecond)
	changed := strings.Replace(watcherTestConfig, "test-model", "changed-model", 1)
	if err := os.WriteFile(cfgPath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	got := st.Get()
	if got != initial {
		t.Fatalf("主配置快照不应被运行时替换（指针已变）")
	}
	if got.LLMConfig.ModelName != "test-model" {
		t.Fatalf("快照内容不应变化，实际 model_name=%q", got.LLMConfig.ModelName)
	}
}
