package state

// group_settings：一个「机器人 × 群」的开关、管理指令管理员与 super agent 根会话 id。
// 新群首次被读写时懒建，默认 chat_enabled=0 / task_enabled=0 / command_admins=[] / harness_session_id=''。

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// GroupSettings 群级配置。开关用 0/1 存库，与 schema 一致。
type GroupSettings struct {
	ID               int64  `gorm:"column:id;primaryKey;autoIncrement" json:"-"`
	WorkspaceID      string `gorm:"column:workspace_id" json:"workspace_id"`
	GroupID          string `gorm:"column:group_id" json:"group_id"`
	ChatEnabled      int    `gorm:"column:chat_enabled" json:"chat_enabled"`
	TaskEnabled      int    `gorm:"column:task_enabled" json:"task_enabled"`
	CommandAdmins    string `gorm:"column:command_admins" json:"command_admins"`
	HarnessSessionID string `gorm:"column:harness_session_id" json:"harness_session_id"`
	CreatedAt        int64  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt        int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (GroupSettings) TableName() string { return "group_settings" }

// CommandAdminsList 解码管理员名单 JSON。
func (g GroupSettings) CommandAdminsList() []string {
	return decodeStringList(g.CommandAdmins)
}

// EnsureGroupSettings 读取群配置；不存在时按默认值插入一行。
func (s *Store) EnsureGroupSettings(workspaceID, groupID string) (GroupSettings, error) {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return GroupSettings{}, errors.New("workspace_id 与 group_id 不能为空")
	}
	if got, ok, err := s.GroupSettingsOf(workspaceID, groupID); err != nil {
		return GroupSettings{}, err
	} else if ok {
		return got, nil
	}
	now := time.Now().Unix()
	row := GroupSettings{
		WorkspaceID: workspaceID, GroupID: groupID,
		ChatEnabled: 0, TaskEnabled: 0, CommandAdmins: "[]", HarnessSessionID: "",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.Create(&row).Error; err != nil {
		// 并发插入撞唯一键时重新读一次。
		if got, ok, _ := s.GroupSettingsOf(workspaceID, groupID); ok {
			return got, nil
		}
		s.noteFailure("创建群配置", err)
		return GroupSettings{}, err
	}
	return row, nil
}

// GroupSettingsOf 读群配置；不存在返回 ok=false（不创建）。
func (s *Store) GroupSettingsOf(workspaceID, groupID string) (GroupSettings, bool, error) {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return GroupSettings{}, false, nil
	}
	var row GroupSettings
	err := s.db.Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return GroupSettings{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取群配置", err)
		return GroupSettings{}, false, err
	}
	return row, true, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// SetGroupAgentSwitch 同时设置 chat_enabled / task_enabled，必要时懒建行。
func (s *Store) SetGroupAgentSwitch(workspaceID, groupID string, chatEnabled, taskEnabled bool) error {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return errors.New("workspace_id 与 group_id 不能为空")
	}
	if _, err := s.EnsureGroupSettings(workspaceID, groupID); err != nil {
		return err
	}
	return s.db.Model(&GroupSettings{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Updates(map[string]any{
			"chat_enabled": boolToInt(chatEnabled), "task_enabled": boolToInt(taskEnabled),
			"updated_at": time.Now().Unix(),
		}).Error
}

// SetGroupChatEnabled 只改 chat_enabled（#启动 / #关闭 与面板开关共用这个字段）。
func (s *Store) SetGroupChatEnabled(workspaceID, groupID string, enabled bool) error {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return errors.New("workspace_id 与 group_id 不能为空")
	}
	if _, err := s.EnsureGroupSettings(workspaceID, groupID); err != nil {
		return err
	}
	return s.db.Model(&GroupSettings{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Updates(map[string]any{"chat_enabled": boolToInt(enabled), "updated_at": time.Now().Unix()}).Error
}

// SetGroupTaskEnabled 只改 task_enabled。
func (s *Store) SetGroupTaskEnabled(workspaceID, groupID string, enabled bool) error {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return errors.New("workspace_id 与 group_id 不能为空")
	}
	if _, err := s.EnsureGroupSettings(workspaceID, groupID); err != nil {
		return err
	}
	return s.db.Model(&GroupSettings{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Updates(map[string]any{"task_enabled": boolToInt(enabled), "updated_at": time.Now().Unix()}).Error
}

// SetGroupCommandAdmins 设置管理指令管理员名单。
func (s *Store) SetGroupCommandAdmins(workspaceID, groupID string, admins []string) error {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return errors.New("workspace_id 与 group_id 不能为空")
	}
	if _, err := s.EnsureGroupSettings(workspaceID, groupID); err != nil {
		return err
	}
	payload, err := json.Marshal(normalizeStrings(admins))
	if err != nil {
		return err
	}
	return s.db.Model(&GroupSettings{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Updates(map[string]any{"command_admins": string(payload), "updated_at": time.Now().Unix()}).Error
}

// SetHarnessSession 记录该群 super agent 的根会话 id。
func (s *Store) SetHarnessSession(workspaceID, groupID, sessionID string) error {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return errors.New("workspace_id 与 group_id 不能为空")
	}
	if _, err := s.EnsureGroupSettings(workspaceID, groupID); err != nil {
		return err
	}
	return s.db.Model(&GroupSettings{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Updates(map[string]any{"harness_session_id": sessionID, "updated_at": time.Now().Unix()}).Error
}

func normalizeStrings(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// ListGroupSettings 列出全部群配置；workspaceID 非空时限定该机器人账号。
func (s *Store) ListGroupSettings(workspaceID string) ([]GroupSettings, error) {
	if s == nil || s.closed.Load() {
		return []GroupSettings{}, nil
	}
	q := s.db.Model(&GroupSettings{}).Order("workspace_id ASC, group_id ASC")
	if workspaceID != "" {
		q = q.Where("workspace_id = ?", workspaceID)
	}
	var rows []GroupSettings
	if err := q.Find(&rows).Error; err != nil {
		s.noteFailure("列出群配置", err)
		return nil, err
	}
	return rows, nil
}
