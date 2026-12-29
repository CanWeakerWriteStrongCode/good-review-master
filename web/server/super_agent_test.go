package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/secretbox"
	"good-review-master/state"
	"good-review-master/workspace"

	"github.com/gin-gonic/gin"
)

type apiEnvelope struct {
	Code int             `json:"code"`
	Err  string          `json:"err"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type adminTestEnv struct {
	server *Server
	mgr    *workspace.Manager
	engine *gin.Engine
}

func newAdminTestEnv(t *testing.T) *adminTestEnv {
	t.Helper()
	dir := t.TempDir()
	system := filepath.Join(dir, "prompt_system.yaml")
	if err := os.WriteFile(system, []byte("cmd: {}\nrules: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{MaxCacheMsg: 10, Database: testutil.Database(t), CredentialKey: "test-credential-key", HarnessToken: "test-harness-token"}
	snapshot := staticSnapshot(cfg)
	mgr, err := workspace.New(snapshot, system, filepath.Join(dir, "prompt_custom.yaml"),
		testutil.NewFakeLLM(), nil, nil, context.Background())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	t.Cleanup(mgr.Close)

	s := &Server{cfg: snapshot, workspaces: mgr}
	locales := newTestLocales(t)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(RecoveryMiddleware(locales))
	api := engine.Group("/api")
	api.Use(ErrorHandler(locales))
	api.GET("/projects", s.handleAPIProjects())
	api.POST("/projects", s.handleAPICreateProject())
	api.GET("/projects/:pid", s.handleAPIProject())
	api.PUT("/projects/:pid", s.handleAPIUpdateProject())
	api.POST("/projects/:pid/archive", s.handleAPIArchiveProject())
	api.DELETE("/projects/:pid", s.handleAPIDeleteProject())
	api.POST("/object-storage/test", s.handleAPIObjectStorageTest())
	api.GET("/gitproxy/audits", s.handleAPIGitProxyAudits())
	api.POST("/projects/:pid/groups", s.handleAPIMapGroup())
	api.DELETE("/projects/:pid/groups/:wid/:gid", s.handleAPIUnmapGroup())
	api.GET("/group-settings", s.handleAPIGroupSettings())
	api.GET("/group-settings/:wid/:gid/members", s.handleAPIGroupMembers())
	api.PUT("/group-settings/:wid/:gid", s.handleAPIUpdateGroupSettings())
	api.GET("/workspace-settings", s.handleAPIWorkspaceSettings())
	api.PUT("/workspace-settings/:wid", s.handleAPIUpdateWorkspaceSettings())
	return &adminTestEnv{server: s, mgr: mgr, engine: engine}
}

func (e *adminTestEnv) do(t *testing.T, method, path string, body any) apiEnvelope {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.engine.ServeHTTP(rec, req)
	var env apiEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s %s 响应不是 JSON：%s", method, path, rec.Body.String())
	}
	return env
}

func decodeData[T any](t *testing.T, env apiEnvelope) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(env.Data, &out); err != nil {
		t.Fatalf("解析 data 失败：%v（%s）", err, string(env.Data))
	}
	return out
}

func objectStorageFixture() map[string]any {
	return map[string]any{
		"provider":          "minio",
		"endpoint":          "http://minio.internal:9000",
		"bucket":            "team-docs",
		"prefix":            "docs",
		"access_key_id":     "minio-ak",
		"secret_access_key": "minio-secret",
	}
}

func Test项目管理接口增改查归档(t *testing.T) {
	e := newAdminTestEnv(t)

	env := e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_a",
		"name":       "项目A",
		"knowledge":  map[string]any{"type": "object_storage", "storage": objectStorageFixture()},
		"publish":    map[string]any{"folder_token": "fld-1"},
	})
	if env.Code != 200 {
		t.Fatalf("创建项目失败：%+v", env)
	}
	created := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	if created.ProjectID != "proj_a" || created.Name != "项目A" || created.Status != "active" {
		t.Fatalf("项目创建结果不对：%+v", created)
	}
	if created.Knowledge.Type != "object_storage" || created.Knowledge.Storage == nil ||
		created.Knowledge.Storage.Prefix != "docs/" || !created.Knowledge.Storage.HasSecretKey {
		t.Fatalf("knowledge 未保存或脱敏视图不对：%+v", created.Knowledge)
	}
	// publish 未写 provider/permission_scope 时补默认值。
	if created.Publish.Provider != "feishu_docs" || created.Publish.FolderToken != "fld-1" ||
		created.Publish.PermissionScope != "tenant_readable" {
		t.Fatalf("publish 默认值不对：%+v", created.Publish)
	}

	// 非法配置被拒。
	cases := []struct {
		name string
		body map[string]any
	}{
		{"缺项目名", map[string]any{"project_id": "proj_x"}},
		{"缺 project_id", map[string]any{"name": "X"}},
		{"重复 project_id", map[string]any{"project_id": "proj_a", "name": "X"}},
		{"非法 project_id", map[string]any{"project_id": "bad id!", "name": "X"}},
		{"project_id 带短横线", map[string]any{"project_id": "proj-x", "name": "X"}},
		{"local_docs 已弃用", map[string]any{"name": "X", "knowledge": map[string]any{"type": "local_docs", "path": "D:/docs"}}},
		{"object_storage 缺 storage", map[string]any{"name": "X", "knowledge": map[string]any{"type": "object_storage"}}},
		{"object_storage 带本地 path", map[string]any{"name": "X", "knowledge": map[string]any{"type": "object_storage", "path": "D:/docs", "storage": objectStorageFixture()}}},
		{"rag 缺 base_url", map[string]any{"name": "X", "knowledge": map[string]any{"type": "rag"}}},
		{"未知 knowledge 类型", map[string]any{"name": "X", "knowledge": map[string]any{"type": "wiki"}}},
		{"非法 repo_url", map[string]any{"name": "X", "knowledge": map[string]any{"repo_url": "ftp://bad/repo"}}},
		{"repo_url 内嵌密码", map[string]any{"name": "X", "knowledge": map[string]any{"repo_url": "https://u:p@github.com/org/repo.git"}}},
		{"repo_url 带空白", map[string]any{"name": "X", "knowledge": map[string]any{"repo_url": "https://github.com/org/repo.git --evil"}}},
		{"非法 repo_ref", map[string]any{"name": "X", "knowledge": map[string]any{"repo_url": "https://github.com/org/repo.git", "repo_ref": "-c"}}},
		{"未知 publish provider", map[string]any{"name": "X", "publish": map[string]any{"provider": "unknown"}}},
		{"knowledge 不是对象", map[string]any{"name": "X", "knowledge": "not-json"}},
	}
	for _, tc := range cases {
		if env := e.do(t, http.MethodPost, "/api/projects", tc.body); env.Code != int(CodeProjectInvalid) {
			t.Fatalf("%s：期望 %d，实际 %+v", tc.name, CodeProjectInvalid, env)
		}
	}

	// 更新只改传入的字段，knowledge/publish 保留。
	env = e.do(t, http.MethodPut, "/api/projects/"+created.ProjectID, map[string]any{"name": "项目A改"})
	if env.Code != 200 {
		t.Fatalf("更新项目失败：%+v", env)
	}
	updated := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	if updated.Name != "项目A改" || updated.Knowledge.Storage == nil || updated.Knowledge.Storage.Bucket != "team-docs" || updated.Publish.FolderToken != "fld-1" {
		t.Fatalf("更新覆盖了未传字段：%+v", updated)
	}

	// 列表 + 详情。
	env = e.do(t, http.MethodGet, "/api/projects", nil)
	list := decodeData[struct {
		Projects []ProjectView `json:"projects"`
	}](t, env)
	if len(list.Projects) != 1 || list.Projects[0].ProjectID != created.ProjectID {
		t.Fatalf("项目列表 = %+v", list.Projects)
	}
	env = e.do(t, http.MethodGet, "/api/projects/"+created.ProjectID, nil)
	detail := decodeData[struct {
		Project ProjectView        `json:"project"`
		Groups  []ProjectGroupView `json:"groups"`
	}](t, env)
	if detail.Project.ProjectID != created.ProjectID || len(detail.Groups) != 0 {
		t.Fatalf("项目详情 = %+v", detail)
	}
	if env := e.do(t, http.MethodGet, "/api/projects/proj_missing", nil); env.Code != int(CodeProjectNotFound) {
		t.Fatalf("不存在的项目应返回 %d：%+v", CodeProjectNotFound, env)
	}

	// 归档：默认列表不再包含，include_archived=1 可见。
	if env := e.do(t, http.MethodPost, "/api/projects/"+created.ProjectID+"/archive", nil); env.Code != 200 {
		t.Fatalf("归档失败：%+v", env)
	}
	list = decodeData[struct {
		Projects []ProjectView `json:"projects"`
	}](t, e.do(t, http.MethodGet, "/api/projects", nil))
	if len(list.Projects) != 0 {
		t.Fatalf("归档后默认列表应为空：%+v", list.Projects)
	}
	list = decodeData[struct {
		Projects []ProjectView `json:"projects"`
	}](t, e.do(t, http.MethodGet, "/api/projects?include_archived=1", nil))
	if len(list.Projects) != 1 || list.Projects[0].Status != "archived" {
		t.Fatalf("include_archived 应返回归档项目：%+v", list.Projects)
	}

	// 只配置 repo_url（type 为空）也能保存，并与 object_storage 叠加保存。
	env = e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_repo",
		"name":       "仓库项目",
		"knowledge":  map[string]any{"repo_url": "https://github.com/org/repo.git"},
	})
	if env.Code != 200 {
		t.Fatalf("仅 repo_url 的项目应可保存：%+v", env)
	}
	repoOnly := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	if repoOnly.Knowledge.RepoURL != "https://github.com/org/repo.git" || repoOnly.Knowledge.Type != "" {
		t.Fatalf("repo_url 未保存：%+v", repoOnly.Knowledge)
	}
	env = e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_both",
		"name":       "组合项目",
		"knowledge": map[string]any{
			"type":      "object_storage",
			"storage":   objectStorageFixture(),
			"repo_url":  "git@git.example.com:team/repo.git",
			"repo_ref":  "main",
			"repo_path": "docs",
		},
	})
	if env.Code != 200 {
		t.Fatalf("object_storage + repo_url 应可保存：%+v", env)
	}
	both := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	if both.Knowledge.Type != "object_storage" || both.Knowledge.RepoURL != "git@git.example.com:team/repo.git" ||
		both.Knowledge.RepoRef != "main" || both.Knowledge.RepoPath != "docs" {
		t.Fatalf("组合 knowledge 未保存：%+v", both.Knowledge)
	}

	// 删除。
	if env := e.do(t, http.MethodDelete, "/api/projects/"+created.ProjectID, nil); env.Code != 200 {
		t.Fatalf("删除失败：%+v", env)
	}
	if env := e.do(t, http.MethodDelete, "/api/projects/"+created.ProjectID, nil); env.Code != int(CodeProjectNotFound) {
		t.Fatalf("重复删除应返回 %d：%+v", CodeProjectNotFound, env)
	}
}

func Test项目级仓库凭据保存与脱敏(t *testing.T) {
	e := newAdminTestEnv(t)
	store := e.server.stateStore()
	const token = "ghp_super_secret_token"
	const fakeKey = "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaA==\n-----END OPENSSH PRIVATE KEY-----"

	env := e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_cred",
		"name":       "私有仓库项目",
		"knowledge": map[string]any{
			"repo_url":        "https://git.example.com/team/repo.git",
			"repo_credential": map[string]any{"type": "token", "token": token},
		},
	})
	if env.Code != 200 {
		t.Fatalf("保存 token 凭据失败：%+v", env)
	}
	if strings.Contains(string(env.Data), token) {
		t.Fatalf("项目接口响应不应返回 Token 明文：%s", string(env.Data))
	}
	created := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	if created.Knowledge.RepoCredential == nil || created.Knowledge.RepoCredential.Type != "token" ||
		!created.Knowledge.RepoCredential.HasToken || created.Knowledge.RepoCredential.Username != "oauth2" {
		t.Fatalf("凭据视图不对：%+v", created.Knowledge.RepoCredential)
	}
	project, ok, err := store.GetProject("proj_cred")
	if err != nil || !ok {
		t.Fatalf("读取项目失败：%v", err)
	}
	cred := project.KnowledgeConfig().RepoCredential
	if cred == nil || !secretbox.IsEncrypted(cred.Token) || strings.Contains(project.Knowledge, token) {
		t.Fatalf("项目 JSON 中的 token 应加密落库：%+v", cred)
	}
	if plain, decErr := secretbox.Decrypt(secretbox.DeriveKey("test-credential-key"), cred.Token); decErr != nil || plain != token {
		t.Fatalf("落库密文解密后应还原 token：%v", decErr)
	}
	savedCipher := cred.Token

	// 编辑时 Token 留空：沿用已保存的 Token。
	env = e.do(t, http.MethodPut, "/api/projects/proj_cred", map[string]any{
		"knowledge": map[string]any{
			"repo_url":        "https://git.example.com/team/repo.git",
			"repo_credential": map[string]any{"type": "token", "token": ""},
		},
	})
	if env.Code != 200 {
		t.Fatalf("留空 Token 更新失败：%+v", env)
	}
	project, _, _ = store.GetProject("proj_cred")
	if cred := project.KnowledgeConfig().RepoCredential; cred == nil || cred.Token != savedCipher {
		t.Fatalf("留空 Token 应原样沿用旧密文：%+v", cred)
	}

	// 切换为 SSH 私钥：响应只暴露 has_private_key，不回传私钥。
	env = e.do(t, http.MethodPut, "/api/projects/proj_cred", map[string]any{
		"knowledge": map[string]any{
			"repo_url":        "git@git.example.com:team/repo.git",
			"repo_credential": map[string]any{"type": "ssh_key", "private_key": fakeKey},
		},
	})
	if env.Code != 200 {
		t.Fatalf("保存 SSH 私钥失败：%+v", env)
	}
	if strings.Contains(string(env.Data), "BEGIN OPENSSH") {
		t.Fatalf("项目接口响应不应返回私钥明文：%s", string(env.Data))
	}
	updated := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	credView := updated.Knowledge.RepoCredential
	if credView == nil || credView.Type != "ssh_key" || !credView.HasPrivateKey || credView.HasToken {
		t.Fatalf("SSH 凭据视图不对：%+v", credView)
	}

	// 不传 repo_credential = 清空凭据。
	env = e.do(t, http.MethodPut, "/api/projects/proj_cred", map[string]any{
		"knowledge": map[string]any{"repo_url": "git@git.example.com:team/repo.git"},
	})
	if env.Code != 200 {
		t.Fatalf("清空凭据失败：%+v", env)
	}
	project, _, _ = store.GetProject("proj_cred")
	if project.KnowledgeConfig().RepoCredential != nil {
		t.Fatalf("不传 repo_credential 应清空凭据：%+v", project.KnowledgeConfig().RepoCredential)
	}
	cleared := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	if cleared.Knowledge.RepoCredential != nil {
		t.Fatalf("清空后视图不应有凭据：%+v", cleared.Knowledge.RepoCredential)
	}

	// 非法组合被拒。
	badCases := []struct {
		name      string
		knowledge map[string]any
	}{
		{"token 配 SSH 地址", map[string]any{
			"repo_url":        "git@git.example.com:team/repo.git",
			"repo_credential": map[string]any{"type": "token", "token": "tok"},
		}},
		{"SSH 私钥配 HTTPS 地址", map[string]any{
			"repo_url":        "https://git.example.com/team/repo.git",
			"repo_credential": map[string]any{"type": "ssh_key", "private_key": fakeKey},
		}},
		{"token 缺失", map[string]any{
			"repo_url":        "https://git.example.com/team/repo.git",
			"repo_credential": map[string]any{"type": "token"},
		}},
		{"未知凭据类型", map[string]any{
			"repo_url":        "https://git.example.com/team/repo.git",
			"repo_credential": map[string]any{"type": "basic", "token": "tok"},
		}},
		{"没有仓库地址却配凭据", map[string]any{
			"repo_credential": map[string]any{"type": "token", "token": "tok"},
		}},
		{"带口令的私钥", map[string]any{
			"repo_url":        "git@git.example.com:team/repo.git",
			"repo_credential": map[string]any{"type": "ssh_key", "private_key": "-----BEGIN ENCRYPTED PRIVATE KEY-----\nabc\n-----END ENCRYPTED PRIVATE KEY-----"},
		}},
		{"repo_credential 缺少 type", map[string]any{
			"repo_url":        "https://git.example.com/team/repo.git",
			"repo_credential": map[string]any{"token": "tok"},
		}},
	}
	for _, tc := range badCases {
		if env := e.do(t, http.MethodPut, "/api/projects/proj_cred", map[string]any{"knowledge": tc.knowledge}); env.Code != int(CodeProjectInvalid) {
			t.Fatalf("%s：期望 %d，实际 %+v", tc.name, CodeProjectInvalid, env)
		}
	}
}

func Test群映射与同物理群唯一校验(t *testing.T) {
	e := newAdminTestEnv(t)
	// 两个机器人账号：不同平台的唯一校验需要 workspace_profile.platform。
	if _, err := e.mgr.ResolveOrCreate("qq", workspace.AccountKindOfficialBot, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.mgr.ResolveOrCreate("qq", workspace.AccountKindOfficialBot, "b"); err != nil {
		t.Fatal(err)
	}
	env := e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_a", "name": "项目A",
	})
	if env.Code != 200 {
		t.Fatalf("创建项目失败：%+v", env)
	}

	// 映射群并规范化派活管理员名单。
	env = e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": "qq_official_bot_a", "group_id": "g1",
		"dispatch_admins": []string{" u1 ", "u1", "", "u2"},
	})
	if env.Code != 200 {
		t.Fatalf("映射群失败：%+v", env)
	}
	group := decodeData[struct {
		Group ProjectGroupView `json:"group"`
	}](t, env).Group
	if len(group.DispatchAdmins) != 2 || group.DispatchAdmins[0] != "u1" || group.DispatchAdmins[1] != "u2" {
		t.Fatalf("dispatch_admins 应去空去重：%+v", group)
	}

	// 同平台同一群第二个账号映射被拒。
	if env := e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": "qq_official_bot_b", "group_id": "g1",
	}); env.Code != int(CodeProjectMapConflict) {
		t.Fatalf("同物理群第二机器人映射应返回 %d：%+v", CodeProjectMapConflict, env)
	}
	// 不同群可以映射。
	if env := e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": "qq_official_bot_b", "group_id": "g2",
	}); env.Code != 200 {
		t.Fatalf("不同群应可映射：%+v", env)
	}
	// 缺参数被拒。
	if env := e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": "qq_official_bot_a",
	}); env.Code != int(CodeSettingsInvalid) {
		t.Fatalf("缺 group_id 应返回 %d：%+v", CodeSettingsInvalid, env)
	}
	// 项目不存在。
	if env := e.do(t, http.MethodPost, "/api/projects/proj_missing/groups", map[string]any{
		"workspace_id": "qq_official_bot_a", "group_id": "g3",
	}); env.Code != int(CodeProjectNotFound) {
		t.Fatalf("映射到不存在的项目应返回 %d：%+v", CodeProjectNotFound, env)
	}

	// 不传 dispatch_admins：保留旧名单；传空数组：清空。
	env = e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": "qq_official_bot_a", "group_id": "g1",
	})
	if got := decodeData[struct {
		Group ProjectGroupView `json:"group"`
	}](t, env).Group; len(got.DispatchAdmins) != 2 {
		t.Fatalf("未传名单应保留：%+v", got)
	}
	env = e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": "qq_official_bot_a", "group_id": "g1", "dispatch_admins": []string{},
	})
	if got := decodeData[struct {
		Group ProjectGroupView `json:"group"`
	}](t, env).Group; len(got.DispatchAdmins) != 0 {
		t.Fatalf("传空数组应清空名单：%+v", got)
	}

	// 详情带出群映射。
	detail := decodeData[struct {
		Groups []ProjectGroupView `json:"groups"`
	}](t, e.do(t, http.MethodGet, "/api/projects/proj_a", nil))
	if len(detail.Groups) != 2 {
		t.Fatalf("项目详情应列出两个群映射：%+v", detail.Groups)
	}

	// 解除映射；重复解除报业务错误。
	if env := e.do(t, http.MethodDelete, "/api/projects/proj_a/groups/qq_official_bot_b/g2", nil); env.Code != 200 {
		t.Fatalf("解除映射失败：%+v", env)
	}
	if env := e.do(t, http.MethodDelete, "/api/projects/proj_a/groups/qq_official_bot_b/g2", nil); env.Code != int(CodeSettingsInvalid) {
		t.Fatalf("重复解除应返回 %d：%+v", CodeSettingsInvalid, env)
	}

	// 归档项目不能映射新群。
	if env := e.do(t, http.MethodPost, "/api/projects/proj_a/archive", nil); env.Code != 200 {
		t.Fatalf("归档失败：%+v", env)
	}
	if env := e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": "qq_official_bot_a", "group_id": "g9",
	}); env.Code != int(CodeProjectInvalid) {
		t.Fatalf("归档项目映射应返回 %d：%+v", CodeProjectInvalid, env)
	}
}

func Test群配置与账号配置接口(t *testing.T) {
	e := newAdminTestEnv(t)
	wsA, err := e.mgr.ResolveOrCreate("qq", workspace.AccountKindOfficialBot, "a")
	if err != nil || wsA == nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	wsA.EnsureGroup("g1")
	wsA.EnsureGroup("g2") // 尚未配置的群：应按默认值 0/0 出现

	// 项目 + 映射，验证列表里的项目归属。
	if env := e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_a", "name": "项目A",
	}); env.Code != 200 {
		t.Fatalf("创建项目失败：%+v", env)
	}
	if env := e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": wsA.ID, "group_id": "g1", "dispatch_admins": []string{"u1"},
	}); env.Code != 200 {
		t.Fatalf("映射失败：%+v", env)
	}

	// 未配置时：两个群都按默认 0/0 / 空名单展示。
	env := e.do(t, http.MethodGet, "/api/group-settings?workspace_id="+wsA.ID, nil)
	if env.Code != 200 {
		t.Fatalf("读取群配置失败：%+v", env)
	}
	list := decodeData[struct {
		Settings []GroupSettingView `json:"settings"`
	}](t, env)
	if len(list.Settings) != 2 {
		t.Fatalf("应列出两个群：%+v", list.Settings)
	}
	for _, item := range list.Settings {
		if item.ChatEnabled || item.TaskEnabled || len(item.CommandAdmins) != 0 || item.HarnessSessionID != "" {
			t.Fatalf("新群默认应为 0/0/空：%+v", item)
		}
		if item.GroupID == "g1" && (item.ProjectID != "proj_a" || len(item.DispatchAdmins) != 1 || item.DispatchAdmins[0] != "u1") {
			t.Fatalf("g1 应带出项目归属与派活管理员：%+v", item)
		}
	}

	// 更新群配置：chat_enabled / task_enabled / command_admins；与 #启动 写同一个字段。
	env = e.do(t, http.MethodPut, "/api/group-settings/"+wsA.ID+"/g1", map[string]any{
		"chat_enabled": true, "task_enabled": true, "command_admins": []string{"*"},
	})
	if env.Code != 200 {
		t.Fatalf("更新群配置失败：%+v", env)
	}
	setting := decodeData[struct {
		Setting GroupSettingView `json:"setting"`
	}](t, env).Setting
	if !setting.ChatEnabled || !setting.TaskEnabled || len(setting.CommandAdmins) != 1 || setting.CommandAdmins[0] != "*" {
		t.Fatalf("更新结果不对：%+v", setting)
	}
	// 落库到 group_settings（Router 读同一份）。
	scope := wsA.State
	if !scope.GroupChatEnabled("g1") || !scope.GroupTaskEnabled("g1") {
		t.Fatal("群开关未写入 group_settings")
	}
	if admins := scope.GroupCommandAdmins("g1"); len(admins) != 1 || admins[0] != "*" {
		t.Fatalf("command_admins 未写入：%v", admins)
	}
	// 部分更新：只关 chat_enabled，其他字段不动。
	env = e.do(t, http.MethodPut, "/api/group-settings/"+wsA.ID+"/g1", map[string]any{"chat_enabled": false})
	if env.Code != 200 {
		t.Fatalf("部分更新失败：%+v", env)
	}
	if scope.GroupChatEnabled("g1") || !scope.GroupTaskEnabled("g1") || len(scope.GroupCommandAdmins("g1")) != 1 {
		t.Fatal("部分更新影响了其他字段")
	}
	// 空 body 被拒。
	if env := e.do(t, http.MethodPut, "/api/group-settings/"+wsA.ID+"/g1", map[string]any{}); env.Code != int(CodeSettingsInvalid) {
		t.Fatalf("空更新应返回 %d：%+v", CodeSettingsInvalid, env)
	}
	// 缺 workspace_id / 未知账号。
	if env := e.do(t, http.MethodGet, "/api/group-settings", nil); env.Code != int(CodeSettingsInvalid) {
		t.Fatalf("缺 workspace_id 应返回 %d：%+v", CodeSettingsInvalid, env)
	}
	if env := e.do(t, http.MethodGet, "/api/group-settings?workspace_id=qq_missing", nil); env.Code != int(CodeWorkspaceNotFound) {
		t.Fatalf("未知账号应返回 %d：%+v", CodeWorkspaceNotFound, env)
	}

	// 账号配置：默认 record_only=false，更新后生效并反射到 state.db。
	env = e.do(t, http.MethodGet, "/api/workspace-settings", nil)
	if env.Code != 200 {
		t.Fatalf("读取账号配置失败：%+v", env)
	}
	wsList := decodeData[struct {
		Settings []WorkspaceSettingView `json:"settings"`
	}](t, env)
	if len(wsList.Settings) != 1 || wsList.Settings[0].WorkspaceID != wsA.ID || wsList.Settings[0].RecordOnly {
		t.Fatalf("账号配置列表不对：%+v", wsList.Settings)
	}
	env = e.do(t, http.MethodPut, "/api/workspace-settings/"+wsA.ID, map[string]any{"record_only": true})
	if env.Code != 200 {
		t.Fatalf("更新账号配置失败：%+v", env)
	}
	if !wsA.RecordOnly() {
		t.Fatal("record_only 未写入 workspace_settings")
	}
	env = e.do(t, http.MethodGet, "/api/workspace-settings", nil)
	wsList = decodeData[struct {
		Settings []WorkspaceSettingView `json:"settings"`
	}](t, env)
	if !wsList.Settings[0].RecordOnly {
		t.Fatalf("列表应反映新的 record_only：%+v", wsList.Settings)
	}
	if env := e.do(t, http.MethodPut, "/api/workspace-settings/"+wsA.ID, map[string]any{}); env.Code != int(CodeSettingsInvalid) {
		t.Fatalf("缺 record_only 应返回 %d：%+v", CodeSettingsInvalid, env)
	}
	if env := e.do(t, http.MethodPut, "/api/workspace-settings/qq_missing", map[string]any{"record_only": true}); env.Code != int(CodeWorkspaceNotFound) {
		t.Fatalf("未知账号应返回 %d：%+v", CodeWorkspaceNotFound, env)
	}
}

// 管理指令管理员下拉：只列当前群 members 表里已收录的人，群配置视图带出已选管理员的显示名。
func Test群成员列表接口供管理员下拉选择(t *testing.T) {
	e := newAdminTestEnv(t)
	wsA, err := e.mgr.ResolveOrCreate("qq", workspace.AccountKindOfficialBot, "a")
	if err != nil || wsA == nil {
		t.Fatalf("ResolveOrCreate: %v", err)
	}
	wsA.EnsureGroup("g1")
	wsA.EnsureGroup("g2")
	wsA.State.SaveMember("g1", "openid-zhang", "张三", "老张")
	wsA.State.SaveMember("g1", "openid-li", "李四", "")
	wsA.State.SaveMember("g2", "openid-wang", "王五", "")

	env := e.do(t, http.MethodGet, "/api/group-settings/"+wsA.ID+"/g1/members", nil)
	if env.Code != 200 {
		t.Fatalf("读取群成员失败：%+v", env)
	}
	list := decodeData[struct {
		Members []state.GroupMember `json:"members"`
	}](t, env)
	if len(list.Members) != 2 {
		t.Fatalf("g1 应只返回两个本群成员：%+v", list.Members)
	}
	names := make(map[string]string, len(list.Members))
	for _, m := range list.Members {
		if m.UserID == "" || m.Name == "" || m.MemberRef == "" {
			t.Fatalf("成员项字段不完整：%+v", m)
		}
		names[m.UserID] = m.Name
	}
	if names["openid-zhang"] != "老张" || names["openid-li"] != "李四" {
		t.Fatalf("成员显示名不对：%+v", names)
	}
	if _, ok := names["openid-wang"]; ok {
		t.Fatalf("不应返回别的群成员：%+v", names)
	}

	// 已选管理员里有成员表可查的人时，群配置视图带出显示名；查不到的不编造。
	if env := e.do(t, http.MethodPut, "/api/group-settings/"+wsA.ID+"/g1", map[string]any{
		"command_admins": []string{"openid-zhang", "openid-unknown"},
	}); env.Code != 200 {
		t.Fatalf("更新管理员失败：%+v", env)
	}
	env = e.do(t, http.MethodGet, "/api/group-settings?workspace_id="+wsA.ID, nil)
	if env.Code != 200 {
		t.Fatalf("读取群配置失败：%+v", env)
	}
	settings := decodeData[struct {
		Settings []GroupSettingView `json:"settings"`
	}](t, env)
	var g1 GroupSettingView
	for _, item := range settings.Settings {
		if item.GroupID == "g1" {
			g1 = item
		}
	}
	if g1.CommandAdminNames["openid-zhang"] != "老张" {
		t.Fatalf("管理员显示名未带出：%+v", g1.CommandAdminNames)
	}
	if _, ok := g1.CommandAdminNames["openid-unknown"]; ok {
		t.Fatalf("未知成员不应出现在显示名映射里：%+v", g1.CommandAdminNames)
	}

	// 派活管理员同样带出显示名（群配置视图 + 项目详情里的群映射）。
	if env := e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_a", "name": "项目A",
	}); env.Code != 200 {
		t.Fatalf("创建项目失败：%+v", env)
	}
	if env := e.do(t, http.MethodPost, "/api/projects/proj_a/groups", map[string]any{
		"workspace_id": wsA.ID, "group_id": "g1",
		"dispatch_admins": []string{"openid-li", "openid-unknown"},
	}); env.Code != 200 {
		t.Fatalf("映射失败：%+v", env)
	}
	env = e.do(t, http.MethodGet, "/api/group-settings?workspace_id="+wsA.ID, nil)
	settings = decodeData[struct {
		Settings []GroupSettingView `json:"settings"`
	}](t, env)
	g1 = GroupSettingView{}
	for _, item := range settings.Settings {
		if item.GroupID == "g1" {
			g1 = item
		}
	}
	if g1.DispatchAdminNames["openid-li"] != "李四" {
		t.Fatalf("派活管理员显示名未带出：%+v", g1.DispatchAdminNames)
	}
	if _, ok := g1.DispatchAdminNames["openid-unknown"]; ok {
		t.Fatalf("未知派活管理员不应出现在显示名映射里：%+v", g1.DispatchAdminNames)
	}
	env = e.do(t, http.MethodGet, "/api/projects/proj_a", nil)
	detail := decodeData[struct {
		Groups []ProjectGroupView `json:"groups"`
	}](t, env)
	if len(detail.Groups) != 1 || detail.Groups[0].DispatchAdminNames["openid-li"] != "李四" {
		t.Fatalf("项目详情派活管理员显示名未带出：%+v", detail.Groups)
	}

	if env := e.do(t, http.MethodGet, "/api/group-settings/qq_missing/g1/members", nil); env.Code != int(CodeWorkspaceNotFound) {
		t.Fatalf("未知账号应返回 %d：%+v", CodeWorkspaceNotFound, env)
	}
}

func Test项目对象存储凭据加密与连接测试(t *testing.T) {
	e := newAdminTestEnv(t)
	store := e.server.stateStore()

	const sk = "oss-super-secret-sk-9f8e7d"
	fakeS3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("list-type") != "2" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if strings.Contains(r.Header.Get("Authorization"), "deny-ak") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>access denied</Message></Error>`))
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>docs/guide.md</Key><Size>12</Size><ETag>"e1"</ETag></Contents></ListBucketResult>`))
	}))
	defer fakeS3.Close()

	storageCfg := map[string]any{
		"provider":          "aliyun_oss",
		"endpoint":          fakeS3.URL,
		"region":            "cn-hangzhou",
		"bucket":            "docs-bucket",
		"prefix":            "docs",
		"access_key_id":     "oss-ak-test",
		"secret_access_key": sk,
	}
	env := e.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_oss",
		"name":       "OSS 文档项目",
		"knowledge":  map[string]any{"type": "object_storage", "storage": storageCfg},
	})
	if env.Code != 200 {
		t.Fatalf("创建对象存储项目失败：%+v", env)
	}
	if strings.Contains(string(env.Data), sk) {
		t.Fatalf("接口响应泄露了 SecretAccessKey 明文：%s", env.Data)
	}
	created := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, env).Project
	if created.Knowledge.Storage == nil || !created.Knowledge.Storage.HasSecretKey ||
		created.Knowledge.Storage.Region != "cn-hangzhou" || created.Knowledge.Storage.Prefix != "docs/" {
		t.Fatalf("对象存储视图不对：%+v", created.Knowledge.Storage)
	}

	proj, ok, err := store.GetProject("proj_oss")
	if err != nil || !ok {
		t.Fatal("读取已存项目失败")
	}
	if strings.Contains(proj.Knowledge, sk) {
		t.Fatalf("state.db knowledge JSON 泄露了 SK 明文：%s", proj.Knowledge)
	}
	storedSK := proj.KnowledgeConfig().Storage.SecretAccessKey
	if !secretbox.IsEncrypted(storedSK) {
		t.Fatalf("SK 应以 enc:v1: 密文保存：%q", storedSK)
	}
	decCfg, err := state.DecryptProjectKnowledgeSecrets(proj.KnowledgeConfig(), secretbox.DeriveKey("test-credential-key"))
	if err != nil || decCfg.Storage.SecretAccessKey != sk {
		t.Fatalf("SK 密文无法还原：%v", err)
	}

	// SK 留空 + AK 不变：沿用已保存的 SK 密文。
	env = e.do(t, http.MethodPut, "/api/projects/proj_oss", map[string]any{
		"knowledge": map[string]any{
			"type": "object_storage",
			"storage": map[string]any{
				"provider": "aliyun_oss", "endpoint": fakeS3.URL, "region": "cn-hangzhou", "path_style": "path",
				"bucket": "docs-bucket", "prefix": "docs/", "access_key_id": "oss-ak-test", "secret_access_key": "",
			},
		},
	})
	if env.Code != 200 {
		t.Fatalf("SK 留空更新失败：%+v", env)
	}
	proj, _, _ = store.GetProject("proj_oss")
	if proj.KnowledgeConfig().Storage.SecretAccessKey != storedSK {
		t.Fatal("SK 留空时应原样保留旧密文")
	}

	// AK 变了但 SK 留空：拒绝，防止新 AK 错配旧 SK。
	env = e.do(t, http.MethodPut, "/api/projects/proj_oss", map[string]any{
		"knowledge": map[string]any{
			"type": "object_storage",
			"storage": map[string]any{
				"provider": "aliyun_oss", "endpoint": fakeS3.URL, "region": "cn-hangzhou", "path_style": "path",
				"bucket": "docs-bucket", "access_key_id": "new-ak", "secret_access_key": "",
			},
		},
	})
	if env.Code != int(CodeProjectInvalid) {
		t.Fatalf("更换 AK 但未填新 SK 应被拒绝：%+v", env)
	}

	// 连接测试：留空 SK 沿用该项目已保存密钥，成功列出样例文件。
	env = e.do(t, http.MethodPost, "/api/object-storage/test", map[string]any{
		"project_id": "proj_oss",
		"storage": map[string]any{
			"provider": "aliyun_oss", "endpoint": fakeS3.URL, "region": "cn-hangzhou", "path_style": "path",
			"bucket": "docs-bucket", "prefix": "docs", "access_key_id": "oss-ak-test",
		},
	})
	if env.Code != 200 {
		t.Fatalf("连接测试接口失败：%+v", env)
	}
	testRes := decodeData[struct {
		OK          bool     `json:"ok"`
		Error       string   `json:"error"`
		SampleCount int      `json:"sample_count"`
		SampleFiles []string `json:"sample_files"`
	}](t, env)
	if !testRes.OK || testRes.SampleCount != 1 || len(testRes.SampleFiles) != 1 || testRes.SampleFiles[0] != "guide.md" {
		t.Fatalf("连接测试结果不对：%+v", testRes)
	}

	// 无权限 bucket：ok=false 且错误信息可读。
	env = e.do(t, http.MethodPost, "/api/object-storage/test", map[string]any{
		"storage": map[string]any{
			"provider": "minio", "endpoint": fakeS3.URL, "bucket": "docs-bucket",
			"access_key_id": "deny-ak", "secret_access_key": "deny-sk",
		},
	})
	testRes2 := decodeData[struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}](t, env)
	if testRes2.OK || testRes2.Error == "" {
		t.Fatalf("连接失败应返回 ok=false 与 error：%+v", testRes2)
	}
}

func Test项目知识来源多标签并存保存(t *testing.T) {
	env := newAdminTestEnv(t)
	body := map[string]any{
		"project_id": "proj_multi_know",
		"name":       "多知识来源项目",
		"knowledge": map[string]any{
			"type":     "object_storage",
			"storage":  objectStorageFixture(),
			"base_url": "https://rag.example.com",
			"repo_url": "https://github.com/org/repo.git",
			"repo_ref": "main",
		},
	}
	res := env.do(t, http.MethodPost, "/api/projects", body)
	if res.Code != 200 {
		t.Fatalf("三种知识来源同时保存应成功：%+v", res)
	}
	proj := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, res).Project
	if proj.Knowledge.Type != "object_storage" || proj.Knowledge.Storage == nil ||
		proj.Knowledge.BaseURL != "https://rag.example.com" || proj.Knowledge.RepoURL != "https://github.com/org/repo.git" {
		t.Fatalf("并存 knowledge 未完整保存：%+v", proj.Knowledge)
	}
	res2 := env.do(t, http.MethodPut, "/api/projects/"+proj.ProjectID, map[string]any{
		"knowledge": map[string]any{"base_url": "https://rag.example.com"},
	})
	if res2.Code != 200 {
		t.Fatalf("仅 RAG 保存失败：%+v", res2)
	}
	proj2 := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, res2).Project
	if proj2.Knowledge.Type != "rag" || proj2.Knowledge.Storage != nil || proj2.Knowledge.RepoURL != "" {
		t.Fatalf("仅 RAG 时旧来源未清理：%+v", proj2.Knowledge)
	}
}

func Test项目受保护分支保存与沿用(t *testing.T) {
	env := newAdminTestEnv(t)
	body := map[string]any{
		"project_id": "proj_prot",
		"name":       "保护分支项目",
		"knowledge": map[string]any{
			"repo_url":                "https://github.com/org/repo.git",
			"repo_protected_branches": []string{"main", "refs/heads/master", "main", " "},
		},
	}
	res := env.do(t, http.MethodPost, "/api/projects", body)
	if res.Code != 200 {
		t.Fatalf("创建项目失败：%+v", res)
	}
	proj := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, res).Project
	got := proj.Knowledge.RepoProtectedBranches
	if len(got) != 2 || got[0] != "main" || got[1] != "master" {
		t.Fatalf("受保护分支未规范化保存：%+v", got)
	}

	// PUT 未传该字段（旧版前端/未改该表单项）应沿用旧值
	res2 := env.do(t, http.MethodPut, "/api/projects/"+proj.ProjectID, map[string]any{
		"knowledge": map[string]any{"repo_url": "https://github.com/org/repo.git"},
	})
	if res2.Code != 200 {
		t.Fatalf("更新项目失败：%+v", res2)
	}
	proj2 := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, res2).Project
	if len(proj2.Knowledge.RepoProtectedBranches) != 2 {
		t.Fatalf("未传字段时应沿用旧值：%+v", proj2.Knowledge.RepoProtectedBranches)
	}

	// PUT 显式传 [] 应清空
	res3 := env.do(t, http.MethodPut, "/api/projects/"+proj.ProjectID, map[string]any{
		"knowledge": map[string]any{"repo_url": "https://github.com/org/repo.git", "repo_protected_branches": []string{}},
	})
	proj3 := decodeData[struct {
		Project ProjectView `json:"project"`
	}](t, res3).Project
	if len(proj3.Knowledge.RepoProtectedBranches) != 0 {
		t.Fatalf("显式传空数组应清空：%+v", proj3.Knowledge.RepoProtectedBranches)
	}

	// git:// 协议保存时应直接拒绝并提示改用 https/ssh
	res4 := env.do(t, http.MethodPost, "/api/projects", map[string]any{
		"project_id": "proj_gitproto",
		"name":       "git协议项目",
		"knowledge":  map[string]any{"repo_url": "git://git.example.com/repo.git"},
	})
	if res4.Code == 200 {
		t.Fatalf("git:// 应被拒绝：%+v", res4)
	}
}
