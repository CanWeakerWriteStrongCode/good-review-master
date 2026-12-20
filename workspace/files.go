package workspace

// 群内文件入站：sync 阶段把消息里的 file 消息段写入 state.db 的 message_files（只记元数据）。
// 字节的异步下载由 groupfiles.Worker 负责（只处理已映射到活跃项目的群）。

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"good-review-master/logutil"
	"good-review-master/onebot"
	"good-review-master/state"
)

// recordMessageFiles 记录一条群消息里的全部 file 消息段（幂等，按 file_index 编号）。
func (w *Workspace) recordMessageFiles(event onebot.Event, chatID string) {
	if w.State == nil || w.State.Store() == nil || event.IsPrivate() || event.MessageID == "" {
		return
	}
	store := w.State.Store()
	index := 0
	for _, seg := range event.Message {
		if seg.Type != onebot.SegmentFile {
			continue
		}
		name := firstNonEmpty(
			seg.String("qq.name"), seg.String("name"), seg.String("file_name"), seg.String("qq.file_name"))
		sourceURL := firstNonEmpty(seg.String("qq.url"), seg.String("url"))
		if name == "" && sourceURL == "" {
			continue
		}
		file := state.MessageFile{
			WorkspaceID:    w.ID,
			GroupID:        chatID,
			MessageID:      event.MessageID,
			FileIndex:      index,
			SenderID:       event.UserID,
			SenderName:     event.SenderName(),
			TS:             int64(event.Time),
			FileName:       name,
			Mime:           firstNonEmpty(seg.String("qq.mime"), seg.String("mime")),
			Size:           sizeOf(seg.Data["size"]),
			SourceURL:      sourceURL,
			PlatformFileID: firstNonEmpty(seg.String("qq.file_id"), seg.String("file_id"), seg.String("id"), seg.String("qq.id")),
		}
		if _, err := store.UpsertMessageFile(file); err != nil {
			logutil.Warn("记录群文件元数据失败",
				"workspace", w.ID, "group", chatID, "message", event.MessageID, "err", err)
		}
		index++
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// sizeOf 从消息段参数里解析文件大小（JSON 数字是 float64，也可能是字符串）。
func sizeOf(raw any) int64 {
	switch value := raw.(type) {
	case nil:
		return 0
	case float64:
		if value < 0 {
			return 0
		}
		return int64(value)
	case float32:
		return int64(value)
	case int:
		return int64(value)
	case int64:
		return value
	case json.Number:
		if n, err := value.Int64(); err == nil && n > 0 {
			return n
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil && n > 0 {
			return n
		}
	case fmt.Stringer:
		if n, err := strconv.ParseInt(strings.TrimSpace(value.String()), 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 0
}
