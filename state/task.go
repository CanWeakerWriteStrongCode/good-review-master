package state

// tasks / task_events：harness 子代理台账的镜像与全过程事件。

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	TaskKindTask         = "task"
	TaskKindProjectQuery = "project_query"

	TaskStatusPlanning   = "planning"
	TaskStatusPlanReview = "plan_review"
	TaskStatusExecuting  = "executing"
	TaskStatusQuerying   = "querying"
	TaskStatusSucceeded  = "succeeded"
	TaskStatusFailed     = "failed"
	TaskStatusCancelled  = "cancelled"
)

// ErrTaskState 表示任务当前状态不允许该操作。
var ErrTaskState = errors.New("任务状态不允许该操作")

// ErrTaskSourceConflict 表示同一入站消息（workspace_id+group_id+source_message_id）
// 已绑定另一条任务：tasks 表按来源唯一，重复派发（例如模型对同一条消息再次调 dispatch_query）
// 不能再新建任务，调用方应返回 409 并让根会话复用/说明现有任务。
var ErrTaskSourceConflict = errors.New("该入站消息已存在任务")

// Task 一条任务台账。
//
// ID 是自增主键，也是模型侧任务号（t<id>，见 5.8 短 ID）；task_id 是内部业务键（t_xxx）。
type Task struct {
	ID               int64  `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	TaskID           string `gorm:"column:task_id" json:"task_id"`
	Kind             string `gorm:"column:kind" json:"kind"`
	ProjectID        string `gorm:"column:project_id" json:"project_id"`
	WorkspaceID      string `gorm:"column:workspace_id" json:"workspace_id"`
	GroupID          string `gorm:"column:group_id" json:"group_id"`
	SourceMessageID  string `gorm:"column:source_message_id" json:"source_message_id"`
	RequesterID      string `gorm:"column:requester_id" json:"requester_id"`
	RequesterName    string `gorm:"column:requester_name" json:"requester_name"`
	Title            string `gorm:"column:title" json:"title"`
	Brief            string `gorm:"column:brief" json:"brief"`
	Status           string `gorm:"column:status" json:"status"`
	Plan             string `gorm:"column:plan" json:"plan"`
	PlanVersion      int    `gorm:"column:plan_version" json:"plan_version"`
	DocName          string `gorm:"column:doc_name" json:"doc_name"`
	ApprovedBy       string `gorm:"column:approved_by" json:"approved_by"`
	ApprovedAt       int64  `gorm:"column:approved_at" json:"approved_at"`
	ParentSessionID  string `gorm:"column:parent_session_id" json:"parent_session_id"`
	ExternalID       string `gorm:"column:external_id" json:"external_id"`
	SubagentName     string `gorm:"column:subagent_name" json:"subagent_name"`
	ResultSummary    string `gorm:"column:result_summary" json:"result_summary"`
	Artifacts        string `gorm:"column:artifacts" json:"artifacts"`
	Error            string `gorm:"column:error" json:"error"`
	Usage            string `gorm:"column:usage" json:"usage"`
	ReceiptMessageID string `gorm:"column:receipt_message_id" json:"receipt_message_id"`
	ReportMessageID  string `gorm:"column:report_message_id" json:"report_message_id"`
	CreatedAt        int64  `gorm:"column:created_at" json:"created_at"`
	StartedAt        int64  `gorm:"column:started_at" json:"started_at"`
	EndedAt          int64  `gorm:"column:ended_at" json:"ended_at"`
	UpdatedAt        int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (Task) TableName() string { return "tasks" }

// TaskEvent 任务事件。
type TaskEvent struct {
	ID        int64  `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	TaskID    string `gorm:"column:task_id" json:"task_id"`
	Kind      string `gorm:"column:kind" json:"kind"`
	Detail    string `gorm:"column:detail" json:"detail"`
	CreatedAt int64  `gorm:"column:created_at" json:"created_at"`
}

func (TaskEvent) TableName() string { return "task_events" }

// TaskFilter 任务列表过滤条件。
type TaskFilter struct {
	ProjectID   string
	WorkspaceID string
	GroupID     string
	Statuses    []string
	Kind        string
	Limit       int
}

// NewTaskID 生成 t_<随机> 业务键。
func NewTaskID() string { return "t_" + randomHex(8) }

// NewArtifactID 生成 art_<随机> 业务键。
func NewArtifactID() string { return "art_" + randomHex(8) }

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// GetTask 按 task_id 读任务。
func (s *Store) GetTask(taskID string) (Task, bool, error) {
	if s == nil || s.closed.Load() || taskID == "" {
		return Task{}, false, nil
	}
	var task Task
	err := s.db.Where("task_id = ?", taskID).First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Task{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取任务", err)
		return Task{}, false, err
	}
	return task, true, nil
}

// TaskBySource 按 (workspace_id, group_id, source_message_id) 查任务（来源唯一键幂等）。
func (s *Store) TaskBySource(workspaceID, groupID, sourceMessageID string) (Task, bool, error) {
	if s == nil || s.closed.Load() || sourceMessageID == "" {
		return Task{}, false, nil
	}
	var task Task
	err := s.db.Where("workspace_id = ? AND group_id = ? AND source_message_id = ?",
		workspaceID, groupID, sourceMessageID).First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Task{}, false, nil
	}
	if err != nil {
		s.noteFailure("按来源读取任务", err)
		return Task{}, false, err
	}
	return task, true, nil
}

// UpsertTaskFromHarness 写入/更新 harness 镜像任务。
//
// 以 task_id 幂等；未携带的字段不覆盖已有值。source_message_id 唯一键保证同一条
// 指令重复投递不会建出两条任务。
func (s *Store) UpsertTaskFromHarness(in Task) (Task, error) {
	if s == nil || s.closed.Load() {
		return Task{}, errors.New("state 未初始化")
	}
	if in.TaskID == "" {
		// 同一来源消息已经存在任务时复用，否则生成新任务号。
		if existing, ok, err := s.TaskBySource(in.WorkspaceID, in.GroupID, in.SourceMessageID); err != nil {
			return Task{}, err
		} else if ok {
			in.TaskID = existing.TaskID
		} else {
			in.TaskID = NewTaskID()
		}
	}
	// 同一入站消息只绑定一条任务：显式 task_id 与已有来源任务不一致时直接返回冲突。
	// 必须先于 Create/Update 检查——孤儿任务的结束回调可能先插了一条空来源行，
	// 之后带完整来源的同步走 Update 改 source_message_id 也会撞唯一键（不能冒成 500）。
	if in.TaskID != "" && in.SourceMessageID != "" && in.WorkspaceID != "" && in.GroupID != "" {
		if existing, ok, err := s.TaskBySource(in.WorkspaceID, in.GroupID, in.SourceMessageID); err != nil {
			return Task{}, err
		} else if ok && existing.TaskID != in.TaskID {
			return existing, fmt.Errorf("%w：%s（已存在任务 %s）", ErrTaskSourceConflict, in.SourceMessageID, existing.TaskID)
		}
	}
	now := time.Now().Unix()
	var existing Task
	err := s.db.Where("task_id = ?", in.TaskID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// 默认值只给新建行；更新走 merge，未携带的字段不覆盖已有值
		// （否则一次不带 status 的重复同步会把 plan_review 打回 planning）。
		if in.Kind == "" {
			in.Kind = TaskKindTask
		}
		if in.Status == "" {
			if in.Kind == TaskKindProjectQuery {
				in.Status = TaskStatusQuerying
			} else {
				in.Status = TaskStatusPlanning
			}
		}
		if in.Artifacts == "" {
			in.Artifacts = "[]"
		}
		if in.Usage == "" {
			in.Usage = "{}"
		}
		if in.CreatedAt == 0 {
			in.CreatedAt = now
		}
		in.UpdatedAt = now
		if err := s.db.Create(&in).Error; err != nil {
			// 并发下可能已被另一路写入：回读后递归更新一次。
			if existing2, ok, getErr := s.GetTask(in.TaskID); getErr == nil && ok {
				in = mergeTaskForUpsert(existing2, in)
				return s.UpsertTaskFromHarness(in)
			}
			// 同一入站消息已绑定另一条任务（来源唯一键冲突）：明确报冲突，不要冒成 500 让插件无限重试。
			if in.SourceMessageID != "" {
				if existing2, ok, getErr := s.TaskBySource(in.WorkspaceID, in.GroupID, in.SourceMessageID); getErr == nil && ok && existing2.TaskID != in.TaskID {
					return existing2, fmt.Errorf("%w：%s（已存在任务 %s）", ErrTaskSourceConflict, in.SourceMessageID, existing2.TaskID)
				}
			}
			return Task{}, err
		}
		return in, nil
	}
	if err != nil {
		s.noteFailure("读取任务", err)
		return Task{}, err
	}
	merged := mergeTaskForUpsert(existing, in)
	merged.UpdatedAt = now
	res := s.db.Model(&Task{}).Where("task_id = ?", merged.TaskID).
		Updates(map[string]any{
			"kind": merged.Kind, "project_id": merged.ProjectID,
			"workspace_id": merged.WorkspaceID, "group_id": merged.GroupID,
			"source_message_id": merged.SourceMessageID,
			"requester_id":      merged.RequesterID, "requester_name": merged.RequesterName,
			"title": merged.Title, "brief": merged.Brief, "status": merged.Status,
			"plan": merged.Plan, "plan_version": merged.PlanVersion, "doc_name": merged.DocName,
			"approved_by": merged.ApprovedBy, "approved_at": merged.ApprovedAt,
			"parent_session_id": merged.ParentSessionID, "external_id": merged.ExternalID,
			"subagent_name": merged.SubagentName, "result_summary": merged.ResultSummary,
			"artifacts": merged.Artifacts, "error": merged.Error, "usage": merged.Usage,
			"receipt_message_id": merged.ReceiptMessageID, "report_message_id": merged.ReportMessageID,
			"started_at": merged.StartedAt, "ended_at": merged.EndedAt,
			"updated_at": merged.UpdatedAt,
		})
	if res.Error != nil {
		s.noteFailure("更新任务", res.Error)
		return Task{}, res.Error
	}
	return merged, nil
}

func mergeTaskForUpsert(existing, in Task) Task {
	out := existing
	if in.Kind != "" {
		out.Kind = in.Kind
	}
	if in.ProjectID != "" {
		out.ProjectID = in.ProjectID
	}
	if in.WorkspaceID != "" {
		out.WorkspaceID = in.WorkspaceID
	}
	if in.GroupID != "" {
		out.GroupID = in.GroupID
	}
	if in.SourceMessageID != "" {
		out.SourceMessageID = in.SourceMessageID
	}
	if in.RequesterID != "" {
		out.RequesterID = in.RequesterID
	}
	if in.RequesterName != "" {
		out.RequesterName = in.RequesterName
	}
	if in.Title != "" {
		out.Title = in.Title
	}
	if in.Brief != "" {
		out.Brief = in.Brief
	}
	if in.Status != "" {
		out.Status = in.Status
	}
	if in.Plan != "" {
		out.Plan = in.Plan
	}
	if in.PlanVersion != 0 {
		out.PlanVersion = in.PlanVersion
	}
	if in.DocName != "" {
		out.DocName = in.DocName
	}
	if in.ApprovedBy != "" {
		out.ApprovedBy = in.ApprovedBy
	}
	if in.ApprovedAt != 0 {
		out.ApprovedAt = in.ApprovedAt
	}
	if in.ParentSessionID != "" {
		out.ParentSessionID = in.ParentSessionID
	}
	if in.ExternalID != "" {
		out.ExternalID = in.ExternalID
	}
	if in.SubagentName != "" {
		out.SubagentName = in.SubagentName
	}
	if in.ResultSummary != "" {
		out.ResultSummary = in.ResultSummary
	}
	if in.Artifacts != "" && in.Artifacts != "[]" {
		out.Artifacts = in.Artifacts
	}
	if in.Error != "" {
		out.Error = in.Error
	}
	if in.Usage != "" && in.Usage != "{}" {
		out.Usage = in.Usage
	}
	if in.ReceiptMessageID != "" {
		out.ReceiptMessageID = in.ReceiptMessageID
	}
	if in.ReportMessageID != "" {
		out.ReportMessageID = in.ReportMessageID
	}
	if in.StartedAt != 0 {
		out.StartedAt = in.StartedAt
	}
	if in.EndedAt != 0 {
		out.EndedAt = in.EndedAt
	}
	if out.Artifacts == "" {
		out.Artifacts = "[]"
	}
	if out.Usage == "" {
		out.Usage = "{}"
	}
	return out
}

// SetPlan 更新计划正文、版本、产物文档名；status 非空时一并更新状态。
func (s *Store) SetPlan(taskID, plan string, planVersion int, docName, status string) error {
	if s == nil || taskID == "" {
		return errors.New("task_id 不能为空")
	}
	updates := map[string]any{
		"plan": plan, "plan_version": planVersion, "doc_name": docName,
		"updated_at": time.Now().Unix(),
	}
	if status != "" {
		updates["status"] = status
	}
	res := s.db.Model(&Task{}).Where("task_id = ?", taskID).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("任务 %s 不存在", taskID)
	}
	return nil
}

// ApproveTask 把 plan_review 任务翻到 executing，记录批准人和时间。幂等要求当前状态为 plan_review。
func (s *Store) ApproveTask(taskID, approvedBy string) error {
	if s == nil || taskID == "" {
		return errors.New("task_id 不能为空")
	}
	task, ok, err := s.GetTask(taskID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("任务 %s 不存在", taskID)
	}
	if task.Status != TaskStatusPlanReview {
		return fmt.Errorf("%w：任务 %s 当前状态 %s，只有 plan_review 才能批准", ErrTaskState, taskID, task.Status)
	}
	if task.DocName == "" {
		return fmt.Errorf("%w：任务 %s 没有产物文档名，不能批准", ErrTaskState, taskID)
	}
	now := time.Now().Unix()
	res := s.db.Model(&Task{}).
		Where("task_id = ? AND status = ?", taskID, TaskStatusPlanReview).
		Updates(map[string]any{
			"status": TaskStatusExecuting, "approved_by": approvedBy,
			"approved_at": now, "started_at": now, "updated_at": now,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w：任务 %s 状态已变化", ErrTaskState, taskID)
	}
	return nil
}

// FinishTask 结束任务（succeeded / failed / cancelled），记录摘要与错误。
func (s *Store) FinishTask(taskID, status, resultSummary, errMsg string) error {
	if s == nil || taskID == "" {
		return errors.New("task_id 不能为空")
	}
	now := time.Now().Unix()
	updates := map[string]any{
		"status": status, "ended_at": now, "updated_at": now,
	}
	if resultSummary != "" {
		updates["result_summary"] = resultSummary
	}
	if errMsg != "" {
		updates["error"] = errMsg
	}
	res := s.db.Model(&Task{}).Where("task_id = ?", taskID).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("任务 %s 不存在", taskID)
	}
	return nil
}

// MarkReported 幂等回写终报/查询报告消息 ID；已汇报过时返回 false。
func (s *Store) MarkReported(taskID, messageID string) (bool, error) {
	if s == nil || taskID == "" || messageID == "" {
		return false, nil
	}
	now := time.Now().Unix()
	res := s.db.Model(&Task{}).
		Where("task_id = ? AND report_message_id = ''", taskID).
		Updates(map[string]any{"report_message_id": messageID, "updated_at": now})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// SetTaskReceiptMessage 记录接单回执消息 ID。
func (s *Store) SetTaskReceiptMessage(taskID, messageID string) error {
	if s == nil || taskID == "" || messageID == "" {
		return nil
	}
	return s.db.Model(&Task{}).Where("task_id = ?", taskID).
		Updates(map[string]any{"receipt_message_id": messageID, "updated_at": time.Now().Unix()}).Error
}

// ListRunningTasks 列出未结束任务（planning/plan_review/executing/querying）。
func (s *Store) ListRunningTasks(workspaceID, groupID string) ([]Task, error) {
	return s.ListTasks(TaskFilter{
		WorkspaceID: workspaceID, GroupID: groupID,
		Statuses: []string{TaskStatusPlanning, TaskStatusPlanReview, TaskStatusExecuting, TaskStatusQuerying},
	})
}

// ListTasks 按条件列任务（按创建/id 升序，最多 limit 条；limit<=0 默认 100）。
func (s *Store) ListTasks(filter TaskFilter) ([]Task, error) {
	if s == nil || s.closed.Load() {
		return []Task{}, nil
	}
	q := s.db.Model(&Task{}).Order("id ASC")
	if filter.ProjectID != "" {
		q = q.Where("project_id = ?", filter.ProjectID)
	}
	if filter.WorkspaceID != "" {
		q = q.Where("workspace_id = ?", filter.WorkspaceID)
	}
	if filter.GroupID != "" {
		q = q.Where("group_id = ?", filter.GroupID)
	}
	if filter.Kind != "" {
		q = q.Where("kind = ?", filter.Kind)
	}
	if len(filter.Statuses) > 0 {
		q = q.Where("status IN ?", filter.Statuses)
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	q = q.Limit(limit)
	var rows []Task
	if err := q.Find(&rows).Error; err != nil {
		s.noteFailure("列出任务", err)
		return nil, err
	}
	return rows, nil
}

// AppendTaskEvent 追加一条任务事件；detail 不是 JSON 时包装成 {"text":...}。
func (s *Store) AppendTaskEvent(taskID, kind, detail string) error {
	if s == nil || s.closed.Load() || taskID == "" || kind == "" {
		return nil
	}
	if strings.TrimSpace(detail) == "" {
		detail = "{}"
	} else if !json.Valid([]byte(detail)) {
		payload, _ := json.Marshal(map[string]string{"text": detail})
		detail = string(payload)
	}
	event := TaskEvent{TaskID: taskID, Kind: kind, Detail: detail, CreatedAt: time.Now().Unix()}
	if err := s.db.Create(&event).Error; err != nil {
		s.noteFailure("追加任务事件", err)
		return err
	}
	return nil
}

// ListTaskEvents 按时间顺序返回任务事件。
func (s *Store) ListTaskEvents(taskID string) ([]TaskEvent, error) {
	if s == nil || s.closed.Load() || taskID == "" {
		return []TaskEvent{}, nil
	}
	var rows []TaskEvent
	if err := s.db.Where("task_id = ?", taskID).Order("id ASC").Find(&rows).Error; err != nil {
		s.noteFailure("读取任务事件", err)
		return nil, err
	}
	return rows, nil
}
