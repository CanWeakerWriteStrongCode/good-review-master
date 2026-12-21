package state

// 项目历史聊天检索：按当前群窗口 (workspace_id, project_id, group_id) 查询 messages
//（与附件 message_files / message_images），供内嵌 MCP 的
// search_project_messages / get_message_context 使用。
// 所有查询都以 scope 解析出的单个映射群为边界，模型不能直接传项目/群/机器人长 ID，
// 同一项目下的其他群窗口也不可见。

import (
	"strings"
)

// ProjectMessageFilter 当前群窗口消息检索条件（Cursor 基于 (ts,id) 倒序分页）。
type ProjectMessageFilter struct {
	Query     string
	From      int64 // 可选：ts >= From（秒）
	To        int64 // 可选：ts <= To（秒）
	Limit     int
	HasCursor bool
	CursorTS  int64
	CursorID  int64
}

// ProjectMessage 一条项目历史消息（对外只暴露短引用与展示字段）。
type ProjectMessage struct {
	ID          int64  `json:"-"`
	WorkspaceID string `json:"-"`
	GroupID     string `json:"-"`
	MessageID   string `json:"-"`
	UserID      string `json:"-"`
	Content     string `json:"-"`
	ReplyTo     string `json:"reply_to,omitempty"` // 短引用 m<id>；原消息未入库时为空
	TS          int64  `json:"ts"`
	SenderName  string `json:"sender"`
	GroupName   string `json:"group_name"`
	GroupRef    string `json:"group"`
	MsgRef      string `json:"msg_id"`
}

// MessageKey 一条消息的定位键（workspace_id + group_id + 平台 message_id）。
type MessageKey struct {
	WorkspaceID string
	GroupID     string
	MessageID   string
}

type projectMessageQueryRow struct {
	ID          int64  `gorm:"column:id"`
	WorkspaceID string `gorm:"column:workspace_id"`
	GroupID     string `gorm:"column:group_id"`
	MessageID   string `gorm:"column:message_id"`
	UserID      string `gorm:"column:user_id"`
	Content     string `gorm:"column:content"`
	ReplyTo     string `gorm:"column:reply_to"`
	TS          int64  `gorm:"column:ts"`
	SenderName  string `gorm:"column:sender_name"`
	GroupName   string `gorm:"column:group_name"`
	GroupRowID  int64  `gorm:"column:group_row_id"`
	ReplyRowID  int64  `gorm:"column:reply_row_id"`
}

const projectMessageSelect = `
	SELECT m.id, m.workspace_id, m.group_id, m.message_id, m.user_id, m.content, m.reply_to, m.ts,
		COALESCE(NULLIF(TRIM(mem.display_name), ''), NULLIF(TRIM(mem.name), ''), '') AS sender_name,
		COALESCE(g.name, '') AS group_name,
		COALESCE(g.id, 0) AS group_row_id,
		COALESCE((SELECT r.id FROM messages r
			WHERE r.workspace_id = m.workspace_id AND r.group_id = m.group_id
				AND m.reply_to <> '' AND r.message_id = m.reply_to
			LIMIT 1), 0) AS reply_row_id
	FROM messages m
	LEFT JOIN members mem ON mem.workspace_id = m.workspace_id
		AND mem.group_id = m.group_id AND mem.user_id = m.user_id
	LEFT JOIN groups g ON g.workspace_id = m.workspace_id AND g.group_id = m.group_id`

func finalizeProjectMessages(rows []projectMessageQueryRow) []ProjectMessage {
	out := make([]ProjectMessage, 0, len(rows))
	for _, row := range rows {
		msg := ProjectMessage{
			ID:          row.ID,
			WorkspaceID: row.WorkspaceID,
			GroupID:     row.GroupID,
			MessageID:   row.MessageID,
			UserID:      row.UserID,
			Content:     row.Content,
			ReplyTo:     FormatRef(RefMessage, row.ReplyRowID),
			TS:          row.TS,
			SenderName:  strings.TrimSpace(row.SenderName),
			GroupName:   strings.TrimSpace(row.GroupName),
			GroupRef:    FormatRef(RefGroup, row.GroupRowID),
			MsgRef:      FormatRef(RefMessage, row.ID),
		}
		if msg.SenderName == "" {
			msg.SenderName = "未知成员"
		}
		if msg.GroupName == "" {
			msg.GroupName = msg.GroupRef
		}
		out = append(out, msg)
	}
	return out
}

func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// SearchProjectMessages 在当前群窗口内检索历史消息（时间倒序，ts DESC, id DESC）。
// 只查 scope 对应的单个 (workspace_id, group_id)，跨群/跨项目一律不可见。
func (s *Store) SearchProjectMessages(projectID, workspaceID, groupID string, filter ProjectMessageFilter) ([]ProjectMessage, error) {
	if s == nil || s.closed.Load() || projectID == "" || workspaceID == "" || groupID == "" {
		return []ProjectMessage{}, nil
	}
	mapped, err := s.scopeMappedToActiveProject(projectID, workspaceID, groupID)
	if err != nil {
		s.noteFailure("校验项目群映射", err)
		return nil, err
	}
	if !mapped {
		return []ProjectMessage{}, nil
	}
	where := []string{"m.workspace_id = ?", "m.group_id = ?"}
	args := []any{workspaceID, groupID}
	if query := strings.TrimSpace(filter.Query); query != "" {
		where = append(where, `m.content ILIKE ? ESCAPE E'\\'`)
		args = append(args, "%"+escapeLikePattern(query)+"%")
	}
	if filter.From > 0 {
		where = append(where, "m.ts >= ?")
		args = append(args, filter.From)
	}
	if filter.To > 0 {
		where = append(where, "m.ts <= ?")
		args = append(args, filter.To)
	}
	if filter.HasCursor {
		where = append(where, "(m.ts < ? OR (m.ts = ? AND m.id < ?))")
		args = append(args, filter.CursorTS, filter.CursorTS, filter.CursorID)
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	args = append(args, limit)
	query := projectMessageSelect + " WHERE " + strings.Join(where, " AND ") +
		" ORDER BY m.ts DESC, m.id DESC LIMIT ?"
	var rows []projectMessageQueryRow
	if err := s.db.Raw(query, args...).Scan(&rows).Error; err != nil {
		s.noteFailure("检索项目历史消息", err)
		return nil, err
	}
	return finalizeProjectMessages(rows), nil
}

// ProjectMessageContext 在当前群窗口内读取目标消息及同群时间相邻消息；
// 目标消息必须属于当前 (workspace_id, project_id, group_id) 窗口。
// before 返回按时间升序（最早 → 目标前一条），after 按时间升序（目标后一条 → 最晚）。
func (s *Store) ProjectMessageContext(projectID, workspaceID, groupID string, messageRowID int64, before, after int) (target ProjectMessage, beforeMsgs, afterMsgs []ProjectMessage, ok bool, err error) {
	if s == nil || s.closed.Load() || projectID == "" || workspaceID == "" || groupID == "" || messageRowID <= 0 {
		return ProjectMessage{}, nil, nil, false, nil
	}
	mapped, err := s.scopeMappedToActiveProject(projectID, workspaceID, groupID)
	if err != nil {
		return ProjectMessage{}, nil, nil, false, err
	}
	if !mapped {
		return ProjectMessage{}, nil, nil, false, nil
	}
	var targets []projectMessageQueryRow
	targetQuery := projectMessageSelect + " WHERE m.workspace_id = ? AND m.group_id = ? AND m.id = ? LIMIT 1"
	if err := s.db.Raw(targetQuery, workspaceID, groupID, messageRowID).Scan(&targets).Error; err != nil {
		s.noteFailure("读取目标消息", err)
		return ProjectMessage{}, nil, nil, false, err
	}
	if len(targets) == 0 {
		return ProjectMessage{}, nil, nil, false, nil
	}
	targetRow := targets[0]
	target = finalizeProjectMessages(targets)[0]

	if before < 0 {
		before = 0
	}
	if before > 20 {
		before = 20
	}
	if after < 0 {
		after = 0
	}
	if after > 20 {
		after = 20
	}

	loadNeighbors := func(direction string, limit int) ([]ProjectMessage, error) {
		if limit == 0 {
			return []ProjectMessage{}, nil
		}
		var where, order string
		if direction == "before" {
			where = "(m.ts < ? OR (m.ts = ? AND m.id < ?))"
			order = "m.ts DESC, m.id DESC"
		} else {
			where = "(m.ts > ? OR (m.ts = ? AND m.id > ?))"
			order = "m.ts ASC, m.id ASC"
		}
		q := projectMessageSelect + " WHERE m.workspace_id = ? AND m.group_id = ? AND " + where +
			" ORDER BY " + order + " LIMIT ?"
		var rows []projectMessageQueryRow
		if err := s.db.Raw(q, workspaceID, groupID,
			targetRow.TS, targetRow.TS, targetRow.ID, limit).Scan(&rows).Error; err != nil {
			return nil, err
		}
		return finalizeProjectMessages(rows), nil
	}

	beforeMsgs, err = loadNeighbors("before", before)
	if err != nil {
		s.noteFailure("读取目标消息前文", err)
		return ProjectMessage{}, nil, nil, false, err
	}
	// 倒序取回后反转为时间升序。
	for i, j := 0, len(beforeMsgs)-1; i < j; i, j = i+1, j-1 {
		beforeMsgs[i], beforeMsgs[j] = beforeMsgs[j], beforeMsgs[i]
	}
	afterMsgs, err = loadNeighbors("after", after)
	if err != nil {
		s.noteFailure("读取目标消息后文", err)
		return ProjectMessage{}, nil, nil, false, err
	}
	return target, beforeMsgs, afterMsgs, true, nil
}

// ProjectMessageFiles 批量查询当前群窗口命中消息的群文件附件；只返回属于当前
// (workspace_id, group_id) 且命中请求键的附件，跨群/跨项目消息不返回。
func (s *Store) ProjectMessageFiles(projectID, workspaceID, groupID string, keys []MessageKey) (map[MessageKey][]MessageFile, error) {
	out := make(map[MessageKey][]MessageFile)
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
	var rows []MessageFile
	if err := s.db.Model(&MessageFile{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Where("message_id IN ?", messageIDs).
		Order("ts ASC, id ASC").Find(&rows).Error; err != nil {
		s.noteFailure("读取消息附件", err)
		return nil, err
	}
	for _, row := range rows {
		key := MessageKey{WorkspaceID: row.WorkspaceID, GroupID: row.GroupID, MessageID: row.MessageID}
		if _, ok := wanted[key]; !ok {
			continue
		}
		out[key] = append(out[key], row)
	}
	return out, nil
}

// ListDownloadedProjectFiles 列出当前群窗口已下载到本地的群文件（供工作区投影 worker 使用）。
func (s *Store) ListDownloadedProjectFiles(projectID, workspaceID, groupID string) ([]MessageFile, error) {
	if s == nil || s.closed.Load() || projectID == "" || workspaceID == "" || groupID == "" {
		return []MessageFile{}, nil
	}
	mapped, err := s.scopeMappedToActiveProject(projectID, workspaceID, groupID)
	if err != nil {
		return nil, err
	}
	if !mapped {
		return []MessageFile{}, nil
	}
	var rows []MessageFile
	if err := s.db.Model(&MessageFile{}).
		Where("workspace_id = ? AND group_id = ?", workspaceID, groupID).
		Where("status = ?", FileStatusDownloaded).
		Order("ts ASC, id ASC").Find(&rows).Error; err != nil {
		s.noteFailure("列出群窗口已下载群文件", err)
		return nil, err
	}
	return dedupMessageFiles(rows), nil
}
