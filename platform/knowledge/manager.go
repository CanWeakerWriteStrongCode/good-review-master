// Package knowledge 管理平台知识源（git / 对象存储 / MCP）与凭据加密托管。
package knowledge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"good-review-master/platform/secret"
	"good-review-master/state"
)

const (
	TypeGit           = "git"
	TypeObjectStorage = "object_storage"
	TypeMCP           = "mcp"
)

var (
	ErrNotFound      = errors.New("knowledge source not found")
	ErrInvalidConfig = errors.New("knowledge source config invalid")
	ErrAccessDenied  = errors.New("knowledge source access denied")
)

// GitTarget 解析后的 git 知识源（凭据已解密，仅在服务端内部使用）。
type GitTarget struct {
	SourceID          string
	TenantID          string
	AppID             string
	SessionID         string
	RepoURL           string
	RepoRef           string
	RepoCredential    *state.ProjectRepoCredential
	ProtectedBranches []string
}

// View 知识源对外视图（Config 已脱敏，不含明文密钥）。
type View struct {
	ID        string         `json:"id"`
	TenantID  string         `json:"tenant_id"`
	AppID     string         `json:"app_id"`
	Type      string         `json:"type"`
	Name      string         `json:"name"`
	Config    map[string]any `json:"config"`
	Status    string         `json:"status"`
	CreatedAt int64          `json:"created_at"`
	UpdatedAt int64          `json:"updated_at"`
}

// Manager 知识源管理服务。
type Manager struct {
	store  *state.Store
	broker *secret.Broker
}

// NewManager 构造 Manager。
func NewManager(store *state.Store, broker *secret.Broker) *Manager {
	return &Manager{store: store, broker: broker}
}

// Create 创建知识源（cfg 明文仅在请求内出现，落库前加密）。
func (m *Manager) Create(ctx context.Context, tenantID, appID, typ, name string, cfg map[string]any) (View, error) {
	tenantID, appID, name = strings.TrimSpace(tenantID), strings.TrimSpace(appID), strings.TrimSpace(name)
	if tenantID == "" || appID == "" || name == "" {
		return View{}, errInvalid("tenant_id、app_id、name 不能为空")
	}
	cleaned, err := normalizeConfig(typ, cfg)
	if err != nil {
		return View{}, err
	}
	enc, err := m.broker.EncryptJSON(cleaned)
	if err != nil {
		return View{}, err
	}
	row, err := m.store.CreatePlatformKnowledgeSource(ctx, state.PlatformKnowledgeSource{
		ID:              newSourceID(),
		TenantID:        tenantID,
		AppID:           appID,
		Type:            typ,
		Name:            name,
		ConfigEncrypted: enc,
	})
	if err != nil {
		return View{}, err
	}
	return toView(row, cleaned), nil
}

// Get 按 ID 获取脱敏视图（校验租户归属）。
func (m *Manager) Get(ctx context.Context, tenantID, id string) (View, error) {
	row, cfg, err := m.getDecrypted(ctx, id)
	if err != nil {
		return View{}, err
	}
	if row.TenantID != strings.TrimSpace(tenantID) {
		return View{}, ErrNotFound
	}
	return toView(row, cfg), nil
}

// List 按租户/App（appID 可空）/类型（typ 可空）查询脱敏视图。
func (m *Manager) List(ctx context.Context, tenantID, appID, typ string) ([]View, error) {
	rows, err := m.store.ListPlatformKnowledgeSources(ctx, tenantID, appID, typ, "")
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, r := range rows {
		var cfg map[string]any
		if err := m.broker.DecryptJSON(r.ConfigEncrypted, &cfg); err != nil {
			continue
		}
		out = append(out, toView(r, cfg))
	}
	return out, nil
}

// Update 更新知识源（cfg 中非 " *** " 的字段覆盖旧值；secret 字段传 "***" 或省略时保持旧值）。
func (m *Manager) Update(ctx context.Context, tenantID, id string, cfg map[string]any, status string) (View, error) {
	row, oldCfg, err := m.getDecrypted(ctx, id)
	if err != nil {
		return View{}, err
	}
	if row.TenantID != strings.TrimSpace(tenantID) {
		return View{}, ErrNotFound
	}
	merged := mergeMaps(oldCfg, cfg)
	cleaned, err := normalizeConfig(row.Type, merged)
	if err != nil {
		return View{}, err
	}
	enc, err := m.broker.EncryptJSON(cleaned)
	if err != nil {
		return View{}, err
	}
	status = strings.TrimSpace(status)
	if status != "" && status != "active" && status != "disabled" {
		return View{}, errInvalid("status 只能是 active 或 disabled")
	}
	updated, err := m.store.UpdatePlatformKnowledgeSource(ctx, id, enc, status)
	if err != nil {
		return View{}, err
	}
	return toView(updated, cleaned), nil
}

// Delete 删除知识源（校验租户归属）。
func (m *Manager) Delete(ctx context.Context, tenantID, id string) error {
	row, _, err := m.getDecrypted(ctx, id)
	if err != nil {
		return err
	}
	if row.TenantID != strings.TrimSpace(tenantID) {
		return ErrNotFound
	}
	return m.store.DeletePlatformKnowledgeSource(ctx, id)
}

// ResolveGitScope 按平台代理 scope（psess~<sessionID>[~<sourceID>]）解析出解密后的 git 目标。
// 严格校验知识源归属会话所属 tenant/app，且状态为 active。
func (m *Manager) ResolveGitScope(ctx context.Context, scope string) (*GitTarget, error) {
	if !strings.HasPrefix(scope, "psess~") {
		return nil, ErrNotFound
	}
	rest := strings.TrimPrefix(scope, "psess~")
	sessionID, sourceID, _ := strings.Cut(rest, "~")
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrNotFound
	}
	sess, ok, err := m.store.GetPlatformSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("平台会话不存在")
	}

	var src state.PlatformKnowledgeSource
	if strings.TrimSpace(sourceID) != "" {
		row, ok, err := m.store.GetPlatformKnowledgeSource(ctx, strings.TrimSpace(sourceID))
		if err != nil {
			return nil, err
		}
		if !ok || row.TenantID != sess.TenantID || row.AppID != sess.AppID {
			return nil, ErrAccessDenied
		}
		src = row
	} else {
		rows, err := m.store.ListPlatformKnowledgeSources(ctx, sess.TenantID, sess.AppID, TypeGit, "active")
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, errors.New("当前 App 未配置代码仓库知识源")
		}
		src = rows[0]
	}
	if src.Type != TypeGit || src.Status != "active" {
		return nil, errors.New("指定的代码仓库知识源不可用")
	}
	var cfg map[string]any
	if err := m.broker.DecryptJSON(src.ConfigEncrypted, &cfg); err != nil {
		return nil, err
	}
	target := &GitTarget{
		SourceID:          src.ID,
		TenantID:          src.TenantID,
		AppID:             src.AppID,
		SessionID:         sess.ID,
		RepoURL:           strings.TrimSpace(strVal(cfg, "repo_url")),
		RepoRef:           strings.TrimSpace(strVal(cfg, "repo_ref")),
		ProtectedBranches: parseStringSlice(cfg["repo_protected_branches"]),
	}
	if credMap, ok := cfg["repo_credential"].(map[string]any); ok && len(credMap) > 0 {
		b, _ := json.Marshal(credMap)
		cred := &state.ProjectRepoCredential{}
		if err := json.Unmarshal(b, cred); err != nil {
			return nil, errInvalid("repo_credential 格式错误")
		}
		target.RepoCredential = cred
	}
	return target, nil
}

func (m *Manager) getDecrypted(ctx context.Context, id string) (state.PlatformKnowledgeSource, map[string]any, error) {
	row, ok, err := m.store.GetPlatformKnowledgeSource(ctx, id)
	if err != nil {
		return state.PlatformKnowledgeSource{}, nil, err
	}
	if !ok {
		return state.PlatformKnowledgeSource{}, nil, ErrNotFound
	}
	var cfg map[string]any
	if err := m.broker.DecryptJSON(row.ConfigEncrypted, &cfg); err != nil {
		return state.PlatformKnowledgeSource{}, nil, err
	}
	return row, cfg, nil
}

func normalizeConfig(typ string, cfg map[string]any) (map[string]any, error) {
	if cfg == nil {
		cfg = map[string]any{}
	}
	switch typ {
	case TypeGit:
		repoURL := strings.TrimSpace(strVal(cfg, "repo_url"))
		if err := state.ValidateRepoURL(repoURL); err != nil {
			return nil, errInvalid(err.Error())
		}
		branches, err := state.ValidateRepoProtectedBranches(parseStringSlice(cfg["repo_protected_branches"]))
		if err != nil {
			return nil, errInvalid(err.Error())
		}
		out := map[string]any{
			"repo_url":                repoURL,
			"repo_ref":                strings.TrimSpace(strVal(cfg, "repo_ref")),
			"repo_protected_branches": branches,
		}
		credMap, _ := cfg["repo_credential"].(map[string]any)
		// "***" 是更新时的掩码占位，由 Update 合并前剔除。
		if len(credMap) > 0 {
			outCred := map[string]any{}
			for _, k := range []string{"type", "username", "token", "private_key"} {
				if v, ok := credMap[k]; ok {
					if s, ok := v.(string); ok && s == "***" {
						continue
					}
					outCred[k] = v
				}
			}
			out["repo_credential"] = outCred
		}
		return out, nil
	case TypeObjectStorage:
		endpoint := strings.TrimRight(strings.TrimSpace(strVal(cfg, "endpoint")), "/")
		u, err := url.Parse(endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errInvalid("endpoint 必须是合法的 http(s) URL")
		}
		bucket := strings.TrimSpace(strVal(cfg, "bucket"))
		if bucket == "" {
			return nil, errInvalid("bucket 不能为空")
		}
		out := map[string]any{
			"endpoint":          endpoint,
			"region":            strings.TrimSpace(strVal(cfg, "region")),
			"bucket":            bucket,
			"prefix":            strings.TrimSpace(strVal(cfg, "prefix")),
			"access_key_id":     strVal(cfg, "access_key_id"),
			"secret_access_key": strVal(cfg, "secret_access_key"),
			"security_token":    strVal(cfg, "security_token"),
		}
		if v, ok := cfg["path_style"].(bool); ok {
			out["path_style"] = v
		} else {
			out["path_style"] = true
		}
		return out, nil
	case TypeMCP:
		u := strings.TrimSpace(strVal(cfg, "url"))
		if u == "" {
			return nil, errInvalid("MCP url 不能为空")
		}
		return map[string]any{"url": u, "token": strVal(cfg, "token")}, nil
	default:
		return nil, errInvalid("type 只能是 git / object_storage / mcp")
	}
}

func toView(r state.PlatformKnowledgeSource, cfg map[string]any) View {
	return View{
		ID: r.ID, TenantID: r.TenantID, AppID: r.AppID, Type: r.Type, Name: r.Name,
		Config: redactMap(cfg), Status: r.Status, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

var sensitiveKeys = map[string]bool{
	"secret_access_key": true, "security_token": true, "token": true, "private_key": true,
}

func redactMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		switch key := k; {
		case key == "repo_credential":
			if cred, ok := v.(map[string]any); ok {
				out[k] = redactMap(cred)
			} else {
				out[k] = v
			}
		case sensitiveKeys[key]:
			if s, ok := v.(string); ok && s != "" {
				out[k] = "***"
			} else {
				out[k] = ""
			}
		default:
			out[k] = v
		}
	}
	return out
}

func mergeMaps(oldMap, patch map[string]any) map[string]any {
	out := make(map[string]any, len(oldMap)+len(patch))
	for k, v := range oldMap {
		out[k] = v
	}
	for k, v := range patch {
		if s, ok := v.(string); ok && s == "***" {
			continue // 脱敏占位不覆盖真实密钥
		}
		if sub, ok := v.(map[string]any); ok {
			if existing, ok := out[k].(map[string]any); ok {
				out[k] = mergeMaps(existing, sub)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func strVal(m map[string]any, k string) string {
	if s, ok := m[k].(string); ok {
		return s
	}
	return ""
}

func parseStringSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		parts := strings.Split(x, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if strings.TrimSpace(p) != "" {
				out = append(out, strings.TrimSpace(p))
			}
		}
		return out
	}
	return nil
}

func errInvalid(msg string) error { return errors.New(ErrInvalidConfig.Error() + ": " + msg) }

func newSourceID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ks_" + hex.EncodeToString(b[:])
}
