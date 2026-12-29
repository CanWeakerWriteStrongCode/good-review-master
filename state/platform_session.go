package state

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 云 Harness 平台会话状态。
const (
	PlatformSessionCreating = "creating"
	PlatformSessionReady    = "ready"
	PlatformSessionRunning  = "running"
	PlatformSessionIdle     = "idle"
	PlatformSessionStopping = "stopping"
	PlatformSessionStopped  = "stopped"
	PlatformSessionFailed   = "failed"
)

// 云 Harness 平台 Run 状态。
const (
	PlatformRunQueued    = "queued"
	PlatformRunRunning   = "running"
	PlatformRunWaiting   = "waiting_input"
	PlatformRunCompleted = "completed"
	PlatformRunFailed    = "failed"
	PlatformRunCancelled = "cancelled"
)

// PlatformSession 平台会话。
type PlatformSession struct {
	ID           string `json:"id" gorm:"column:session_id"`
	TenantID     string `json:"tenant_id"`
	AppID        string `json:"app_id"`
	SessionKey   string `json:"session_key"`
	ExternalRef  string `json:"external_ref,omitempty"`
	TemplateID   string `json:"template_id,omitempty"`
	Status       string `json:"status"`
	SandboxID    string `json:"sandbox_id,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
	// WorkspaceKey 外部持久工作区的目录段键（渠道会话按窗口键派生，同一窗口跨沙箱重建复用同一工作目录）。
	WorkspaceKey     string `json:"workspace_key,omitempty"`
	HarnessSessionID string `json:"harness_session_id,omitempty"`
	MetadataJSON     string `json:"-"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
}

// PlatformRun 平台一次运行。
type PlatformRun struct {
	ID             string `json:"id" gorm:"column:run_id"`
	SessionID      string `json:"session_id"`
	Status         string `json:"status"`
	InputJSON      string `json:"input_json"`
	ResultJSON     string `json:"result_json,omitempty"`
	Error          string `json:"error,omitempty"`
	IdempotencyKey string `json:"-"`
	StartedAt      int64  `json:"started_at"`
	FinishedAt     int64  `json:"finished_at,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// PlatformSessionEvent 会话事件（seq 在会话内单调递增，供 SSE Last-Event-ID 续传）。
type PlatformSessionEvent struct {
	ID          int64  `json:"-"`
	SessionID   string `json:"-"`
	RunID       string `json:"run_id,omitempty"`
	Seq         int64  `json:"seq"`
	Type        string `json:"type"`
	PayloadJSON string `json:"payload_json"`
	CreatedAt   int64  `json:"created_at"`
}

// CreatePlatformSession 幂等按 (tenant, app, session_key) 创建会话；返回 created 表示是否新建。
func (s *Store) CreatePlatformSession(ctx context.Context, row PlatformSession) (PlatformSession, bool, error) {
	now := time.Now().Unix()
	row.CreatedAt, row.UpdatedAt = now, now
	res := s.db.WithContext(ctx).Exec(`INSERT INTO platform_sessions
		(session_id, tenant_id, app_id, session_key, external_ref, template_id, status, sandbox_id, workspace_dir, harness_session_id, workspace_key, metadata_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		row.ID, row.TenantID, row.AppID, row.SessionKey, row.ExternalRef, row.TemplateID, row.Status,
		row.SandboxID, row.WorkspaceDir, row.HarnessSessionID, row.WorkspaceKey, defaultJSON(row.MetadataJSON), row.CreatedAt, row.UpdatedAt)
	if res.Error != nil {
		return PlatformSession{}, false, res.Error
	}
	if res.RowsAffected == 1 {
		return row, true, nil
	}
	existing, _, err := s.GetPlatformSessionByKey(ctx, row.TenantID, row.AppID, row.SessionKey)
	return existing, false, err
}

// GetPlatformSession 按 ID 查会话。
func (s *Store) GetPlatformSession(ctx context.Context, id string) (PlatformSession, bool, error) {
	rows, err := scanPlatformSessions(s.db.WithContext(ctx).Raw(
		`SELECT session_id, tenant_id, app_id, session_key, external_ref, template_id, status, sandbox_id, workspace_dir, harness_session_id, workspace_key, metadata_json, created_at, updated_at FROM platform_sessions WHERE session_id = ?`, id))
	if err != nil || len(rows) == 0 {
		return PlatformSession{}, false, err
	}
	return rows[0], true, nil
}

// GetPlatformSessionByKey 按租户/App/session_key 查会话。
func (s *Store) GetPlatformSessionByKey(ctx context.Context, tenantID, appID, key string) (PlatformSession, bool, error) {
	rows, err := scanPlatformSessions(s.db.WithContext(ctx).Raw(
		`SELECT session_id, tenant_id, app_id, session_key, external_ref, template_id, status, sandbox_id, workspace_dir, harness_session_id, workspace_key, metadata_json, created_at, updated_at FROM platform_sessions WHERE tenant_id = ? AND app_id = ? AND session_key = ?`,
		tenantID, appID, key))
	if err != nil || len(rows) == 0 {
		return PlatformSession{}, false, err
	}
	return rows[0], true, nil
}

func scanPlatformSessions(db *gorm.DB) ([]PlatformSession, error) {
	var rows []PlatformSession
	err := db.Scan(&rows).Error
	return rows, err
}

// UpdatePlatformSessionFields 更新允许的字段。
func (s *Store) UpdatePlatformSessionFields(ctx context.Context, id string, fields map[string]any) (PlatformSession, error) {
	allowed := map[string]bool{
		"status": true, "sandbox_id": true, "workspace_dir": true, "workspace_key": true,
		"harness_session_id": true, "external_ref": true, "metadata_json": true,
	}
	updates := map[string]any{"updated_at": time.Now().Unix()}
	for k, v := range fields {
		if allowed[k] {
			updates[k] = v
		}
	}
	if err := s.db.WithContext(ctx).Table("platform_sessions").Where("session_id = ?", id).Updates(updates).Error; err != nil {
		return PlatformSession{}, err
	}
	row, ok, err := s.GetPlatformSession(ctx, id)
	if err != nil {
		return PlatformSession{}, err
	}
	if !ok {
		return PlatformSession{}, errors.New("platform session not found: " + id)
	}
	return row, nil
}

// CreatePlatformRun 创建 Run；idempotency_key 非空时同 session 幂等复用（created=false）。
func (s *Store) CreatePlatformRun(ctx context.Context, row PlatformRun) (PlatformRun, bool, error) {
	now := time.Now().Unix()
	row.CreatedAt, row.UpdatedAt = now, now
	res := s.db.WithContext(ctx).Exec(`INSERT INTO platform_runs
		(run_id, session_id, status, input_json, result_json, error, idempotency_key, started_at, finished_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		row.ID, row.SessionID, row.Status, defaultJSON(row.InputJSON), defaultJSON(row.ResultJSON), row.Error,
		row.IdempotencyKey, row.StartedAt, row.FinishedAt, row.CreatedAt, row.UpdatedAt)
	if res.Error != nil {
		return PlatformRun{}, false, res.Error
	}
	if res.RowsAffected == 1 {
		return row, true, nil
	}
	if row.IdempotencyKey != "" {
		existing, ok, err := s.GetPlatformRunByIdempotency(ctx, row.SessionID, row.IdempotencyKey)
		if err != nil {
			return PlatformRun{}, false, err
		}
		if ok {
			return existing, false, nil
		}
	}
	existing, ok, err := s.GetPlatformRun(ctx, row.ID)
	if err != nil {
		return PlatformRun{}, false, err
	}
	if !ok {
		return PlatformRun{}, false, errors.New("platform run conflict but not found")
	}
	return existing, false, nil
}

// GetPlatformRun 按 ID 查 Run。
func (s *Store) GetPlatformRun(ctx context.Context, id string) (PlatformRun, bool, error) {
	var rows []PlatformRun
	err := s.db.WithContext(ctx).Raw(`SELECT run_id, session_id, status, input_json, result_json, error, idempotency_key, started_at, finished_at, created_at, updated_at FROM platform_runs WHERE run_id = ?`, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformRun{}, false, err
	}
	return rows[0], true, nil
}

// GetPlatformRunByIdempotency 按幂等键查 Run。
func (s *Store) GetPlatformRunByIdempotency(ctx context.Context, sessionID, key string) (PlatformRun, bool, error) {
	var rows []PlatformRun
	err := s.db.WithContext(ctx).Raw(`SELECT run_id, session_id, status, input_json, result_json, error, idempotency_key, started_at, finished_at, created_at, updated_at FROM platform_runs WHERE session_id = ? AND idempotency_key = ?`, sessionID, key).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return PlatformRun{}, false, err
	}
	return rows[0], true, nil
}

// ListActivePlatformRuns 查某会话未完成（queued/running/waiting_input）的 Run。
func (s *Store) ListActivePlatformRuns(ctx context.Context, sessionID string) ([]PlatformRun, error) {
	var rows []PlatformRun
	err := s.db.WithContext(ctx).Raw(`SELECT run_id, session_id, status, input_json, result_json, error, idempotency_key, started_at, finished_at, created_at, updated_at FROM platform_runs WHERE session_id = ? AND status IN ('queued','running','waiting_input') ORDER BY queue_seq ASC`, sessionID).Scan(&rows).Error
	return rows, err
}

// ListNonTerminalPlatformRuns 查全库未完成的 Run（控制面重启恢复用）。
func (s *Store) ListNonTerminalPlatformRuns(ctx context.Context) ([]PlatformRun, error) {
	var rows []PlatformRun
	err := s.db.WithContext(ctx).Raw(`SELECT run_id, session_id, status, input_json, result_json, error, idempotency_key, started_at, finished_at, created_at, updated_at FROM platform_runs WHERE status IN ('queued','running','waiting_input')`).Scan(&rows).Error
	return rows, err
}

// UpdatePlatformRunFields 更新允许的字段。
func (s *Store) UpdatePlatformRunFields(ctx context.Context, id string, fields map[string]any) (PlatformRun, error) {
	allowed := map[string]bool{
		"status": true, "result_json": true, "error": true,
		"started_at": true, "finished_at": true,
	}
	updates := map[string]any{"updated_at": time.Now().Unix()}
	for k, v := range fields {
		if allowed[k] {
			updates[k] = v
		}
	}
	if err := s.db.WithContext(ctx).Table("platform_runs").Where("run_id = ?", id).Updates(updates).Error; err != nil {
		return PlatformRun{}, err
	}
	row, ok, err := s.GetPlatformRun(ctx, id)
	if err != nil {
		return PlatformRun{}, err
	}
	if !ok {
		return PlatformRun{}, errors.New("platform run not found: " + id)
	}
	return row, nil
}

// AppendPlatformSessionEvent 在会话行锁内分配单调递增的 seq 并落库。
func (s *Store) AppendPlatformSessionEvent(ctx context.Context, sessionID, runID, typ, payloadJSON string) (PlatformSessionEvent, error) {
	var out PlatformSessionEvent
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var id string
		if err := tx.Raw(`SELECT session_id FROM platform_sessions WHERE session_id = ? FOR UPDATE`, sessionID).Scan(&id).Error; err != nil {
			return err
		}
		if strings.TrimSpace(id) == "" {
			return errors.New("platform session not found: " + sessionID)
		}
		var seq int64
		if err := tx.Raw(`SELECT COALESCE(MAX(seq), 0) + 1 FROM platform_session_events WHERE session_id = ?`, sessionID).Scan(&seq).Error; err != nil {
			return err
		}
		now := time.Now().Unix()
		out = PlatformSessionEvent{
			SessionID: sessionID, RunID: runID, Seq: seq, Type: typ,
			PayloadJSON: defaultJSON(payloadJSON), CreatedAt: now,
		}
		var newID int64
		if err := tx.Raw(`INSERT INTO platform_session_events (session_id, run_id, seq, type, payload_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?) RETURNING id`, out.SessionID, out.RunID, out.Seq, out.Type, out.PayloadJSON, out.CreatedAt).Scan(&newID).Error; err != nil {
			return err
		}
		out.ID = newID
		return nil
	})
	return out, err
}

// ListPlatformSessionEvents 从 afterSeq 之后按 seq 升序查事件；runID 非空时按 Run 过滤。
func (s *Store) ListPlatformSessionEvents(ctx context.Context, sessionID string, afterSeq int64, runID string, limit int) ([]PlatformSessionEvent, error) {
	if limit <= 0 {
		limit = 500
	}
	q := `SELECT id, session_id, run_id, seq, type, payload_json, created_at FROM platform_session_events WHERE session_id = ? AND seq > ?`
	args := []any{sessionID, afterSeq}
	if runID != "" {
		q += ` AND run_id = ?`
		args = append(args, runID)
	}
	q += ` ORDER BY seq ASC LIMIT ?`
	args = append(args, limit)
	var rows []PlatformSessionEvent
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

func defaultJSON(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

// ListPlatformSessionEventsAfterID 按自增 id 升序返回 id > afterID 且 type 匹配的事件（应用层有序消费回复事件用）。
func (s *Store) ListPlatformSessionEventsAfterID(ctx context.Context, afterID int64, typ string, limit int) ([]PlatformSessionEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, session_id, run_id, seq, type, payload_json, created_at FROM platform_session_events WHERE id > ?`
	args := []any{afterID}
	if typ != "" {
		q += ` AND type = ?`
		args = append(args, typ)
	}
	q += ` ORDER BY id ASC LIMIT ?`
	args = append(args, limit)
	var rows []PlatformSessionEvent
	err := s.db.WithContext(ctx).Raw(q, args...).Scan(&rows).Error
	return rows, err
}

// MaxPlatformSessionEventID 返回当前最大事件自增 id（消费器启动基线，避免重启重投历史事件）。
func (s *Store) MaxPlatformSessionEventID(ctx context.Context) (int64, error) {
	var id int64
	err := s.db.WithContext(ctx).Raw(`SELECT COALESCE(MAX(id), 0) FROM platform_session_events`).Scan(&id).Error
	return id, err
}
