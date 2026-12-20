package state

// task_artifacts：任务产物的权威记录与云文档发布状态。

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

const (
	PublishPending   = "pending"
	PublishPublished = "published"
	PublishFailed    = "failed"
)

// TaskArtifact 一条任务产物。
type TaskArtifact struct {
	ID              int64  `gorm:"column:id;primaryKey;autoIncrement" json:"-"`
	ArtifactID      string `gorm:"column:artifact_id" json:"artifact_id"`
	TaskID          string `gorm:"column:task_id" json:"task_id"`
	ProjectID       string `gorm:"column:project_id" json:"project_id"`
	DocName         string `gorm:"column:doc_name" json:"doc_name"`
	FileName        string `gorm:"column:file_name" json:"file_name"`
	Mime            string `gorm:"column:mime" json:"mime"`
	Size            int64  `gorm:"column:size" json:"size"`
	SHA256          string `gorm:"column:sha256" json:"sha256"`
	LocalPath       string `gorm:"column:local_path" json:"local_path"`
	Provider        string `gorm:"column:provider" json:"provider"`
	CloudDocID      string `gorm:"column:cloud_doc_id" json:"cloud_doc_id"`
	CloudURL        string `gorm:"column:cloud_url" json:"cloud_url"`
	PermissionScope string `gorm:"column:permission_scope" json:"permission_scope"`
	PublishStatus   string `gorm:"column:publish_status" json:"publish_status"`
	Error           string `gorm:"column:error" json:"error"`
	CreatedAt       int64  `gorm:"column:created_at" json:"created_at"`
	PublishedAt     int64  `gorm:"column:published_at" json:"published_at"`
	UpdatedAt       int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (TaskArtifact) TableName() string { return "task_artifacts" }

// UpsertArtifact 登记任务产物；同 (task_id, doc_name) 幂等。
// 文件内容变化时重置发布状态为 pending，等待重新发布。
func (s *Store) UpsertArtifact(in TaskArtifact) (TaskArtifact, error) {
	if s == nil || s.closed.Load() {
		return TaskArtifact{}, errors.New("state 未初始化")
	}
	if in.TaskID == "" || in.DocName == "" || in.LocalPath == "" {
		return TaskArtifact{}, errors.New("task_id、doc_name、local_path 不能为空")
	}
	if in.ArtifactID == "" {
		in.ArtifactID = NewArtifactID()
	}
	if in.Provider == "" {
		in.Provider = "feishu_docs"
	}
	if in.PublishStatus == "" {
		in.PublishStatus = PublishPending
	}
	if in.FileName == "" {
		in.FileName = in.DocName
	}
	now := time.Now().Unix()
	var existing TaskArtifact
	err := s.db.Where("task_id = ? AND doc_name = ?", in.TaskID, in.DocName).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		in.CreatedAt = now
		in.UpdatedAt = now
		if err := s.db.Create(&in).Error; err != nil {
			return TaskArtifact{}, err
		}
		return in, nil
	}
	if err != nil {
		s.noteFailure("读取任务产物", err)
		return TaskArtifact{}, err
	}
	// 复用原 artifact_id；内容或元数据变化时回到 pending 并清掉上次发布错误。
	updates := map[string]any{
		"project_id": in.ProjectID, "file_name": in.FileName, "mime": in.Mime,
		"size": in.Size, "sha256": in.SHA256, "local_path": in.LocalPath,
		"provider": in.Provider, "permission_scope": in.PermissionScope,
		"updated_at": now,
	}
	if existing.SHA256 != in.SHA256 || existing.LocalPath != in.LocalPath {
		updates["publish_status"] = PublishPending
		updates["error"] = ""
		updates["cloud_doc_id"] = ""
		updates["cloud_url"] = ""
		updates["published_at"] = 0
	}
	if err := s.db.Model(&TaskArtifact{}).Where("artifact_id = ?", existing.ArtifactID).
		Updates(updates).Error; err != nil {
		s.noteFailure("更新任务产物", err)
		return TaskArtifact{}, err
	}
	got, ok, err := s.GetArtifact(existing.ArtifactID)
	if err != nil || !ok {
		return TaskArtifact{}, err
	}
	return got, nil
}

// GetArtifact 按 artifact_id 读产物。
func (s *Store) GetArtifact(artifactID string) (TaskArtifact, bool, error) {
	if s == nil || s.closed.Load() || artifactID == "" {
		return TaskArtifact{}, false, nil
	}
	var row TaskArtifact
	err := s.db.Where("artifact_id = ?", artifactID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return TaskArtifact{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取任务产物", err)
		return TaskArtifact{}, false, err
	}
	return row, true, nil
}

// MarkArtifactPublished 回写发布成功结果。
func (s *Store) MarkArtifactPublished(artifactID, provider, cloudDocID, cloudURL, permissionScope string) error {
	if s == nil || artifactID == "" {
		return errors.New("artifact_id 不能为空")
	}
	now := time.Now().Unix()
	updates := map[string]any{
		"publish_status": PublishPublished, "cloud_doc_id": cloudDocID,
		"cloud_url": cloudURL, "error": "", "published_at": now, "updated_at": now,
	}
	if provider != "" {
		updates["provider"] = provider
	}
	if permissionScope != "" {
		updates["permission_scope"] = permissionScope
	}
	res := s.db.Model(&TaskArtifact{}).Where("artifact_id = ?", artifactID).Updates(updates)
	if res.Error != nil {
		s.noteFailure("标记产物已发布", res.Error)
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("产物 %s 不存在", artifactID)
	}
	return nil
}

// MarkArtifactPublishFailed 回写发布失败原因，保留重试可能。
func (s *Store) MarkArtifactPublishFailed(artifactID, errMsg string) error {
	if s == nil || artifactID == "" {
		return errors.New("artifact_id 不能为空")
	}
	now := time.Now().Unix()
	res := s.db.Model(&TaskArtifact{}).Where("artifact_id = ?", artifactID).Updates(map[string]any{
		"publish_status": PublishFailed, "error": errMsg, "updated_at": now,
	})
	if res.Error != nil {
		s.noteFailure("标记产物发布失败", res.Error)
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("产物 %s 不存在", artifactID)
	}
	return nil
}

// ListTaskArtifacts 列出某任务的全部产物（按创建顺序）。
func (s *Store) ListTaskArtifacts(taskID string) ([]TaskArtifact, error) {
	if s == nil || s.closed.Load() || taskID == "" {
		return []TaskArtifact{}, nil
	}
	var rows []TaskArtifact
	if err := s.db.Where("task_id = ?", taskID).Order("id ASC").Find(&rows).Error; err != nil {
		s.noteFailure("列出任务产物", err)
		return nil, err
	}
	return rows, nil
}

// ArtifactsByIDs 按 artifact_id 批量读取（保持输入顺序，忽略不存在的）。
func (s *Store) ArtifactsByIDs(ids []string) ([]TaskArtifact, error) {
	if s == nil || s.closed.Load() || len(ids) == 0 {
		return []TaskArtifact{}, nil
	}
	var rows []TaskArtifact
	if err := s.db.Where("artifact_id IN ?", ids).Find(&rows).Error; err != nil {
		s.noteFailure("批量读取任务产物", err)
		return nil, err
	}
	byID := make(map[string]TaskArtifact, len(rows))
	for _, row := range rows {
		byID[row.ArtifactID] = row
	}
	out := make([]TaskArtifact, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if row, ok := byID[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

// ListPendingArtifacts 列出待发布或发布失败的产物（重试/对账用）。
func (s *Store) ListPendingArtifacts(limit int) ([]TaskArtifact, error) {
	if s == nil || s.closed.Load() {
		return []TaskArtifact{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	var rows []TaskArtifact
	err := s.db.Where("publish_status IN ?", []string{PublishPending, PublishFailed}).
		Order("id ASC").Limit(limit).Find(&rows).Error
	if err != nil {
		s.noteFailure("列出待发布产物", err)
		return nil, err
	}
	return rows, nil
}
