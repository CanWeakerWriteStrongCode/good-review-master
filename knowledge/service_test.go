package knowledge

import (
	"context"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/mcpserver"
	"good-review-master/projectworkspace"
	"good-review-master/state"
)

func testKnowledgeService(t *testing.T) (*Service, *state.Store) {
	t.Helper()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("打开测试数据库：%v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st, func() *config.Config { return &config.Config{} }), st
}

type scopeFixture struct {
	task1Scope string // p1 / ws1 / g1 子代理：t<tasks.id>
	task2Scope string // p2 / ws1 / g2 子代理
	root1Scope string // p1 / ws1 / g1 根会话：r<group_settings.id>
	root2Scope string // p2 / ws1 / g2 根会话
	root3Scope string // p1 / ws1 / g3 根会话（同项目另一群）
	unbound    string // 未绑定根会话的 r<id>
	unmapped   string // 群未映射项目的 r<id>
	g1Ref      string
	g2Ref      string
	g3Ref      string
}

func seedScopeFixture(t *testing.T, st *state.Store) scopeFixture {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("准备测试数据失败：%v", err)
		}
	}
	for _, p := range []state.Project{
		{ProjectID: "p1", Name: "项目一", Status: state.ProjectStatusActive},
		{ProjectID: "p2", Name: "项目二", Status: state.ProjectStatusActive},
	} {
		_, err := st.SaveProject(p)
		must(err)
	}
	_, err := st.MapGroup("p1", "ws1", "g1", nil)
	must(err)
	_, err = st.MapGroup("p1", "ws1", "g3", nil)
	must(err)
	_, err = st.MapGroup("p2", "ws1", "g2", nil)
	must(err)
	must(st.SetHarnessSession("ws1", "g1", "qq-root-1"))
	must(st.SetHarnessSession("ws1", "g2", "qq-root-2"))
	must(st.SetHarnessSession("ws1", "g3", "qq-root-3"))
	must(st.SetHarnessSession("ws1", "g9", "qq-root-9")) // 未映射项目
	for _, task := range []state.Task{
		{TaskID: "t_1", Kind: state.TaskKindTask, ProjectID: "p1", WorkspaceID: "ws1", GroupID: "g1",
			Title: "任务一", Status: state.TaskStatusPlanning, ExternalID: "sub-1"},
		{TaskID: "t_2", Kind: state.TaskKindTask, ProjectID: "p2", WorkspaceID: "ws1", GroupID: "g2",
			Title: "任务二", Status: state.TaskStatusPlanning, ExternalID: "sub-2"},
	} {
		_, err := st.UpsertTaskFromHarness(task)
		must(err)
	}
	task1, _, _ := st.GetTask("t_1")
	task2, _, _ := st.GetTask("t_2")
	gs1, _, _ := st.GroupSettingsOf("ws1", "g1")
	gs2, _, _ := st.GroupSettingsOf("ws1", "g2")
	gs3, _, _ := st.GroupSettingsOf("ws1", "g3")
	gs9, _, _ := st.GroupSettingsOf("ws1", "g9")
	gs0, err := st.EnsureGroupSettings("ws1", "g0")
	must(err)
	return scopeFixture{
		task1Scope: state.TaskRef(task1), task2Scope: state.TaskRef(task2),
		root1Scope: state.RootRef(gs1.ID), root2Scope: state.RootRef(gs2.ID),
		root3Scope: state.RootRef(gs3.ID),
		unbound:    state.RootRef(gs0.ID), unmapped: state.RootRef(gs9.ID),
		g1Ref: st.GroupRef("ws1", "g1"), g2Ref: st.GroupRef("ws1", "g2"), g3Ref: st.GroupRef("ws1", "g3"),
	}
}

func TestResolve按Scope句柄校验身份(t *testing.T) {
	svc, st := testKnowledgeService(t)
	fx := seedScopeFixture(t, st)

	cases := []struct {
		name    string
		scope   mcpserver.KnowledgeScope
		want    string
		wantErr string
	}{
		{name: "子代理 scope 解析到任务所属项目", scope: mcpserver.KnowledgeScope{Scope: fx.task1Scope}, want: "p1"},
		{name: "另一个子代理 scope 解析到它自己的项目", scope: mcpserver.KnowledgeScope{Scope: fx.task2Scope}, want: "p2"},
		{name: "根会话 scope 解析到映射项目", scope: mcpserver.KnowledgeScope{Scope: fx.root1Scope}, want: "p1"},
		{name: "同项目另一群根会话 scope 也解析到同一项目", scope: mcpserver.KnowledgeScope{Scope: fx.root3Scope}, want: "p1"},
		{name: "空 scope 被拒", scope: mcpserver.KnowledgeScope{}, wantErr: "缺少身份"},
		{name: "不存在的任务号被拒", scope: mcpserver.KnowledgeScope{Scope: "t999999"}, wantErr: "scope 无效"},
		{name: "不存在的根会话号被拒", scope: mcpserver.KnowledgeScope{Scope: "r999999"}, wantErr: "scope 无效"},
		{name: "无前缀的裸数字被拒", scope: mcpserver.KnowledgeScope{Scope: "12"}, wantErr: "scope 无效"},
		{name: "根会话尚未绑定被拒", scope: mcpserver.KnowledgeScope{Scope: fx.unbound}, wantErr: "根会话尚未绑定"},
		{name: "群未映射到活跃项目被拒", scope: mcpserver.KnowledgeScope{Scope: fx.unmapped}, wantErr: "未映射到活跃项目"},
	}

	ctx := context.Background()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := svc.Resolve(tc.scope)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Resolve: 意外失败：%v", err)
				}
				if got.ProjectID != tc.want {
					t.Fatalf("Resolve.ProjectID = %q, want %q", got.ProjectID, tc.want)
				}
				if _, err := svc.ListFiles(ctx, tc.scope, "", 10); err != nil {
					t.Fatalf("ListFiles: 意外失败：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Resolve err = %v, want contains %q", err, tc.wantErr)
			}
			if _, err := svc.ListFiles(ctx, tc.scope, "", 10); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ListFiles err = %v, want contains %q", err, tc.wantErr)
			}
			// 校验失败的 ReadFile 同样必须在解析阶段被拒绝，不能触及文件库。
			if _, err := svc.ReadFile(ctx, tc.scope, "f_any", "text", 0); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ReadFile err = %v, want contains %q", err, tc.wantErr)
			}
		})
	}
}

func Test任务所在群映射失效后scope被拒(t *testing.T) {
	svc, st := testKnowledgeService(t)
	fx := seedScopeFixture(t, st)
	if err := st.UnmapGroup("ws1", "g1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Resolve(mcpserver.KnowledgeScope{Scope: fx.task1Scope}); err == nil || !strings.Contains(err.Error(), "未映射到对应活跃项目") {
		t.Fatalf("群映射解除后子代理 scope 应被拒，err=%v", err)
	}
}

func TestListFiles返回裁剪字段并按群短号过滤(t *testing.T) {
	svc, st := testKnowledgeService(t)
	fx := seedScopeFixture(t, st)

	_ = st.Scope("ws1").SaveMessage(conversation.Message{
		MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "方案在这里", Time: 10,
	})
	f1, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", SenderID: "openid-long-1",
		SenderName: "张三", TS: 10, FileName: "方案.md", PlatformFileID: "pf1",
	})
	if err != nil {
		t.Fatal(err)
	}
	f2, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "ws1", GroupID: "g2", MessageID: "m2", SenderID: "openid-long-2",
		SenderName: "李四", TS: 20, FileName: "另一个.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Scope("ws1").SaveMessage(conversation.Message{
		MessageID: "m3", GroupID: "g3", UserID: "u3", Content: "同项目其他群", Time: 30,
	})
	f3, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "ws1", GroupID: "g3", MessageID: "m3", SenderID: "openid-long-3",
		SenderName: "王五", TS: 30, FileName: "同项目群3.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = f1

	scope := mcpserver.KnowledgeScope{Scope: fx.root1Scope}
	files, err := svc.ListFiles(context.Background(), scope, "", 10)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(files) != 1 || files[0].FileName != "方案.md" {
		t.Fatalf("ListFiles 应只返回 p1 映射群 g1 的文件：%+v", files)
	}
	// 模型视图裁剪：短 file_id、msg_id，不含 workspace/group/平台消息 ID/发送人 ID。
	if files[0].FileID != f1.FileID() || !strings.HasPrefix(files[0].MsgRef, "m") {
		t.Fatalf("file_id / msg_id 应为短引用：%+v", files[0])
	}
	if files[0].SenderName != "张三" {
		t.Fatalf("应保留发送人昵称：%+v", files[0])
	}

	// 按群短号过滤：只有当前窗口所属群可用；同项目其他群与别的项目群都被拒绝。
	if got, err := svc.ListFiles(context.Background(), scope, fx.g1Ref, 10); err != nil || len(got) != 1 {
		t.Fatalf("按群短号过滤失败：%+v, %v", got, err)
	}
	if _, err := svc.ListFiles(context.Background(), scope, fx.g3Ref, 10); err == nil || !strings.Contains(err.Error(), "群不属于当前会话窗口") {
		t.Fatalf("同项目其他群短号应被拒，err=%v", err)
	}
	if _, err := svc.ListFiles(context.Background(), scope, fx.g2Ref, 10); err == nil || !strings.Contains(err.Error(), "群不属于当前项目") {
		t.Fatalf("别的项目的群短号应被拒，err=%v", err)
	}
	if _, err := svc.ListFiles(context.Background(), scope, "g999999", 10); err == nil || !strings.Contains(err.Error(), "群参数无效") {
		t.Fatalf("不存在的群短号应被拒，err=%v", err)
	}

	// 读取其他群（含同项目其他群）或其他项目的文件一律拒绝。
	if _, err := svc.ReadFile(context.Background(), scope, f3.FileID(), "meta", 0); err == nil || !strings.Contains(err.Error(), "文件不属于当前会话窗口") {
		t.Fatalf("同项目其他群读文件应被拒，err=%v", err)
	}
	if _, err := svc.ReadFile(context.Background(), scope, f2.FileID(), "meta", 0); err == nil || !strings.Contains(err.Error(), "文件不属于当前会话窗口") {
		t.Fatalf("跨项目读文件应被拒，err=%v", err)
	}
	// 本项目文件可读（meta 模式不需要真实文件）。
	if got, err := svc.ReadFile(context.Background(), scope, f1.FileID(), "meta", 0); err != nil || got.FileName != "方案.md" {
		t.Fatalf("读本项目文件 meta 失败：%+v, %v", got, err)
	}
	// 同项目其他群的 scope 只能看到自己的文件。
	otherGroupScope := mcpserver.KnowledgeScope{Scope: fx.root3Scope}
	groupFiles, err := svc.ListFiles(context.Background(), otherGroupScope, "", 10)
	if err != nil || len(groupFiles) != 1 || groupFiles[0].FileName != "同项目群3.md" {
		t.Fatalf("同项目 g3 scope ListFiles = %+v, %v", groupFiles, err)
	}
	if _, err := svc.ReadFile(context.Background(), otherGroupScope, f1.FileID(), "meta", 0); err == nil || !strings.Contains(err.Error(), "文件不属于当前会话窗口") {
		t.Fatalf("g3 scope 不应读到 g1 文件，err=%v", err)
	}
}

func TestSearchMessages按项目检索分页与附件(t *testing.T) {
	svc, st := testKnowledgeService(t)
	fx := seedScopeFixture(t, st)
	sc := st.Scope("ws1")
	sc.SaveGroup("g1", "研发群")
	sc.SaveGroup("g2", "运维群")
	sc.SaveMember("g1", "u1", "张三", "张三")
	id1 := sc.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "鉴权改成 token 校验", Time: 100})
	id2 := sc.SaveMessage(conversation.Message{MessageID: "m2", GroupID: "g1", UserID: "u1", Content: "普通讨论", Time: 200})
	id3 := sc.SaveMessage(conversation.Message{MessageID: "m3", GroupID: "g1", UserID: "u1", Content: "鉴权第二轮评审", Time: 300})
	id4 := sc.SaveMessage(conversation.Message{MessageID: "m4", GroupID: "g2", UserID: "u2", Content: "鉴权属于另一个项目", Time: 400})
	id5 := sc.SaveMessage(conversation.Message{MessageID: "m5", GroupID: "g3", UserID: "u3", Content: "鉴权同项目其他群", Time: 350})
	if id1 == 0 || id2 == 0 || id3 == 0 || id4 == 0 || id5 == 0 {
		t.Fatal("消息写入失败")
	}
	f, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", SenderName: "张三", TS: 100,
		FileName: "接口设计.md", PlatformFileID: "pf-doc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkFileDownloadedByID(f.ID, "/tmp/blob", "abc123", 12, "text/markdown"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	scope := mcpserver.KnowledgeScope{Scope: fx.root1Scope}
	first, err := svc.SearchMessages(ctx, scope, mcpserver.MessageSearchFilter{Query: "鉴权", Limit: 1})
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if first.Count != 1 || first.Messages[0].MsgID != state.FormatRef(state.RefMessage, id3) || first.NextCursor == "" {
		t.Fatalf("第一页结果不对：%+v", first)
	}
	second, err := svc.SearchMessages(ctx, scope, mcpserver.MessageSearchFilter{Query: "鉴权", Limit: 1, Cursor: first.NextCursor})
	if err != nil {
		t.Fatalf("SearchMessages 第二页: %v", err)
	}
	if second.Count != 1 || second.Messages[0].MsgID != state.FormatRef(state.RefMessage, id1) || second.NextCursor != "" {
		t.Fatalf("第二页结果不对：%+v", second)
	}
	msg := second.Messages[0]
	if msg.Group != fx.g1Ref || msg.GroupName != "研发群" || msg.Sender != "张三" || msg.ReplyTo != "" {
		t.Fatalf("消息裁剪字段不对：%+v", msg)
	}
	if len(msg.Attachments) != 1 || msg.Attachments[0].FileName != "接口设计.md" ||
		msg.Attachments[0].FileID != state.FormatRef(state.RefFile, f.ID) ||
		msg.Attachments[0].Path != projectworkspace.RelativeMaterialPath(projectworkspace.FilesDirName, projectworkspace.MaterialFileName(f.ID, "接口设计.md")) {
		t.Fatalf("附件相对路径不对：%+v", msg.Attachments)
	}
	if strings.Contains(msg.Attachments[0].Path, "\\") || strings.HasPrefix(msg.Attachments[0].Path, "..") {
		t.Fatalf("附件路径应相对当前 cwd 统一用 /：%q", msg.Attachments[0].Path)
	}
	// 同项目其他群 g3 的消息不可见。
	inScope, err := svc.SearchMessages(ctx, scope, mcpserver.MessageSearchFilter{Query: "鉴权", Limit: 10})
	if err != nil {
		t.Fatalf("SearchMessages g1: %v", err)
	}
	if inScope.Count != 2 || inScope.Messages[0].MsgID != state.FormatRef(state.RefMessage, id3) ||
		inScope.Messages[1].MsgID != state.FormatRef(state.RefMessage, id1) {
		t.Fatalf("g1 window 不应搜到同项目其他群消息：%+v", inScope)
	}
	// 同项目 g3 scope 只看到自己的消息，也不能按群短号切到 g1。
	otherGroup, err := svc.SearchMessages(ctx, mcpserver.KnowledgeScope{Scope: fx.root3Scope}, mcpserver.MessageSearchFilter{Query: "鉴权", Limit: 10})
	if err != nil {
		t.Fatalf("SearchMessages g3: %v", err)
	}
	if otherGroup.Count != 1 || otherGroup.Messages[0].MsgID != state.FormatRef(state.RefMessage, id5) {
		t.Fatalf("同项目 g3 scope 应只返回 g3 消息：%+v", otherGroup)
	}
	if _, err := svc.SearchMessages(ctx, mcpserver.KnowledgeScope{Scope: fx.root3Scope}, mcpserver.MessageSearchFilter{Group: fx.g1Ref}); err == nil || !strings.Contains(err.Error(), "群不属于当前会话窗口") {
		t.Fatalf("同项目其他群过滤应被拒，err=%v", err)
	}

	// 跨项目 scope 只能搜到自己项目（g2），不能搜到 p1 的 g1 消息。
	other, err := svc.SearchMessages(ctx, mcpserver.KnowledgeScope{Scope: fx.root2Scope}, mcpserver.MessageSearchFilter{Query: "鉴权"})
	if err != nil {
		t.Fatalf("SearchMessages p2: %v", err)
	}
	if other.Count != 1 || other.Messages[0].MsgID != state.FormatRef(state.RefMessage, id4) {
		t.Fatalf("p2 应只返回自己的消息：%+v", other)
	}
	// 群短号必须属于当前项目。
	if _, err := svc.SearchMessages(ctx, scope, mcpserver.MessageSearchFilter{Group: fx.g2Ref}); err == nil || !strings.Contains(err.Error(), "群不属于当前项目") {
		t.Fatalf("跨项目群过滤应被拒，err=%v", err)
	}
	// 无关键词时按时间倒序列出（可按时间范围过滤）。
	byTime, err := svc.SearchMessages(ctx, scope, mcpserver.MessageSearchFilter{From: 150, To: 300, Limit: 10})
	if err != nil {
		t.Fatalf("SearchMessages 时间范围: %v", err)
	}
	if byTime.Count != 2 || byTime.Messages[0].MsgID != state.FormatRef(state.RefMessage, id3) ||
		byTime.Messages[1].MsgID != state.FormatRef(state.RefMessage, id2) {
		t.Fatalf("时间范围/倒序结果不对：%+v", byTime)
	}
	// 非法游标被拒绝。
	if _, err := svc.SearchMessages(ctx, scope, mcpserver.MessageSearchFilter{Cursor: "bad"}); err == nil {
		t.Fatal("非法 cursor 应被拒")
	}
}

func TestGetMessageContext范围与越权拒绝(t *testing.T) {
	svc, st := testKnowledgeService(t)
	fx := seedScopeFixture(t, st)
	sc := st.Scope("ws1")
	id1 := sc.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "一", Time: 100})
	id2 := sc.SaveMessage(conversation.Message{MessageID: "m2", GroupID: "g1", UserID: "u2", Content: "二", Time: 200})
	id3 := sc.SaveMessage(conversation.Message{MessageID: "m3", GroupID: "g1", UserID: "u3", Content: "三", Time: 300})
	idOther := sc.SaveMessage(conversation.Message{MessageID: "m4", GroupID: "g2", UserID: "u9", Content: "别项目", Time: 400})
	idSameProjectOtherGroup := sc.SaveMessage(conversation.Message{MessageID: "m5", GroupID: "g3", UserID: "u8", Content: "同项目别群", Time: 500})
	if id1 == 0 || id2 == 0 || id3 == 0 || idOther == 0 || idSameProjectOtherGroup == 0 {
		t.Fatal("消息写入失败")
	}
	ctx := context.Background()
	scope := mcpserver.KnowledgeScope{Scope: fx.root1Scope}
	got, err := svc.GetMessageContext(ctx, scope, state.FormatRef(state.RefMessage, id2), 5, 5)
	if err != nil {
		t.Fatalf("GetMessageContext: %v", err)
	}
	if got.Message.MsgID != state.FormatRef(state.RefMessage, id2) || len(got.Before) != 1 || len(got.After) != 1 ||
		got.Before[0].MsgID != state.FormatRef(state.RefMessage, id1) || got.After[0].MsgID != state.FormatRef(state.RefMessage, id3) {
		t.Fatalf("上下文结果不对：%+v", got)
	}
	// before/after 上限 20，且不会越过群边界。
	clamped, err := svc.GetMessageContext(ctx, scope, state.FormatRef(state.RefMessage, id1), 99, 99)
	if err != nil {
		t.Fatalf("GetMessageContext 上限: %v", err)
	}
	if len(clamped.Before) != 0 || len(clamped.After) != 2 {
		t.Fatalf("上下文应只包含同群消息：%+v", clamped)
	}
	// 非短号 / 不存在 / 跨群（含同项目其他群） / 跨项目消息一律拒绝。
	for _, bad := range []string{
		"123", "x1", "m999999",
		state.FormatRef(state.RefMessage, idOther),
		state.FormatRef(state.RefMessage, idSameProjectOtherGroup),
	} {
		if _, err := svc.GetMessageContext(ctx, scope, bad, 0, 0); err == nil {
			t.Fatalf("message_id=%q 应被拒绝", bad)
		}
	}
	// 另一个项目的 scope 不能读取 p1 的消息。
	if _, err := svc.GetMessageContext(ctx, mcpserver.KnowledgeScope{Scope: fx.root2Scope}, state.FormatRef(state.RefMessage, id2), 0, 0); err == nil {
		t.Fatal("跨项目读取上下文应被拒绝")
	}
}
