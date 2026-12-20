package state

// workspace_settings：机器人账号级配置（目前只有 record_only）。

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// WorkspaceSettings 账号级配置。
type WorkspaceSettings struct {
	ID          int64  `gorm:"column:id;primaryKey;autoIncrement" json:"-"`
	WorkspaceID string `gorm:"column:workspace_id" json:"workspace_id"`
	RecordOnly  int    `gorm:"column:record_only" json:"record_only"`
	CreatedAt   int64  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt   int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (WorkspaceSettings) TableName() string { return "workspace_settings" }

// RecordOnly 读账号是否「只记录不回复」；没配置返回 false。
func (s *Store) RecordOnly(workspaceID string) bool {
	got, ok, err := s.WorkspaceSettingsOf(workspaceID)
	if err != nil {
		return false
	}
	return ok && got.RecordOnly != 0
}

// WorkspaceSettingsOf 读账号配置。
func (s *Store) WorkspaceSettingsOf(workspaceID string) (WorkspaceSettings, bool, error) {
	if s == nil || s.closed.Load() || workspaceID == "" {
		return WorkspaceSettings{}, false, nil
	}
	var row WorkspaceSettings
	err := s.db.Where("workspace_id = ?", workspaceID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return WorkspaceSettings{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取账号配置", err)
		return WorkspaceSettings{}, false, err
	}
	return row, true, nil
}

// SetRecordOnly 设置账号是否只记录不回复，必要时懒建。
func (s *Store) SetRecordOnly(workspaceID string, recordOnly bool) error {
	if s == nil || s.closed.Load() || workspaceID == "" {
		return errors.New("workspace_id 不能为空")
	}
	now := time.Now().Unix()
	value := boolToInt(recordOnly)
	res := s.db.Model(&WorkspaceSettings{}).Where("workspace_id = ?", workspaceID).
		Updates(map[string]any{"record_only": value, "updated_at": now})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		// 先查一次避免把已存在但值相同的行重复插入。
		if _, ok, _ := s.WorkspaceSettingsOf(workspaceID); ok {
			return nil
		}
		row := WorkspaceSettings{WorkspaceID: workspaceID, RecordOnly: value, CreatedAt: now, UpdatedAt: now}
		if err := s.db.Create(&row).Error; err != nil {
			s.noteFailure("保存账号配置", err)
			return err
		}
	}
	return nil
}

// ListWorkspaceSettings 列出全部账号配置。
func (s *Store) ListWorkspaceSettings() ([]WorkspaceSettings, error) {
	if s == nil || s.closed.Load() {
		return []WorkspaceSettings{}, nil
	}
	var rows []WorkspaceSettings
	if err := s.db.Order("workspace_id ASC").Find(&rows).Error; err != nil {
		s.noteFailure("列出账号配置", err)
		return nil, err
	}
	return rows, nil
}
