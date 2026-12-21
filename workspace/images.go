package workspace

// 群内图片入站：sync 阶段把消息里的 image 消息段写入 state.db 的 message_images（只记元数据）。
// 字节的异步下载由 imagefiles.Worker 负责（统一内容寻址，不要求群先映射到项目）。

import (
	"good-review-master/logutil"
	"good-review-master/onebot"
	"good-review-master/state"
)

// recordMessageImages 记录一条群消息里的全部 image 消息段（幂等，按 asset_index 编号）。
func (w *Workspace) recordMessageImages(event onebot.Event, chatID string) {
	if w.State == nil || w.State.Store() == nil || event.IsPrivate() || event.MessageID == "" {
		return
	}
	store := w.State.Store()
	index := 0
	for _, seg := range event.Message {
		if seg.Type != onebot.SegmentImage {
			continue
		}
		sourceURL := firstNonEmpty(seg.String("qq.url"), seg.String("url"))
		name := firstNonEmpty(
			seg.String("qq.file_name"), seg.String("qq.name"), seg.String("file_name"), seg.String("name"), seg.String("filename"))
		if sourceURL == "" && name == "" {
			continue
		}
		image := state.MessageImage{
			WorkspaceID: w.ID,
			GroupID:     chatID,
			MessageID:   event.MessageID,
			AssetIndex:  index,
			SenderID:    event.UserID,
			SenderName:  event.SenderName(),
			TS:          int64(event.Time),
			URL:         sourceURL,
			FileName:    name,
			Mime:        firstNonEmpty(seg.String("qq.mime"), seg.String("mime")),
			Size:        sizeOf(seg.Data["size"]),
		}
		if _, err := store.UpsertMessageImage(image); err != nil {
			logutil.Warn("记录群图片元数据失败",
				"workspace", w.ID, "group", chatID, "message", event.MessageID, "err", err)
		}
		index++
	}
}
