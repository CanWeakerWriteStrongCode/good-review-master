package state

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// GetGroupSettingsByID 按主键 ID 查询群配置（用于校验 root_id 短引用 r<id> 归属）。
func (s *Store) GetGroupSettingsByID(ctx context.Context, id int64) (GroupSettings, bool, error) {
	var row GroupSettings
	err := s.db.WithContext(ctx).Table("group_settings").Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return GroupSettings{}, false, nil
	}
	if err != nil {
		return GroupSettings{}, false, err
	}
	return row, true, nil
}

// FindLatestActivePlatformSessionByExternalRef 查找某外部引用（渠道会话写入的是群窗口键，
// 如 <channel>:<workspace_id>:<group_id>）最近一个仍活跃的会话。
// stopped / stopping / failed 视为非活跃，由调用方重建新会话。
func (s *Store) FindLatestActivePlatformSessionByExternalRef(ctx context.Context, tenantID, externalRef string) (PlatformSession, bool, error) {
	rows, err := scanPlatformSessions(s.db.WithContext(ctx).Raw(
		`SELECT session_id, tenant_id, app_id, session_key, external_ref, template_id, status, sandbox_id, workspace_dir, harness_session_id, workspace_key, metadata_json, created_at, updated_at
		 FROM platform_sessions
		 WHERE tenant_id = ? AND external_ref = ? AND status NOT IN (?, ?, ?)
		 ORDER BY created_at DESC, id DESC LIMIT 1`,
		tenantID, externalRef, PlatformSessionStopped, PlatformSessionStopping, PlatformSessionFailed))
	if err != nil || len(rows) == 0 {
		return PlatformSession{}, false, err
	}
	return rows[0], true, nil
}

// ClaimNextQueuedPlatformRunIfIdle 原子领取下一个 queued Run，但仅当会话当前没有其他 running/waiting_input 的 Run。
// 用于拉取式桥接的单会话串行执行：沙箱内插件一次只处理一个 Run，Run 终态后再领取下一个。
func (s *Store) ClaimNextQueuedPlatformRunIfIdle(ctx context.Context, sessionID string) (PlatformRun, bool, error) {
	var claimed []PlatformRun
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Raw(`SELECT run_id FROM platform_runs
			WHERE session_id = ? AND status = 'queued'
			  AND NOT EXISTS (
			    SELECT 1 FROM platform_runs r WHERE r.session_id = ? AND r.status IN ('running', 'waiting_input')
			  )
			ORDER BY queue_seq ASC LIMIT 1 FOR UPDATE SKIP LOCKED`, sessionID, sessionID).Scan(&ids).Error; err != nil {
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
