package state

// message_files：群内 file 消息段的元数据与本地副本状态。

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	FileStatusPending     = "pending"
	FileStatusDownloading = "downloading"
	FileStatusDownloaded  = "downloaded"
	FileStatusFailed      = "failed"
)

// MessageFile 群内文件附件元数据。
type MessageFile struct {
	ID             int64  `gorm:"column:id;primaryKey;autoIncrement" json:"-"`
	WorkspaceID    string `gorm:"column:workspace_id" json:"workspace_id"`
	GroupID        string `gorm:"column:group_id" json:"group_id"`
	MessageID      string `gorm:"column:message_id" json:"message_id"`
	FileIndex      int    `gorm:"column:file_index" json:"file_index"`
	SenderID       string `gorm:"column:sender_id" json:"sender_id"`
	SenderName     string `gorm:"column:sender_name" json:"sender_name"`
	TS             int64  `gorm:"column:ts" json:"ts"`
	FileName       string `gorm:"column:file_name" json:"file_name"`
	Mime           string `gorm:"column:mime" json:"mime"`
	Size           int64  `gorm:"column:size" json:"size"`
	SourceURL      string `gorm:"column:source_url" json:"source_url"`
	PlatformFileID string `gorm:"column:platform_file_id" json:"platform_file_id"`
	SHA256         string `gorm:"column:sha256" json:"sha256"`
	LocalPath      string `gorm:"column:local_path" json:"local_path"`
	Status         string `gorm:"column:status" json:"status"`
	Error          string `gorm:"column:error" json:"error"`
	FetchedAt      int64  `gorm:"column:fetched_at" json:"fetched_at"`
	CreatedAt      int64  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt      int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (MessageFile) TableName() string { return "message_files" }

// FileID 返回对外使用的 file_id（自增主键的字符串形式）。
func (f MessageFile) FileID() string { return strconv.FormatInt(f.ID, 10) }

// UpsertMessageFile 写入/更新群文件元数据（按 workspace/group/message/file_index 幂等）。
// 已下载的本地副本信息不会被一次重复入站覆盖回 pending。
func (s *Store) UpsertMessageFile(in MessageFile) (MessageFile, error) {
	if s == nil || s.closed.Load() {
		return MessageFile{}, errors.New("state 未初始化")
	}
	if in.WorkspaceID == "" || in.GroupID == "" || in.MessageID == "" {
		return MessageFile{}, errors.New("workspace_id、group_id、message_id 不能为空")
	}
	if in.Status == "" {
		in.Status = FileStatusPending
	}
	now := time.Now().Unix()
	var existing MessageFile
	err := s.db.Where("workspace_id = ? AND group_id = ? AND message_id = ? AND file_index = ?",
		in.WorkspaceID, in.GroupID, in.MessageID, in.FileIndex).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		in.CreatedAt = now
		in.UpdatedAt = now
		if err := s.db.Create(&in).Error; err != nil {
			return MessageFile{}, err
		}
		return in, nil
	}
	if err != nil {
		s.noteFailure("读取群文件", err)
		return MessageFile{}, err
	}
	// 重复入站：更新元数据，不覆盖已到达终态的本地副本。
	status := existing.Status
	if status == "" || (status == FileStatusPending && in.Status != FileStatusPending) {
		status = in.Status
	}
	updates := map[string]any{
		"sender_id": in.SenderID, "sender_name": in.SenderName, "ts": in.TS,
		"file_name": in.FileName, "source_url": in.SourceURL,
		"platform_file_id": in.PlatformFileID, "updated_at": now,
	}
	if in.Mime != "" {
		updates["mime"] = in.Mime
	}
	if in.Size > 0 {
		updates["size"] = in.Size
	}
	if existing.Status == "" || existing.Status == FileStatusPending || existing.Status == FileStatusFailed {
		updates["status"] = status
		if in.Status == FileStatusFailed && in.Error != "" {
			updates["error"] = in.Error
		}
	}
	if existing.SHA256 == "" && in.SHA256 != "" {
		updates["sha256"] = in.SHA256
	}
	if existing.LocalPath == "" && in.LocalPath != "" {
		updates["local_path"] = in.LocalPath
	}
	res := s.db.Model(&MessageFile{}).
		Where("workspace_id = ? AND group_id = ? AND message_id = ? AND file_index = ?",
			in.WorkspaceID, in.GroupID, in.MessageID, in.FileIndex).
		Updates(updates)
	if res.Error != nil {
		s.noteFailure("更新群文件", res.Error)
		return MessageFile{}, res.Error
	}
	got, ok, err := s.MessageFileOf(in.WorkspaceID, in.GroupID, in.MessageID, in.FileIndex)
	if err != nil || !ok {
		return MessageFile{}, err
	}
	return got, nil
}

// MessageFileOf 按来源定位一条群文件。
func (s *Store) MessageFileOf(workspaceID, groupID, messageID string, fileIndex int) (MessageFile, bool, error) {
	if s == nil || s.closed.Load() {
		return MessageFile{}, false, nil
	}
	var row MessageFile
	err := s.db.Where("workspace_id = ? AND group_id = ? AND message_id = ? AND file_index = ?",
		workspaceID, groupID, messageID, fileIndex).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return MessageFile{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取群文件", err)
		return MessageFile{}, false, err
	}
	return row, true, nil
}

// MarkFileDownloadedByID 按自增 id 回填本地副本。
func (s *Store) MarkFileDownloadedByID(id int64, localPath, sha256 string, size int64, mime string) error {
	if s == nil || id <= 0 {
		return errors.New("file id 不合法")
	}
	now := time.Now().Unix()
	updates := map[string]any{
		"local_path": localPath, "sha256": sha256, "status": FileStatusDownloaded,
		"error": "", "fetched_at": now, "updated_at": now,
	}
	if size >= 0 {
		updates["size"] = size
	}
	if mime != "" {
		updates["mime"] = mime
	}
	res := s.db.Model(&MessageFile{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		s.noteFailure("回填群文件下载结果", res.Error)
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("群文件 %d 不存在", id)
	}
	return nil
}

// FindDownloadedFileByContent 按内容指纹（sha256 + 字节大小）查已下载的群文件。
// 用于跨群、跨机器人去重：大小与哈希都一致即视为同一个文件，只存一份磁盘副本，
// 多条 message_files 指向同一个 local_path。
func (s *Store) FindDownloadedFileByContent(size int64, sha256 string) (MessageFile, bool, error) {
	if s == nil || s.closed.Load() || strings.TrimSpace(sha256) == "" {
		return MessageFile{}, false, nil
	}
	var row MessageFile
	err := s.db.Where("sha256 = ? AND size = ? AND status = ? AND local_path <> ''",
		sha256, size, FileStatusDownloaded).
		Order("id ASC").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return MessageFile{}, false, nil
	}
	if err != nil {
		s.noteFailure("按内容指纹查群文件", err)
		return MessageFile{}, false, err
	}
	return row, true, nil
}

// MarkFileDownloaded 按来源键回填本地副本（先 UPDATE 再 INSERT 风格不需要，行必须已存在）。
func (s *Store) MarkFileDownloaded(workspaceID, groupID, messageID string, fileIndex int, localPath, sha256 string, size int64, mime string) error {
	row, ok, err := s.MessageFileOf(workspaceID, groupID, messageID, fileIndex)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("群文件不存在：%s/%s/%s#%d", workspaceID, groupID, messageID, fileIndex)
	}
	return s.MarkFileDownloadedByID(row.ID, localPath, sha256, size, mime)
}

// MarkFileFailedByID 标记下载失败并记录错误。
func (s *Store) MarkFileFailedByID(id int64, errMsg string) error {
	if s == nil || id <= 0 {
		return errors.New("file id 不合法")
	}
	now := time.Now().Unix()
	res := s.db.Model(&MessageFile{}).Where("id = ?", id).Updates(map[string]any{
		"status": FileStatusFailed, "error": errMsg, "updated_at": now,
	})
	if res.Error != nil {
		s.noteFailure("标记群文件下载失败", res.Error)
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("群文件 %d 不存在", id)
	}
	return nil
}

// MarkFileFailed 按来源键标记下载失败。
func (s *Store) MarkFileFailed(workspaceID, groupID, messageID string, fileIndex int, errMsg string) error {
	row, ok, err := s.MessageFileOf(workspaceID, groupID, messageID, fileIndex)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("群文件不存在：%s/%s/%s#%d", workspaceID, groupID, messageID, fileIndex)
	}
	return s.MarkFileFailedByID(row.ID, errMsg)
}

// MarkFileDownloadingByID 标记正在下载（用于租约/去重）。
func (s *Store) MarkFileDownloadingByID(id int64) error {
	if s == nil || id <= 0 {
		return errors.New("file id 不合法")
	}
	return s.db.Model(&MessageFile{}).Where("id = ?", id).Updates(map[string]any{
		"status": FileStatusDownloading, "updated_at": time.Now().Unix(),
	}).Error
}

// FileByID 按对外 file_id 读群文件；接受纯数字与 mf_ 前缀。
func (s *Store) FileByID(fileID string) (MessageFile, bool, error) {
	if s == nil || s.closed.Load() || strings.TrimSpace(fileID) == "" {
		return MessageFile{}, false, nil
	}
	raw := strings.TrimPrefix(strings.TrimSpace(fileID), "mf_")
	if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
		var row MessageFile
		err := s.db.Where("id = ?", id).First(&row).Error
		if err == nil {
			return row, true, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			s.noteFailure("按 ID 读取群文件", err)
			return MessageFile{}, false, err
		}
	}
	// 兼容平台 file id：取最新一条。
	var row MessageFile
	err := s.db.Where("platform_file_id = ?", fileID).Order("id DESC").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return MessageFile{}, false, nil
	}
	if err != nil {
		s.noteFailure("按平台文件 ID 读取群文件", err)
		return MessageFile{}, false, err
	}
	return row, true, nil
}

// ListMessageFiles 按群与状态列出群文件（limit<=0 默认 100）。
func (s *Store) ListMessageFiles(workspaceID, groupID, status string, limit int) ([]MessageFile, error) {
	if s == nil || s.closed.Load() {
		return []MessageFile{}, nil
	}
	q := s.db.Model(&MessageFile{}).Order("ts ASC, id ASC")
	if workspaceID != "" {
		q = q.Where("workspace_id = ?", workspaceID)
	}
	if groupID != "" {
		q = q.Where("group_id = ?", groupID)
	}
	if status != "" {
		q = q.Where("status = ?", status)
	}
	if limit <= 0 {
		limit = 100
	}
	var rows []MessageFile
	if err := q.Limit(limit).Find(&rows).Error; err != nil {
		s.noteFailure("列出群文件", err)
		return nil, err
	}
	return rows, nil
}

// ListPendingMessageFiles 列出可下载/可重试的群文件。
//
// 网盘模型：所有群文件都下载，不要求群先映射到项目；项目只是数据库里的
// 逻辑归属（project_groups 关联 message_files），映射/新建项目后历史文件直接可用。
func (s *Store) ListPendingMessageFiles(limit int) ([]MessageFile, error) {
	if s == nil || s.closed.Load() {
		return []MessageFile{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	var rows []MessageFile
	err := s.db.Where("status IN ? AND source_url <> ''",
		[]string{FileStatusPending, FileStatusFailed}).
		Order("id ASC").Limit(limit).Find(&rows).Error
	if err != nil {
		s.noteFailure("列出待下载群文件", err)
		return nil, err
	}
	return rows, nil
}

// ResetStaleFileDownloads 把租约超时仍停在 downloading 的行重置回 pending
// （进程在下载中途崩溃后的恢复；由后台 worker 扫描前调用）。
func (s *Store) ResetStaleFileDownloads(olderThan int64) (int64, error) {
	if s == nil || s.closed.Load() {
		return 0, nil
	}
	res := s.db.Model(&MessageFile{}).
		Where("status = ? AND updated_at < ?", FileStatusDownloading, olderThan).
		Updates(map[string]any{"status": FileStatusPending, "updated_at": time.Now().Unix()})
	if res.Error != nil {
		s.noteFailure("回收超时的群文件下载租约", res.Error)
		return 0, res.Error
	}
	return res.RowsAffected, nil
}

// projectGroupPairs 返回项目映射的所有 (workspace_id, group_id)。
func (s *Store) projectGroupPairs(projectID string) ([]ProjectGroup, error) {
	var groups []ProjectGroup
	if err := s.db.Where("project_id = ?", projectID).Order("id ASC").Find(&groups).Error; err != nil {
		return nil, err
	}
	return groups, nil
}

// ListProjectFiles 列出项目所有映射群的文件，可选按群过滤。
func (s *Store) ListProjectFiles(projectID, groupFilter string, limit int) ([]MessageFile, error) {
	if s == nil || s.closed.Load() || projectID == "" {
		return []MessageFile{}, nil
	}
	groups, err := s.projectGroupPairs(projectID)
	if err != nil {
		s.noteFailure("读取项目群映射", err)
		return nil, err
	}
	if len(groups) == 0 {
		return []MessageFile{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	q := s.db.Model(&MessageFile{}).Order("ts DESC, id DESC").Limit(limit)
	cond, args := groupScopeCondition(groups, groupFilter)
	q = q.Where(cond, args...)
	var rows []MessageFile
	if err := q.Find(&rows).Error; err != nil {
		s.noteFailure("列出项目群文件", err)
		return nil, err
	}
	return dedupMessageFiles(rows), nil
}

// groupScopeCondition 构造 (workspace_id, group_id) 集合的 WHERE 条件。
func groupScopeCondition(groups []ProjectGroup, groupFilter string) (string, []any) {
	var clauses []string
	var args []any
	for _, g := range groups {
		if groupFilter != "" && g.GroupID != groupFilter {
			continue
		}
		clauses = append(clauses, "(workspace_id = ? AND group_id = ?)")
		args = append(args, g.WorkspaceID, g.GroupID)
	}
	if len(clauses) == 0 {
		return "1 = 0", nil
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

// dedupMessageFiles 跨机器人同群同消息同附件按 (group_id, message_id, file_index) 去重。
func dedupMessageFiles(rows []MessageFile) []MessageFile {
	seen := make(map[string]struct{}, len(rows))
	out := make([]MessageFile, 0, len(rows))
	for _, row := range rows {
		key := row.GroupID + "\x00" + row.MessageID + "\x00" + strconv.Itoa(row.FileIndex)
		if row.MessageID != "" {
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
		}
		out = append(out, row)
	}
	return out
}

// SearchProjectFiles 按文件名、发送人、平台文件 ID 与来源消息正文检索项目群文件。
func (s *Store) SearchProjectFiles(projectID, query string, limit int) ([]MessageFile, error) {
	if s == nil || s.closed.Load() || projectID == "" {
		return []MessageFile{}, nil
	}
	groups, err := s.projectGroupPairs(projectID)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return []MessageFile{}, nil
	}
	if limit <= 0 {
		limit = 50
	}
	cond, args := groupScopeCondition(groups, "")
	like := "%" + strings.TrimSpace(query) + "%"
	where := cond + ` AND (
		file_name ILIKE ? OR sender_name ILIKE ? OR platform_file_id ILIKE ? OR error ILIKE ? OR
		EXISTS (SELECT 1 FROM messages m
			WHERE m.workspace_id = message_files.workspace_id AND m.group_id = message_files.group_id
			AND m.message_id = message_files.message_id AND m.content ILIKE ?)
	)`
	queryArgs := append(append([]any{}, args...), like, like, like, like, like)
	var rows []MessageFile
	if err := s.db.Model(&MessageFile{}).Where(where, queryArgs...).
		Order("ts DESC, id DESC").Limit(limit).Find(&rows).Error; err != nil {
		s.noteFailure("检索项目群文件", err)
		return nil, err
	}
	return dedupMessageFiles(rows), nil
}
