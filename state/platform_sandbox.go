package state

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// PlatformSandboxInstance 平台沙箱实例持久化记录（供重启恢复与孤儿回收使用）。
type PlatformSandboxInstance struct {
	ID          string `json:"id" gorm:"column:sandbox_id"`
	SessionID   string `json:"session_id"`
	Provider    string `json:"provider"`
	ProviderRef string `json:"provider_ref"`
	Status      string `json:"status"`
	Endpoint    string `json:"endpoint,omitempty"`
	Image       string `json:"image,omitempty"`
	StartedAt   int64  `json:"started_at"`
	StoppedAt   int64  `json:"stopped_at,omitempty"`
	Reason      string `json:"reason,omitempty"`
	// ExpiresAt 下次空闲到期回收的绝对 Unix 秒时间戳（随任务活动滑动续期）。
	ExpiresAt int64 `json:"expires_at,omitempty"`
	UpdatedAt int64 `json:"updated_at"`
}

const platformSandboxCols = `sandbox_id, session_id, provider, provider_ref, status, endpoint, image, started_at, stopped_at, reason, expires_at, updated_at`

// CreatePlatformSandboxInstance 记录一个已启动沙箱。
func (s *Store) CreatePlatformSandboxInstance(ctx context.Context, row PlatformSandboxInstance) error {
	now := time.Now().Unix()
	row.StartedAt, row.UpdatedAt = now, now
	return s.db.WithContext(ctx).Exec(`INSERT INTO platform_sandbox_instances (`+platformSandboxCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (sandbox_id) DO UPDATE SET
		status = EXCLUDED.status, provider_ref = EXCLUDED.provider_ref, endpoint = EXCLUDED.endpoint,
		stopped_at = 0, reason = '', expires_at = EXCLUDED.expires_at, updated_at = EXCLUDED.updated_at`,
		row.ID, row.SessionID, row.Provider, row.ProviderRef, defaultStr(row.Status, "running"), row.Endpoint, row.Image,
		row.StartedAt, row.StoppedAt, row.Reason, row.ExpiresAt, row.UpdatedAt).Error
}

// UpdatePlatformSandboxExpiresAt 更新沙箱实例的空闲到期时间（滑动续期）。
func (s *Store) UpdatePlatformSandboxExpiresAt(ctx context.Context, sandboxID string, expiresAt int64) error {
	return s.db.WithContext(ctx).Exec(`UPDATE platform_sandbox_instances SET expires_at = ?, updated_at = ? WHERE sandbox_id = ?`,
		expiresAt, time.Now().Unix(), sandboxID).Error
}

// ListRunningSandboxInstancesByWorkspaceKey 列出除 excludeSessionID 外、同一 workspace_key 下仍标记 running 的沙箱实例。
// 用于挂载共享宿主工作目录前清理旧容器，避免两个容器同时写同一目录。
func (s *Store) ListRunningSandboxInstancesByWorkspaceKey(ctx context.Context, workspaceKey, excludeSessionID string) ([]PlatformSandboxInstance, error) {
	var rows []PlatformSandboxInstance
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformSandboxCols+` FROM platform_sandbox_instances
		WHERE status = 'running' AND session_id <> ? AND session_id IN (SELECT session_id FROM platform_sessions WHERE workspace_key = ?)
		ORDER BY started_at ASC`, excludeSessionID, workspaceKey).Scan(&rows).Error
	return rows, err
}

// GetActivePlatformSandboxForSession 查某会话当前运行中的沙箱实例。
func (s *Store) GetActivePlatformSandboxForSession(ctx context.Context, sessionID string) (PlatformSandboxInstance, bool, error) {
	var rows []PlatformSandboxInstance
	err := s.db.WithContext(ctx).Raw(`SELECT `+platformSandboxCols+` FROM platform_sandbox_instances WHERE session_id = ? AND status = 'running' ORDER BY updated_at DESC LIMIT 1`, sessionID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformSandboxInstance{}, false, err
	}
	return rows[0], true, nil
}

// ListRunningPlatformSandboxInstances 列出所有标记为 running 的沙箱实例。
func (s *Store) ListRunningPlatformSandboxInstances(ctx context.Context) ([]PlatformSandboxInstance, error) {
	var rows []PlatformSandboxInstance
	err := s.db.WithContext(ctx).Raw(`SELECT ` + platformSandboxCols + ` FROM platform_sandbox_instances WHERE status = 'running' ORDER BY started_at ASC`).Scan(&rows).Error
	return rows, err
}

// MarkPlatformSandboxStopped 将实例标记为 stopped（幂等）。
func (s *Store) MarkPlatformSandboxStopped(ctx context.Context, id, reason string) error {
	now := time.Now().Unix()
	return s.db.WithContext(ctx).Exec(`UPDATE platform_sandbox_instances SET status = 'stopped', stopped_at = ?, reason = ?, updated_at = ? WHERE sandbox_id = ?`,
		now, reason, now, id).Error
}

// ClaimNextQueuedPlatformRun 原子领取会话下一个 queued Run（FOR UPDATE SKIP LOCKED 防多 worker 抢同一 Run）。
func (s *Store) ClaimNextQueuedPlatformRun(ctx context.Context, sessionID string) (PlatformRun, bool, error) {
	var claimed []PlatformRun
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Raw(`SELECT run_id FROM platform_runs WHERE session_id = ? AND status = 'queued' ORDER BY queue_seq ASC LIMIT 1 FOR UPDATE SKIP LOCKED`, sessionID).Scan(&ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		now := time.Now().Unix()
		if err := tx.Exec(`UPDATE platform_runs SET status = ?, started_at = ?, updated_at = ? WHERE run_id = ?`,
			PlatformRunRunning, now, now, ids[0]).Error; err != nil {
			return err
		}
		return tx.Raw(`SELECT run_id, session_id, status, input_json, result_json, error, idempotency_key, started_at, finished_at, created_at, updated_at FROM platform_runs WHERE run_id = ?`, ids[0]).Scan(&claimed).Error
	})
	if err != nil || len(claimed) == 0 {
		return PlatformRun{}, false, err
	}
	return claimed[0], true, nil
}
