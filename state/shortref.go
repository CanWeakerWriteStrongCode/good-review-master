package state

// 模型侧短 ID（计划 5.8）：下发给 super agent / 子代理的记录引用与身份一律用本地表
// 自增主键加单字母前缀（如 t12 / u45 / m1024 / g3 / p1 / w2 / r4），长平台 ID、harness
// 会话 UUID 与 t_xxx / art_xxx 业务键只留在 Go 与插件内部；模型返回短号后由 Go 在这里
// 换回真实记录。转换是无状态查表（WHERE id = ?），不维护会话级映射。
//
// 解析同时兼容：带前缀短号（t12）、纯数字（12）、旧业务键（t_xxx / art_xxx / 平台 ID）。

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 短号前缀：字母 = 本地表，前缀后即自增 id。
const (
	RefTask      = "t" // tasks.id
	RefArtifact  = "a" // task_artifacts.id
	RefFile      = "f" // message_files.id（对外 file_id 保持纯数字，兼容 f 前缀）
	RefImage     = "i" // message_images.id
	RefMessage   = "m" // messages.id
	RefMember    = "u" // members.id（沿用聊天记录给大模型看的 u<id> 约定）
	RefGroup     = "g" // groups.id
	RefProject   = "p" // projects.id
	RefWorkspace = "w" // workspace_profile.id
	RefRoot      = "r" // group_settings.id（super agent 根会话）
)

// FormatRef 拼短号（id<=0 返回空串）。
func FormatRef(prefix string, id int64) string {
	if id <= 0 {
		return ""
	}
	return prefix + strconv.FormatInt(id, 10)
}

// ParseRef 解析短号：接受带前缀（t12，前缀不区分大小写）或纯数字（12）。
// 返回 (id, ok)；前缀不匹配、不是纯数字或 id<=0 时 ok=false。
func ParseRef(raw, prefix string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if prefix != "" && len(raw) > len(prefix) && strings.EqualFold(raw[:len(prefix)], prefix) {
		raw = raw[len(prefix):]
	}
	if raw == "" {
		return 0, false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// HasRefPrefix 判断原始串是否显式带短号前缀且整体是合法短号（如 m1024 / u45），用于和
// 平台 ID 区分：平台消息 ID / 用户 ID 可能是纯数字，只有带前缀时才按短号解析。
func HasRefPrefix(raw, prefix string) bool {
	raw = strings.TrimSpace(raw)
	if prefix == "" || len(raw) <= len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) {
		return false
	}
	_, ok := ParseRef(raw, prefix)
	return ok
}

// ---------- 任务 ----------

// TaskRef 模型侧任务号：t<tasks.id>；没有自增 id 时退回业务键。
func TaskRef(task Task) string {
	if task.ID > 0 {
		return FormatRef(RefTask, task.ID)
	}
	return task.TaskID
}

// ResolveTaskRef 按模型侧短号（t12 / 12）或业务键（t_xxx / q_xxx）读任务。
func (s *Store) ResolveTaskRef(ref string) (Task, bool, error) {
	if s == nil || s.closed.Load() {
		return Task{}, false, nil
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Task{}, false, nil
	}
	if id, ok := ParseRef(ref, RefTask); ok {
		var task Task
		err := s.db.Where("id = ?", id).First(&task).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Task{}, false, nil
		}
		if err != nil {
			s.noteFailure("读取任务", err)
			return Task{}, false, err
		}
		return task, true, nil
	}
	return s.GetTask(ref)
}

// ArtifactRef 模型侧产物号：a<task_artifacts.id>；没有自增 id 时退回业务键。
func ArtifactRef(artifact TaskArtifact) string {
	if artifact.ID > 0 {
		return FormatRef(RefArtifact, artifact.ID)
	}
	return artifact.ArtifactID
}

// ---------- 群 / 根会话 / 工作空间 / 项目 ----------

// GroupSettingsByID 按自增 id 读群配置。
func (s *Store) GroupSettingsByID(id int64) (GroupSettings, bool, error) {
	if s == nil || s.closed.Load() || id <= 0 {
		return GroupSettings{}, false, nil
	}
	var row GroupSettings
	err := s.db.Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return GroupSettings{}, false, nil
	}
	if err != nil {
		s.noteFailure("按 ID 读取群配置", err)
		return GroupSettings{}, false, err
	}
	return row, true, nil
}

// WorkspaceRef 返回工作空间的短号 w<workspace_profile.id>；账号未登记时返回空串。
func (s *Store) WorkspaceRef(workspaceID string) string {
	if s == nil || s.closed.Load() || workspaceID == "" {
		return ""
	}
	var id int64
	if err := s.db.Raw(`SELECT id FROM workspace_profile WHERE workspace_id = ?`, workspaceID).Scan(&id).Error; err != nil {
		return ""
	}
	return FormatRef(RefWorkspace, id)
}

// ProjectRef 返回项目短号 p<projects.id>；项目不存在时返回空串。
func (s *Store) ProjectRef(projectID string) string {
	if s == nil || s.closed.Load() || projectID == "" {
		return ""
	}
	var id int64
	if err := s.db.Raw(`SELECT id FROM projects WHERE project_id = ?`, projectID).Scan(&id).Error; err != nil {
		return ""
	}
	return FormatRef(RefProject, id)
}

// ProjectByRef 按短号 p<id>（或纯数字）读项目。
func (s *Store) ProjectByRef(ref string) (Project, bool, error) {
	if s == nil || s.closed.Load() {
		return Project{}, false, nil
	}
	id, ok := ParseRef(ref, RefProject)
	if !ok {
		return Project{}, false, nil
	}
	var project Project
	err := s.db.Where("id = ?", id).First(&project).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Project{}, false, nil
	}
	if err != nil {
		s.noteFailure("按短号读取项目", err)
		return Project{}, false, err
	}
	return project, true, nil
}

// EnsureGroupRow 保证 groups 里有该群的行并返回自增 id（没有就补建空行）。
func (s *Store) EnsureGroupRow(workspaceID, groupID string) (int64, error) {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" {
		return 0, nil
	}
	var id int64
	if err := s.db.Raw(`SELECT id FROM groups WHERE workspace_id = ? AND group_id = ?`,
		workspaceID, groupID).Scan(&id).Error; err != nil {
		return 0, err
	}
	if id > 0 {
		return id, nil
	}
	groupType := "group"
	if strings.HasPrefix(groupID, "private:") {
		groupType = "private"
	}
	// 只在新行缺失时插入；ON CONFLICT DO NOTHING 仅防并发下另一路刚建好同一行。
	if err := s.db.Exec(`INSERT INTO groups
		(workspace_id, group_id, name, type, message_count, member_count, last_ts, extra, updated_at)
		VALUES (?, ?, '', ?, 0, 0, 0, '{}', ?)
		ON CONFLICT (workspace_id, group_id) DO NOTHING`,
		workspaceID, groupID, groupType, time.Now().Unix()).Error; err != nil {
		s.noteFailure("补建群行", err)
		return 0, err
	}
	if err := s.db.Raw(`SELECT id FROM groups WHERE workspace_id = ? AND group_id = ?`,
		workspaceID, groupID).Scan(&id).Error; err != nil {
		return 0, err
	}
	return id, nil
}

// GroupRef 返回群短号 g<groups.id>（缺失时补建群行；失败返回空串）。
func (s *Store) GroupRef(workspaceID, groupID string) string {
	id, err := s.EnsureGroupRow(workspaceID, groupID)
	if err != nil {
		return ""
	}
	return FormatRef(RefGroup, id)
}

type groupRefRow struct {
	WorkspaceID string `gorm:"column:workspace_id"`
	GroupID     string `gorm:"column:group_id"`
}

// GroupByRef 按短号 g<id>（或纯数字）读群所属的工作空间与平台群号。
func (s *Store) GroupByRef(ref string) (workspaceID, groupID string, ok bool, err error) {
	if s == nil || s.closed.Load() {
		return "", "", false, nil
	}
	id, ok := ParseRef(ref, RefGroup)
	if !ok {
		return "", "", false, nil
	}
	var row groupRefRow
	res := s.db.Raw(`SELECT workspace_id, group_id FROM groups WHERE id = ?`, id).Scan(&row)
	if res.Error != nil {
		s.noteFailure("按短号读取群", res.Error)
		return "", "", false, res.Error
	}
	if res.RowsAffected == 0 || row.GroupID == "" {
		return "", "", false, nil
	}
	return row.WorkspaceID, row.GroupID, true, nil
}

// ---------- 成员 ----------

type idRow struct {
	ID int64 `gorm:"column:id"`
}

// EnsureMemberRow 保证 members 里有该成员的行并返回自增 id；缺失时补建一行（只填名字，不写历史）。
func (s *Store) EnsureMemberRow(workspaceID, groupID, userID, name string) (int64, error) {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" || userID == "" {
		return 0, nil
	}
	var row idRow
	res := s.db.Raw(`SELECT id FROM members WHERE workspace_id = ? AND group_id = ? AND user_id = ?`,
		workspaceID, groupID, userID).Scan(&row)
	if res.Error != nil {
		return 0, res.Error
	}
	if row.ID > 0 {
		return row.ID, nil
	}
	now := time.Now().Unix()
	if err := s.db.Exec(`INSERT INTO members
		(workspace_id, group_id, user_id, name, display_name, extra, updated_at)
		VALUES (?, ?, ?, ?, ?, '{}', ?)
		ON CONFLICT (workspace_id, group_id, user_id) DO NOTHING`,
		workspaceID, groupID, userID, name, name, now).Error; err != nil {
		s.noteFailure("补建成员行", err)
		return 0, err
	}
	row = idRow{}
	if err := s.db.Raw(`SELECT id FROM members WHERE workspace_id = ? AND group_id = ? AND user_id = ?`,
		workspaceID, groupID, userID).Scan(&row).Error; err != nil {
		return 0, err
	}
	return row.ID, nil
}

// MemberRef 查成员短号 u<members.id>；表里没有该成员时返回空串（不补建）。
func (s *Store) MemberRef(workspaceID, groupID, userID string) string {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" || userID == "" {
		return ""
	}
	var row idRow
	if err := s.db.Raw(`SELECT id FROM members WHERE workspace_id = ? AND group_id = ? AND user_id = ?`,
		workspaceID, groupID, userID).Scan(&row).Error; err != nil {
		return ""
	}
	return FormatRef(RefMember, row.ID)
}

// EnsureMemberRef 同 MemberRef，但成员行缺失时补建（入站指令的发起人用）。
func (s *Store) EnsureMemberRef(workspaceID, groupID, userID, name string) string {
	id, err := s.EnsureMemberRow(workspaceID, groupID, userID, name)
	if err != nil {
		return ""
	}
	return FormatRef(RefMember, id)
}

// MemberByRef 按短号 u<id> 在当前群内反查平台 user_id（@ 某成员用；别群成员拒绝）。
func (s *Store) MemberByRef(ref, workspaceID, groupID string) (userID string, ok bool, err error) {
	if s == nil || s.closed.Load() {
		return "", false, nil
	}
	id, ok := ParseRef(ref, RefMember)
	if !ok {
		return "", false, nil
	}
	var row struct {
		UserID string `gorm:"column:user_id"`
	}
	res := s.db.Raw(`SELECT user_id FROM members WHERE id = ? AND workspace_id = ? AND group_id = ?`,
		id, workspaceID, groupID).Scan(&row)
	if res.Error != nil {
		s.noteFailure("按短号读取成员", res.Error)
		return "", false, res.Error
	}
	if res.RowsAffected == 0 || row.UserID == "" {
		return "", false, nil
	}
	return row.UserID, true, nil
}

// ---------- 消息 ----------

// MessageRef 查消息短号 m<messages.id>；消息未落库时返回空串。
func (s *Store) MessageRef(workspaceID, groupID, messageID string) string {
	if s == nil || s.closed.Load() || workspaceID == "" || groupID == "" || messageID == "" {
		return ""
	}
	var row idRow
	if err := s.db.Raw(`SELECT id FROM messages WHERE workspace_id = ? AND group_id = ? AND message_id = ?`,
		workspaceID, groupID, messageID).Scan(&row).Error; err != nil {
		return ""
	}
	return FormatRef(RefMessage, row.ID)
}

// MessageByRef 按短号 m<id> 在当前群内反查平台 message_id（引用回复用；别群消息拒绝）。
func (s *Store) MessageByRef(ref, workspaceID, groupID string) (messageID string, ok bool, err error) {
	if s == nil || s.closed.Load() {
		return "", false, nil
	}
	id, ok := ParseRef(ref, RefMessage)
	if !ok {
		return "", false, nil
	}
	var row struct {
		MessageID string `gorm:"column:message_id"`
	}
	res := s.db.Raw(`SELECT message_id FROM messages WHERE id = ? AND workspace_id = ? AND group_id = ?`,
		id, workspaceID, groupID).Scan(&row)
	if res.Error != nil {
		s.noteFailure("按短号读取消息", res.Error)
		return "", false, res.Error
	}
	if res.RowsAffected == 0 || row.MessageID == "" {
		return "", false, nil
	}
	return row.MessageID, true, nil
}

// RootRef 根会话短号 r<group_settings.id>。
func RootRef(groupSettingsID int64) string {
	return FormatRef(RefRoot, groupSettingsID)
}
