package state

// message_images：群消息 image 消息段的元数据与本地副本状态。
//
// 与 message_files 分离成两张表：图片的字节同样落在 files.root 内容寻址库，
// 但图片有独立的 8MB 下载上限、尺寸信息与查看链路（manifest / view_image）。

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	ImageStatusPending     = "pending"
	ImageStatusDownloading = "downloading"
	ImageStatusDownloaded  = "downloaded"
	ImageStatusFailed      = "failed"
)

// MessageImage 群消息里一张图片的元数据。
type MessageImage struct {
	ID          int64  `gorm:"column:id;primaryKey;autoIncrement" json:"-"`
	WorkspaceID string `gorm:"column:workspace_id" json:"workspace_id"`
	GroupID     string `gorm:"column:group_id" json:"group_id"`
	MessageID   string `gorm:"column:message_id" json:"message_id"`
	AssetIndex  int    `gorm:"column:asset_index" json:"asset_index"`
	SenderID    string `gorm:"column:sender_id" json:"sender_id"`
	SenderName  string `gorm:"column:sender_name" json:"sender_name"`
	TS          int64  `gorm:"column:ts" json:"ts"`
	URL         string `gorm:"column:url" json:"url"`
	FileName    string `gorm:"column:file_name" json:"file_name"`
	Mime        string `gorm:"column:mime" json:"mime"`
	Size        int64  `gorm:"column:size" json:"size"`
	Width       int    `gorm:"column:width" json:"width"`
	Height      int    `gorm:"column:height" json:"height"`
	SHA256      string `gorm:"column:sha256" json:"sha256"`
	LocalPath   string `gorm:"column:local_path" json:"local_path"`
	Status      string `gorm:"column:status" json:"status"`
	Error       string `gorm:"column:error" json:"error"`
	FetchedAt   int64  `gorm:"column:fetched_at" json:"fetched_at"`
	CreatedAt   int64  `gorm:"column:created_at" json:"created_at"`
	UpdatedAt   int64  `gorm:"column:updated_at" json:"updated_at"`
}

func (MessageImage) TableName() string { return "message_images" }

// ImageRef 返回对外使用的图片短号 i<message_images.id>。
func (m MessageImage) ImageRef() string { return FormatRef(RefImage, m.ID) }

// ImageIDString 返回对外使用的字符串主键（兼容旧调用）。
func (m MessageImage) ImageIDString() string { return strconv.FormatInt(m.ID, 10) }

// UpsertMessageImage 写入/更新群图片元数据（按 workspace/group/message/asset_index 幂等）。
// 已下载的本地副本信息不会被一次重复入站覆盖回 pending。
func (s *Store) UpsertMessageImage(in MessageImage) (MessageImage, error) {
	if s == nil || s.closed.Load() {
		return MessageImage{}, errors.New("state 未初始化")
	}
	if in.WorkspaceID == "" || in.GroupID == "" || in.MessageID == "" {
		return MessageImage{}, errors.New("workspace_id、group_id、message_id 不能为空")
	}
	if in.Status == "" {
		in.Status = ImageStatusPending
	}
	now := time.Now().Unix()
	var existing MessageImage
	err := s.db.Where("workspace_id = ? AND group_id = ? AND message_id = ? AND asset_index = ?",
		in.WorkspaceID, in.GroupID, in.MessageID, in.AssetIndex).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		in.CreatedAt = now
		in.UpdatedAt = now
		if err := s.db.Create(&in).Error; err != nil {
			return MessageImage{}, err
		}
		return in, nil
	}
	if err != nil {
		s.noteFailure("读取群图片", err)
		return MessageImage{}, err
	}
	status := existing.Status
	if status == "" || (status == ImageStatusPending && in.Status != ImageStatusPending) {
		status = in.Status
	}
	updates := map[string]any{
		"sender_id": in.SenderID, "sender_name": in.SenderName, "ts": in.TS,
		"url": in.URL, "updated_at": now,
	}
	if trimmed := strings.TrimSpace(in.FileName); trimmed != "" {
		updates["file_name"] = in.FileName
	}
	if in.Mime != "" {
		updates["mime"] = in.Mime
	}
	if in.Size > 0 {
		updates["size"] = in.Size
	}
	if in.Width > 0 {
		updates["width"] = in.Width
	}
	if in.Height > 0 {
		updates["height"] = in.Height
	}
	if existing.Status == "" || existing.Status == ImageStatusPending || existing.Status == ImageStatusFailed {
		updates["status"] = status
		if in.Status == ImageStatusFailed && in.Error != "" {
			updates["error"] = in.Error
		}
	}
	if existing.SHA256 == "" && in.SHA256 != "" {
		updates["sha256"] = in.SHA256
	}
	if existing.LocalPath == "" && in.LocalPath != "" {
		updates["local_path"] = in.LocalPath
	}
	res := s.db.Model(&MessageImage{}).
		Where("workspace_id = ? AND group_id = ? AND message_id = ? AND asset_index = ?",
			in.WorkspaceID, in.GroupID, in.MessageID, in.AssetIndex).
		Updates(updates)
	if res.Error != nil {
		s.noteFailure("更新群图片", res.Error)
		return MessageImage{}, res.Error
	}
	got, ok, err := s.MessageImageOf(in.WorkspaceID, in.GroupID, in.MessageID, in.AssetIndex)
	if err != nil || !ok {
		return MessageImage{}, err
	}
	return got, nil
}

// MessageImageOf 按来源定位一条群图片。
func (s *Store) MessageImageOf(workspaceID, groupID, messageID string, assetIndex int) (MessageImage, bool, error) {
	if s == nil || s.closed.Load() {
		return MessageImage{}, false, nil
	}
	var row MessageImage
	err := s.db.Where("workspace_id = ? AND group_id = ? AND message_id = ? AND asset_index = ?",
		workspaceID, groupID, messageID, assetIndex).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return MessageImage{}, false, nil
	}
	if err != nil {
		s.noteFailure("读取群图片", err)
		return MessageImage{}, false, err
	}
	return row, true, nil
}

// MarkImageDownloadedByID 按自增 id 回填本地副本与图片元信息。
func (s *Store) MarkImageDownloadedByID(id int64, localPath, sha256 string, size int64, mime string, width, height int, fileName string) error {
	if s == nil || id <= 0 {
		return errors.New("image id 不合法")
	}
	now := time.Now().Unix()
	updates := map[string]any{
		"local_path": localPath, "sha256": sha256, "status": ImageStatusDownloaded,
		"error": "", "fetched_at": now, "updated_at": now,
	}
	if size >= 0 {
		updates["size"] = size
	}
	if mime != "" {
		updates["mime"] = mime
	}
	if width > 0 {
		updates["width"] = width
	}
	if height > 0 {
		updates["height"] = height
	}
	if trimmed := strings.TrimSpace(fileName); trimmed != "" {
		updates["file_name"] = trimmed
	}
	res := s.db.Model(&MessageImage{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		s.noteFailure("回填群图片下载结果", res.Error)
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("群图片 %d 不存在", id)
	}
	return nil
}

// FindDownloadedImageByContent 按内容指纹（sha256 + 字节大小）查已下载的群图片。
// 跨群、跨机器人同内容图片只存一份磁盘副本。
func (s *Store) FindDownloadedImageByContent(size int64, sha256 string) (MessageImage, bool, error) {
	if s == nil || s.closed.Load() || strings.TrimSpace(sha256) == "" {
		return MessageImage{}, false, nil
	}
	var row MessageImage
	err := s.db.Where("sha256 = ? AND size = ? AND status = ? AND local_path <> ''",
		sha256, size, ImageStatusDownloaded).
		Order("id ASC").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return MessageImage{}, false, nil
	}
	if err != nil {
		s.noteFailure("按内容指纹查群图片", err)
		return MessageImage{}, false, err
	}
	return row, true, nil
}

// MarkImageFailedByID 标记下载失败并记录错误。
func (s *Store) MarkImageFailedByID(id int64, errMsg string) error {
	if s == nil || id <= 0 {
		return errors.New("image id 不合法")
	}
	now := time.Now().Unix()
	res := s.db.Model(&MessageImage{}).Where("id = ?", id).Updates(map[string]any{
		"status": ImageStatusFailed, "error": errMsg, "updated_at": now,
	})
	if res.Error != nil {
		s.noteFailure("标记群图片下载失败", res.Error)
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("群图片 %d 不存在", id)
	}
	return nil
}

// MarkImageDownloadingByID 标记正在下载（用于租约/去重）。
func (s *Store) MarkImageDownloadingByID(id int64) error {
	if s == nil || id <= 0 {
		return errors.New("image id 不合法")
	}
	return s.db.Model(&MessageImage{}).Where("id = ?", id).Updates(map[string]any{
		"status": ImageStatusDownloading, "updated_at": time.Now().Unix(),
	}).Error
}

// ListMessageImages 按群与状态列出群图片（limit<=0 默认 100）。
func (s *Store) ListMessageImages(workspaceID, groupID, status string, limit int) ([]MessageImage, error) {
	if s == nil || s.closed.Load() {
		return []MessageImage{}, nil
	}
	q := s.db.Model(&MessageImage{}).Order("ts ASC, id ASC")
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
	var rows []MessageImage
	if err := q.Limit(limit).Find(&rows).Error; err != nil {
		s.noteFailure("列出群图片", err)
		return nil, err
	}
	return rows, nil
}

// ListPendingMessageImages 列出可下载/可重试的群图片。
// 与群文件一致：所有群图片都下载，不要求群先映射到项目。
func (s *Store) ListPendingMessageImages(limit int) ([]MessageImage, error) {
	if s == nil || s.closed.Load() {
		return []MessageImage{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	var rows []MessageImage
	err := s.db.Where("status IN ? AND url <> ''",
		[]string{ImageStatusPending, ImageStatusFailed}).
		Order("id ASC").Limit(limit).Find(&rows).Error
	if err != nil {
		s.noteFailure("列出待下载群图片", err)
		return nil, err
	}
	return rows, nil
}

// ResetStaleImageDownloads 把租约超时仍停在 downloading 的行重置回 pending。
func (s *Store) ResetStaleImageDownloads(olderThan int64) (int64, error) {
	if s == nil || s.closed.Load() {
		return 0, nil
	}
	res := s.db.Model(&MessageImage{}).
		Where("status = ? AND updated_at < ?", ImageStatusDownloading, olderThan).
		Updates(map[string]any{"status": ImageStatusPending, "updated_at": time.Now().Unix()})
	if res.Error != nil {
		s.noteFailure("回收超时的群图片下载租约", res.Error)
		return 0, res.Error
	}
	return res.RowsAffected, nil
}

// ProjectMessageImages 批量查询当前群窗口命中消息的群图片。
// 只返回属于当前 (workspace_id, group_id) 且命中请求键的图片。
func (s *Store) ProjectMessageImages(projectID, workspaceID, groupID string, keys []MessageKey) (map[MessageKey][]MessageImage, error) {
	out := make(map[MessageKey][]MessageImage)
	if s == nil || s.closed.Load() || projectID == "" || workspaceID == "" || groupID == "" || len(keys) == 0 {
		return out, nil
	}
	mapped, err := s.scopeMappedToActiveProject(projectID, workspaceID, groupID)
	if err != nil {
		return nil, err
	}
	if !mapped {
		return out, nil
	}
	wanted := make(map[MessageKey]struct{}, len(keys))
	messageIDs := make([]string, 0, len(keys))
	seenID := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if key.WorkspaceID != workspaceID || key.GroupID != groupID || key.MessageID == "" {
			continue
		}
		wanted[key] = struct{}{}
		if _, seen := seenID[key.MessageID]; !seen {
			seenID[key.MessageID] = struct{}{}
			messageIDs = append(messageIDs, key.MessageID)
		}
	}
	if len(messageIDs) == 0 {
		return out, nil
	}
	var rows []MessageImage
	if err := s.db.Model(&MessageImage{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Where("message_id IN ?", messageIDs).
		Order("ts ASC, asset_index ASC, id ASC").Find(&rows).Error; err != nil {
		s.noteFailure("读取消息图片", err)
		return nil, err
	}
	for _, row := range dedupMessageImages(rows) {
		key := MessageKey{WorkspaceID: row.WorkspaceID, GroupID: row.GroupID, MessageID: row.MessageID}
		if _, ok := wanted[key]; !ok {
			continue
		}
		out[key] = append(out[key], row)
	}
	return out, nil
}

// ListDownloadedProjectImages 列出当前群窗口 (workspace_id, group_id) 已下载的群图片
// （供工作区投影 worker 使用）。
func (s *Store) ListDownloadedProjectImages(projectID, workspaceID, groupID string) ([]MessageImage, error) {
	if s == nil || s.closed.Load() || projectID == "" || workspaceID == "" || groupID == "" {
		return []MessageImage{}, nil
	}
	mapped, err := s.scopeMappedToActiveProject(projectID, workspaceID, groupID)
	if err != nil {
		return []MessageImage{}, err
	}
	if !mapped {
		return []MessageImage{}, nil
	}
	var rows []MessageImage
	if err := s.db.Model(&MessageImage{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Where("status = ?", ImageStatusDownloaded).
		Order("ts ASC, id ASC").Find(&rows).Error; err != nil {
		s.noteFailure("列出项目已下载群图片", err)
		return nil, err
	}
	return dedupMessageImages(rows), nil
}

// ProjectImageByRef 按图片短号 i<id>（或纯数字）读取当前群窗口内的图片。
// 其他群/项目的图片返回 ok=false，不泄露它是否存在。
func (s *Store) ProjectImageByRef(projectID, workspaceID, groupID, ref string) (MessageImage, bool, error) {
	if s == nil || s.closed.Load() || projectID == "" || workspaceID == "" || groupID == "" {
		return MessageImage{}, false, nil
	}
	mapped, err := s.scopeMappedToActiveProject(projectID, workspaceID, groupID)
	if err != nil {
		return MessageImage{}, false, err
	}
	if !mapped {
		return MessageImage{}, false, nil
	}
	id, ok := ParseRef(ref, RefImage)
	if !ok {
		return MessageImage{}, false, nil
	}
	var row MessageImage
	err = s.db.Model(&MessageImage{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return MessageImage{}, false, nil
	}
	if err != nil {
		s.noteFailure("按短号读取群窗口图片", err)
		return MessageImage{}, false, err
	}
	return row, true, nil
}

// dedupMessageImages 跨机器人同群同消息同附件按 (group_id, message_id, asset_index) 去重。
func dedupMessageImages(rows []MessageImage) []MessageImage {
	seen := make(map[string]struct{}, len(rows))
	out := make([]MessageImage, 0, len(rows))
	for _, row := range rows {
		key := row.GroupID + "\x00" + row.MessageID + "\x00" + strconv.Itoa(row.AssetIndex)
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
