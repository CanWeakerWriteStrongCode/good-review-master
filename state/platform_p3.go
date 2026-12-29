package state

import (
	"context"
	"time"
)

// ---------- API Key ----------

// PlatformAPIKey 平台 API Key（只存 SHA-256 哈希，不存明文）。
type PlatformAPIKey struct {
	ID         string `json:"id" gorm:"column:api_key_id"`
	TenantID   string `json:"tenant_id"`
	AppID      string `json:"app_id"`
	Name       string `json:"name"`
	KeyHash    string `json:"-"`
	Prefix     string `json:"prefix"`
	ScopesJSON string `json:"-"`
	ExpiresAt  int64  `json:"expires_at"`
	LastUsedAt int64  `json:"last_used_at"`
	Status     string `json:"status"`
	CreatedAt  int64  `json:"created_at"`
}

const platformAPIKeyCols = `api_key_id, tenant_id, app_id, name, key_hash, prefix, scopes_json, expires_at, last_used_at, status, created_at`

// CreatePlatformAPIKey 创建 API Key。
func (s *Store) CreatePlatformAPIKey(ctx context.Context, row PlatformAPIKey) (PlatformAPIKey, error) {
	row.CreatedAt = time.Now().Unix()
	if row.Status == "" {
		row.Status = "active"
	}
	err := s.db.WithContext(ctx).Exec(`INSERT INTO platform_api_keys (`+platformAPIKeyCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.TenantID, row.AppID, row.Name, row.KeyHash, row.Prefix, defaultStr(row.ScopesJSON, "[]"),
		row.ExpiresAt, row.LastUsedAt, row.Status, row.CreatedAt).Error
	return row, err
}

// GetPlatformAPIKeyByHash 按哈希查 API Key。
func (s *Store) GetPlatformAPIKeyByHash(ctx context.Context, hash string) (PlatformAPIKey, bool, error) {
	var rows []PlatformAPIKey
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformAPIKeyCols+` FROM platform_api_keys WHERE key_hash = ?`, hash).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformAPIKey{}, false, err
	}
	return rows[0], true, nil
}

// ListPlatformAPIKeys 列出某租户（appID 可空）下的 API Key（倒序）。
func (s *Store) ListPlatformAPIKeys(ctx context.Context, tenantID, appID string) ([]PlatformAPIKey, error) {
	q := `SELECT ` + platformAPIKeyCols + ` FROM platform_api_keys WHERE tenant_id = ?`
	args := []any{tenantID}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	q += ` ORDER BY created_at DESC`
	var rows []PlatformAPIKey
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// RevokePlatformAPIKey 吊销 API Key（幂等）。
func (s *Store) RevokePlatformAPIKey(ctx context.Context, tenantID, id string) error {
	return s.db.WithContext(ctx).Exec(`UPDATE platform_api_keys SET status = 'revoked' WHERE tenant_id = ? AND api_key_id = ?`, tenantID, id).Error
}

// TouchPlatformAPIKeyUsed 更新最近使用时间。
func (s *Store) TouchPlatformAPIKeyUsed(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Exec(`UPDATE platform_api_keys SET last_used_at = ? WHERE api_key_id = ?`, time.Now().Unix(), id).Error
}

// ---------- Webhook ----------

// PlatformWebhook 平台 Webhook 订阅（secret_encrypted 加密存，不回传明文）。
type PlatformWebhook struct {
	ID              string `json:"id" gorm:"column:webhook_id"`
	TenantID        string `json:"tenant_id"`
	AppID           string `json:"app_id"` // 空 = 租户下全部 App
	URL             string `json:"url"`
	SecretEncrypted string `json:"-"`
	EventsJSON      string `json:"events_json"`
	Status          string `json:"status"`
	MaxAttempts     int    `json:"max_attempts"` // 单次投递最大总尝试次数（0 = 用默认 1+重试次数）
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

const platformWebhookCols = `webhook_id, tenant_id, app_id, url, secret_encrypted, events_json, status, max_attempts, created_at, updated_at`

// CreatePlatformWebhook 创建 Webhook。
func (s *Store) CreatePlatformWebhook(ctx context.Context, row PlatformWebhook) (PlatformWebhook, error) {
	now := time.Now().Unix()
	row.CreatedAt, row.UpdatedAt = now, now
	if row.Status == "" {
		row.Status = "active"
	}
	err := s.db.WithContext(ctx).Exec(`INSERT INTO platform_webhooks (`+platformWebhookCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.TenantID, row.AppID, row.URL, row.SecretEncrypted, defaultStr(row.EventsJSON, "[]"), row.Status, row.MaxAttempts, row.CreatedAt, row.UpdatedAt).Error
	return row, err
}

// ListPlatformWebhooks 列出 Webhook（status 可空表示全部）。
func (s *Store) ListPlatformWebhooks(ctx context.Context, tenantID, appID, status string) ([]PlatformWebhook, error) {
	q := `SELECT ` + platformWebhookCols + ` FROM platform_webhooks WHERE tenant_id = ?`
	args := []any{tenantID}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC`
	var rows []PlatformWebhook
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// GetPlatformWebhook 按 ID 查 Webhook。
func (s *Store) GetPlatformWebhook(ctx context.Context, id string) (PlatformWebhook, bool, error) {
	var rows []PlatformWebhook
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformWebhookCols+` FROM platform_webhooks WHERE webhook_id = ?`, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformWebhook{}, false, err
	}
	return rows[0], true, nil
}

// DeletePlatformWebhook 删除 Webhook。
func (s *Store) DeletePlatformWebhook(ctx context.Context, tenantID, id string) error {
	return s.db.WithContext(ctx).Exec(`DELETE FROM platform_webhooks WHERE webhook_id = ? AND tenant_id = ?`, id, tenantID).Error
}

// ---------- 用量与游标查询 ----------

// PlatformUsageRecord 用量记录。
type PlatformUsageRecord struct {
	ID         int64   `json:"id"`
	TenantID   string  `json:"tenant_id"`
	AppID      string  `json:"app_id"`
	SessionID  string  `json:"session_id"`
	Metric     string  `json:"metric"`
	Value      float64 `json:"value"`
	Unit       string  `json:"unit"`
	RecordedAt int64   `json:"recorded_at"`
}

// AppendPlatformUsageRecord 追加一条用量。
func (s *Store) AppendPlatformUsageRecord(ctx context.Context, row PlatformUsageRecord) error {
	if row.RecordedAt == 0 {
		row.RecordedAt = time.Now().Unix()
	}
	return s.db.WithContext(ctx).Exec(`INSERT INTO platform_usage_records (tenant_id, app_id, session_id, metric, value, unit, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, row.TenantID, row.AppID, row.SessionID, row.Metric, row.Value, row.Unit, row.RecordedAt).Error
}

// PlatformUsageSummary 用量按 metric+unit 聚合结果。
type PlatformUsageSummary struct {
	Metric     string  `json:"metric"`
	Unit       string  `json:"unit"`
	TotalValue float64 `json:"total_value"`
	Count      int64   `json:"count"`
}

// SummarizePlatformUsage 聚合指定租户（可选 appID/sessionID 过滤）的用量。
func (s *Store) SummarizePlatformUsage(ctx context.Context, tenantID, appID, sessionID string) ([]PlatformUsageSummary, error) {
	q := `SELECT metric, unit, COALESCE(SUM(value), 0) AS total_value, COUNT(*) AS count FROM platform_usage_records WHERE tenant_id = ?`
	args := []any{tenantID}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	if sessionID != "" {
		q += ` AND session_id = ?`
		args = append(args, sessionID)
	}
	q += ` GROUP BY metric, unit ORDER BY metric ASC`
	var rows []PlatformUsageSummary
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// ListPlatformAuditLogsPage 游标分页查审计（cursor 为上一页最后一条 id，取比它小的，倒序）。
func (s *Store) ListPlatformAuditLogsPage(ctx context.Context, tenantID, appID, sessionID string, cursorID int64, limit int) ([]PlatformAuditLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if cursorID <= 0 {
		cursorID = 1 << 62
	}
	q := `SELECT id, tenant_id, app_id, session_id, actor, action, target, status, detail_json, created_at FROM platform_audit_logs WHERE tenant_id = ? AND id < ?`
	args := []any{tenantID, cursorID}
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

// ListPlatformKnowledgeSourcesPage 游标分页查知识源（按 id 升序，cursor 为上一页最后一条 id）。
func (s *Store) ListPlatformKnowledgeSourcesPage(ctx context.Context, tenantID, appID, typ, cursorID string, limit int) ([]PlatformKnowledgeSource, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT ` + platformKnowledgeSourceCols + ` FROM platform_knowledge_sources WHERE tenant_id = ?`
	args := []any{tenantID}
	if cursorID != "" {
		q += ` AND source_id > ?`
		args = append(args, cursorID)
	}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	if typ != "" {
		q += ` AND type = ?`
		args = append(args, typ)
	}
	q += ` ORDER BY source_id ASC LIMIT ?`
	args = append(args, limit)
	var rows []PlatformKnowledgeSource
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}
