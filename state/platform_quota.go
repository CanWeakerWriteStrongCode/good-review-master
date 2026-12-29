package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// PlatformQuota 租户或 App 级配额（app_id 为空 = 租户级默认配额；数值字段 0 表示不限制/继承）。
type PlatformQuota struct {
	TenantID               string  `json:"tenant_id"`
	AppID                  string  `json:"app_id"`
	MaxConcurrentSessions  int     `json:"max_concurrent_sessions"`
	MaxConcurrentSandboxes int     `json:"max_concurrent_sandboxes"`
	MaxSessionTTLSeconds   int     `json:"max_session_ttl_seconds"`
	MaxCPUMillicores       int     `json:"max_cpu_millicores"`
	MaxMemoryMB            int     `json:"max_memory_mb"`
	APIQPS                 float64 `json:"api_qps"`
	MaxWebhookAttempts     int     `json:"max_webhook_attempts"`
	UpdatedAt              int64   `json:"updated_at"`
}

const platformQuotaCols = `tenant_id, app_id, max_concurrent_sessions, max_concurrent_sandboxes, max_session_ttl_seconds, max_cpu_millicores, max_memory_mb, api_qps, max_webhook_attempts, updated_at`

// UpsertPlatformQuota 新增或覆盖配额行。
func (s *Store) UpsertPlatformQuota(ctx context.Context, row PlatformQuota) (PlatformQuota, error) {
	row.UpdatedAt = time.Now().Unix()
	err := s.db.WithContext(ctx).Exec(`INSERT INTO platform_quotas (`+platformQuotaCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (tenant_id, app_id) DO UPDATE SET
			max_concurrent_sessions = EXCLUDED.max_concurrent_sessions,
			max_concurrent_sandboxes = EXCLUDED.max_concurrent_sandboxes,
			max_session_ttl_seconds = EXCLUDED.max_session_ttl_seconds,
			max_cpu_millicores = EXCLUDED.max_cpu_millicores,
			max_memory_mb = EXCLUDED.max_memory_mb,
			api_qps = EXCLUDED.api_qps,
			max_webhook_attempts = EXCLUDED.max_webhook_attempts,
			updated_at = EXCLUDED.updated_at`,
		row.TenantID, row.AppID, row.MaxConcurrentSessions, row.MaxConcurrentSandboxes,
		row.MaxSessionTTLSeconds, row.MaxCPUMillicores, row.MaxMemoryMB, row.APIQPS,
		row.MaxWebhookAttempts, row.UpdatedAt).Error
	return row, err
}

// GetPlatformQuota 按 (tenant_id, app_id) 精确查询配额行（未配置返回 ok=false 与零值）。
func (s *Store) GetPlatformQuota(ctx context.Context, tenantID, appID string) (PlatformQuota, bool, error) {
	var rows []PlatformQuota
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformQuotaCols+` FROM platform_quotas WHERE tenant_id = ? AND app_id = ?`, tenantID, appID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformQuota{}, false, err
	}
	return rows[0], true, nil
}

// ListPlatformQuotas 查询租户下全部配额行（含租户级默认行）。
func (s *Store) ListPlatformQuotas(ctx context.Context, tenantID string) ([]PlatformQuota, error) {
	rows := make([]PlatformQuota, 0)
	q := `SELECT ` + platformQuotaCols + ` FROM platform_quotas`
	args := []any{}
	if tenantID != "" {
		q += ` WHERE tenant_id = ?`
		args = append(args, tenantID)
	}
	q += ` ORDER BY tenant_id ASC, app_id ASC`
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// DeletePlatformQuota 删除配额行（删除后恢复默认不限）。
func (s *Store) DeletePlatformQuota(ctx context.Context, tenantID, appID string) error {
	return s.db.WithContext(ctx).Exec(`DELETE FROM platform_quotas WHERE tenant_id = ? AND app_id = ?`, tenantID, appID).Error
}

// PlatformQuotaExceededError 配额超限（HTTP 层映射 429 QUOTA_EXCEEDED）。
type PlatformQuotaExceededError struct {
	Resource string `json:"resource"`
	Max      int    `json:"max"`
	Current  int    `json:"current"` // 本次申请前的当前占用；对规格类限额表示本次申请的数值
	Unit     string `json:"unit,omitempty"`
}

func (e *PlatformQuotaExceededError) Error() string {
	return fmt.Sprintf("平台配额超限：%s 当前/申请=%d，上限=%d", e.Resource, e.Current, e.Max)
}

// PlatformScopeInactiveError 租户或 App 被停用（HTTP 层映射 403）。
type PlatformScopeInactiveError struct {
	Scope string `json:"scope"` // tenant / app
	ID    string `json:"id"`
}

func (e *PlatformScopeInactiveError) Error() string {
	return fmt.Sprintf("平台 %s 已停用或非 active 状态：%s", e.Scope, e.ID)
}

// IsPlatformQuotaExceeded 判断是否为配额超限错误。
func IsPlatformQuotaExceeded(err error) bool {
	var qe *PlatformQuotaExceededError
	return errors.As(err, &qe)
}

// CreatePlatformSessionWithinQuota 在单事务内完成：
//  1. 按租户加 Postgres 事务级咨询锁（序列化同租户并发建会话，防止并发突破并发配额）；
//  2. session_key 幂等查询（命中直接返回已存在会话，不占配额）；
//  3. 校验租户与 App 均为 active；
//  4. 校验并发会话数与运行中沙箱数配额；
//  5. 写入会话行。
func (s *Store) CreatePlatformSessionWithinQuota(ctx context.Context, row PlatformSession, q PlatformQuota) (PlatformSession, bool, error) {
	now := time.Now().Unix()
	row.CreatedAt, row.UpdatedAt = now, now
	var result PlatformSession
	created := false

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, "plat-sess-quota:"+row.TenantID).Error; err != nil {
			return err
		}

		// 幂等复用已存在的同 key 会话
		var existRows []PlatformSession
		if err := tx.Raw(`SELECT session_id, tenant_id, app_id, session_key, external_ref, template_id, status, sandbox_id, workspace_dir, harness_session_id, workspace_key, metadata_json, created_at, updated_at
			FROM platform_sessions WHERE tenant_id = ? AND app_id = ? AND session_key = ?`, row.TenantID, row.AppID, row.SessionKey).Scan(&existRows).Error; err != nil {
			return err
		}
		if len(existRows) > 0 {
			result = existRows[0]
			created = false
			return nil
		}

		// 校验租户状态
		var tenantStatuses []string
		if err := tx.Raw(`SELECT status FROM tenants WHERE id = ?`, row.TenantID).Scan(&tenantStatuses).Error; err != nil {
			return err
		}
		if len(tenantStatuses) > 0 && tenantStatuses[0] != "active" {
			return &PlatformScopeInactiveError{Scope: "tenant", ID: row.TenantID}
		}
		// 校验 App 状态
		var appStatuses []string
		if err := tx.Raw(`SELECT status FROM apps WHERE tenant_id = ? AND id = ?`, row.TenantID, row.AppID).Scan(&appStatuses).Error; err != nil {
			return err
		}
		if len(appStatuses) > 0 && appStatuses[0] != "active" {
			return &PlatformScopeInactiveError{Scope: "app", ID: row.AppID}
		}

		appScoped := q.AppID != ""
		if q.MaxConcurrentSessions > 0 {
			countSQL := `SELECT COUNT(*) FROM platform_sessions WHERE tenant_id = ? AND status NOT IN ('stopped', 'failed')`
			args := []any{row.TenantID}
			if appScoped {
				countSQL += ` AND app_id = ?`
				args = append(args, row.AppID)
			}
			var count int64
			if err := tx.Raw(countSQL, args...).Scan(&count).Error; err != nil {
				return err
			}
			if int(count) >= q.MaxConcurrentSessions {
				return &PlatformQuotaExceededError{Resource: "max_concurrent_sessions", Max: q.MaxConcurrentSessions, Current: int(count)}
			}
		}

		if q.MaxConcurrentSandboxes > 0 {
			countSQL := `SELECT COUNT(*) FROM platform_sandbox_instances i JOIN platform_sessions s ON s.session_id = i.session_id
				WHERE i.status = 'running' AND s.tenant_id = ?`
			args := []any{row.TenantID}
			if appScoped {
				countSQL += ` AND s.app_id = ?`
				args = append(args, row.AppID)
			}
			var count int64
			if err := tx.Raw(countSQL, args...).Scan(&count).Error; err != nil {
				return err
			}
			if int(count) >= q.MaxConcurrentSandboxes {
				return &PlatformQuotaExceededError{Resource: "max_concurrent_sandboxes", Max: q.MaxConcurrentSandboxes, Current: int(count)}
			}
		}

		res := tx.Exec(`INSERT INTO platform_sessions
			(session_id, tenant_id, app_id, session_key, external_ref, template_id, status, sandbox_id, workspace_dir, harness_session_id, workspace_key, metadata_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.ID, row.TenantID, row.AppID, row.SessionKey, row.ExternalRef, row.TemplateID, row.Status,
			row.SandboxID, row.WorkspaceDir, row.HarnessSessionID, row.WorkspaceKey, defaultJSON(row.MetadataJSON), row.CreatedAt, row.UpdatedAt)
		if res.Error != nil {
			return res.Error
		}
		result = row
		created = true
		return nil
	})
	if err != nil {
		return PlatformSession{}, false, err
	}
	return result, created, nil
}
