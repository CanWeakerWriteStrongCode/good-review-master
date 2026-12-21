package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/onebot"
	"good-review-master/state"
)

func syncTestWorkspace(t *testing.T) (*Manager, *Workspace) {
	t.Helper()
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MaxCacheMsg:  100,
		MaxMsgRune:   500,
		LLMSendCount: 10,
		Database:     testutil.Database(t),
	}
	mgr, err := New(func() *config.Config { return cfg }, system,
		filepath.Join(dir, "prompt_custom.yaml"), testutil.NewFakeLLM(), nil, nil, context.Background())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(mgr.Close)
	ws, err := mgr.ResolveOrCreate("qq", AccountKindOfficialBot, "1906")
	if err != nil || ws == nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	return mgr, ws
}

func syncEvent(messageID, userID, text string, mentions ...string) onebot.Event {
	segments := []onebot.Segment{onebot.TextSegment(text)}
	for _, id := range mentions {
		segments = append(segments, onebot.MentionSegment(id))
	}
	return onebot.Event{
		Type: "message", DetailType: "group", GroupID: "g1",
		UserID: userID, MessageID: messageID,
		Self:    onebot.Self{Platform: "qq", UserID: "bot-openid"},
		Message: segments,
		Time:    100,
	}
}

func TestPrepareBatch批量补名并同步入库(t *testing.T) {
	mgr, ws := syncTestWorkspace(t)
	// 先给 u2 建好名字：批量补名应该从 members 表一次取回。
	scope := mgr.StateStore().Scope(ws.ID)
	if _, err := scope.SaveMemberInfo(state.MemberInfo{
		GroupID: "g1", UserID: "u2", Name: "李四", DisplayName: "李四", Source: "member_info",
	}); err != nil {
		t.Fatal(err)
	}

	events := []conversation.Inbound{
		{WorkspaceID: ws.ID, Event: syncEvent("m1", "u1", "大家好")},
		{WorkspaceID: ws.ID, Event: syncEvent("m2", "u2", "我是李四")},
		{WorkspaceID: ws.ID, Event: syncEvent("m3", "u3", "找个人", "u2")},
	}
	synced := ws.PrepareBatch(context.Background(), events)
	if len(synced) != 3 {
		t.Fatalf("应产出 3 条，实际 %d", len(synced))
	}
	if synced[1].Message.Nickname != "李四" {
		t.Fatalf("u2 昵称 = %q", synced[1].Message.Nickname)
	}
	if !strings.Contains(synced[2].Message.Content, "@李四(u2)") {
		t.Fatalf("mention 应渲染成 @昵称(ID)：%q", synced[2].Message.Content)
	}

	// 同步入库：PrepareBatch 返回后立刻能读到，不需要等待任何队列。
	msgs, err := ws.State.LoadRecent(10)
	if err != nil || len(msgs) != 3 {
		t.Fatalf("LoadRecent = %+v, %v", msgs, err)
	}

	// 机器人身份入库时解析一次，随 Synced 带给下游：
	// 事件带 self 时用它；普通群消息的哨兵用库里学到的 openid 兜底；
	// 两者都换成与聊天记录同一套 members 短号。
	ws.LearnIdentity("self-openid")
	for _, id := range []string{"bot-openid", "self-openid"} {
		if _, err := scope.SaveMemberInfo(state.MemberInfo{
			GroupID: "g1", UserID: id, Name: "小助理", DisplayName: "小助理", Source: "member_info",
		}); err != nil {
			t.Fatal(err)
		}
	}
	wantBot := scope.LookupMemberShortIDs("g1", []string{"bot-openid"})["bot-openid"]
	wantSelf := scope.LookupMemberShortIDs("g1", []string{"self-openid"})["self-openid"]
	if wantBot == "" || wantSelf == "" {
		t.Fatal("测试前置失败：机器人自己的 members 短号没建出来")
	}

	sentinel := syncEvent("m5", "u1", "哨兵消息")
	sentinel.Self.UserID = onebot.SentinelSelfID
	again := ws.PrepareBatch(context.Background(), []conversation.Inbound{
		{WorkspaceID: ws.ID, Event: syncEvent("m4", "u1", "带 self")},
		{WorkspaceID: ws.ID, Event: sentinel},
	})
	if len(again) != 2 {
		t.Fatalf("应产出 2 条，实际 %d", len(again))
	}
	if again[0].BotName != ws.Name() || again[1].BotName != ws.Name() {
		t.Fatalf("BotName 应带上当前昵称：%q / %q，期望 %q", again[0].BotName, again[1].BotName, ws.Name())
	}
	if again[0].BotShortID != wantBot {
		t.Fatalf("带 self 的 BotShortID = %q，期望 %q", again[0].BotShortID, wantBot)
	}
	if again[1].BotShortID != wantSelf {
		t.Fatalf("哨兵事件的 BotShortID = %q，期望库里的 %q", again[1].BotShortID, wantSelf)
	}
}

func TestPrepareBatch去重且全量接入(t *testing.T) {
	_, ws := syncTestWorkspace(t)
	event := syncEvent("m1", "u1", "你好")
	synced := ws.PrepareBatch(context.Background(), []conversation.Inbound{
		{WorkspaceID: ws.ID, Event: event},
		{WorkspaceID: ws.ID, Event: event},
	})
	if len(synced) != 1 {
		t.Fatalf("同一批重复消息应只保留一条，实际 %d", len(synced))
	}

	// 全量接入：没有群白名单，任意新群的推送消息都要照常补名入库。
	other := syncEvent("m2", "u1", "别的群")
	other.GroupID = "g2"
	if got := ws.PrepareBatch(context.Background(), []conversation.Inbound{{WorkspaceID: ws.ID, Event: other}}); len(got) != 1 {
		t.Fatalf("新群消息应照常入库，实际 %+v", got)
	}
	msgs, err := ws.State.LoadRecent(10)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("两个群的消息都应落库，实际 %+v, %v", msgs, err)
	}
}

// Test群文件消息段写入message_files sync 解析 file 消息段落 message_files（只记元数据）。
func Test群文件消息段写入message_files(t *testing.T) {
	_, ws := syncTestWorkspace(t)
	seg := onebot.FileSegment("方案.md", "https://example.com/a")
	seg.Data["size"] = float64(123)
	seg.Data["file_id"] = "pf-1"
	event := syncEvent("m1", "u1", "看看这个")
	event.Message = append(event.Message, seg)
	event.Sender = &onebot.Sender{UserID: "u1", Nickname: "张三"}

	if got := ws.PrepareBatch(context.Background(), []conversation.Inbound{{WorkspaceID: ws.ID, Event: event}}); len(got) != 1 {
		t.Fatalf("带文件的消息应照常入库，实际 %+v", got)
	}
	store := ws.State.Store()
	files, err := store.ListMessageFiles(ws.ID, "g1", "", 10)
	if err != nil || len(files) != 1 {
		t.Fatalf("ListMessageFiles = %+v, %v", files, err)
	}
	f := files[0]
	if f.FileName != "方案.md" || f.SourceURL != "https://example.com/a" ||
		f.Size != 123 || f.SenderID != "u1" || f.SenderName != "张三" ||
		f.MessageID != "m1" || f.PlatformFileID != "pf-1" || f.TS != 100 {
		t.Fatalf("群文件元数据不对：%+v", f)
	}
	if f.Status != state.FileStatusPending || f.LocalPath != "" {
		t.Fatalf("入站后应为 pending 且未落盘：%+v", f)
	}

	// 同一消息重复入站：幂等，不新增行。
	ws.PrepareBatch(context.Background(), []conversation.Inbound{{WorkspaceID: ws.ID, Event: event}})
	if again, _ := store.ListMessageFiles(ws.ID, "g1", "", 10); len(again) != 1 {
		t.Fatalf("重复入站不应新增群文件行：%+v", again)
	}
}

// 群图片消息段写入 message_images：只记元数据，按 asset_index 编号。
func Test群图片消息段写入message_images(t *testing.T) {
	_, ws := syncTestWorkspace(t)
	first := onebot.ImageSegment("https://example.com/a.png")
	first.Data["name"] = "截图1.png"
	first.Data["size"] = float64(321)
	second := onebot.ImageSegment("https://example.com/b.png")
	event := syncEvent("m1", "u1", "看图")
	event.Message = append(event.Message, first, second)
	event.Sender = &onebot.Sender{UserID: "u1", Nickname: "张三"}

	if got := ws.PrepareBatch(context.Background(), []conversation.Inbound{{WorkspaceID: ws.ID, Event: event}}); len(got) != 1 {
		t.Fatalf("带图片的消息应正常入站，实际 %+v", got)
	}
	store := ws.State.Store()
	images, err := store.ListMessageImages(ws.ID, "g1", "", 10)
	if err != nil || len(images) != 2 {
		t.Fatalf("ListMessageImages = %+v, %v", images, err)
	}
	if images[0].AssetIndex != 0 || images[1].AssetIndex != 1 {
		t.Fatalf("asset_index 应为 0/1：%+v", images)
	}
	img := images[0]
	if img.URL != "https://example.com/a.png" || img.FileName != "截图1.png" || img.Size != 321 ||
		img.SenderID != "u1" || img.SenderName != "张三" || img.MessageID != "m1" || img.TS != 100 {
		t.Fatalf("群图片元数据不对：%+v", img)
	}
	if img.Status != state.ImageStatusPending || img.LocalPath != "" {
		t.Fatalf("入站后应为 pending 且未落盘：%+v", img)
	}
	// 重复入站保持幂等。
	ws.PrepareBatch(context.Background(), []conversation.Inbound{{WorkspaceID: ws.ID, Event: event}})
	if again, _ := store.ListMessageImages(ws.ID, "g1", "", 10); len(again) != 2 {
		t.Fatalf("重复入站不应新增群图片行：%+v", again)
	}
}
