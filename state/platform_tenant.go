package state

import (
	"context"
	"errors"
	"time"
)

// ErrInvalidPlatformScope 租户/App 参数非法（空 ID、非法状态等）。
var ErrInvalidPlatformScope = errors.New("invalid platform tenant/app")

// ListPlatformTenants 返回全部租户。
func (s *Store) ListPlatformTenants(ctx context.Context) ([]PlatformTenant, error) {
	rows := make([]PlatformTenant, 0)
	err := s.db.WithContext(ctx).Raw(`SELECT id, name, status, created_at FROM tenants ORDER BY id ASC`).Scan(&rows).Error
	return rows, err
}

// CreatePlatformTenant 创建租户（同名幂等返回 created=false）。
func (s *Store) CreatePlatformTenant(ctx context.Context, row PlatformTenant) (PlatformTenant, bool, error) {
	if row.ID == "" {
		return PlatformTenant{}, false, ErrInvalidPlatformScope
	}
	if row.Name == "" {
		row.Name = row.ID
	}
	if row.Status == "" {
		row.Status = "active"
	}
	if row.Status != "active" && row.Status != "suspended" {
		return PlatformTenant{}, false, ErrInvalidPlatformScope
	}
	row.CreatedAt = time.Now().Unix()
	res := s.db.WithContext(ctx).Exec(`INSERT INTO tenants (id, name, status, created_at) VALUES (?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`,
		row.ID, row.Name, row.Status, row.CreatedAt)
	if res.Error != nil {
		return PlatformTenant{}, false, res.Error
	}
	if res.RowsAffected == 0 {
		existing, _, err := s.GetPlatformTenant(row.ID)
		return existing, false, err
	}
	return row, true, nil
}

// UpdatePlatformTenant 更新租户名称/状态（白名单字段）。默认种子租户允许改名但禁停由上层控制或此处限制。
func (s *Store) UpdatePlatformTenant(ctx context.Context, id, name, status string) (PlatformTenant, bool, error) {
	existing, ok, err := s.GetPlatformTenant(id)
	if err != nil || !ok {
		return existing, ok, err
	}
	if name != "" {
		existing.Name = name
	}
	if status != "" {
		if status != "active" && status != "suspended" {
			return existing, true, ErrInvalidPlatformScope
		}
		existing.Status = status
	}
	err = s.db.WithContext(ctx).Exec(`UPDATE tenants SET name = ?, status = ? WHERE id = ?`, existing.Name, existing.Status, id).Error
	return existing, true, err
}

// ListPlatformApps 返回某租户下的 App（tenantID 为空返回全部）。
func (s *Store) ListPlatformApps(ctx context.Context, tenantID string) ([]PlatformApp, error) {
	rows := make([]PlatformApp, 0)
	q := `SELECT id, tenant_id, name, description, status, created_at FROM apps`
	args := []any{}
	if tenantID != "" {
		q += ` WHERE tenant_id = ?`
		args = append(args, tenantID)
	}
	q += ` ORDER BY tenant_id ASC, id ASC`
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// CreatePlatformApp 创建 App（同 tenant+id 幂等返回 created=false）。
func (s *Store) CreatePlatformApp(ctx context.Context, row PlatformApp) (PlatformApp, bool, error) {
	if row.ID == "" || row.TenantID == "" {
		return PlatformApp{}, false, ErrInvalidPlatformScope
	}
	if row.Name == "" {
		row.Name = row.ID
	}
	if row.Status == "" {
		row.Status = "active"
	}
	if row.Status != "active" && row.Status != "suspended" {
		return PlatformApp{}, false, ErrInvalidPlatformScope
	}
	if _, ok, err := s.GetPlatformTenant(row.TenantID); err != nil {
		return row, false, err
	} else if !ok {
		return PlatformApp{}, false, ErrInvalidPlatformScope
	}
	row.CreatedAt = time.Now().Unix()
	res := s.db.WithContext(ctx).Exec(`INSERT INTO apps (id, tenant_id, name, description, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (tenant_id, id) DO NOTHING`,
		row.ID, row.TenantID, row.Name, row.Description, row.Status, row.CreatedAt)
	if res.Error != nil {
		return PlatformApp{}, false, res.Error
	}
	if res.RowsAffected == 0 {
		existing, _, err := s.GetPlatformApp(row.TenantID, row.ID)
		return existing, false, err
	}
	return row, true, nil
}

// UpdatePlatformApp 更新 App 名称/描述/状态（白名单字段）。
func (s *Store) UpdatePlatformApp(ctx context.Context, tenantID, appID, name, description, status string) (PlatformApp, bool, error) {
	existing, ok, err := s.GetPlatformApp(tenantID, appID)
	if err != nil || !ok {
		return existing, ok, err
	}
	if name != "" {
		existing.Name = name
	}
	if description != "" {
		existing.Description = description
	}
	if status != "" {
		if status != "active" && status != "suspended" {
			return existing, true, ErrInvalidPlatformScope
		}
		existing.Status = status
	}
	err = s.db.WithContext(ctx).Exec(`UPDATE apps SET name = ?, description = ?, status = ? WHERE tenant_id = ? AND id = ?`,
		existing.Name, existing.Description, existing.Status, tenantID, appID).Error
	return existing, true, err
}

// ListPlatformSessionsAdmin 管理端按条件分页查询会话（返回 items 与 total）。
func (s *Store) ListPlatformSessionsAdmin(ctx context.Context, tenantID, appID, status string, limit, offset int) ([]PlatformSession, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	where := ` WHERE 1 = 1`
	args := []any{}
	if tenantID != "" {
		where += ` AND tenant_id = ?`
		args = append(args, tenantID)
	}
	if appID != "" {
		where += ` AND app_id = ?`
		args = append(args, appID)
	}
	if status != "" {
		where += ` AND status = ?`
		args = append(args, status)
	}
	var total int64
	if err := s.db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM platform_sessions`+where, args...).Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := scanPlatformSessions(s.db.WithContext(ctx).Raw(
		`SELECT session_id, tenant_id, app_id, session_key, external_ref, template_id, status, sandbox_id, workspace_dir, harness_session_id, workspace_key, metadata_json, created_at, updated_at
		 FROM platform_sessions`+where+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, queryArgs...))
	if rows == nil {
		rows = []PlatformSession{}
	}
	return rows, total, err
}

// ListPlatformRunsBySession 返回会话最近的 Run（按创建时间倒序）。
func (s *Store) ListPlatformRunsBySession(ctx context.Context, sessionID string, limit int) ([]PlatformRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows := make([]PlatformRun, 0)
	err := s.db.WithContext(ctx).Raw(`SELECT run_id, session_id, status, input_json, result_json, error, idempotency_key, started_at, finished_at, created_at, updated_at
		FROM platform_runs WHERE session_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, sessionID, limit).Scan(&rows).Error
	return rows, err
}

// PlatformUsageDailyRow 按天聚合的用量行。
type PlatformUsageDailyRow struct {
	Day        string  `json:"day"`
	Metric     string  `json:"metric"`
	Unit       string  `json:"unit"`
	TotalValue float64 `json:"total_value"`
	Count      int64   `json:"count"`
}

// SummarizePlatformUsageDaily 按 UTC 自然日 + metric 聚合用量（sinceUnix 之前的记录不计）。
func (s *Store) SummarizePlatformUsageDaily(ctx context.Context, tenantID, appID string, sinceUnix int64) ([]PlatformUsageDailyRow, error) {
	type rawRow struct {
		DayTs      int64   `gorm:"column:day_ts"`
		Metric     string  `gorm:"column:metric"`
		Unit       string  `gorm:"column:unit"`
		TotalValue float64 `gorm:"column:total_value"`
		Count      int64   `gorm:"column:cnt"`
	}
	q := `SELECT (CAST(FLOOR(recorded_at / 86400) AS BIGINT) * 86400) AS day_ts, metric, unit, COALESCE(SUM(value), 0) AS total_value, COUNT(*) AS cnt
		FROM platform_usage_records WHERE 1 = 1`
	args := []any{}
	if tenantID != "" {
		q += ` AND tenant_id = ?`
		args = append(args, tenantID)
	}
	if appID != "" {
		q += ` AND app_id = ?`
		args = append(args, appID)
	}
	if sinceUnix > 0 {
		q += ` AND recorded_at >= ?`
		args = append(args, sinceUnix)
	}
	q += ` GROUP BY day_ts, metric, unit ORDER BY day_ts ASC, metric ASC`
	var raws []rawRow
	if err := s.db.WithContext(ctx).Raw(q, args...).Scan(&raws).Error; err != nil {
		return nil, err
	}
	out := make([]PlatformUsageDailyRow, 0, len(raws))
	for _, r := range raws {
		out = append(out, PlatformUsageDailyRow{
			Day: time.Unix(r.DayTs, 0).UTC().Format("2006-01-02"), Metric: r.Metric, Unit: r.Unit, TotalValue: r.TotalValue, Count: r.Count,
		})
	}
	return out, nil
}

// ListPlatformSandboxInstancesBySession 返回某会话的全部沙箱台账记录（含已停止，按启动时间倒序）。
func (s *Store) ListPlatformSandboxInstancesBySession(ctx context.Context, sessionID string) ([]PlatformSandboxInstance, error) {
	rows := make([]PlatformSandboxInstance, 0)
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformSandboxCols+` FROM platform_sandbox_instances WHERE session_id = ? ORDER BY started_at DESC LIMIT 20`, sessionID).Scan(&rows).Error
	return rows, err
}

// ListPlatformAuditLogsAdmin 管理端审计查询：tenantID/appID/sessionID/action 均可选过滤，支持 id 游标倒序分页。
func (s *Store) ListPlatformAuditLogsAdmin(ctx context.Context, tenantID, appID, sessionID, action string, cursorID int64, limit int) ([]PlatformAuditLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if cursorID <= 0 {
		cursorID = 1 << 62
	}
	q := `SELECT id, tenant_id, app_id, session_id, actor, action, target, status, detail_json, created_at FROM platform_audit_logs WHERE id < ?`
	args := []any{cursorID}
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
	if action != "" {
		q += ` AND action = ?`
		args = append(args, action)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows := make([]PlatformAuditLog, 0)
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}
