package knowledge

import (
	"context"
	"strings"
	"testing"

	"good-review-master/config"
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

func seedScopeFixture(t *testing.T, st *state.Store) {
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
	for _, task := range []state.Task{
		{TaskID: "t_1", Kind: state.TaskKindTask, ProjectID: "p1", WorkspaceID: "ws1", GroupID: "g1",
			Title: "任务一", Status: state.TaskStatusPlanning, ExternalID: "sub-1"},
		{TaskID: "t_2", Kind: state.TaskKindTask, ProjectID: "p2", WorkspaceID: "ws1", GroupID: "g2",
			Title: "任务二", Status: state.TaskStatusPlanning, ExternalID: "sub-2"},
	} {
		_, err := st.UpsertTaskFromHarness(task)
		must(err)
	}
}

func TestResolveProject校验子代理与会话身份(t *testing.T) {
	svc, st := testKnowledgeService(t)
	seedScopeFixture(t, st)

	cases := []struct {
		name    string
		scope   mcpserver.KnowledgeScope
		wantErr string
	}{
		{
			name: "子代理身份与任务群项目一致",
			scope: mcpserver.KnowledgeScope{
				TaskID: "t_1", SubagentID: "sub-1",
				WorkspaceID: "ws1", GroupID: "g1", ProjectID: "p1",
			},
		},
		{
			name: "根会话身份与群绑定一致",
			scope: mcpserver.KnowledgeScope{
				RootSessionID: "qq-root-1",
				WorkspaceID:   "ws1", GroupID: "g1", ProjectID: "p1",
			},
		},
		{
			name: "子代理冒用别的 subagent_id",
			scope: mcpserver.KnowledgeScope{
				TaskID: "t_1", SubagentID: "sub-2",
				WorkspaceID: "ws1", GroupID: "g1", ProjectID: "p1",
			},
			wantErr: "subagent_id 校验失败",
		},
		{
			name: "子代理拿自己的身份查别的任务",
			scope: mcpserver.KnowledgeScope{
				TaskID: "t_2", SubagentID: "sub-1",
				WorkspaceID: "ws1", GroupID: "g2", ProjectID: "p2",
			},
			wantErr: "subagent_id 校验失败",
		},
		{
			name: "project_id 与群当前映射不一致",
			scope: mcpserver.KnowledgeScope{
				TaskID: "t_1", SubagentID: "sub-1",
				WorkspaceID: "ws1", GroupID: "g1", ProjectID: "p2",
			},
			wantErr: "project_id 校验失败",
		},
		{
			name: "任务不属于传入的群",
			scope: mcpserver.KnowledgeScope{
				TaskID: "t_1", SubagentID: "sub-1",
				WorkspaceID: "ws1", GroupID: "g2", ProjectID: "p2",
			},
			wantErr: "任务 t_1 不属于该群",
		},
		{
			name: "子代理只传 task_id 不传 subagent_id",
			scope: mcpserver.KnowledgeScope{
				TaskID:      "t_1",
				WorkspaceID: "ws1", GroupID: "g1", ProjectID: "p1",
			},
			wantErr: "必须同时传 task_id 与 subagent_id",
		},
		{
			name: "根会话 id 与群绑定不一致",
			scope: mcpserver.KnowledgeScope{
				RootSessionID: "qq-root-2",
				WorkspaceID:   "ws1", GroupID: "g1", ProjectID: "p1",
			},
			wantErr: "root_session_id 校验失败",
		},
		{
			name: "既无子代理身份也无根会话身份",
			scope: mcpserver.KnowledgeScope{
				WorkspaceID: "ws1", GroupID: "g1", ProjectID: "p1",
			},
			wantErr: "缺少身份",
		},
		{
			name: "缺少 project_id",
			scope: mcpserver.KnowledgeScope{
				TaskID: "t_1", SubagentID: "sub-1",
				WorkspaceID: "ws1", GroupID: "g1",
			},
			wantErr: "缺少范围",
		},
		{
			name: "群未映射到活跃项目",
			scope: mcpserver.KnowledgeScope{
				RootSessionID: "qq-root-1",
				WorkspaceID:   "ws1", GroupID: "g9", ProjectID: "p1",
			},
			wantErr: "未映射到活跃项目",
		},
	}

	ctx := context.Background()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := svc.ResolveProject(tc.scope)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ResolveProject: 意外失败：%v", err)
				}
				if got != tc.scope.ProjectID {
					t.Fatalf("ResolveProject = %q, want %q", got, tc.scope.ProjectID)
				}
				if _, err := svc.ListFiles(ctx, tc.scope, "", 10); err != nil {
					t.Fatalf("ListFiles: 意外失败：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ResolveProject err = %v, want contains %q", err, tc.wantErr)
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
