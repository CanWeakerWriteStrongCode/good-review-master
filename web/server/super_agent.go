package server

// super_agent.go：管理端「项目」「机器人与群」页的后端接口。
//
// 数据来源全部是 state.db：
//   - projects / project_groups：项目 CRUD、归档、知识来源（knowledge）、
//     云文档发布配置（publish）、群映射与派活管理员（dispatch_admins）；
//   - group_settings：每个「机器人 × 群」的 chat_enabled / task_enabled /
//     command_admins / harness_session_id（#启动 / #关闭 写同一个字段）；
//   - workspace_settings：每个机器人账号的 record_only。
//
// 约定沿用面板其它接口：业务失败走 fail(c, code, args)，由 ErrorHandler 统一翻译。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"good-review-master/logutil"
	"good-review-master/objectstore"
	"good-review-master/secretbox"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

var projectIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// RepoCredentialView 项目级仓库凭据的脱敏视图：只告诉前端配了哪种鉴权、密钥是否已保存。
type RepoCredentialView struct {
	Type          string `json:"type"`
	Username      string `json:"username,omitempty"`
	HasToken      bool   `json:"has_token,omitempty"`
	HasPrivateKey bool   `json:"has_private_key,omitempty"`
}

// ObjectStorageView 项目对象存储配置的脱敏视图：只返回非敏感的连接参数与密钥是否存在。
type ObjectStorageView struct {
	Provider         string `json:"provider"`
	Endpoint         string `json:"endpoint"`
	Region           string `json:"region"`
	Bucket           string `json:"bucket"`
	Prefix           string `json:"prefix,omitempty"`
	AccessKeyID      string `json:"access_key_id,omitempty"`
	PathStyle        string `json:"path_style,omitempty"`
	HasSecretKey     bool   `json:"has_secret_key"`
	HasSecurityToken bool   `json:"has_security_token,omitempty"`
}

// ProjectKnowledgeView 面板上的项目知识配置（不包含 Token / 私钥 / SecretKey 明文）。
type ProjectKnowledgeView struct {
	Type                  string              `json:"type,omitempty"`
	BaseURL               string              `json:"base_url,omitempty"`
	CredentialRef         string              `json:"credential_ref,omitempty"`
	Storage               *ObjectStorageView  `json:"storage,omitempty"`
	RepoURL               string              `json:"repo_url,omitempty"`
	RepoRef               string              `json:"repo_ref,omitempty"`
	RepoPath              string              `json:"repo_path,omitempty"`
	RepoCredential        *RepoCredentialView `json:"repo_credential,omitempty"`
	RepoProtectedBranches []string            `json:"repo_protected_branches,omitempty"`
}

func viewKnowledge(cfg state.ProjectKnowledgeConfig) ProjectKnowledgeView {
	out := ProjectKnowledgeView{
		Type:                  cfg.Type,
		BaseURL:               cfg.BaseURL,
		CredentialRef:         cfg.CredentialRef,
		RepoURL:               cfg.RepoURL,
		RepoRef:               cfg.RepoRef,
		RepoPath:              cfg.RepoPath,
		RepoProtectedBranches: cfg.RepoProtectedBranches,
	}
	if st := cfg.Storage; st != nil {
		out.Storage = &ObjectStorageView{
			Provider:         st.Provider,
			Endpoint:         st.Endpoint,
			Region:           st.Region,
			Bucket:           st.Bucket,
			Prefix:           st.Prefix,
			AccessKeyID:      st.AccessKeyID,
			PathStyle:        st.PathStyle,
			HasSecretKey:     strings.TrimSpace(st.SecretAccessKey) != "",
			HasSecurityToken: strings.TrimSpace(st.SecurityToken) != "",
		}
	}
	if cred := cfg.RepoCredential; cred != nil && strings.TrimSpace(cred.Type) != "" {
		out.RepoCredential = &RepoCredentialView{
			Type:          cred.Type,
			Username:      cred.Username,
			HasToken:      strings.TrimSpace(cred.Token) != "",
			HasPrivateKey: strings.TrimSpace(cred.PrivateKey) != "",
		}
	}
	return out
}

// credentialKey 返回项目凭据落库加密密钥（secretbox.DeriveKey 的 32 字节 AES 密钥）。
func (s *Server) credentialKey() []byte {
	pass := ""
	if s != nil && s.cfg != nil {
		if cfg := s.cfg(); cfg != nil {
			pass = strings.TrimSpace(cfg.CredentialKey)
			if pass == "" {
				pass = cfg.JWTSecret
			}
		}
	}
	return secretbox.DeriveKey(pass)
}

// ProjectView 面板上的项目。
type ProjectView struct {
	ProjectID   string                     `json:"project_id"`
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	Status      string                     `json:"status"`
	Knowledge   ProjectKnowledgeView       `json:"knowledge"`
	Publish     state.ProjectPublishConfig `json:"publish"`
	CreatedAt   int64                      `json:"created_at"`
	UpdatedAt   int64                      `json:"updated_at"`
}

// ProjectGroupView 项目下的群映射与派活管理员。
type ProjectGroupView struct {
	ProjectID          string            `json:"project_id"`
	WorkspaceID        string            `json:"workspace_id"`
	GroupID            string            `json:"group_id"`
	DispatchAdmins     []string          `json:"dispatch_admins"`
	DispatchAdminNames map[string]string `json:"dispatch_admin_names,omitempty"`
	CreatedAt          int64             `json:"created_at"`
	UpdatedAt          int64             `json:"updated_at"`
}

// GroupSettingView 「机器人与群」页的一行：群级开关、管理员、根会话与项目归属。
type GroupSettingView struct {
	WorkspaceID        string            `json:"workspace_id"`
	GroupID            string            `json:"group_id"`
	GroupName          string            `json:"group_name"`
	ChatEnabled        bool              `json:"chat_enabled"`
	TaskEnabled        bool              `json:"task_enabled"`
	CommandAdmins      []string          `json:"command_admins"`
	CommandAdminNames  map[string]string `json:"command_admin_names,omitempty"`
	HarnessSessionID   string            `json:"harness_session_id"`
	ProjectID          string            `json:"project_id"`
	DispatchAdmins     []string          `json:"dispatch_admins"`
	DispatchAdminNames map[string]string `json:"dispatch_admin_names,omitempty"`
}

// WorkspaceSettingView 账号级配置（record_only）。
type WorkspaceSettingView struct {
	WorkspaceID string `json:"workspace_id"`
	Name        string `json:"name"`
	RecordOnly  bool   `json:"record_only"`
}

type projectRequest struct {
	ProjectID   *string         `json:"project_id"`
	Name        *string         `json:"name"`
	Description *string         `json:"description"`
	Knowledge   json.RawMessage `json:"knowledge"`
	Publish     json.RawMessage `json:"publish"`
}

func viewProject(p state.Project) ProjectView {
	return ProjectView{
		ProjectID:   p.ProjectID,
		Name:        p.Name,
		Description: p.Description,
		Status:      p.Status,
		Knowledge:   viewKnowledge(p.KnowledgeConfig()),
		Publish:     p.PublishConfig(),
		CreatedAt:   p.CreatedAt,
		UpdatedAt:   p.UpdatedAt,
	}
}

func viewProjectGroup(g state.ProjectGroup) ProjectGroupView {
	return ProjectGroupView{
		ProjectID:      g.ProjectID,
		WorkspaceID:    g.WorkspaceID,
		GroupID:        g.GroupID,
		DispatchAdmins: nonNilStrings(g.DispatchAdminsList()),
		CreatedAt:      g.CreatedAt,
		UpdatedAt:      g.UpdatedAt,
	}
}

func nonNilStrings(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

// adminNamesFor 把管理员名单里的 user_id 映射成当前群成员显示名（"*" 与成员表查不到的人不出现）。
func adminNamesFor(store *state.Store, workspaceID, groupID string, admins []string) map[string]string {
	if store == nil || workspaceID == "" || groupID == "" || len(admins) == 0 {
		return nil
	}
	ids := make([]string, 0, len(admins))
	for _, admin := range admins {
		if admin != "" && admin != "*" {
			ids = append(ids, admin)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	names := store.Scope(workspaceID).LookupMemberNames(groupID, ids)
	if len(names) == 0 {
		return nil
	}
	return names
}

// normalizeList 去空白、去空项、去重；返回值恒非 nil（显式清空名单用空切片表达）。
func normalizeList(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func newProjectID() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "proj_" + hex.EncodeToString([]byte("fallback"))[:8]
	}
	return "proj_" + hex.EncodeToString(buf)
}

// canonicalJSONObject 解析请求里的 JSON 字段：既接受对象也接受内含 JSON 的字符串。
// present=false 表示请求没有携带这个字段（update 时保留原值）。
func canonicalJSONObject(raw json.RawMessage) (string, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", false, nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var inner string
		if err := json.Unmarshal(raw, &inner); err != nil {
			return "", false, fmt.Errorf("不是合法的 JSON")
		}
		trimmed = strings.TrimSpace(inner)
		if trimmed == "" {
			return "", false, nil
		}
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return "", false, fmt.Errorf("必须是 JSON 对象")
	}
	compact, err := json.Marshal(obj)
	if err != nil {
		return "", false, err
	}
	return string(compact), true, nil
}

// normalizeRepoCredential 规范化项目级仓库凭据：
//   - 未传或全空 → nil（清空凭据）；
//   - 编辑时 Token / 私钥留空 → 沿用该项目上一次保存的同类密钥；
//   - token 模式未填用户名 → 补默认 oauth2。
func normalizeRepoCredential(in, prev *state.ProjectRepoCredential) *state.ProjectRepoCredential {
	if in == nil {
		return nil
	}
	out := &state.ProjectRepoCredential{
		Type:       strings.TrimSpace(in.Type),
		Username:   strings.TrimSpace(in.Username),
		Token:      strings.TrimSpace(in.Token),
		PrivateKey: strings.TrimSpace(in.PrivateKey),
	}
	if out.Type == "" {
		if out.Username == "" && out.Token == "" && out.PrivateKey == "" {
			return nil
		}
		return out
	}
	switch out.Type {
	case state.RepoCredentialTypeToken:
		if out.Username == "" {
			out.Username = state.DefaultRepoTokenUsername
		}
		if out.Token == "" && prev != nil && prev.Type == state.RepoCredentialTypeToken {
			out.Token = strings.TrimSpace(prev.Token)
		}
	case state.RepoCredentialTypeSSHKey:
		if out.PrivateKey == "" && prev != nil && prev.Type == state.RepoCredentialTypeSSHKey {
			out.PrivateKey = strings.TrimSpace(prev.PrivateKey)
		}
	}
	return out
}

// normalizeObjectStorage 整理并校验对象存储配置，返回待落库（密钥仍为明文或沿用旧密文）的结构。
func normalizeObjectStorage(in, prev *state.ProjectObjectStorage, key []byte) (*state.ProjectObjectStorage, error) {
	if in == nil {
		return nil, errors.New("object_storage 需要配置 storage")
	}
	st := &state.ProjectObjectStorage{
		Provider:        strings.TrimSpace(in.Provider),
		Endpoint:        strings.TrimRight(strings.TrimSpace(in.Endpoint), "/"),
		Region:          strings.TrimSpace(in.Region),
		Bucket:          strings.TrimSpace(in.Bucket),
		AccessKeyID:     strings.TrimSpace(in.AccessKeyID),
		SecretAccessKey: in.SecretAccessKey,
		SecurityToken:   in.SecurityToken,
		PathStyle:       strings.TrimSpace(in.PathStyle),
	}
	if st.Provider == "" {
		st.Provider = state.StorageProviderAliyunOSS
	}
	if st.PathStyle == "" {
		st.PathStyle = state.StoragePathStyleAuto
	}
	if st.Region == "" {
		st.Region = state.DefaultObjectStorageRegion(st.Provider, st.Endpoint)
	}
	prefix, err := state.NormalizeObjectStoragePrefix(in.Prefix)
	if err != nil {
		return nil, err
	}
	st.Prefix = prefix

	// 密钥留空沿用旧值：仅当 AK 未变化时保留 SK；STS Token 在 SK 沿用旧值时才一并保留。
	var prevPlainSK, prevPlainToken string
	if prev != nil {
		if dec, decErr := state.DecryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{Storage: prev}, key); decErr == nil && dec.Storage != nil {
			prevPlainSK = dec.Storage.SecretAccessKey
			prevPlainToken = dec.Storage.SecurityToken
		}
	}
	plainSK := st.SecretAccessKey
	plainToken := st.SecurityToken
	skPreserved := false
	if plainSK == "" && prev != nil && prevPlainSK != "" && prev.AccessKeyID == st.AccessKeyID {
		st.SecretAccessKey = prev.SecretAccessKey
		plainSK = prevPlainSK
		skPreserved = true
	}
	if plainToken == "" && skPreserved {
		st.SecurityToken = prev.SecurityToken
		plainToken = prevPlainToken
	}

	plain := *st
	plain.SecretAccessKey = plainSK
	plain.SecurityToken = plainToken
	if err := state.ValidateObjectStorage(&plain); err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Server) normalizeKnowledge(raw string, prev state.ProjectKnowledgeConfig) (string, error) {
	cfg := state.ProjectKnowledgeConfig{}
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return "", fmt.Errorf("knowledge 必须是 JSON 对象")
		}
	}
	rawType := strings.TrimSpace(cfg.Type)
	switch rawType {
	case "", state.KnowledgeTypeObjectStorage, "rag":
	default:
		return "", fmt.Errorf("不支持的 knowledge.type：%s（可选 object_storage / rag）", rawType)
	}
	cfg.Path = strings.TrimSpace(cfg.Path)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.CredentialRef = strings.TrimSpace(cfg.CredentialRef)
	cfg.RepoURL = strings.TrimSpace(cfg.RepoURL)
	cfg.RepoRef = strings.TrimSpace(cfg.RepoRef)
	cfg.RepoPath = strings.TrimSpace(cfg.RepoPath)
	if cfg.Path != "" {
		return "", errors.New("本地目录 path（local_docs）已弃用，文档请改用云对象存储 object_storage")
	}

	// 多来源可同时配置：云对象存储（storage）、代码仓库（repo_url/repo_*）、RAG（base_url/credential_ref）
	// 彼此独立保存在同一 knowledge JSON 中。type 仅作为云文档读取兼容标记：
	// 配了云存储就是 object_storage，只有 RAG 时才是 rag。
	hasStorage := cfg.Storage != nil || rawType == state.KnowledgeTypeObjectStorage
	if hasStorage {
		st, stErr := normalizeObjectStorage(cfg.Storage, prev.Storage, s.credentialKey())
		if stErr != nil {
			return "", stErr
		}
		cfg.Storage = st
	} else {
		cfg.Storage = nil
	}

	if cfg.BaseURL != "" {
		if !strings.HasPrefix(cfg.BaseURL, "http://") && !strings.HasPrefix(cfg.BaseURL, "https://") {
			return "", errors.New("rag.base_url 必须以 http:// 或 https:// 开头")
		}
	} else {
		if rawType == "rag" {
			return "", errors.New("rag 需要配置 base_url")
		}
		cfg.CredentialRef = ""
	}

	if err := state.ValidateRepoURL(cfg.RepoURL); err != nil {
		return "", err
	}
	if err := state.ValidateRepoRef(cfg.RepoRef); err != nil {
		return "", err
	}
	if err := state.ValidateRepoPath(cfg.RepoPath); err != nil {
		return "", err
	}
	if cfg.RepoProtectedBranches == nil {
		// 前端暂未暴露该字段：未传时沿用旧配置，显式传 [] 才清空。
		cfg.RepoProtectedBranches = prev.RepoProtectedBranches
	}
	protected, err := state.ValidateRepoProtectedBranches(cfg.RepoProtectedBranches)
	if err != nil {
		return "", err
	}
	cfg.RepoProtectedBranches = protected
	cfg.RepoCredential = normalizeRepoCredential(cfg.RepoCredential, prev.RepoCredential)
	if cfg.RepoURL == "" {
		cfg.RepoRef = ""
		cfg.RepoPath = ""
	}

	key := s.credentialKey()
	// 仓库凭据统一解密到明文后再校验（兼容旧明文与本次新填明文 + 旧密文混合的情况）。
	plainForRepo, err := state.DecryptProjectKnowledgeSecrets(cfg, key)
	if err != nil {
		return "", err
	}
	if err := state.ValidateRepoCredential(cfg.RepoURL, plainForRepo.RepoCredential); err != nil {
		return "", err
	}

	switch {
	case cfg.Storage != nil:
		cfg.Type = state.KnowledgeTypeObjectStorage
	case cfg.BaseURL != "":
		cfg.Type = "rag"
	default:
		cfg.Type = ""
	}
	// 落库前统一加密敏感字段（已加密的旧密文自动跳过，幂等）。
	stored, err := state.EncryptProjectKnowledgeSecrets(cfg, key)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(stored)
	if err != nil {
		return "", err
	}
	return string(payload), nil
}

func normalizePublish(raw string) (string, error) {
	cfg := state.ProjectPublishConfig{}
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return "", fmt.Errorf("publish 必须是 JSON 对象")
		}
	}
	cfg.Provider = strings.TrimSpace(cfg.Provider)
	cfg.FolderToken = strings.TrimSpace(cfg.FolderToken)
	cfg.PermissionScope = strings.TrimSpace(cfg.PermissionScope)
	if cfg.Provider == "" && cfg.FolderToken == "" && cfg.PermissionScope == "" {
		return "{}", nil
	}
	if cfg.Provider == "" {
		cfg.Provider = "feishu_docs"
	}
	switch cfg.Provider {
	case "feishu_docs", "tencent_docs":
	default:
		return "", fmt.Errorf("不支持的 publish.provider：%s（v1 默认 feishu_docs）", cfg.Provider)
	}
	if cfg.PermissionScope == "" {
		cfg.PermissionScope = "tenant_readable"
	}
	payload, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(payload), nil
}

// mergeProjectRequest 把请求字段合到项目上并校验；返回不合法的原因（空串 = 合法）。
func (s *Server) mergeProjectRequest(out state.Project, req projectRequest) (state.Project, string) {
	if req.Name != nil {
		out.Name = strings.TrimSpace(*req.Name)
	}
	if req.Description != nil {
		out.Description = strings.TrimSpace(*req.Description)
	}
	if req.Knowledge != nil {
		raw, present, err := canonicalJSONObject(req.Knowledge)
		if err != nil {
			return out, "knowledge " + err.Error()
		}
		if present {
			normalized, err := s.normalizeKnowledge(raw, out.KnowledgeConfig())
			if err != nil {
				return out, err.Error()
			}
			out.Knowledge = normalized
		}
	}
	if out.Knowledge == "" {
		out.Knowledge = "{}"
	}
	if req.Publish != nil {
		raw, present, err := canonicalJSONObject(req.Publish)
		if err != nil {
			return out, "publish " + err.Error()
		}
		if present {
			normalized, err := normalizePublish(raw)
			if err != nil {
				return out, err.Error()
			}
			out.Publish = normalized
		}
	}
	if out.Publish == "" {
		out.Publish = "{}"
	}
	if out.Name == "" {
		return out, "项目名不能为空"
	}
	return out, ""
}

// handleAPIProjects 列出项目；?include_archived=1 时连归档的一起返回。
func (s *Server) handleAPIProjects() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		includeArchived := c.Query("include_archived") == "1"
		projects, err := store.ListProjects(includeArchived)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		views := make([]ProjectView, 0, len(projects))
		for _, p := range projects {
			views = append(views, viewProject(p))
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"projects": views}})
	}
}

// handleAPICreateProject 新建项目；project_id 缺省自动生成，已存在则更新。
func (s *Server) handleAPICreateProject() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		var req projectRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, CodeBadJSON, nil)
			return
		}
		projectID := ""
		if req.ProjectID != nil {
			projectID = strings.TrimSpace(*req.ProjectID)
		}
		if projectID == "" {
			projectID = newProjectID()
			for {
				if _, exists, _ := store.GetProject(projectID); !exists {
					break
				}
				projectID = newProjectID()
			}
		}
		if !projectIDPattern.MatchString(projectID) {
			fail(c, CodeProjectInvalid, map[string]any{
				"Reason": "project_id 只能包含字母、数字、下划线和短横线（最多 64 字符）",
			})
			return
		}
		existing, ok, err := store.GetProject(projectID)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		p := state.Project{ProjectID: projectID, Status: state.ProjectStatusActive}
		if ok {
			p = existing
		}
		p, reason := s.mergeProjectRequest(p, req)
		if reason != "" {
			fail(c, CodeProjectInvalid, map[string]any{"Reason": reason})
			return
		}
		saved, err := store.SaveProject(p)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"project": viewProject(saved)}})
	}
}

// handleAPIProject 返回项目详情与群映射列表。
func (s *Server) handleAPIProject() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		project, ok, err := store.GetProject(c.Param("pid"))
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		if !ok {
			fail(c, CodeProjectNotFound, nil)
			return
		}
		rows, err := store.ListProjectGroups(project.ProjectID)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		groups := make([]ProjectGroupView, 0, len(rows))
		for _, row := range rows {
			view := viewProjectGroup(row)
			view.DispatchAdminNames = adminNamesFor(store, row.WorkspaceID, row.GroupID, view.DispatchAdmins)
			groups = append(groups, view)
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{
			"project": viewProject(project),
			"groups":  groups,
		}})
	}
}

// handleAPIUpdateProject 部分更新项目（name / description / knowledge / publish）。
func (s *Server) handleAPIUpdateProject() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		project, ok, err := store.GetProject(c.Param("pid"))
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		if !ok {
			fail(c, CodeProjectNotFound, nil)
			return
		}
		var req projectRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, CodeBadJSON, nil)
			return
		}
		project, reason := s.mergeProjectRequest(project, req)
		if reason != "" {
			fail(c, CodeProjectInvalid, map[string]any{"Reason": reason})
			return
		}
		saved, err := store.SaveProject(project)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"project": viewProject(saved)}})
	}
}

// handleAPIObjectStorageTest 测试对象存储连接：POST /api/object-storage/test。
// 用 ListObjectsV2 拉取最多 5 个对象验证 Endpoint / Bucket / AK / SK / 网络权限；
// 未填写 secret_access_key 且传了 project_id 时，沿用该项目已保存的 SK。
// 测试结果固定以 code=200 + {ok:true/false,...} 返回，方便弹窗内联展示而不触发全局错误弹窗。
func (s *Server) handleAPIObjectStorageTest() gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Storage   *state.ProjectObjectStorage `json:"storage"`
			ProjectID string                      `json:"project_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Storage == nil {
			fail(c, CodeBadJSON, nil)
			return
		}
		st := *req.Storage
		st.SecretAccessKey = req.Storage.SecretAccessKey
		st.SecurityToken = req.Storage.SecurityToken
		if st.SecretAccessKey == "" && strings.TrimSpace(req.ProjectID) != "" {
			if store := s.stateStore(); store != nil {
				if proj, ok, err := store.GetProject(strings.TrimSpace(req.ProjectID)); err == nil && ok {
					saved := proj.KnowledgeConfig().Storage
					if saved != nil {
						if dec, decErr := state.DecryptProjectKnowledgeSecrets(
							state.ProjectKnowledgeConfig{Storage: saved}, s.credentialKey()); decErr == nil && dec.Storage != nil {
							if st.AccessKeyID == "" || st.AccessKeyID == saved.AccessKeyID {
								if st.AccessKeyID == "" {
									st.AccessKeyID = saved.AccessKeyID
								}
								st.SecretAccessKey = dec.Storage.SecretAccessKey
								if st.SecurityToken == "" {
									st.SecurityToken = dec.Storage.SecurityToken
								}
							}
						}
					}
				}
			}
		}
		if st.Provider == "" {
			st.Provider = state.StorageProviderAliyunOSS
		}
		if st.Region == "" {
			st.Region = state.DefaultObjectStorageRegion(st.Provider, st.Endpoint)
		}
		prefix, err := state.NormalizeObjectStoragePrefix(st.Prefix)
		if err != nil {
			c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"ok": false, "error": err.Error()}})
			return
		}
		st.Prefix = prefix
		if err := state.ValidateObjectStorage(&st); err != nil {
			c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"ok": false, "error": err.Error()}})
			return
		}
		client, err := objectstore.New(objectstore.Config{
			Endpoint:        st.Endpoint,
			Region:          st.EffectiveRegion(),
			Bucket:          st.Bucket,
			AccessKeyID:     st.AccessKeyID,
			SecretAccessKey: st.SecretAccessKey,
			SecurityToken:   st.SecurityToken,
			PathStyle:       st.UsePathStyle(),
		})
		if err != nil {
			c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"ok": false, "error": err.Error()}})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
		defer cancel()
		items, err := client.ListObjects(ctx, st.EffectivePrefix(), 5)
		if err != nil {
			c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"ok": false, "error": err.Error()}})
			return
		}
		samples := make([]string, 0, len(items))
		for _, item := range items {
			rel := strings.TrimPrefix(item.Key, st.EffectivePrefix())
			if rel != "" {
				samples = append(samples, rel)
			}
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{
			"ok":           true,
			"uri":          st.StorageURI(),
			"sample_count": len(items),
			"sample_files": samples,
		}})
	}
}

// handleAPIArchiveProject 归档项目（归档后其群映射不再算活跃）。
func (s *Server) handleAPIArchiveProject() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		pid := c.Param("pid")
		if err := store.ArchiveProject(pid); err != nil {
			if errors.Is(err, state.ErrProjectNotFound) {
				fail(c, CodeProjectNotFound, nil)
				return
			}
			failWrap(c, CodeInternal, err, nil)
			return
		}
		project, _, err := store.GetProject(pid)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"project": viewProject(project)}})
	}
}

// handleAPIDeleteProject 删除项目及其群映射。
func (s *Server) handleAPIDeleteProject() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		pid := c.Param("pid")
		if _, ok, err := store.GetProject(pid); err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		} else if !ok {
			fail(c, CodeProjectNotFound, nil)
			return
		}
		if err := store.DeleteProject(pid); err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"ok": true}})
	}
}

// handleAPIMapGroup 把 (workspace_id, group_id) 映射到项目并设置派活管理员。
// dispatch_admins 不传（null/缺失）时保留旧名单；传 [] 表示清空。
func (s *Server) handleAPIMapGroup() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		var body struct {
			WorkspaceID    string    `json:"workspace_id"`
			GroupID        string    `json:"group_id"`
			DispatchAdmins *[]string `json:"dispatch_admins"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			fail(c, CodeBadJSON, nil)
			return
		}
		wid := strings.TrimSpace(body.WorkspaceID)
		gid := strings.TrimSpace(body.GroupID)
		if wid == "" || gid == "" {
			fail(c, CodeSettingsInvalid, map[string]any{"Reason": "workspace_id 与 group_id 不能为空"})
			return
		}
		var admins []string
		if body.DispatchAdmins != nil {
			admins = normalizeList(*body.DispatchAdmins)
		}
		row, err := store.MapGroup(c.Param("pid"), wid, gid, admins)
		if err != nil {
			switch {
			case errors.Is(err, state.ErrProjectNotFound):
				fail(c, CodeProjectNotFound, nil)
			case errors.Is(err, state.ErrProjectArchived):
				fail(c, CodeProjectInvalid, map[string]any{"Reason": "项目已归档，不能映射新群"})
			case errors.Is(err, state.ErrGroupMappedByPeer):
				fail(c, CodeProjectMapConflict, map[string]any{"Reason": err.Error()})
			default:
				failWrap(c, CodeInternal, err, nil)
			}
			return
		}
		view := viewProjectGroup(row)
		view.DispatchAdminNames = adminNamesFor(store, wid, gid, view.DispatchAdmins)
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"group": view}})
	}
}

// handleAPIUnmapGroup 解除群映射。
func (s *Server) handleAPIUnmapGroup() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		wid, gid := c.Param("wid"), c.Param("gid")
		if err := store.UnmapGroup(wid, gid); err != nil {
			if errors.Is(err, state.ErrProjectGroupAbsent) {
				fail(c, CodeSettingsInvalid, map[string]any{"Reason": "群映射不存在"})
				return
			}
			failWrap(c, CodeInternal, err, nil)
			return
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"ok": true}})
	}
}

// groupSettingViewFor 拼某群的完整设置视图（含默认值与项目归属）。
func (s *Server) groupSettingViewFor(store *state.Store, wid, gid string) GroupSettingView {
	view := GroupSettingView{
		WorkspaceID:    wid,
		GroupID:        gid,
		CommandAdmins:  []string{},
		DispatchAdmins: []string{},
	}
	if row, ok, err := store.GroupSettingsOf(wid, gid); err == nil && ok {
		view.ChatEnabled = row.ChatEnabled != 0
		view.TaskEnabled = row.TaskEnabled != 0
		view.CommandAdmins = nonNilStrings(row.CommandAdminsList())
		view.HarnessSessionID = row.HarnessSessionID
	}
	view.CommandAdminNames = adminNamesFor(store, wid, gid, view.CommandAdmins)
	if pg, ok, err := store.ProjectOfGroup(wid, gid); err == nil && ok {
		view.ProjectID = pg.ProjectID
		view.DispatchAdmins = nonNilStrings(pg.DispatchAdminsList())
		view.DispatchAdminNames = adminNamesFor(store, wid, gid, view.DispatchAdmins)
	}
	if ws, ok := s.workspaceView(wid); ok {
		if ws.State != nil {
			view.GroupName = ws.State.GroupName(gid)
		}
	}
	return view
}

// handleAPIGroupSettings 列出某机器人账号下所有群的配置（含尚未配置的群，按默认值 0/0 展示）。
func (s *Server) handleAPIGroupSettings() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		wid := strings.TrimSpace(c.Query("workspace_id"))
		if wid == "" {
			fail(c, CodeSettingsInvalid, map[string]any{"Reason": "缺少 workspace_id"})
			return
		}
		groupSet := make(map[string]struct{})
		if s.workspaces != nil {
			view, ok := s.workspaceView(wid)
			if !ok {
				fail(c, CodeWorkspaceNotFound, nil)
				return
			}
			for _, gid := range view.Groups {
				groupSet[gid] = struct{}{}
			}
		}
		rows, err := store.ListGroupSettings(wid)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		for _, row := range rows {
			groupSet[row.GroupID] = struct{}{}
		}
		mappings, err := store.ListProjectGroups("")
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		for _, pg := range mappings {
			if pg.WorkspaceID == wid {
				groupSet[pg.GroupID] = struct{}{}
			}
		}
		ids := make([]string, 0, len(groupSet))
		for gid := range groupSet {
			ids = append(ids, gid)
		}
		sort.Strings(ids)
		out := make([]GroupSettingView, 0, len(ids))
		for _, gid := range ids {
			out = append(out, s.groupSettingViewFor(store, wid, gid))
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"settings": out}})
	}
}

// handleAPIGroupMembers 列出某群在 members 表里已收录的成员，供「管理指令管理员」多选下拉使用。
func (s *Server) handleAPIGroupMembers() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		wid := strings.TrimSpace(c.Param("wid"))
		gid := strings.TrimSpace(c.Param("gid"))
		if wid == "" || gid == "" {
			fail(c, CodeSettingsInvalid, map[string]any{"Reason": "workspace_id 与 group_id 不能为空"})
			return
		}
		if s.workspaces != nil {
			if _, ok := s.workspaceView(wid); !ok {
				fail(c, CodeWorkspaceNotFound, nil)
				return
			}
		}
		members, err := store.ListGroupMembers(wid, gid)
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"members": members}})
	}
}

// handleAPIUpdateGroupSettings 部分更新群级配置：
// chat_enabled（与 #启动/#关闭 同一个字段）/ task_enabled / command_admins。
func (s *Server) handleAPIUpdateGroupSettings() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		wid := strings.TrimSpace(c.Param("wid"))
		gid := strings.TrimSpace(c.Param("gid"))
		if wid == "" || gid == "" {
			fail(c, CodeSettingsInvalid, map[string]any{"Reason": "workspace_id 与 group_id 不能为空"})
			return
		}
		var body struct {
			ChatEnabled   *bool     `json:"chat_enabled"`
			TaskEnabled   *bool     `json:"task_enabled"`
			CommandAdmins *[]string `json:"command_admins"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			fail(c, CodeBadJSON, nil)
			return
		}
		if body.ChatEnabled == nil && body.TaskEnabled == nil && body.CommandAdmins == nil {
			fail(c, CodeSettingsInvalid, map[string]any{"Reason": "至少提供 chat_enabled / task_enabled / command_admins 之一"})
			return
		}
		if body.ChatEnabled != nil {
			if err := store.SetGroupChatEnabled(wid, gid, *body.ChatEnabled); err != nil {
				failWrap(c, CodeInternal, err, nil)
				return
			}
		}
		if body.TaskEnabled != nil {
			if err := store.SetGroupTaskEnabled(wid, gid, *body.TaskEnabled); err != nil {
				failWrap(c, CodeInternal, err, nil)
				return
			}
		}
		if body.CommandAdmins != nil {
			if err := store.SetGroupCommandAdmins(wid, gid, normalizeList(*body.CommandAdmins)); err != nil {
				failWrap(c, CodeInternal, err, nil)
				return
			}
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{
			"setting": s.groupSettingViewFor(store, wid, gid),
		}})
	}
}

// handleAPIWorkspaceSettings 列出全部机器人账号的配置（含尚未配置的账号，默认 record_only=false）。
func (s *Server) handleAPIWorkspaceSettings() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		rows, err := store.ListWorkspaceSettings()
		if err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		names := make(map[string]string)
		for _, view := range s.workspaceViews() {
			names[view.ID] = view.Name
		}
		byID := make(map[string]WorkspaceSettingView, len(rows)+len(names))
		for id, name := range names {
			byID[id] = WorkspaceSettingView{WorkspaceID: id, Name: name}
		}
		for _, row := range rows {
			item := byID[row.WorkspaceID]
			item.WorkspaceID = row.WorkspaceID
			if item.Name == "" {
				item.Name = names[row.WorkspaceID]
			}
			item.RecordOnly = row.RecordOnly != 0
			byID[row.WorkspaceID] = item
		}
		ids := make([]string, 0, len(byID))
		for id := range byID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		out := make([]WorkspaceSettingView, 0, len(ids))
		for _, id := range ids {
			out = append(out, byID[id])
		}
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"settings": out}})
	}
}

// handleAPIUpdateWorkspaceSettings 设置账号级 record_only（只记录不回复）。
func (s *Server) handleAPIUpdateWorkspaceSettings() gin.HandlerFunc {
	return func(c *gin.Context) {
		store := s.stateStore()
		if store == nil {
			failWrap(c, CodeInternal, errors.New("state.db 不可用"), nil)
			return
		}
		wid := strings.TrimSpace(c.Param("wid"))
		if wid == "" {
			fail(c, CodeSettingsInvalid, map[string]any{"Reason": "缺少 workspace_id"})
			return
		}
		if s.workspaces != nil {
			if _, ok := s.workspaceView(wid); !ok {
				fail(c, CodeWorkspaceNotFound, nil)
				return
			}
		}
		var body struct {
			RecordOnly *bool `json:"record_only"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			fail(c, CodeBadJSON, nil)
			return
		}
		if body.RecordOnly == nil {
			fail(c, CodeSettingsInvalid, map[string]any{"Reason": "缺少 record_only"})
			return
		}
		if err := store.SetRecordOnly(wid, *body.RecordOnly); err != nil {
			failWrap(c, CodeInternal, err, nil)
			return
		}
		view := WorkspaceSettingView{WorkspaceID: wid, RecordOnly: *body.RecordOnly}
		if ws, ok := s.workspaceView(wid); ok {
			view.Name = ws.Name
		}
		logutil.InfoCtx(c.Request.Context(), "账号只记录开关已更新", "workspace", wid, "record_only", *body.RecordOnly)
		c.JSON(http.StatusOK, APIResponse{Code: 200, Data: gin.H{"setting": view}})
	}
}
