package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/logutil"
	"good-review-master/onebot"
	"good-review-master/state"
)

// testConfig 给测试配置挂上隔离的 PostgreSQL 测试 schema（调用方未显式指定时）。
func testConfig(t *testing.T, cfg *config.Config) *config.Config {
	t.Helper()
	if cfg == nil {
		cfg = &config.Config{}
	}
	if cfg.Database.DBName == "" {
		cfg.Database = testutil.Database(t)
	}
	return cfg
}

// TestMain 把 cwd 切到临时目录：logutil 默认把日志写到 cwd/log，
// 不隔离就会在仓库里留下 workspace/log/bot.log。
func TestMain(m *testing.M) {
	original, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	temp, err := os.MkdirTemp("", "workspace-test-")
	if err != nil {
		panic(err)
	}
	if err := os.Chdir(temp); err != nil {
		panic(err)
	}
	logutil.SetupLogger()

	code := m.Run()

	logutil.Close()
	_ = os.Chdir(original)
	_ = os.RemoveAll(temp)
	os.Exit(code)
}

func testManager(t *testing.T, cfg *config.Config) *Manager {
	t.Helper()
	dir := t.TempDir()
	cfg = testConfig(t, cfg)
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manager, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(manager.Close)
	return manager
}

func allowedConfig(_ ...string) *config.Config {
	return &config.Config{}
}

// Test数据库连不上时启动失败 锁住 fail-fast：数据库不可用时 New 必须返回错误，
// 不再静默降级为纯内存继续跑。
func Test数据库连不上时启动失败(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Database: config.DatabaseConf{
		Host: "127.0.0.1", Port: 1, User: "nobody", DBName: "nodb", SSLMode: "disable",
	}}
	m, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err == nil {
		if m != nil {
			m.Close()
		}
		t.Fatal("数据库连不上时 New 应返回错误中止启动")
	}
}

func TestWorkspaceID(t *testing.T) {
	cases := []struct {
		platform, kind, account, want string
		wantErr                       bool
	}{
		{"qq", AccountKindOfficialBot, "1906xxxx", "qq_official_bot_1906xxxx", false},
		{"qq", AccountKindPersonalAccount, "1906xxxx", "qq_personal_account_1906xxxx", false},
		{"zulip.my-instance", AccountKindApp, "abc", "zulip_my-instance_app_abc", false},
		{"qq_official", AccountKindOfficialBot, "1", "", true}, // 下划线不符合 OB12 平台名
		{"qq", "unknown", "1", "", true},                       // 账号类型必须是枚举值
		{"qq", AccountKindOfficialBot, "bad/account", "", true},
		{"qq", AccountKindOfficialBot, "", "", true},
	}
	for _, tc := range cases {
		got, err := WorkspaceID(tc.platform, tc.kind, tc.account)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("WorkspaceID(%q,%q,%q) 应失败，得到 %q", tc.platform, tc.kind, tc.account, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("WorkspaceID(%q,%q,%q) = %q, %v; want %q",
				tc.platform, tc.kind, tc.account, got, err, tc.want)
		}
	}
}

func TestResolveOrCreate全量自动开通(t *testing.T) {
	m := testManager(t, allowedConfig("qq_official_bot_1906xxxx"))

	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "1906xxxx")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}
	if ws.ID != "qq_official_bot_1906xxxx" || ws.Platform != "qq" ||
		ws.AccountKind != AccountKindOfficialBot || ws.Account != "1906xxxx" {
		t.Fatalf("workspace = %+v", ws)
	}
	if ws.State == nil {
		t.Fatal("工作空间应挂上 state.db 的 Scope")
	}

	again, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "1906xxxx")
	if err != nil || again != ws {
		t.Fatalf("同一账号应复用同一个工作空间")
	}

	// 全量接入：不在任何名单里的新账号也会自动登记工作空间（不再有账号白名单）。
	opened, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "9999")
	if err != nil || opened == nil {
		t.Fatalf("新账号应自动开通，得到 %v, %v", opened, err)
	}
	if opened.ID != "qq_official_bot_9999" {
		t.Fatalf("自动开通的工作空间 ID = %q", opened.ID)
	}
}

func TestResolveOrCreate缺少类型时匹配已有档案(t *testing.T) {
	m := testManager(t, allowedConfig("qq_official_bot_1906"))

	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "1906")
	if err != nil || ws == nil {
		t.Fatalf("首次开通失败：%v, %v", ws, err)
	}
	// 旧桥接不带 account_kind：按 (platform, account) 找到已有档案，沿用原类型。
	got, err := m.ResolveOrCreate("qq", "", "1906")
	if err != nil || got != ws {
		t.Fatalf("缺少类型时应复用已有工作空间，得到 %v, %v", got, err)
	}
	// 新账号没有类型：不猜，直接拒绝。
	if _, err := m.ResolveOrCreate("qq", "", "9999"); !errors.Is(err, ErrAccountKindRequired) {
		t.Fatalf("新账号缺类型应返回 ErrAccountKindRequired，得到 %v", err)
	}
}

func TestResolveOrCreate同账号不同类型分开(t *testing.T) {
	m := testManager(t, allowedConfig("qq_official_bot_1", "qq_personal_account_1"))

	official, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "1")
	if err != nil || official == nil {
		t.Fatalf("official 开通失败：%v, %v", official, err)
	}
	personal, err := m.ResolveOrCreate("qq", AccountKindPersonalAccount, "1")
	if err != nil || personal == nil {
		t.Fatalf("personal 开通失败：%v, %v", personal, err)
	}
	if official == personal || official.ID == personal.ID {
		t.Fatalf("同一平台同一账号的不同类型必须是两个工作空间：%q vs %q", official.ID, personal.ID)
	}
	// 两个候选同时存在时，旧事件缺类型无法判断归属，必须拒绝而不是猜。
	if _, err := m.ResolveOrCreate("qq", "", "1"); !errors.Is(err, ErrAccountKindRequired) {
		t.Fatalf("存在多个类型时应拒绝缺类型事件，得到 %v", err)
	}
}

// Test档案里的工作空间无需名单 锁住 D4：名单只控制新建，
// 重启后已有工作空间从 state.db 恢复，删掉名单不会让它停止工作。
func Test档案里的工作空间无需名单(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dbCfg := testutil.Database(t)
	newManager := func(cfg *config.Config) *Manager {
		cfg.Database = dbCfg
		m, err := New(func() *config.Config { return cfg }, system,
			filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		return m
	}

	first := newManager(allowedConfig("qq_official_bot_existing"))
	if ws, err := first.ResolveOrCreate("qq", AccountKindOfficialBot, "existing"); err != nil || ws == nil {
		t.Fatalf("首次开通失败：%v, %v", ws, err)
	}
	first.Close()

	// 重启时名单为空：工作空间已在档案里，仍应被加载
	restarted := newManager(allowedConfig())
	t.Cleanup(restarted.Close)
	if _, ok := restarted.ByID("qq_official_bot_existing"); !ok {
		t.Fatalf("档案里的工作空间应被恢复，实际 %+v", restarted.List())
	}
}

func Test启动恢复时跳过不完整档案(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	firstCfg := testConfig(t, &config.Config{})
	first, err := New(func() *config.Config { return firstCfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	// 只有 platform、没有 account：无法重建工作空间，应跳过而不是报错退出
	if err := first.stateStore.Scope("qq_official_bot_bad").SaveProfile(state.WorkspaceProfile{Platform: "qq"}); err != nil {
		t.Fatal(err)
	}
	if err := first.stateStore.Scope("not-a-workspace!").SaveProfile(state.WorkspaceProfile{Platform: "qq"}); err != nil {
		t.Fatal(err)
	}
	first.Close()

	m, err := New(func() *config.Config { return firstCfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("不完整档案不该让启动失败：%v", err)
	}
	t.Cleanup(m.Close)
	if len(m.List()) != 0 {
		t.Fatalf("不完整档案应被跳过，实际 %+v", m.List())
	}
}

func Test并发开通只创建一次(t *testing.T) {
	m := testManager(t, allowedConfig("qq_official_bot_1"))

	var wg sync.WaitGroup
	results := make([]*Workspace, 16)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "1")
			if err != nil {
				t.Errorf("ResolveOrCreate: %v", err)
			}
			results[i] = ws
		}(i)
	}
	wg.Wait()
	for i := 1; i < len(results); i++ {
		if results[i] != results[0] {
			t.Fatalf("并发开通应只创建一个实例")
		}
	}
}

func Test缓存隔离而提示词共享(t *testing.T) {
	m := testManager(t, allowedConfig("qq_official_bot_a", "qq_official_bot_b"))
	wsA, _ := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	wsB, _ := m.ResolveOrCreate("qq", AccountKindOfficialBot, "b")

	wsA.Cache.GetGroupCache("g1", 8).Add(conversation.Message{MessageID: "1", Content: "a", Time: 1})
	wsB.Cache.GetGroupCache("g1", 8).Add(conversation.Message{MessageID: "1", Content: "b", Time: 1})
	if wsA.Cache.GetGroupCache("g1", 8).GetAll()[0].Content != "a" {
		t.Fatal("账号 A 的缓存被账号 B 污染")
	}

	// 提示词只有一份：任何账号的增删都写根目录的 prompt_custom.yaml。
	if wsA.Prompt != wsB.Prompt {
		t.Fatal("所有工作空间应共享同一个提示词配置")
	}
	if err := wsA.Prompt.AddCommand("chat_review", "共享指令", "提示词", nil); err != nil {
		t.Fatalf("AddCommand() error = %v", err)
	}
	wsB.Prompt.Reload()
	if len(wsB.Prompt.Snapshot().CmdConfigs["chat_review"]) != 1 {
		t.Fatal("账号 B 应看到共享提示词里新增的指令")
	}
}

func TestManager识别昵称唯一性(t *testing.T) {
	m := testManager(t, allowedConfig("qq_official_bot_a", "qq_official_bot_b"))
	wsA, _ := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	wsB, _ := m.ResolveOrCreate("qq", AccountKindOfficialBot, "b")

	wsA.setName("同名")
	wsB.setName("同名")
	if m.NicknameUnique("同名") {
		t.Fatal("两个账号同名时不能用昵称做归属兜底")
	}
	wsB.setName("另一个")
	if !m.NicknameUnique("另一个") {
		t.Fatal("昵称唯一时应允许兜底")
	}
	if m.NicknameUnique("") {
		t.Fatal("空昵称不能做兜底")
	}
}

func TestDefault只在单工作空间时返回(t *testing.T) {
	m := testManager(t, allowedConfig("qq_official_bot_a", "qq_official_bot_b"))
	if m.Default() != nil {
		t.Fatal("没有工作空间时 Default 应为 nil")
	}
	wsA, _ := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if m.Default() != wsA {
		t.Fatal("只有一个工作空间时应返回它")
	}
	m.ResolveOrCreate("qq", AccountKindOfficialBot, "b")
	if m.Default() != nil {
		t.Fatal("多个工作空间时不能猜默认账号")
	}
}

// Test多账号共用一个档案库 锁住"单库 + workspace_id"的语义：
// 库文件在工作目录而不是每个工作空间一个库；两个账号写同一个群、同一个 message_id
// 互不覆盖，重启后各自恢复自己的内容。
func Test多账号共用一个档案库(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dbCfg := testutil.Database(t)
	cfg := &config.Config{
		MaxCacheMsg: 10,
		Database:    dbCfg,
	}

	m, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	wsA, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || wsA == nil {
		t.Fatalf("ResolveOrCreate(a) = %v, %v", wsA, err)
	}
	wsB, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "b")
	if err != nil || wsB == nil {
		t.Fatalf("ResolveOrCreate(b) = %v, %v", wsB, err)
	}

	if _, err := os.Stat(filepath.Join(dir, "workspaces")); !os.IsNotExist(err) {
		t.Fatalf("不应再创建工作空间目录：%v", err)
	}

	wsA.State.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "from-a", Time: 1})
	wsB.State.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "from-b", Time: 2})
	m.Close()

	// 名单为空：只可能从档案恢复，不能再靠"目录存在"兜底。
	cfg = &config.Config{MaxCacheMsg: 10, Database: dbCfg}
	m2, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("重启 New() error = %v", err)
	}
	defer m2.Close()

	for id, want := range map[string]string{"qq_official_bot_a": "from-a", "qq_official_bot_b": "from-b"} {
		ws, ok := m2.ByID(id)
		if !ok || ws == nil {
			t.Fatalf("%s 重启后应被扫描加载", id)
		}
		msgs, err := ws.State.LoadRecent(10)
		if err != nil || len(msgs) != 1 || msgs[0].Content != want {
			t.Fatalf("%s 恢复的消息 = %+v, %v; want %q", id, msgs, err, want)
		}
	}
}

// Test群档案与成员随消息入库 EnsureGroup/ObserveMember 的写入要跨重启保留：
// 面板靠它们展示群名与“已收录成员数”。
func Test群档案与成员随消息入库(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg: 10,
	}
	cfg = testConfig(t, cfg)
	newManager := func() *Manager {
		m, err := New(func() *config.Config { return cfg }, system,
			filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		return m
	}

	m := newManager()
	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}
	ws.EnsureGroup("g1")
	ws.ObserveMember("g1", "u1")
	ws.ObserveMember("g1", "u1") // 同一个人重复出现不能重复计数
	if got := ws.MemberCount("g1"); got != 1 {
		t.Fatalf("MemberCount = %d, want 1", got)
	}
	m.Close()

	m2 := newManager()
	defer m2.Close()
	if got := m2.MemberCount("qq_official_bot_a", "g1"); got != 1 {
		t.Fatalf("重启后已收录成员数 = %d, want 1", got)
	}
	if got := m2.GroupName("qq_official_bot_a", "g1"); got != "" {
		t.Fatalf("没有群名时应为空串，得到 %q", got)
	}
	ws2, ok := m2.ByID("qq_official_bot_a")
	if !ok || ws2 == nil {
		t.Fatal("工作空间应从档案恢复")
	}
	groups, err := ws2.State.LoadGroups()
	if err != nil || groups["g1"] != "" {
		t.Fatalf("群档案应从库里恢复：%+v, %v", groups, err)
	}
}

// TestWorkspace入站时核对昵称改名 昵称可能在平台侧被改：加载沿用 state.db 的旧名，
// 收到第一条入站消息时按 self_id / group_id 精确定位账号核对一次，变了就同时更新内存与 meta。
func TestWorkspace入站时核对昵称改名(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbCfg := testutil.Database(t)
	store, err := state.Open(dbCfg)
	if err != nil {
		t.Fatalf("打开 state.db：%v", err)
	}
	scope := store.Scope("qq_official_bot_100")
	if err := scope.SaveProfile(state.WorkspaceProfile{
		Platform: "qq", AccountKind: "official_bot", Account: "100", Name: "旧名",
	}); err != nil {
		t.Fatal(err)
	}
	// 机器人自己在两个群里的成员行：g1 没设群名片（显示名等于账号名），
	// g2 设了独立名片——改名时前者要跟着改，后者不能被覆盖。
	scope.SaveSelfUserID("openid-100")
	scope.SaveMember("g1", "openid-100", "旧名", "旧名")
	scope.SaveMember("g2", "openid-100", "旧名", "专属名片")
	store.Close()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Action string         `json:"action"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Action != "get_self_info" {
			t.Errorf("action = %q", body.Action)
		}
		// 多账号共用一个实现端时，必须靠这两个参数定位是哪个机器人
		if body.Params["group_id"] != "g1" || body.Params["self_id"] != "openid-100" {
			t.Errorf("应带上定位账号的参数，实际 %+v", body.Params)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "retcode": 0,
			"data": map[string]any{"user_id": "openid-100", "user_name": "新名"},
		})
	}))
	defer server.Close()

	obClient := onebot.NewClient(server.URL, nil, "").For("qq_official_bot_100")
	mCfg := &config.Config{Database: dbCfg}
	m, err := New(func() *config.Config { return mCfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, obClient, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer m.Close()

	list := m.List()
	if len(list) != 1 {
		t.Fatalf("应恢复 1 个工作空间，实际 %d", len(list))
	}
	ws := list[0]
	// 启动只读缓存，不查网络：有缓存名时保持旧名
	if got := ws.Name(); got != "旧名" {
		t.Fatalf("启动应沿用缓存昵称，实际 %q", got)
	}

	ws.SyncSelfName("openid-100", "g1")
	deadline := time.Now().Add(3 * time.Second)
	for ws.Name() != "新名" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := ws.Name(); got != "新名" {
		t.Fatalf("内存昵称应更新为新名，实际 %q", got)
	}
	if profile, ok, err := ws.State.LoadProfile(); err != nil || !ok || profile.Name != "新名" {
		t.Fatalf("画像里的名字应更新为新名，实际 %+v, %v, %v", profile, ok, err)
	}

	// members 表也要跟着改：g1 跟随账号名，g2 的独立群名片保留
	deadline = time.Now().Add(3 * time.Second)
	for ws.DisplayNameFor("g1")("openid-100") != "新名" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := ws.DisplayNameFor("g1")("openid-100"); got != "新名" {
		t.Fatalf("g1 内存成员名应更新为新名，实际 %q", got)
	}
	members, err := ws.State.LoadMembers()
	if err != nil {
		t.Fatalf("读取成员表：%v", err)
	}
	if got := members["g1"]["openid-100"]; got != "新名" {
		t.Fatalf("g1 members 行应更新为新名，实际 %q", got)
	}
	if got := members["g2"]["openid-100"]; got != "专属名片" {
		t.Fatalf("g2 独立群名片不应被覆盖，实际 %q", got)
	}

	// 节流：短时间内再来消息不会再打实现端
	ws.SyncSelfName("openid-100", "g1")
	time.Sleep(100 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("同一节流窗口内只应核对一次，实际请求 %d 次", got)
	}
}

// TestWorkspace成员名先写members再镜像meta 名字的落点顺序：
// 群友/机器人的名字先落到成员目录（members），机器人自己那一行变了才镜像到 meta；
// 群友改名只留在 members，不能动工作空间展示名。
func TestWorkspace成员名先写members再镜像meta(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbCfg := testutil.Database(t)
	store, err := state.Open(dbCfg)
	if err != nil {
		t.Fatalf("打开 state.db：%v", err)
	}
	scope := store.Scope("qq_official_bot_100")
	if err := scope.SaveProfile(state.WorkspaceProfile{
		Platform: "qq", AccountKind: "official_bot", Account: "100", Name: "旧名",
	}); err != nil {
		t.Fatal(err)
	}
	scope.SaveSelfUserID("openid-100")
	store.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string         `json:"action"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		userID, _ := body.Params["user_id"].(string)
		name := "张三"
		if userID == "openid-100" {
			name = "群里的机器人名"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "retcode": 0,
			"data": map[string]any{"user_id": userID, "user_name": name, "user_displayname": name},
		})
	}))
	defer server.Close()

	obClient := onebot.NewClient(server.URL, nil, "").For("qq_official_bot_100")
	mCfg := &config.Config{Database: dbCfg}
	m, err := New(func() *config.Config { return mCfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, obClient, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer m.Close()
	ws := m.List()[0]

	// 群友：只更新 members，工作空间展示名保持不动
	ws.DisplayNameFor("g1")("u1") // 未命中会异步查成员信息
	deadline := time.Now().Add(3 * time.Second)
	for ws.DisplayNameFor("g1")("u1") != "张三" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := ws.DisplayNameFor("g1")("u1"); got != "张三" {
		t.Fatalf("群友名字应写入 members，实际 %q", got)
	}
	if got := ws.Name(); got != "旧名" {
		t.Fatalf("群友改名不应影响 meta.name，实际 %q", got)
	}

	// 机器人自己：members 先更新，随后镜像到 meta
	ws.DisplayNameFor("g1")("openid-100")
	deadline = time.Now().Add(3 * time.Second)
	for ws.Name() != "群里的机器人名" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := ws.Name(); got != "群里的机器人名" {
		t.Fatalf("机器人成员名变化应镜像到 meta.name，实际 %q", got)
	}
	if got := ws.DisplayNameFor("g1")("openid-100"); got != "群里的机器人名" {
		t.Fatalf("机器人成员名应先写入 members，实际 %q", got)
	}
	members, err := ws.State.LoadMembers()
	if err != nil {
		t.Fatalf("读取成员表：%v", err)
	}
	if got := members["g1"]["openid-100"]; got != "群里的机器人名" {
		t.Fatalf("members 行应为新名，实际 %q", got)
	}
	if profile, ok, err := ws.State.LoadProfile(); err != nil || !ok || profile.Name != "群里的机器人名" {
		t.Fatalf("画像里的名字应为新名，实际 %+v, %v, %v", profile, ok, err)
	}
}

// TestLearnMemberName消息自带名字 桥接透传 sender 昵称时不需要等 get_group_member_info：
// 目录立即生效，并落 members 表供重启后继续使用。
func TestLearnMemberName消息自带名字(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg: 10,
	}
	cfg = testConfig(t, cfg)
	newManager := func() *Manager {
		m, err := New(func() *config.Config { return cfg }, system,
			filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		return m
	}

	m := newManager()
	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}
	ws.LearnMemberName("g1", "u1", "小张")
	if got := ws.DisplayNameFor("g1")("u1"); got != "小张" {
		t.Fatalf("消息自带的名字应立即生效，实际 %q", got)
	}
	// 同名重复学习是幂等的，不能把名字打回空。
	ws.LearnMemberName("g1", "u1", "小张")
	if got := ws.DisplayNameFor("g1")("u1"); got != "小张" {
		t.Fatalf("重复学习后名字不应变化，实际 %q", got)
	}
	m.Close()

	m2 := newManager()
	defer m2.Close()
	ws2, ok := m2.ByID("qq_official_bot_a")
	if !ok || ws2 == nil {
		t.Fatal("工作空间应从档案恢复")
	}
	if got := ws2.DisplayNameFor("g1")("u1"); got != "小张" {
		t.Fatalf("重启后应按 members 表恢复名字，实际 %q", got)
	}
}

// TestResolveNames内存优先查库兜底 入站缺名时按群批量查 members 表：
// 内存里有的直接用；内存缺的从库里补并回填目录；内存里较新的名字不被库里旧名覆盖。
func TestResolveNames内存优先查库兜底(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg: 10,
	}
	cfg = testConfig(t, cfg)
	m, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer m.Close()
	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}

	// 只写库、不写内存目录：模拟库里已有名字而内存缺（例如目录恢复失败）。
	ws.State.SaveMember("g1", "u1", "账号名", "群名片")
	if got := ws.MemberName("g1", "u1"); got != "" {
		t.Fatalf("内存目录此时应为空，实际 %q", got)
	}

	got := ws.ResolveNames("g1", []string{"u1", "u2", "u1", ""})
	if got["u1"] != "群名片" {
		t.Fatalf("应从库里补回群名片，实际 %q", got["u1"])
	}
	if len(got) != 1 {
		t.Fatalf("只应返回查到名字的成员，实际 %v", got)
	}
	if ws.MemberName("g1", "u1") != "群名片" {
		t.Fatal("查到名字后应回填内存目录")
	}

	// 内存里更新过的名字优先：库里仍是旧账号名。
	if !ws.LearnMemberName("g1", "u1", "新名") {
		t.Fatal("新名字应写入目录")
	}
	if got := ws.ResolveNames("g1", []string{"u1"})["u1"]; got != "新名" {
		t.Fatalf("内存中的新名应优先于库里的旧名，实际 %q", got)
	}
}

// Test重启恢复历史消息昵称 messages 表不存 nickname：重启后按 members 表补回，
// 拼给模型的聊天记录里才能看出谁说的。
func Test重启恢复历史消息昵称(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg: 10,
	}
	cfg = testConfig(t, cfg)
	newManager := func() *Manager {
		m, err := New(func() *config.Config { return cfg }, system,
			filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		return m
	}

	m := newManager()
	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}
	ws.State.SaveMember("g1", "u1", "小张", "")
	ws.State.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "你好", Time: 1})
	m.Close()

	m2 := newManager()
	defer m2.Close()
	ws2, ok := m2.ByID("qq_official_bot_a")
	if !ok || ws2 == nil {
		t.Fatal("工作空间应从档案恢复")
	}
	msgs := ws2.Cache.GetGroupCache("g1", cfg.MaxCacheMsg).GetAll()
	if len(msgs) != 1 {
		t.Fatalf("应恢复 1 条消息，实际 %d", len(msgs))
	}
	if msgs[0].Nickname != "小张" {
		t.Fatalf("历史消息应按 members 表补回昵称，实际 %q", msgs[0].Nickname)
	}
}

// Test历史消息里的占位在学到名字后回填 入站时被 @ 的人还没名字，正文只能写成
// @用户(openid)；名字随后从 sender 透传或 get_group_member_info 学到，
// 这里验证它会被异步换回正文，并且不再留在待办里。
func Test历史消息里的占位在学到名字后回填(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg: 10,
	}
	cfg = testConfig(t, cfg)
	m, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer m.Close()
	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}

	const (
		fish = "DBF09B44D411F63340CE2924D744BA86"
		rice = "ADA3988201B97492C659ADDAB0EAF113"
	)
	event := onebot.Event{
		MessageID: "m1", GroupID: "g1", UserID: "u1", Time: 100,
		Message: []onebot.Segment{
			{Type: onebot.SegmentMention, Data: map[string]any{"user_id": fish}},
			{Type: onebot.SegmentMention, Data: map[string]any{"user_id": rice}},
			{Type: onebot.SegmentText, Data: map[string]any{"text": " 你好啊"}},
		},
	}
	synced := ws.PrepareBatch(context.Background(), []conversation.Inbound{{Event: event}})
	if len(synced) != 1 {
		t.Fatalf("应落库 1 条消息，实际 %d", len(synced))
	}
	placeholder := "@用户(" + fish + ")" + "@用户(" + rice + ") 你好啊"
	if got := synced[0].Message.Content; got != placeholder {
		t.Fatalf("没名字时应落占位，实际 %q", got)
	}
	if got := synced[0].Message.Mentions; len(got) != 2 || got[0] != fish || got[1] != rice {
		t.Fatalf("消息上应按出现顺序带 @ 名单，实际 %v", got)
	}
	if rows, err := ws.State.PendingMentionRows("g1", 10); err != nil || len(rows) != 1 {
		t.Fatalf("应留下 1 条待办，实际 %+v, %v", rows, err)
	}

	// 只认识第一个人：换上他，但另一个还是占位，这条不能出列。
	ws.LearnMemberName("g1", fish, "谁是大肥鱼")
	waitMessageContent(t, ws, "m1", "@谁是大肥鱼("+fish+")@用户("+rice+") 你好啊")
	if rows, err := ws.State.PendingMentionRows("g1", 10); err != nil || len(rows) != 1 {
		t.Fatalf("第二个人的名字还不知道，应继续留在待办：%+v, %v", rows, err)
	}

	// 第二个名字到了才出列。
	ws.LearnMemberName("g1", rice, "给你家白饭倒可乐的大肥鱼")
	waitMessageContent(t, ws, "m1",
		"@谁是大肥鱼("+fish+")@给你家白饭倒可乐的大肥鱼("+rice+") 你好啊")
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows, err := ws.State.PendingMentionRows("g1", 10)
		if err != nil {
			t.Fatalf("读待办：%v", err)
		}
		if len(rows) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("两个人的名字都学到了，这条不该再是待办：%+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitMessageContent 等异步回填把某条消息的正文改成 want。
func waitMessageContent(t *testing.T, ws *Workspace, messageID, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		msgs, err := ws.State.LoadRecent(10)
		if err != nil {
			t.Fatalf("读取消息：%v", err)
		}
		for _, msg := range msgs {
			if msg.MessageID == messageID && msg.Content == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("正文没有变成 %q", want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitSenderID 等异步回填把某条消息的发送者改成 want。
func waitSenderID(t *testing.T, ws *Workspace, groupID, messageID, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		msgs, _, err := ws.State.Messages(groupID, 10)
		if err != nil {
			t.Fatalf("读取消息：%v", err)
		}
		for _, msg := range msgs {
			if msg.MessageID == messageID && msg.UserID == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s 的发送者没有补成 %q", messageID, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestLearnIdentity回填机器人消息 机器人回复出站时拿不到身份，user_id 只能存空串；
// 学到真实 openid 的那一刻要把账号下所有群的历史都补上，占位值则不能补、也不能覆盖真值。
func TestLearnIdentity回填机器人消息(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg: 10,
	}
	cfg = testConfig(t, cfg)
	m, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer m.Close()
	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}

	ws.State.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "群友说的", Time: 100})
	ws.State.SaveMessage(conversation.Message{MessageID: "bot-1", GroupID: "g1", Content: "机器人说的", Time: 200})
	ws.State.SaveMessage(conversation.Message{MessageID: "bot-2", GroupID: "g2", Content: "别的群也是它说的", Time: 300})

	// 占位值不是身份：既不能回填，也不能把真值冲掉。
	ws.LearnIdentity(onebot.SentinelSelfID)
	time.Sleep(100 * time.Millisecond)
	if msgs, _, _ := ws.State.Messages("g1", 10); len(msgs) == 2 && msgs[0].UserID != "" {
		t.Fatalf("哨兵不该被写进消息：%+v", msgs[0])
	}

	// 学到真实 openid：一次把账号下两个群的都补上，别人的不动。
	ws.LearnIdentity("openid-self")
	waitSenderID(t, ws, "g1", "bot-1", "openid-self")
	waitSenderID(t, ws, "g2", "bot-2", "openid-self")
	if msgs, _, err := ws.State.Messages("g1", 10); err != nil || msgs[1].UserID != "u1" {
		t.Fatalf("群友的发送者不该被改：%+v, %v", msgs, err)
	}

	// 之后再来一个占位值，已学到的真值不能被覆盖。
	ws.LearnIdentity(onebot.SentinelSelfID)
	if got, _ := ws.State.LoadSelfUserID(); got != "openid-self" {
		t.Fatalf("占位值不该覆盖已学到的 openid，实际 %q", got)
	}
}

// 重置要把学到的身份一起忘掉：ResetData 只清了库，内存里留着的话，
// LearnIdentity 会把同一个 openid 判成“没变化”，不再写库，重置后的档案就
// 永远补不回身份，面板与历史消息都会当成没学到过。
func TestResetAll忘记已学到的身份(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg: 10,
	}
	cfg = testConfig(t, cfg)
	m, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), nil, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer m.Close()
	ws, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate = %v, %v", ws, err)
	}

	ws.LearnIdentity("openid-self")
	if got, _ := ws.State.LoadSelfUserID(); got != "openid-self" {
		t.Fatalf("学到的身份应落库，实际 %q", got)
	}

	m.ResetAll()
	if got, _ := ws.State.LoadSelfUserID(); got != "" {
		t.Fatalf("重置后库里不该还有身份，实际 %q", got)
	}

	// 再学到同一个值：内存已经忘了，所以会重新写库，顺带把重置后攒下的空行补上。
	ws.State.SaveMessage(conversation.Message{MessageID: "bot-9", GroupID: "g1", Content: "重置后它说的", Time: 500})
	ws.LearnIdentity("openid-self")
	waitSenderID(t, ws, "g1", "bot-9", "openid-self")
	if got, _ := ws.State.LoadSelfUserID(); got != "openid-self" {
		t.Fatalf("重置后重新学到的身份应再次落库，实际 %q", got)
	}
}

// Test机器人与同群第二机器人守卫 peer 集合按同平台其他账号的 self openid 组成；
// 同平台同一 group_id 出现第二个机器人时 GroupHasPeerBot 为真（禁用昵称兜底）。
func Test机器人与同群第二机器人守卫(t *testing.T) {
	m := testManager(t, allowedConfig())
	wsA, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "a")
	if err != nil || wsA == nil {
		t.Fatalf("ResolveOrCreate(a): %v, %v", wsA, err)
	}
	wsB, err := m.ResolveOrCreate("qq", AccountKindOfficialBot, "b")
	if err != nil || wsB == nil {
		t.Fatalf("ResolveOrCreate(b): %v, %v", wsB, err)
	}
	wsA.LearnIdentity("bot-a-openid")
	wsB.LearnIdentity("bot-b-openid")

	peers := wsA.Snapshot()().PeerRobots
	if len(peers) != 1 || peers[0] != "bot-b-openid" {
		t.Fatalf("账号 A 的 peer 集合 = %v，期望只有账号 B 的 openid", peers)
	}
	if peersB := wsB.Snapshot()().PeerRobots; len(peersB) != 1 || peersB[0] != "bot-a-openid" {
		t.Fatalf("账号 B 的 peer 集合 = %v", peersB)
	}

	wsA.EnsureGroup("g1")
	if m.GroupHasPeerBot(wsA.ID, "g1") {
		t.Fatal("只有账号 A 见过 g1 时不应判为同群第二机器人")
	}
	wsB.EnsureGroup("g1")
	if !m.GroupHasPeerBot(wsA.ID, "g1") || !m.GroupHasPeerBot(wsB.ID, "g1") {
		t.Fatal("两个账号都见过 g1 时应禁用昵称兜底")
	}
	if m.GroupHasPeerBot(wsA.ID, "g2") {
		t.Fatal("没有 peer 的群不应误判")
	}
}
