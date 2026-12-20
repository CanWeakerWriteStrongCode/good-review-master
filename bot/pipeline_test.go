package bot

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/logutil"
	"good-review-master/onebot"
	"good-review-master/pipeline"
	"good-review-master/workspace"
)

// TestMain 把 cwd 切到临时目录并初始化 logger：workspace.New 启动时会打日志。
func TestMain(m *testing.M) {
	original, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	temp, err := os.MkdirTemp("", "bot-test-")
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

// enableChat 打开某群普通聊天（group_settings.chat_enabled=1）。
// 全量接入后新群默认 0/0 只留档，测试里要走 agent 必须先显式开启。
func enableChat(t *testing.T, mgr *workspace.Manager, workspaceID, groupID string) {
	t.Helper()
	store := mgr.StateStore()
	if store == nil {
		t.Fatal("state.db 未打开")
	}
	if err := store.SetGroupAgentSwitch(workspaceID, groupID, true, false); err != nil {
		t.Fatalf("开启群聊天失败：%v", err)
	}
}

// Test消息走完三段流水线 验证 IM→前置 sync→assets→agent 这条主链路走通。
func Test消息走完三段流水线(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		BotNickname: "小助理",
		// 直接构造的配置不走 SetDefaults，会话开关得手动打开，否则 agent 会静默。
		MaxCacheMsg:  100,
		MaxMsgRune:   500,
		LLMSendCount: 10,
		LLMTimeout:   2 * time.Second,
		LLMConfig:    config.LLMConf{},
	}
	cfg.Database = testutil.Database(t)
	snapshot := func() *config.Config { return cfg }
	fake := testutil.NewFakeLLM()
	mgr, err := workspace.New(snapshot, system, filepath.Join(dir, "prompt_custom.yaml"),
		fake, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	t.Cleanup(mgr.Close)
	enableChat(t, mgr, "qq_official_bot_1906", "g1")

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := NewBot(snapshot, mgr)
	go b.Run(ctx)

	event := onebot.Event{
		ID:          "e1",
		Time:        float64(time.Now().Unix()),
		Type:        "message",
		DetailType:  "group",
		Self:        onebot.Self{Platform: "qq", UserID: "bot-openid"},
		AccountKind: "official_bot",
		MessageID:   "m1",
		GroupID:     "g1",
		UserID:      "u1",
		Message: []onebot.Segment{
			onebot.TextSegment("你好"),
			onebot.MentionSegment("bot-openid"),
		},
		AltMessage: "@小助理 你好",
	}
	accepted, err := b.AcceptEvent(ctx, "1906", event)
	if err != nil || !accepted {
		t.Fatalf("AcceptEvent = %v, %v", accepted, err)
	}

	fake.SetStructuredReply(`{"replies": [{"id": 0, "content": "【测试回复】锐评完毕"}]}`)

	deadline := time.Now().Add(3 * time.Second)
	for len(fake.StructuredCalls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	calls := fake.StructuredCalls()
	if len(calls) == 0 {
		t.Fatal("消息没有走到 agent（FakeLLM 未被调用）")
	}
	gen := calls[0]
	userMsg := gen.Messages[len(gen.Messages)-1].Content
	if !strings.Contains(userMsg, "你好") {
		t.Fatalf("发给模型的群聊记录缺少正文：%s", userMsg)
	}
	if !strings.Contains(gen.Messages[0].Content, "你的昵称是【小助理】") {
		t.Fatalf("system prompt 缺少机器人身份：%s", gen.Messages[0].Content)
	}

	ws, ok := mgr.ByID("qq_official_bot_1906")
	if !ok {
		t.Fatal("工作空间未开通")
	}
	msgs := ws.Cache.GetGroupCache("g1", 100).GetAll()
	found := false
	for _, msg := range msgs {
		if msg.MessageID == "m1" && strings.Contains(msg.Content, "你好") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("入站消息没有进入窗口缓存：%+v", msgs)
	}
}

func Test图片消息在assets生成描述并入库(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "a.png")
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		BotNickname: "小助理",
		// 直接构造的配置不走 SetDefaults：会话开关关着时 assets 会跳过打标签。
		MaxCacheMsg:  100,
		MaxMsgRune:   500,
		LLMSendCount: 10,
		LLMTimeout:   2 * time.Second,
		Assets: config.AssetsConf{
			MessageBudget: 5 * time.Second, TagConcurrency: 1, PromptVersion: "test",
		},
	}
	cfg.LLMConfig.ImageNoteMaxSide = 640
	cfg.LLMConfig.ImageNoteMaxPixels = 400000
	cfg.LLMConfig.ImageNoteTimeoutSec = 2
	cfg.LLMConfig.ImageNoteRetries = 2
	cfg.LLMConfig.ImageLocalDirs = []string{dir}
	cfg.Database = testutil.Database(t)
	snapshot := func() *config.Config { return cfg }
	fake := testutil.NewFakeLLM()
	fake.SetStructuredReply(`{"content":"一张测试图","info_level":"low","has_text":false}`)
	mgr, err := workspace.New(snapshot, system, filepath.Join(dir, "prompt_custom.yaml"),
		fake, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	t.Cleanup(mgr.Close)
	enableChat(t, mgr, "qq_official_bot_1906", "g1")

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := NewBot(snapshot, mgr)
	go b.Run(ctx)

	event := onebot.Event{
		ID: "e1", Time: float64(time.Now().Unix()), Type: "message", DetailType: "group",
		Self: onebot.Self{Platform: "qq", UserID: "bot-openid"}, AccountKind: "official_bot",
		MessageID: "m1", GroupID: "g1", UserID: "u1",
		Message: []onebot.Segment{
			onebot.TextSegment("看看这个"),
			onebot.ImageSegment(imgPath),
			onebot.MentionSegment("bot-openid"),
		},
	}
	accepted, err := b.AcceptEvent(ctx, "1906", event)
	if err != nil || !accepted {
		t.Fatalf("AcceptEvent = %v, %v", accepted, err)
	}

	ws, ok := mgr.ByID("qq_official_bot_1906")
	if !ok {
		t.Fatal("工作空间未开通")
	}
	deadline := time.Now().Add(3 * time.Second)
	var msgs []conversation.Message
	for time.Now().Before(deadline) {
		msgs = ws.Cache.GetGroupCache("g1", 100).GetAll()
		if len(msgs) == 1 && len(msgs[0].ImageNotes) == 1 && msgs[0].ImageNotes[0].Note != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(msgs) != 1 || len(msgs[0].ImageNotes) != 1 || msgs[0].ImageNotes[0].Note != "一张测试图" {
		t.Fatalf("assets 写入的图片描述未进缓存：%+v", msgs)
	}
	if len(msgs[0].ImageIDs) != 1 || msgs[0].ImageIDs[0].SHA == "" {
		t.Fatalf("图片标识缺失：%+v", msgs[0].ImageIDs)
	}

	persisted, err := ws.State.LoadRecent(10)
	if err != nil || len(persisted) != 1 || len(persisted[0].ImageIDs) != 1 {
		t.Fatalf("图片标识未入库：%+v, %v", persisted, err)
	}
	if len(persisted[0].ImageNotes) != 1 || persisted[0].ImageNotes[0].Note != "一张测试图" {
		t.Fatalf("按 id 回填描述失败：%+v", persisted[0].ImageNotes)
	}
}

// Test只记录账号不回复但照常入缓存 验证 record_only_accounts：
// 消息照常走到 agent 进缓存，但大模型一次都不会被调用。
func Test只记录账号不回复但照常入缓存(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		BotNickname:  "小助理",
		MaxCacheMsg:  100,
		MaxMsgRune:   500,
		LLMSendCount: 10,
		LLMTimeout:   2 * time.Second,
	}
	cfg.Database = testutil.Database(t)
	snapshot := func() *config.Config { return cfg }
	fake := testutil.NewFakeLLM()
	mgr, err := workspace.New(snapshot, system, filepath.Join(dir, "prompt_custom.yaml"),
		fake, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	t.Cleanup(mgr.Close)
	enableChat(t, mgr, "qq_official_bot_1906", "g1")
	if err := mgr.StateStore().SetRecordOnly("qq_official_bot_1906", true); err != nil {
		t.Fatalf("设置只记录账号失败：%v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := NewBot(snapshot, mgr)
	go b.Run(ctx)

	event := onebot.Event{
		ID:          "e1",
		Time:        float64(time.Now().Unix()),
		Type:        "message",
		DetailType:  "group",
		Self:        onebot.Self{Platform: "qq", UserID: "bot-openid"},
		AccountKind: "official_bot",
		MessageID:   "m1",
		GroupID:     "g1",
		UserID:      "u1",
		Message: []onebot.Segment{
			onebot.TextSegment("你好"),
			onebot.MentionSegment("bot-openid"),
		},
		AltMessage: "@小助理 你好",
	}
	if accepted, err := b.AcceptEvent(ctx, "1906", event); err != nil || !accepted {
		t.Fatalf("AcceptEvent = %v, %v", accepted, err)
	}

	ws, ok := mgr.ByID("qq_official_bot_1906")
	if !ok {
		t.Fatal("工作空间未开通")
	}
	// 缓存能出现，说明 agent 已经处理过这条消息了；再等一小会儿确认它没继续往下调模型。
	deadline := time.Now().Add(3 * time.Second)
	var msgs []conversation.Message
	for time.Now().Before(deadline) {
		msgs = ws.Cache.GetGroupCache("g1", 100).GetAll()
		if len(msgs) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(msgs) != 1 || msgs[0].MessageID != "m1" {
		t.Fatalf("只记录账号的消息没有进缓存：%+v", msgs)
	}
	time.Sleep(200 * time.Millisecond)
	if calls := fake.Calls(); len(calls) != 0 {
		t.Fatalf("只记录账号不应调用大模型，实际 %d 次", len(calls))
	}
}

// Test指令在聊天工作流入口终止 内部指令是聊天链的第一站，执行完就地终止：
// 不调大模型、不进群聊缓存。走错路径时 #帮助 会先被 gc.Add 再回复，
// 所以“缓存里没有它”就是 command_done 生效的证据。
func Test指令在聊天工作流入口终止(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		BotNickname: "小助理",
		// 开关开着才能证明“没进缓存”是指令终止造成的，而不是被闸门静默了。
		MaxCacheMsg:  100,
		MaxMsgRune:   500,
		LLMSendCount: 10,
		LLMTimeout:   2 * time.Second,
	}
	cfg.Database = testutil.Database(t)
	snapshot := func() *config.Config { return cfg }
	fake := testutil.NewFakeLLM()
	mgr, err := workspace.New(snapshot, system, filepath.Join(dir, "prompt_custom.yaml"),
		fake, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	t.Cleanup(mgr.Close)
	enableChat(t, mgr, "qq_official_bot_1906", "g1")

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := NewBot(snapshot, mgr)
	go b.Run(ctx)

	event := onebot.Event{
		ID:          "e1",
		Time:        float64(time.Now().Unix()),
		Type:        "message",
		DetailType:  "group",
		Self:        onebot.Self{Platform: "qq", UserID: "bot-openid"},
		AccountKind: "official_bot",
		MessageID:   "m1",
		GroupID:     "g1",
		UserID:      "u1",
		Message: []onebot.Segment{
			onebot.TextSegment("#帮助"),
			onebot.MentionSegment("bot-openid"),
		},
		AltMessage: "@小助理 #帮助",
	}
	if accepted, err := b.AcceptEvent(ctx, "1906", event); err != nil || !accepted {
		t.Fatalf("AcceptEvent = %v, %v", accepted, err)
	}

	// 给前置与 command 域足够时间跑完；分流失效的话这会儿已经进缓存了。
	time.Sleep(500 * time.Millisecond)
	ws, ok := mgr.ByID("qq_official_bot_1906")
	if !ok {
		t.Fatal("工作空间未开通")
	}
	// 机器人自己的回复会进缓存（recordSelfReply），但入站的那条指令本体不该进：
	// 它没走 agent，也就没有 gc.Add。
	msgs := ws.Cache.GetGroupCache("g1", 100).GetAll()
	replied := false
	for _, msg := range msgs {
		if msg.MessageID == "m1" {
			t.Fatalf("管理指令本体不应进入群聊缓存：%+v", msg)
		}
		if strings.Contains(msg.Content, "指令帮助") {
			replied = true
		}
	}
	if !replied {
		t.Fatalf("指令没有得到回复，可能根本没执行：%+v", msgs)
	}
	if calls := fake.Calls(); len(calls) != 0 {
		t.Fatalf("管理指令不应调用大模型，实际 %d 次", len(calls))
	}

	// 拓扑要覆盖全部事件：指令工作流并进 chat 之后，四个事件都归 chat 认识。
	// 终点必须是显式声明——不能靠"没连线"推断，那样漏一条线就会变成静默少走一步。
	assertEventsCovered(t, b.orch, WorkflowChat,
		EventCommandPass, EventCommandDone, EventTagged, EventReplied)
	if b.orch.router == nil {
		t.Fatal("应当挂了一个前置")
	}
	if len(b.orch.workflows) != 1 {
		t.Fatalf("指令已并进聊天工作流，应当只有一条工作流，实际 %d 条", len(b.orch.workflows))
	}
	wf := b.orch.workflows[WorkflowChat]
	if wf.entry != pipeline.NodeCommand {
		t.Fatalf("聊天工作流的入口应当是指令域，实际 %q", wf.entry)
	}
	if wf.next[EventCommandPass] != pipeline.NodeAssets {
		t.Fatalf("command_pass 应当接打标签域，实际 %q", wf.next[EventCommandPass])
	}
	if wf.next[EventTagged] != pipeline.NodeAgent {
		t.Fatalf("tagged 应当接生成域，实际 %q", wf.next[EventTagged])
	}
	if !wf.ends[EventCommandDone] {
		t.Fatal("command_done 应当是聊天工作流的终点")
	}
	if !wf.ends[EventReplied] {
		t.Fatal("replied 应当是聊天工作流的终点")
	}
}

// Test同一会话多条消息进同一批 验证 agent 节点按批处理：150ms 攒批窗口内
// 到达的三条 @ 消息只触发一次裁判、一次生成候选列表（三条 id）。
func Test同一会话多条消息进同一批(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		BotNickname:  "小助理",
		MaxCacheMsg:  100,
		MaxMsgRune:   500,
		LLMSendCount: 10,
		LLMTimeout:   2 * time.Second,
		LLMConfig:    config.LLMConf{},
		Pipeline: config.PipelineConf{
			AgentMaxBatch:    4,
			AgentLinger:      150 * time.Millisecond,
			AgentConcurrency: 1,
		},
	}
	cfg.Database = testutil.Database(t)
	snapshot := func() *config.Config { return cfg }
	fake := testutil.NewFakeLLM()
	mgr, err := workspace.New(snapshot, system, filepath.Join(dir, "prompt_custom.yaml"),
		fake, nil, nil, context.Background())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	t.Cleanup(mgr.Close)
	enableChat(t, mgr, "qq_official_bot_1906", "g1")

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := NewBot(snapshot, mgr)
	go b.Run(ctx)

	for i := 1; i <= 3; i++ {
		event := onebot.Event{
			ID:          fmt.Sprintf("e%d", i),
			Time:        float64(time.Now().Unix()),
			Type:        "message",
			DetailType:  "group",
			Self:        onebot.Self{Platform: "qq", UserID: "bot-openid"},
			AccountKind: "official_bot",
			MessageID:   fmt.Sprintf("m%d", i),
			GroupID:     "g1",
			UserID:      "u1",
			Message: []onebot.Segment{
				onebot.TextSegment(fmt.Sprintf("问题%d", i)),
				onebot.MentionSegment("bot-openid"),
			},
			AltMessage: fmt.Sprintf("@小助理 问题%d", i),
		}
		if accepted, err := b.AcceptEvent(ctx, "1906", event); err != nil || !accepted {
			t.Fatalf("AcceptEvent(m%d) = %v, %v", i, accepted, err)
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	for len(fake.StructuredCalls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	judges := fake.JSONCalls()
	if len(judges) != 1 {
		t.Fatalf("三条消息应只触发一次裁判，实际 %d 次", len(judges))
	}
	judgeUser := judges[0].Messages[len(judges[0].Messages)-1].Content
	if got := strings.Count(judgeUser, "message_id="); got != 3 {
		t.Fatalf("裁判候选应为 3 条，实际 %d：%s", got, judgeUser)
	}

	structured := fake.StructuredCalls()
	if len(structured) == 0 {
		t.Fatal("生成没有调用")
	}
	genUser := structured[0].Messages[len(structured[0].Messages)-1].Content
	if strings.Count(genUser, "\nid=") != 3 {
		t.Fatalf("生成候选应列出 3 条 id：%s", genUser)
	}
}
