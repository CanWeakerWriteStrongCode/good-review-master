package state

import (
	"errors"
	"testing"

	"good-review-master/internal/testutil"
)

func Test八张新表建表(t *testing.T) {
	st, _ := openTemp(t)
	for _, table := range []string{
		"projects", "project_groups", "group_settings", "workspace_settings",
		"tasks", "task_events", "message_files", "task_artifacts",
	} {
		if !tableExists(st.db, table) {
			t.Fatalf("缺少表 %s", table)
		}
	}
	var version int
	if err := st.db.Raw(`SELECT version FROM schema_meta WHERE id = 1`).Scan(&version).Error; err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion {
		t.Fatalf("schema_meta.version = %d, want %d", version, schemaVersion)
	}
}

func Test群配置默认值与懒建(t *testing.T) {
	_, scope := openTemp(t)
	// 未配置的群：默认两个开关都关、管理员为空、无根会话。
	if row, ok := scope.GroupSettingsFor("g1"); ok {
		t.Fatalf("未写入前不应有配置行：%+v", row)
	}
	if scope.GroupChatEnabled("g1") || scope.GroupTaskEnabled("g1") {
		t.Fatal("新群默认应为 0/0 只留档")
	}
	if admins := scope.GroupCommandAdmins("g1"); len(admins) != 0 {
		t.Fatalf("新群默认无管理员：%v", admins)
	}

	if err := scope.SaveGroupGate("g1", true); err != nil {
		t.Fatalf("SaveGroupGate: %v", err)
	}
	if !scope.GroupChatEnabled("g1") {
		t.Fatal("#启动 后应开启普通聊天")
	}
	gates, err := scope.LoadGroupGates()
	if err != nil || !gates["g1"] {
		t.Fatalf("LoadGroupGates = %+v, %v", gates, err)
	}

	store := scope.Store()
	if err := store.SetGroupTaskEnabled(scope.workspaceID, "g1", true); err != nil {
		t.Fatal(err)
	}
	if !scope.GroupTaskEnabled("g1") || !scope.GroupChatEnabled("g1") {
		t.Fatal("task_enabled 不应影响 chat_enabled")
	}
	if err := store.SetGroupCommandAdmins(scope.workspaceID, "g1", []string{" u1 ", "u1", "u2", ""}); err != nil {
		t.Fatal(err)
	}
	admins := scope.GroupCommandAdmins("g1")
	if len(admins) != 2 || admins[0] != "u1" || admins[1] != "u2" {
		t.Fatalf("管理员名单应去空去重：%v", admins)
	}
	if err := store.SetHarnessSession(scope.workspaceID, "g1", "sess-1"); err != nil {
		t.Fatal(err)
	}
	row, ok, err := store.GroupSettingsOf(scope.workspaceID, "g1")
	if err != nil || !ok || row.HarnessSessionID != "sess-1" {
		t.Fatalf("根会话 id 未保存：%+v, %v", row, err)
	}
	// 别的账号读不到这个群的配置。
	if other, ok, _ := store.GroupSettingsOf("qq_other", "g1"); ok {
		t.Fatalf("配置不应跨账号泄漏：%+v", other)
	}
}

func Test账号只记录配置(t *testing.T) {
	st, _ := openTemp(t)
	if st.RecordOnly("qq_test") {
		t.Fatal("默认应正常回复")
	}
	if err := st.SetRecordOnly("qq_test", true); err != nil {
		t.Fatal(err)
	}
	if !st.RecordOnly("qq_test") {
		t.Fatal("设置后应为只记录")
	}
	if st.RecordOnly("qq_other") {
		t.Fatal("只记录按账号隔离")
	}
	// 幂等重写不报错。
	if err := st.SetRecordOnly("qq_test", true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRecordOnly("qq_test", false); err != nil {
		t.Fatal(err)
	}
	if st.RecordOnly("qq_test") {
		t.Fatal("关闭后应恢复回复")
	}
}

func Test项目增改与归档(t *testing.T) {
	st, _ := openTemp(t)
	p, err := st.SaveProject(Project{
		ProjectID: "proj_a", Name: "项目A",
		Knowledge: `{"type":"local_docs","path":"D:/repo/docs"}`,
		Publish:   `{"provider":"feishu_docs","folder_token":"fld","permission_scope":"tenant_readable"}`,
	})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if p.Status != ProjectStatusActive || p.KnowledgeConfig().Path != "D:/repo/docs" ||
		p.PublishConfig().FolderToken != "fld" {
		t.Fatalf("项目保存结果不对：%+v", p)
	}
	// upsert 更新不新增行。
	if _, err := st.SaveProject(Project{ProjectID: "proj_a", Name: "项目A改"}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListProjects(false)
	if err != nil || len(list) != 1 || list[0].Name != "项目A改" {
		t.Fatalf("ListProjects = %+v, %v", list, err)
	}
	if err := st.ArchiveProject("proj_a"); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListProjects(false); len(list) != 0 {
		t.Fatalf("归档后默认列表不应包含：%+v", list)
	}
	if list, _ := st.ListProjects(true); len(list) != 1 || list[0].Status != ProjectStatusArchived {
		t.Fatalf("includeArchived 应返回归档项目：%+v", list)
	}
	if err := st.ArchiveProject("proj_missing"); err == nil {
		t.Fatal("归档不存在的项目应报错")
	}
}

func Test群映射与同物理群唯一校验(t *testing.T) {
	st, _ := openTemp(t)
	if _, err := st.MapGroup("proj_a", "qq_official_bot_a", "g1", nil); err == nil {
		t.Fatal("项目不存在时应拒绝映射")
	}
	if _, err := st.SaveProject(Project{ProjectID: "proj_a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	// 两个账号同平台：用于同物理群唯一校验。
	if err := st.Scope("qq_official_bot_a").SaveProfile(WorkspaceProfile{Platform: "qq", AccountKind: "official_bot", Account: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Scope("qq_official_bot_b").SaveProfile(WorkspaceProfile{Platform: "qq", AccountKind: "official_bot", Account: "b"}); err != nil {
		t.Fatal(err)
	}

	row, err := st.MapGroup("proj_a", "qq_official_bot_a", "g1", []string{"u1"})
	if err != nil || row.ProjectID != "proj_a" {
		t.Fatalf("MapGroup = %+v, %v", row, err)
	}
	// 同平台同群第二个机器人映射必须被拒。
	if _, err := st.MapGroup("proj_a", "qq_official_bot_b", "g1", nil); err == nil {
		t.Fatal("同一物理群已有 super agent，第二个账号映射应被拒")
	}
	// 不同群可以映射。
	if _, err := st.MapGroup("proj_a", "qq_official_bot_b", "g2", nil); err != nil {
		t.Fatalf("不同群应可映射：%v", err)
	}

	got, ok, err := st.ProjectOfGroup("qq_official_bot_a", "g1")
	if err != nil || !ok || len(got.DispatchAdminsList()) != 1 || got.DispatchAdminsList()[0] != "u1" {
		t.Fatalf("ProjectOfGroup = %+v, ok=%v, err=%v", got, ok, err)
	}
	// 重复 MapGroup 同一 (workspace, group)：更新管理员、不新增行。
	if _, err := st.MapGroup("proj_a", "qq_official_bot_a", "g1", []string{"u2"}); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := st.ProjectOfGroup("qq_official_bot_a", "g1"); !ok || got.DispatchAdminsList()[0] != "u2" {
		t.Fatalf("重复映射应更新管理员：%+v", got)
	}
	// nil 名单保留旧管理员。
	if _, err := st.MapGroup("proj_a", "qq_official_bot_a", "g1", nil); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := st.ProjectOfGroup("qq_official_bot_a", "g1"); !ok || got.DispatchAdminsList()[0] != "u2" {
		t.Fatalf("nil 名单不应清空管理员：%+v", got)
	}

	all, err := st.ListProjectGroups("proj_a")
	if err != nil || len(all) != 2 {
		t.Fatalf("ListProjectGroups = %+v, %v", all, err)
	}
	if err := st.UnmapGroup("qq_official_bot_b", "g2"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.ProjectOfGroup("qq_official_bot_b", "g2"); ok {
		t.Fatal("UnmapGroup 后不应再查到映射")
	}
	// 归档项目的映射不再算活跃。
	if err := st.ArchiveProject("proj_a"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.ProjectOfGroup("qq_official_bot_a", "g1"); ok {
		t.Fatal("归档项目的映射不应返回 ok")
	}
}

func Test任务台账生命周期(t *testing.T) {
	st, _ := openTemp(t)

	in := Task{
		TaskID: NewTaskID(), ProjectID: "proj_a", WorkspaceID: "qq_official_bot_a", GroupID: "g1",
		SourceMessageID: "m1", RequesterID: "u1", RequesterName: "张三",
		Title: "整理方案", Brief: "把上周群里定下的方案整理成实施计划",
	}
	task, err := st.UpsertTaskFromHarness(in)
	if err != nil {
		t.Fatalf("UpsertTaskFromHarness: %v", err)
	}
	if task.Status != TaskStatusPlanning || task.Kind != TaskKindTask || task.PlanVersion != 0 {
		t.Fatalf("新任务默认值不对：%+v", task)
	}
	// 同一 task_id 重复同步：幂等更新，不新增行，不覆盖未携带的字段。
	updated, err := st.UpsertTaskFromHarness(Task{
		TaskID: task.TaskID, Plan: "1. 做A\n2. 做B\n产物：文档a.md", PlanVersion: 1,
		DocName: "文档a.md", Status: TaskStatusPlanReview,
		// 故意留空 title/brief：不应被清掉。
	})
	if err != nil {
		t.Fatalf("upsert 更新: %v", err)
	}
	if updated.Title != "整理方案" || updated.Brief != in.Brief {
		t.Fatalf("未携带的字段被覆盖了：%+v", updated)
	}
	if updated.PlanVersion != 1 || updated.DocName != "文档a.md" || updated.Status != TaskStatusPlanReview {
		t.Fatalf("计划未写入：%+v", updated)
	}

	// 来源唯一键：同一来源消息重复投递不再建第二条任务（不传 task_id 时复用）。
	replay, err := st.UpsertTaskFromHarness(Task{
		ProjectID: "proj_a", WorkspaceID: "qq_official_bot_a", GroupID: "g1",
		SourceMessageID: "m1", RequesterID: "u1", Brief: "重复投递",
	})
	if err != nil {
		t.Fatal(err)
	}
	if replay.TaskID != task.TaskID {
		t.Fatalf("同一来源消息应复用 task_id：%s vs %s", replay.TaskID, task.TaskID)
	}
	all, _ := st.ListTasks(TaskFilter{WorkspaceID: "qq_official_bot_a", GroupID: "g1"})
	if len(all) != 1 {
		t.Fatalf("任务行数 = %d, want 1", len(all))
	}

	// 批准：只有 plan_review 且 doc_name 非空才能翻 executing。
	if err := st.ApproveTask(task.TaskID, "u1"); err != nil {
		t.Fatalf("ApproveTask: %v", err)
	}
	got, _, _ := st.GetTask(task.TaskID)
	if got.Status != TaskStatusExecuting || got.ApprovedBy != "u1" || got.StartedAt == 0 {
		t.Fatalf("批准结果不对：%+v", got)
	}
	if err := st.ApproveTask(task.TaskID, "u2"); err == nil {
		t.Fatal("非 plan_review 状态不应能再次批准")
	}

	if err := st.FinishTask(task.TaskID, TaskStatusSucceeded, "已完成", ""); err != nil {
		t.Fatal(err)
	}
	got, _, _ = st.GetTask(task.TaskID)
	if got.Status != TaskStatusSucceeded || got.ResultSummary != "已完成" || got.EndedAt == 0 {
		t.Fatalf("结束结果不对：%+v", got)
	}

	// 终报幂等：只有第一次写入成功。
	changed, err := st.MarkReported(task.TaskID, "rep-1")
	if err != nil || !changed {
		t.Fatalf("首次 MarkReported = %v, %v", changed, err)
	}
	changed, err = st.MarkReported(task.TaskID, "rep-2")
	if err != nil || changed {
		t.Fatalf("重复 MarkReported 不应再改：%v, %v", changed, err)
	}
	got, _, _ = st.GetTask(task.TaskID)
	if got.ReportMessageID != "rep-1" {
		t.Fatalf("report_message_id = %q", got.ReportMessageID)
	}

	// 项目查询任务：kind=project_query，doc_name 为空，默认 status=querying。
	query, err := st.UpsertTaskFromHarness(Task{
		ProjectID: "proj_a", WorkspaceID: "qq_official_bot_a", GroupID: "g1",
		SourceMessageID: "m2", RequesterID: "u2", Kind: TaskKindProjectQuery, Brief: "上周确认了哪些接口变更",
	})
	if err != nil {
		t.Fatal(err)
	}
	if query.Status != TaskStatusQuerying || query.Kind != TaskKindProjectQuery || query.DocName != "" {
		t.Fatalf("查询任务默认值不对：%+v", query)
	}

	running, err := st.ListRunningTasks("qq_official_bot_a", "g1")
	if err != nil || len(running) != 1 || running[0].TaskID != query.TaskID {
		t.Fatalf("ListRunningTasks = %+v, %v", running, err)
	}
	// 事件追加 + 非法 JSON 包装为 {"text":...}。
	if err := st.AppendTaskEvent(task.TaskID, "plan_posted", `{"plan_version":1}`); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendTaskEvent(task.TaskID, "note", "纯文本"); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListTaskEvents(task.TaskID)
	if err != nil || len(events) != 2 || events[0].Detail != `{"plan_version":1}` || events[1].Detail != `{"text":"纯文本"}` {
		t.Fatalf("ListTaskEvents = %+v, %v", events, err)
	}
}

func Test群文件入站下载与项目检索(t *testing.T) {
	_, scope := openTemp(t)
	st := scope.Store()
	if _, err := st.SaveProject(Project{ProjectID: "proj_a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Scope("qq_official_bot_a").SaveProfile(WorkspaceProfile{Platform: "qq", AccountKind: "official_bot", Account: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_a", "qq_official_bot_a", "g1", nil); err != nil {
		t.Fatal(err)
	}

	row, err := st.UpsertMessageFile(MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1",
		SenderID: "u1", SenderName: "张三", TS: 100,
		FileName: "方案.md", SourceURL: "https://example.com/a", PlatformFileID: "pf1",
	})
	if err != nil {
		t.Fatalf("UpsertMessageFile: %v", err)
	}
	if row.Status != FileStatusPending || row.FileID() == "" {
		t.Fatalf("入站应为 pending：%+v", row)
	}
	// 幂等：同一 (workspace, group, message, file_index) 不新增行。
	if _, err := st.UpsertMessageFile(MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1",
		FileName: "方案.md", SourceURL: "https://example.com/a2", PlatformFileID: "pf1",
	}); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListMessageFiles("qq_official_bot_a", "g1", "", 10); len(list) != 1 {
		t.Fatalf("重复入站不应新增行：%+v", list)
	}

	pending, err := st.ListPendingMessageFiles(10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPendingMessageFiles = %+v, %v", pending, err)
	}
	if err := st.MarkFileDownloadingByID(pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkFileDownloadedByID(pending[0].ID, "/data/proj_a/g1/m1/方案.md", "abc123", 12, "text/markdown"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.FileByID(row.FileID())
	if err != nil || !ok || got.Status != FileStatusDownloaded || got.SHA256 != "abc123" || got.LocalPath == "" {
		t.Fatalf("回填本地副本结果不对：%+v, ok=%v, err=%v", got, ok, err)
	}
	if pending, _ := st.ListPendingMessageFiles(10); len(pending) != 0 {
		t.Fatalf("下载完成后不应再算待下载：%+v", pending)
	}
	// 重复入站不能把已下载状态覆盖回 pending。
	if _, err := st.UpsertMessageFile(MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1", FileName: "方案.md",
	}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := st.FileByID(row.FileID()); got.Status != FileStatusDownloaded || got.LocalPath == "" {
		t.Fatalf("已下载副本被重复入站覆盖：%+v", got)
	}

	// 映射项目的群文件列表 / 检索（含按来源消息正文检索）。
	files, err := st.ListProjectFiles("proj_a", "qq_official_bot_a", "g1", 10)
	if err != nil || len(files) != 1 || files[0].FileName != "方案.md" {
		t.Fatalf("ListProjectFiles = %+v, %v", files, err)
	}
	// 同项目映射的另一个群窗口看不到 g1 的文件。
	if other, err := st.ListProjectFiles("proj_a", "qq_official_bot_a", "g_other", 10); err != nil || len(other) != 0 {
		t.Fatalf("其他群窗口 ListProjectFiles 应为空：%+v, %v", other, err)
	}
	hits, err := st.SearchProjectFiles("proj_a", "qq_official_bot_a", "g1", "方案", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("SearchProjectFiles = %+v, %v", hits, err)
	}
	// 同项目其他群、别的项目都查不到。
	if hits, _ := st.SearchProjectFiles("proj_a", "qq_official_bot_a", "g2", "方案", 10); len(hits) != 0 {
		t.Fatalf("同项目其他群不应查到群文件：%+v", hits)
	}
	if hits, _ := st.SearchProjectFiles("proj_other", "qq_official_bot_a", "g1", "方案", 10); len(hits) != 0 {
		t.Fatalf("跨项目不应查到群文件：%+v", hits)
	}

	// 失败标记与重试。
	failed, err := st.UpsertMessageFile(MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m2", FileName: "b.pdf", SourceURL: "https://example.com/b",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkFileFailedByID(failed.ID, "timeout"); err != nil {
		t.Fatal(err)
	}
	if pending, _ := st.ListPendingMessageFiles(10); len(pending) != 1 || pending[0].MessageID != "m2" {
		t.Fatalf("失败文件应可重试：%+v", pending)
	}
}

func Test任务产物与云文档发布(t *testing.T) {
	st, _ := openTemp(t)
	art, err := st.UpsertArtifact(TaskArtifact{
		TaskID: "t_1", ProjectID: "proj_a", DocName: "文档a.md",
		FileName: "文档a.md", Mime: "text/markdown", Size: 10, SHA256: "h1",
		LocalPath: "/data/artifacts/t_1/文档a.md",
	})
	if err != nil {
		t.Fatalf("UpsertArtifact: %v", err)
	}
	if art.ArtifactID == "" || art.PublishStatus != PublishPending || art.Provider != "feishu_docs" {
		t.Fatalf("产物默认值不对：%+v", art)
	}
	// 同 (task_id, doc_name) 幂等：复用 artifact_id。
	again, err := st.UpsertArtifact(TaskArtifact{
		TaskID: "t_1", ProjectID: "proj_a", DocName: "文档a.md",
		FileName: "文档a.md", SHA256: "h1", LocalPath: "/data/artifacts/t_1/文档a.md",
	})
	if err != nil || again.ArtifactID != art.ArtifactID {
		t.Fatalf("重复登记应复用 artifact_id：%+v vs %s, %v", again, art.ArtifactID, err)
	}

	if err := st.MarkArtifactPublished(art.ArtifactID, "feishu_docs", "doc123", "https://feishu.example/doc123", "tenant_readable"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetArtifact(art.ArtifactID)
	if err != nil || !ok || got.PublishStatus != PublishPublished || got.CloudURL == "" || got.CloudDocID != "doc123" {
		t.Fatalf("发布回写不对：%+v, %v", got, err)
	}

	// 内容变化：重置为 pending 并清掉上次发布结果。
	if _, err := st.UpsertArtifact(TaskArtifact{
		TaskID: "t_1", ProjectID: "proj_a", DocName: "文档a.md",
		FileName: "文档a.md", SHA256: "h2", LocalPath: "/data/artifacts/t_1/文档a.md",
	}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = st.GetArtifact(art.ArtifactID)
	if got.PublishStatus != PublishPending || got.CloudURL != "" || got.CloudDocID != "" {
		t.Fatalf("内容变化应重置发布状态：%+v", got)
	}

	// 发布失败与重试列表。
	if err := st.MarkArtifactPublishFailed(art.ArtifactID, "feishu 500"); err != nil {
		t.Fatal(err)
	}
	pending, err := st.ListPendingArtifacts(10)
	if err != nil || len(pending) != 1 || pending[0].Error != "feishu 500" {
		t.Fatalf("ListPendingArtifacts = %+v, %v", pending, err)
	}
	// 多产物批量读取保持输入顺序。
	other, err := st.UpsertArtifact(TaskArtifact{
		TaskID: "t_1", ProjectID: "proj_a", DocName: "文档b.md",
		FileName: "文档b.md", SHA256: "h3", LocalPath: "/data/artifacts/t_1/文档b.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := st.ListTaskArtifacts("t_1")
	if len(list) != 2 {
		t.Fatalf("ListTaskArtifacts = %+v", list)
	}
	batch, err := st.ArtifactsByIDs([]string{other.ArtifactID, art.ArtifactID, "art_missing"})
	if err != nil || len(batch) != 2 || batch[0].ArtifactID != other.ArtifactID || batch[1].ArtifactID != art.ArtifactID {
		t.Fatalf("ArtifactsByIDs = %+v, %v", batch, err)
	}
}

// Test新表唯一约束 幂等键由唯一索引兜底，绕过应用层直接插重复行必须失败。
func Test新表唯一约束(t *testing.T) {
	st, _ := openTemp(t)
	if _, err := st.SaveProject(Project{ProjectID: "proj_a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	dup := `INSERT INTO project_groups (project_id, workspace_id, group_id, dispatch_admins, created_at, updated_at)
		VALUES ('proj_a','w1','g1','[]',1,1)`
	if err := st.db.Exec(dup).Error; err != nil {
		t.Fatalf("首次插入应成功：%v", err)
	}
	if err := st.db.Exec(dup).Error; err == nil {
		t.Fatal("(workspace_id, group_id) 唯一约束未生效")
	}
	if err := st.db.Exec(`INSERT INTO group_settings (workspace_id, group_id, created_at, updated_at) VALUES ('w1','g1',1,1)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Exec(`INSERT INTO group_settings (workspace_id, group_id, created_at, updated_at) VALUES ('w1','g1',1,1)`).Error; err == nil {
		t.Fatal("group_settings 唯一约束未生效")
	}
	if err := st.db.Exec(`INSERT INTO tasks (task_id, project_id, workspace_id, group_id, source_message_id, requester_id, brief, created_at, updated_at)
		VALUES ('t_1','p','w1','g1','m1','u1','x',1,1)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.db.Exec(`INSERT INTO tasks (task_id, project_id, workspace_id, group_id, source_message_id, requester_id, brief, created_at, updated_at)
		VALUES ('t_1','p','w1','g1','m1','u1','x',1,1)`).Error; err == nil {
		t.Fatal("tasks.task_id 唯一约束未生效")
	}
}

// Test新表跨重启持久化 重启后项目、任务、群配置、产物都还在。
func Test新表跨重启持久化(t *testing.T) {
	cfg := testutil.Database(t)
	st, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveProject(Project{ProjectID: "proj_a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupChatEnabled("w1", "g1", true); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRecordOnly("w1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertTaskFromHarness(Task{
		TaskID: "t_1", ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1",
		SourceMessageID: "m1", RequesterID: "u1", Brief: "x", DocName: "文档a.md", Status: TaskStatusExecuting,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if p, ok, _ := reopened.GetProject("proj_a"); !ok || p.Name != "A" {
		t.Fatalf("项目未持久化：%+v", p)
	}
	if !reopened.Scope("w1").GroupChatEnabled("g1") {
		t.Fatal("group_settings 未持久化")
	}
	if !reopened.RecordOnly("w1") {
		t.Fatal("workspace_settings 未持久化")
	}
	if task, ok, _ := reopened.GetTask("t_1"); !ok || task.DocName != "文档a.md" {
		t.Fatalf("任务未持久化：%+v", task)
	}
}

// Test任务来源唯一冲突返回明确错误 同一条入站消息再次派发新 task_id 时不能冒成数据库 500：
// 返回 ErrTaskSourceConflict 并带回已有任务（handler 据此返回 409）。
func Test任务来源唯一冲突返回明确错误(t *testing.T) {
	st, _ := openTemp(t)
	first, err := st.UpsertTaskFromHarness(Task{
		TaskID: "q_old", ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1",
		SourceMessageID: "m1", Kind: TaskKindProjectQuery, Status: TaskStatusQuerying, Brief: "查进程",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.UpsertTaskFromHarness(Task{
		TaskID: "q_new", ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1",
		SourceMessageID: "m1", Kind: TaskKindProjectQuery, Status: TaskStatusQuerying, Brief: "重复派发",
	})
	if !errors.Is(err, ErrTaskSourceConflict) {
		t.Fatalf("应返回 ErrTaskSourceConflict，实际 err=%v", err)
	}
	if got.TaskID != first.TaskID {
		t.Fatalf("冲突时应返回已存在任务 %q，实际 %q", first.TaskID, got.TaskID)
	}
	all, _ := st.ListTasks(TaskFilter{WorkspaceID: "w1", GroupID: "g1"})
	if len(all) != 1 {
		t.Fatalf("不应写入第二条任务，实际 %d 条", len(all))
	}
	if _, err := st.UpsertTaskFromHarness(Task{
		TaskID: "q_2", ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1",
		SourceMessageID: "m2", Kind: TaskKindProjectQuery, Brief: "另一问",
	}); err != nil {
		t.Fatalf("不同来源消息应能正常创建：%v", err)
	}

	// 孤儿任务：结束回调（只有 task_id/status）先插入空来源行，之后带完整来源的同源同步
	// 走 Update 改 source_message_id 也会撞唯一键，同样应返回冲突而不是 500。
	if _, err := st.UpsertTaskFromHarness(Task{TaskID: "q_orphan", Status: TaskStatusFailed, ResultSummary: "failed"}); err != nil {
		t.Fatalf("孤儿任务回调应能落库：%v", err)
	}
	got, err = st.UpsertTaskFromHarness(Task{
		TaskID: "q_orphan", ProjectID: "proj_a", WorkspaceID: "w1", GroupID: "g1",
		SourceMessageID: "m1", Kind: TaskKindProjectQuery, Status: TaskStatusQuerying, Brief: "补发完整来源",
	})
	if !errors.Is(err, ErrTaskSourceConflict) {
		t.Fatalf("孤儿任务补全来源撞唯一键应返回 ErrTaskSourceConflict，实际 err=%v", err)
	}
	if got.TaskID != first.TaskID {
		t.Fatalf("应返回已有来源任务 %q，实际 %q", first.TaskID, got.TaskID)
	}
}
