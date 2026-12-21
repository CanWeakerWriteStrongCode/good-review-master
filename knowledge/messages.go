package knowledge

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"good-review-master/mcpserver"
	"good-review-master/projectworkspace"
	"good-review-master/state"
)

const (
	defaultMessageLimit = 30
	maxMessageLimit     = 100
	defaultContextLimit = 10
	maxContextLimit     = 20
	maxSnippetRunes     = 240
)

func normalizeMessageLimit(limit int) int {
	if limit <= 0 {
		return defaultMessageLimit
	}
	if limit > maxMessageLimit {
		return maxMessageLimit
	}
	return limit
}

func normalizeContextWindow(v int) int {
	if v <= 0 {
		return defaultContextLimit
	}
	if v > maxContextLimit {
		return maxContextLimit
	}
	return v
}

// encodeMessageCursor 游标基于 (ts,id)，不暴露/依赖其他内部字段。
func encodeMessageCursor(ts, id int64) string {
	return strconv.FormatInt(ts, 10) + ":" + strconv.FormatInt(id, 10)
}

func parseMessageCursor(raw string) (ts, id int64, ok bool, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0, false, nil
	}
	left, right, found := strings.Cut(raw, ":")
	if !found {
		return 0, 0, false, errors.New("cursor 无效（应为 next_cursor 原值）")
	}
	ts, err1 := strconv.ParseInt(left, 10, 64)
	id, err2 := strconv.ParseInt(right, 10, 64)
	if err1 != nil || err2 != nil || ts < 0 || id <= 0 {
		return 0, 0, false, errors.New("cursor 无效（应为 next_cursor 原值）")
	}
	return ts, id, true, nil
}

func messageSnippet(content string) string {
	text := strings.Join(strings.Fields(content), " ")
	if text == "" {
		text = "（空消息）"
	}
	if utf8.RuneCountInString(text) <= maxSnippetRunes {
		return text
	}
	runes := []rune(text)
	return string(runes[:maxSnippetRunes]) + "…"
}

func (s *Service) buildMessageInfos(resolved Resolved, rows []state.ProjectMessage) ([]mcpserver.ProjectMessageInfo, error) {
	out := make([]mcpserver.ProjectMessageInfo, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	keys := make([]state.MessageKey, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, state.MessageKey{
			WorkspaceID: row.WorkspaceID,
			GroupID:     row.GroupID,
			MessageID:   row.MessageID,
		})
	}
	filesByKey, err := s.store.ProjectMessageFiles(resolved.ProjectID, resolved.WorkspaceID, resolved.GroupID, keys)
	if err != nil {
		return nil, err
	}
	imagesByKey, err := s.store.ProjectMessageImages(resolved.ProjectID, resolved.WorkspaceID, resolved.GroupID, keys)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		info := mcpserver.ProjectMessageInfo{
			MsgID:     row.MsgRef,
			Group:     row.GroupRef,
			GroupName: row.GroupName,
			Sender:    row.SenderName,
			TS:        row.TS,
			Snippet:   messageSnippet(row.Content),
			ReplyTo:   row.ReplyTo,
		}
		key := state.MessageKey{WorkspaceID: row.WorkspaceID, GroupID: row.GroupID, MessageID: row.MessageID}
		for _, f := range filesByKey[key] {
			att := mcpserver.ProjectMessageAttachment{
				FileID:   state.FormatRef(state.RefFile, f.ID),
				FileName: f.FileName,
			}
			if f.Status == state.FileStatusDownloaded && strings.TrimSpace(f.LocalPath) != "" {
				att.Path = projectworkspace.RelativeMaterialPath(projectworkspace.FilesDirName,
					projectworkspace.MaterialFileName(f.ID, f.FileName))
			}
			info.Attachments = append(info.Attachments, att)
		}
		for _, img := range imagesByKey[key] {
			displayName := strings.TrimSpace(img.FileName)
			if displayName == "" {
				displayName = projectworkspace.MaterialImageFileName(img.ID, "")
			}
			att := mcpserver.ProjectMessageAttachment{
				ImageID:  img.ImageRef(),
				FileName: displayName,
			}
			if img.Status == state.ImageStatusDownloaded && strings.TrimSpace(img.LocalPath) != "" {
				att.Path = projectworkspace.RelativeMaterialPath(projectworkspace.ImagesDirName,
					projectworkspace.MaterialImageFileName(img.ID, img.FileName))
			}
			info.Attachments = append(info.Attachments, att)
		}
		out = append(out, info)
	}
	return out, nil
}

// SearchMessages 检索当前 scope 所属群窗口的历史聊天（关键词/群/时间/游标分页），返回附件相对路径。
func (s *Service) SearchMessages(ctx context.Context, scope mcpserver.KnowledgeScope, filter mcpserver.MessageSearchFilter) (mcpserver.MessageSearchResult, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return mcpserver.MessageSearchResult{}, err
	}
	if _, _, err := s.resolveGroupFilter(resolved, filter.Group); err != nil {
		return mcpserver.MessageSearchResult{}, err
	}
	if filter.From > 0 && filter.To > 0 && filter.From > filter.To {
		return mcpserver.MessageSearchResult{}, errors.New("时间范围无效：from 不能大于 to")
	}
	limit := normalizeMessageLimit(filter.Limit)
	cursorTS, cursorID, hasCursor, err := parseMessageCursor(filter.Cursor)
	if err != nil {
		return mcpserver.MessageSearchResult{}, err
	}
	stateFilter := state.ProjectMessageFilter{
		Query:     strings.TrimSpace(filter.Query),
		From:      filter.From,
		To:        filter.To,
		Limit:     limit + 1,
		HasCursor: hasCursor,
		CursorTS:  cursorTS,
		CursorID:  cursorID,
	}
	rows, err := s.store.SearchProjectMessages(resolved.ProjectID, resolved.WorkspaceID, resolved.GroupID, stateFilter)
	if err != nil {
		return mcpserver.MessageSearchResult{}, err
	}
	nextCursor := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		nextCursor = encodeMessageCursor(last.TS, last.ID)
	}
	infos, err := s.buildMessageInfos(resolved, rows)
	if err != nil {
		return mcpserver.MessageSearchResult{}, err
	}
	return mcpserver.MessageSearchResult{Messages: infos, Count: len(infos), NextCursor: nextCursor}, nil
}

// GetMessageContext 读取目标消息（短号 m<id>）及同群前后文；跨项目消息拒绝。
func (s *Service) GetMessageContext(ctx context.Context, scope mcpserver.KnowledgeScope, messageID string, before, after int) (mcpserver.MessageContextResult, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return mcpserver.MessageContextResult{}, err
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return mcpserver.MessageContextResult{}, errors.New("message_id 不能为空（应传短号 m<id>）")
	}
	if !state.HasRefPrefix(messageID, state.RefMessage) {
		return mcpserver.MessageContextResult{}, fmt.Errorf("message_id 无效：%s（应传短号 m<id>）", messageID)
	}
	rowID, ok := state.ParseRef(messageID, state.RefMessage)
	if !ok {
		return mcpserver.MessageContextResult{}, fmt.Errorf("message_id 无效：%s（应传短号 m<id>）", messageID)
	}
	before = normalizeContextWindow(before)
	after = normalizeContextWindow(after)
	target, beforeRows, afterRows, found, err := s.store.ProjectMessageContext(resolved.ProjectID, resolved.WorkspaceID, resolved.GroupID, rowID, before, after)
	if err != nil {
		return mcpserver.MessageContextResult{}, err
	}
	if !found {
		return mcpserver.MessageContextResult{}, fmt.Errorf("消息 %s 不存在或不属于当前会话窗口", messageID)
	}
	allRows := make([]state.ProjectMessage, 0, 1+len(beforeRows)+len(afterRows))
	allRows = append(allRows, target)
	allRows = append(allRows, beforeRows...)
	allRows = append(allRows, afterRows...)
	infos, err := s.buildMessageInfos(resolved, allRows)
	if err != nil {
		return mcpserver.MessageContextResult{}, err
	}
	result := mcpserver.MessageContextResult{
		Message: infos[0],
		Before:  infos[1 : 1+len(beforeRows)],
		After:   infos[1+len(beforeRows):],
	}
	return result, nil
}
