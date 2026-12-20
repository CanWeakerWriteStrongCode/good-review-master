package state

import (
	"strings"
	"testing"

	"good-review-master/conversation"
)

func TestParseRef与HasRefPrefix(t *testing.T) {
	cases := []struct {
		raw, prefix string
		wantID      int64
		wantOK      bool
	}{
		{"t12", "t", 12, true},
		{"T12", "t", 12, true},
		{"12", "t", 12, true},
		{"t_abc", "t", 0, false},
		{"m1024", "m", 1024, true},
		{"u45", "u", 45, true},
		{"g3", "g", 3, true},
		{"0", "t", 0, false},
		{"", "t", 0, false},
		{"t", "t", 0, false},
	}
	for _, tc := range cases {
		id, ok := ParseRef(tc.raw, tc.prefix)
		if ok != tc.wantOK || id != tc.wantID {
			t.Fatalf("ParseRef(%q, %q) = (%d, %v), want (%d, %v)", tc.raw, tc.prefix, id, ok, tc.wantID, tc.wantOK)
		}
	}
	if !HasRefPrefix("m1024", "m") || HasRefPrefix("12345", "m") || HasRefPrefix("t_xxx", "t") {
		t.Fatal("HasRefPrefix 只认显式字母前缀")
	}
	if got := FormatRef(RefTask, 7); got != "t7" {
		t.Fatalf("FormatRef = %q", got)
	}
	if FormatRef(RefTask, 0) != "" {
		t.Fatal("id<=0 应返回空串")
	}
}

func Test短号反查与跨群拒绝(t *testing.T) {
	st, _ := openTemp(t)
	ws := "qq_official_bot_a"
	scope := st.Scope(ws)
	if _, err := st.SaveProject(Project{ProjectID: "proj_a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	if err := scope.SaveProfile(WorkspaceProfile{Platform: "qq", AccountKind: "official_bot", Account: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_a", ws, "g1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_a", ws, "g2", nil); err != nil {
		t.Fatal(err)
	}

	// 群短号：没有消息行时 EnsureGroupRow 也会补建。
	g1Ref := st.GroupRef(ws, "g1")
	g2Ref := st.GroupRef(ws, "g2")
	if !strings.HasPrefix(g1Ref, "g") || g1Ref == g2Ref {
		t.Fatalf("群短号不对：%q / %q", g1Ref, g2Ref)
	}
	gotWS, gid, ok, err := st.GroupByRef(g1Ref)
	if err != nil || !ok || gotWS != ws || gid != "g1" {
		t.Fatalf("GroupByRef = %q %q %v %v", gotWS, gid, ok, err)
	}
	if _, _, ok, _ := st.GroupByRef("g999999"); ok {
		t.Fatal("不存在的群短号不应解析成功")
	}

	// 成员短号：u<members.id>，按群隔离，别群短号不能当本群成员用。
	u1 := st.EnsureMemberRef(ws, "g1", "openid-user-1", "张三")
	u2 := st.EnsureMemberRef(ws, "g2", "openid-user-2", "李四")
	if !strings.HasPrefix(u1, "u") || u1 == u2 {
		t.Fatalf("成员短号不对：%q / %q", u1, u2)
	}
	if got, ok, _ := st.MemberByRef(u1, ws, "g1"); !ok || got != "openid-user-1" {
		t.Fatalf("MemberByRef 本群 = %q %v", got, ok)
	}
	if _, ok, _ := st.MemberByRef(u2, ws, "g1"); ok {
		t.Fatal("别群成员短号不能在本群解析")
	}
	if st.MemberRef(ws, "g1", "nobody") != "" {
		t.Fatal("未收录成员 MemberRef 应返回空串")
	}

	// 消息短号：m<messages.id>，跨群拒绝。
	_ = scope.SaveMessage(conversation.Message{
		MessageID: "ROBOT1.0_long_message_id_g1", GroupID: "g1", UserID: "openid-user-1", Content: "hi", Time: 1,
	})
	_ = scope.SaveMessage(conversation.Message{
		MessageID: "ROBOT1.0_long_message_id_g2", GroupID: "g2", UserID: "openid-user-2", Content: "hi", Time: 2,
	})
	m1 := st.MessageRef(ws, "g1", "ROBOT1.0_long_message_id_g1")
	m2 := st.MessageRef(ws, "g2", "ROBOT1.0_long_message_id_g2")
	if !strings.HasPrefix(m1, "m") || m1 == m2 {
		t.Fatalf("消息短号不对：%q / %q", m1, m2)
	}
	if got, ok, _ := st.MessageByRef(m1, ws, "g1"); !ok || got != "ROBOT1.0_long_message_id_g1" {
		t.Fatalf("MessageByRef 本群 = %q %v", got, ok)
	}
	if _, ok, _ := st.MessageByRef(m2, ws, "g1"); ok {
		t.Fatal("别群消息短号不能在本群解析")
	}

	// 项目 / 工作空间短号。
	pRef := st.ProjectRef("proj_a")
	if !strings.HasPrefix(pRef, "p") {
		t.Fatalf("项目短号不对：%q", pRef)
	}
	if p, ok, _ := st.ProjectByRef(pRef); !ok || p.ProjectID != "proj_a" {
		t.Fatalf("ProjectByRef = %+v %v", p, ok)
	}
	if wRef := st.WorkspaceRef(ws); !strings.HasPrefix(wRef, "w") {
		t.Fatalf("工作空间短号不对：%q", wRef)
	}
}

func Test任务短号与MCP_Scope(t *testing.T) {
	st, _ := openTemp(t)
	task, err := st.UpsertTaskFromHarness(Task{
		ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1", SourceMessageID: "m1",
		Kind: TaskKindTask, Status: TaskStatusPlanning, Brief: "做点事",
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID <= 0 || task.TaskID == "" {
		t.Fatalf("新建任务应有自增 id 与业务键：%+v", task)
	}
	ref := TaskRef(task)
	if ref != FormatRef(RefTask, task.ID) {
		t.Fatalf("TaskRef = %q, want t%d", ref, task.ID)
	}
	// 短号（带前缀 / 纯数字）与业务键都能解析到同一行。
	for _, q := range []string{ref, FormatRef("", task.ID), task.TaskID} {
		got, ok, err := st.ResolveTaskRef(q)
		if err != nil || !ok || got.ID != task.ID {
			t.Fatalf("ResolveTaskRef(%q) = %+v %v %v", q, got, ok, err)
		}
	}
	if _, ok, _ := st.ResolveTaskRef("t999999"); ok {
		t.Fatal("不存在的短号不应解析成功")
	}
	// 同一来源幂等：再次建行拿回同一个 id。
	again, err := st.UpsertTaskFromHarness(Task{
		ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1", SourceMessageID: "m1", Brief: "重复",
	})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != task.ID {
		t.Fatalf("同来源应幂等复用任务：%+v vs %+v", again, task)
	}

	// 根会话短号：r<group_settings.id>，按 id 反查群配置（MCP 根会话身份校验用）。
	gs, err := st.EnsureGroupSettings("w1", "g1")
	if err != nil {
		t.Fatal(err)
	}
	if RootRef(gs.ID) != FormatRef(RefRoot, gs.ID) {
		t.Fatalf("RootRef = %q, want r%d", RootRef(gs.ID), gs.ID)
	}
	if got, ok, _ := st.GroupSettingsByID(gs.ID); !ok || got.ID != gs.ID || got.WorkspaceID != "w1" {
		t.Fatalf("GroupSettingsByID = %+v %v", got, ok)
	}
}
