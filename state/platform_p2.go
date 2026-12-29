package state

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ---------- 模板 ----------

// PlatformTemplate 平台模板版本（按 (tenant_id, name, version) 唯一，已发布版本不修改）。
type PlatformTemplate struct {
	ID             string `json:"id" gorm:"column:template_id"`
	TenantID       string `json:"tenant_id"` // 空 = 平台全局模板
	Name           string `json:"name"`
	Version        int    `json:"version"`
	Image          string `json:"image"`
	EntrypointJSON string `json:"entrypoint_json"`
	PresetsJSON    string `json:"presets_json"`
	ResourcesJSON  string `json:"resources_json"`
	PlaybookJSON   string `json:"playbook_json"`
	SandboxJSON    string `json:"sandbox_json"`
	Status         string `json:"status"`
	CreatedAt      int64  `json:"created_at"`
}

const platformTemplateCols = `template_id, tenant_id, name, version, image, entrypoint_json, presets_json, resources_json, playbook_json, sandbox_json, status, created_at`

// CreatePlatformTemplateVersion 自动递增版本创建新模板版本。
func (s *Store) CreatePlatformTemplateVersion(ctx context.Context, row PlatformTemplate) (PlatformTemplate, error) {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, "tpl:"+row.TenantID+":"+row.Name).Error; err != nil {
			return err
		}
		var next int
		if err := tx.Raw(`SELECT COALESCE(MAX(version), 0) + 1 FROM platform_templates WHERE tenant_id = ? AND name = ?`,
			row.TenantID, row.Name).Scan(&next).Error; err != nil {
			return err
		}
		row.Version = next
		row.CreatedAt = time.Now().Unix()
		if row.Status == "" {
			row.Status = "active"
		}
		return tx.Exec(`INSERT INTO platform_templates (`+platformTemplateCols+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.ID, row.TenantID, row.Name, row.Version, row.Image, defaultStr(row.EntrypointJSON, "[]"),
			defaultStr(row.PresetsJSON, "{}"), defaultStr(row.ResourcesJSON, "{}"), defaultStr(row.PlaybookJSON, "{}"),
			defaultStr(row.SandboxJSON, "{}"), row.Status, row.CreatedAt).Error
	})
	return row, err
}

// GetPlatformTemplate 按 ID 查模板版本。
func (s *Store) GetPlatformTemplate(ctx context.Context, id string) (PlatformTemplate, bool, error) {
	var rows []PlatformTemplate
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformTemplateCols+` FROM platform_templates WHERE template_id = ?`, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformTemplate{}, false, err
	}
	return rows[0], true, nil
}

// ListPlatformTemplatesLatest 返回当前租户（可选含全局）每个 name 的最新版本，租户同名模板优先于全局。
func (s *Store) ListPlatformTemplatesLatest(ctx context.Context, tenantID string) ([]PlatformTemplate, error) {
	var rows []PlatformTemplate
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformTemplateCols+` FROM platform_templates
		WHERE status = 'active' AND (tenant_id = '' OR tenant_id = ?) ORDER BY name ASC, version DESC`, tenantID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	out := make([]PlatformTemplate, 0, len(rows))
	// 两轮：先精确租户，再全局兜底，保证同名时租户版优先。
	for _, preferTenant := range []bool{true, false} {
		for _, r := range rows {
			if preferTenant != (r.TenantID != "") {
				continue
			}
			if seen[r.Name] {
				continue
			}
			seen[r.Name] = true
			out = append(out, r)
		}
	}
	return out, nil
}

// ---------- 知识源 ----------

// PlatformKnowledgeSource 平台知识源（config_encrypted 为 AES-GCM 密文）。
type PlatformKnowledgeSource struct {
	ID              string `json:"id" gorm:"column:source_id"`
	TenantID        string `json:"tenant_id"`
	AppID           string `json:"app_id"`
	Type            string `json:"type"` // git / object_storage / mcp
	Name            string `json:"name"`
	ConfigEncrypted string `json:"-"`
	Status          string `json:"status"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

const platformKnowledgeSourceCols = `source_id, tenant_id, app_id, type, name, config_encrypted, status, created_at, updated_at`

// CreatePlatformKnowledgeSource 创建知识源。
func (s *Store) CreatePlatformKnowledgeSource(ctx context.Context, row PlatformKnowledgeSource) (PlatformKnowledgeSource, error) {
	now := time.Now().Unix()
	row.CreatedAt, row.UpdatedAt = now, now
	if row.Status == "" {
		row.Status = "active"
	}
	err := s.db.WithContext(ctx).Exec(`INSERT INTO platform_knowledge_sources (`+platformKnowledgeSourceCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.TenantID, row.AppID, row.Type, row.Name, row.ConfigEncrypted, row.Status, row.CreatedAt, row.UpdatedAt).Error
	return row, err
}

// GetPlatformKnowledgeSource 按 ID 查知识源。
func (s *Store) GetPlatformKnowledgeSource(ctx context.Context, id string) (PlatformKnowledgeSource, bool, error) {
	var rows []PlatformKnowledgeSource
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformKnowledgeSourceCols+` FROM platform_knowledge_sources WHERE source_id = ?`, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformKnowledgeSource{}, false, err
	}
	return rows[0], true, nil
}

// ListPlatformKnowledgeSources 按租户/App（appID 可空）/类型（typ 可空）/状态过滤查询。
func (s *Store) ListPlatformKnowledgeSources(ctx context.Context, tenantID, appID, typ, status string) ([]PlatformKnowledgeSource, error) {
	q := `SELECT ` + platformKnowledgeSourceCols + ` FROM platform_knowledge_sources WHERE 1=1`
	args := []any{}
	if tenantID != "" {
		q += ` AND tenant_id = ?`
		args = append(args, tenantID)
	}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	if typ != "" {
		q += ` AND type = ?`
		args = append(args, typ)
	}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at ASC`
	var rows []PlatformKnowledgeSource
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// UpdatePlatformKnowledgeSource 更新知识源配置密文/状态（空串保持原值）。
func (s *Store) UpdatePlatformKnowledgeSource(ctx context.Context, id, configEncrypted, status string) (PlatformKnowledgeSource, error) {
	updates := map[string]any{"updated_at": time.Now().Unix()}
	if strings.TrimSpace(configEncrypted) != "" {
		updates["config_encrypted"] = configEncrypted
	}
	if strings.TrimSpace(status) != "" {
		updates["status"] = status
	}
	if err := s.db.WithContext(ctx).Table("platform_knowledge_sources").Where("source_id = ?", id).Updates(updates).Error; err != nil {
		return PlatformKnowledgeSource{}, err
	}
	row, ok, err := s.GetPlatformKnowledgeSource(ctx, id)
	if err != nil {
		return PlatformKnowledgeSource{}, err
	}
	if !ok {
		return PlatformKnowledgeSource{}, errors.New("knowledge source not found: " + id)
	}
	return row, nil
}

// DeletePlatformKnowledgeSource 删除知识源。
func (s *Store) DeletePlatformKnowledgeSource(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Exec(`DELETE FROM platform_knowledge_sources WHERE source_id = ?`, id).Error
}

// ---------- 审计与产物 ----------

// PlatformAuditLog 平台审计记录。
type PlatformAuditLog struct {
	ID         int64  `json:"id"`
	TenantID   string `json:"tenant_id,omitempty"`
	AppID      string `json:"app_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Actor      string `json:"actor"`
	Action     string `json:"action"`
	Target     string `json:"target,omitempty"`
	Status     string `json:"status"`
	DetailJSON string `json:"detail_json,omitempty"`
	CreatedAt  int64  `json:"created_at"`
}

// AppendPlatformAuditLog 写入一条平台审计。
func (s *Store) AppendPlatformAuditLog(ctx context.Context, row PlatformAuditLog) error {
	now := time.Now().Unix()
	if row.Status == "" {
		row.Status = "success"
	}
	return s.db.WithContext(ctx).Exec(`INSERT INTO platform_audit_logs
		(tenant_id, app_id, session_id, actor, action, target, status, detail_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.TenantID, row.AppID, row.SessionID, row.Actor, row.Action, row.Target, row.Status, defaultStr(row.DetailJSON, "{}"), now).Error
}

// ListPlatformAuditLogs 按租户/App/会话查询审计（倒序，最多 limit 条）。
func (s *Store) ListPlatformAuditLogs(ctx context.Context, tenantID, appID, sessionID string, limit int) ([]PlatformAuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, tenant_id, app_id, session_id, actor, action, target, status, detail_json, created_at FROM platform_audit_logs WHERE 1=1`
	args := []any{}
	if tenantID != "" {
		q += ` AND tenant_id = ?`
		args = append(args, tenantID)
	}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	if sessionID != "" {
		q += ` AND session_id = ?`
		args = append(args, sessionID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	var rows []PlatformAuditLog
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// PlatformArtifact 会话产物索引。
type PlatformArtifact struct {
	ID         string `json:"id" gorm:"column:artifact_id"`
	SessionID  string `json:"session_id"`
	Name       string `json:"name"`
	StorageKey string `json:"storage_key"`
	SizeBytes  int64  `json:"size_bytes"`
	CreatedAt  int64  `json:"created_at"`
}

// CreatePlatformArtifact 记录一条产物。
func (s *Store) CreatePlatformArtifact(ctx context.Context, row PlatformArtifact) (PlatformArtifact, error) {
	row.CreatedAt = time.Now().Unix()
	err := s.db.WithContext(ctx).Exec(`INSERT INTO platform_artifacts (artifact_id, session_id, name, storage_key, size_bytes, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, row.ID, row.SessionID, row.Name, row.StorageKey, row.SizeBytes, row.CreatedAt).Error
	return row, err
}

// ListPlatformArtifacts 列出会话产物。
func (s *Store) ListPlatformArtifacts(ctx context.Context, sessionID string) ([]PlatformArtifact, error) {
	var rows []PlatformArtifact
	err := s.db.WithContext(ctx).Raw(`SELECT artifact_id, session_id, name, storage_key, size_bytes, created_at FROM platform_artifacts WHERE session_id = ? ORDER BY created_at ASC`, sessionID).Scan(&rows).Error
	return rows, err
}

func defaultStr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
