package app

import (
	"fmt"
	"testing"

	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/state"
)

// 任务指令送到 super agent 时要带上本条指令之前的最近 20 条群聊（时间升序、短号、
// 附件摘要），且不把本条指令自己混进上文。
func TestRecentGroupChat带前20条群聊上文(t *testing.T) {
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	const ws, group, project = "qq_test_ws", "g1", "proj_a"
	if _, err := st.SaveProject(state.Project{ProjectID: project, Name: "A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup(project, ws, group, nil); err != nil {
		t.Fatal(err)
	}
	scope := st.Scope(ws)
	if err := scope.SaveProfile(state.WorkspaceProfile{Platform: "qq", AccountKind: "official_bot", Account: "a"}); err != nil {
		t.Fatal(err)
	}
	u1 := st.EnsureMemberRef(ws, group, "openid-zhang", "张三")
	u2 := st.EnsureMemberRef(ws, group, "openid-li", "李四")

	for i := 1; i <= 25; i++ {
		userID, content := "openid-zhang", fmt.Sprintf("消息%02d", i)
		if i == 24 {
			userID = "openid-li"
			content = "@张三(openid-zhang) 看一下"
		}
		scope.SaveMessage(conversation.Message{
			GroupID: group, MessageID: fmt.Sprintf("p%d", i), UserID: userID, Content: content, Time: int64(1000 + i),
		})
	}
	img, err := st.UpsertMessageImage(state.MessageImage{
		WorkspaceID: ws, GroupID: group, MessageID: "p25", SenderID: "openid-zhang", SenderName: "张三",
		FileName: "photo.png", TS: 1025,
	})
	if err != nil {
		t.Fatal(err)
	}
	file, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: ws, GroupID: group, MessageID: "p25", SenderID: "openid-zhang", SenderName: "张三",
		FileName: "方案.pdf", TS: 1025,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 当前指令尚未落库（没有行号）时退回取最近 20 条。
	fallback := recentGroupChat(st, project, ws, group, "")
	if len(fallback) != 20 || fallback[0].Content != "消息06" || fallback[19].Content != "消息25" {
		t.Fatalf("退回取最近 20 条不对：len=%d first=%q last=%q", len(fallback), fallback[0].Content, fallback[len(fallback)-1].Content)
	}

	currentRow := scope.SaveMessage(conversation.Message{
		GroupID: group, MessageID: "cmd", UserID: "openid-zhang", Content: "@机器人 #新建任务 整理方案", Time: 2000,
	})
	got := recentGroupChat(st, project, ws, group, state.FormatRef(state.RefMessage, currentRow))
	if len(got) != 20 {
		t.Fatalf("上文条数 = %d，want 20", len(got))
	}
	if got[0].Content != "消息06" || got[19].Content != "消息25" {
		t.Fatalf("上文范围不对：first=%q last=%q", got[0].Content, got[19].Content)
	}
	for i := 1; i < len(got); i++ {
		if got[i].TS < got[i-1].TS {
			t.Fatalf("上文不是时间升序：%d -> %d", got[i-1].TS, got[i].TS)
		}
	}
	if got[18].Sender != "李四" || got[18].SenderRef != u2 {
		t.Fatalf("发送人/短号不对：%+v", got[18])
	}
	if got[18].Content != "@张三(u1) 看一下" {
		t.Fatalf("@ 正文没换成短号：%q", got[18].Content)
	}
	if got[19].SenderRef != u1 || got[19].MsgID == "" {
		t.Fatalf("第 25 条发送人短号/消息短号不对：%+v", got[19])
	}
	if len(got[19].Attachments) != 2 {
		t.Fatalf("附件摘要条数 = %d，want 2：%+v", len(got[19].Attachments), got[19].Attachments)
	}
	if got[19].Attachments[0].Kind != "image" || got[19].Attachments[0].Ref != img.ImageRef() ||
		got[19].Attachments[0].Name != "photo.png" {
		t.Fatalf("图片摘要不对：%+v", got[19].Attachments[0])
	}
	if got[19].Attachments[1].Kind != "file" || got[19].Attachments[1].Ref != state.FormatRef(state.RefFile, file.ID) ||
		got[19].Attachments[1].Name != "方案.pdf" {
		t.Fatalf("文件摘要不对：%+v", got[19].Attachments[1])
	}
}
