package knowledge

import (
	"context"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/mcpserver"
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
	unbound    string // 未绑定根会话的 r<id>
	unmapped   string // 群未映射项目的 r<id>
	g1Ref      string
	g2Ref      string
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
	_, err = st.MapGroup("p2", "ws1", "g2", nil)
	must(err)
	must(st.SetHarnessSession("ws1", "g1", "qq-root-1"))
	must(st.SetHarnessSession("ws1", "g2", "qq-root-2"))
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
	gs9, _, _ := st.GroupSettingsOf("ws1", "g9")
	gs0, err := st.EnsureGroupSettings("ws1", "g0")
	must(err)
	return scopeFixture{
		task1Scope: state.TaskRef(task1), task2Scope: state.TaskRef(task2),
		root1Scope: state.RootRef(gs1.ID), root2Scope: state.RootRef(gs2.ID),
		unbound: state.RootRef(gs0.ID), unmapped: state.RootRef(gs9.ID),
		g1Ref: st.GroupRef("ws1", "g1"), g2Ref: st.GroupRef("ws1", "g2"),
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
	if _, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "ws1", GroupID: "g2", MessageID: "m2", SenderID: "openid-long-2",
		SenderName: "李四", TS: 20, FileName: "另一个.md",
	}); err != nil {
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

	// 按群短号过滤：本项目的群可用，别的项目的群被拒，不存在的短号被拒。
	if got, err := svc.ListFiles(context.Background(), scope, fx.g1Ref, 10); err != nil || len(got) != 1 {
		t.Fatalf("按群短号过滤失败：%+v, %v", got, err)
	}
	if _, err := svc.ListFiles(context.Background(), scope, fx.g2Ref, 10); err == nil || !strings.Contains(err.Error(), "群不属于当前项目") {
		t.Fatalf("别的项目的群短号应被拒，err=%v", err)
	}
	if _, err := svc.ListFiles(context.Background(), scope, "g999999", 10); err == nil || !strings.Contains(err.Error(), "群参数无效") {
		t.Fatalf("不存在的群短号应被拒，err=%v", err)
	}

	// 读取别的项目群的文件：scope 限定本项目，g2 的文件不属于 p1。
	if _, err := svc.ReadFile(context.Background(), scope, "2", "meta", 0); err == nil || !strings.Contains(err.Error(), "文件不属于当前项目") {
		t.Fatalf("跨项目读文件应被拒，err=%v", err)
	}
	// 本项目文件可读（meta 模式不需要真实文件）。
	if got, err := svc.ReadFile(context.Background(), scope, f1.FileID(), "meta", 0); err != nil || got.FileName != "方案.md" {
		t.Fatalf("读本项目文件 meta 失败：%+v, %v", got, err)
	}
}
