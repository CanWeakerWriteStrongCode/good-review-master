// Package imagefiles 是群消息图片的后台下载 worker。
//
// 群聊消息里的 image 消息段在 sync 时已写入 state.db 的 message_images（只记元数据）；
// 本 worker 定期扫描待下载记录，通过内置图片下载器（http/https、file:// 与
// llm.image_local_dirs 白名单本地路径）把字节拉下来，写入 files.root 内容寻址库：
// <files.root>/objects/<sha256 前两位>/<sha256>。
//
// 与 groupfiles 一致：不按项目/群分目录，大小与 sha256 同时一致即复用同一份本地副本；
// 单张上限 8MB，失败按指数退避重试。图片尺寸用标准库解码头部得到（png/jpeg/gif）。
package imagefiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"good-review-master/apppath"
	"good-review-master/config"
	"good-review-master/logutil"
	"good-review-master/mcpserver"
	"good-review-master/state"
)

const (
	// scanBatch 一轮最多处理的待下载图片数。
	scanBatch = 50
	// exhaustedBackoff 重试次数用尽后的重试间隔。
	exhaustedBackoff = time.Hour
)

// Worker 群图片后台下载器。
type Worker struct {
	store   *state.Store
	cfg     config.Snapshot
	fetcher mcpserver.Fetcher // 测试可注入；nil 时按 cfg 构造默认下载器
	now     func() time.Time

	mu       sync.Mutex
	attempts map[int64]int
	nextTry  map[int64]time.Time
}

// New 创建图片下载 worker。
func New(store *state.Store, cfg config.Snapshot) *Worker {
	return &Worker{
		store:    store,
		cfg:      cfg,
		now:      time.Now,
		attempts: make(map[int64]int),
		nextTry:  make(map[int64]time.Time),
	}
}

// Run 定期扫描并下载，阻塞直到 ctx 取消。
func (w *Worker) Run(ctx context.Context) {
	if w == nil || w.store == nil || w.cfg == nil {
		return
	}
	interval := time.Duration(w.cfg().Files.ScanIntervalSec) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	logutil.Info("群图片下载 worker 已启动", "interval", interval.String(), "root", w.rootDir())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	w.scanAndLog(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.scanAndLog(ctx)
		}
	}
}

func (w *Worker) scanAndLog(ctx context.Context) {
	downloaded, failed := w.ScanOnce(ctx)
	if downloaded > 0 || failed > 0 {
		logutil.Info("群图片下载扫描完成", "downloaded", downloaded, "failed", failed)
	}
}

// ScanOnce 扫描一轮待下载图片并并发下载；返回成功与失败的条数。
// 导出供测试直接驱动，不需要等定时器。
func (w *Worker) ScanOnce(ctx context.Context) (downloaded, failed int) {
	if w == nil || w.store == nil || w.cfg == nil {
		return 0, 0
	}
	cfg := w.cfg()
	now := w.now()
	timeout := time.Duration(cfg.Files.DownloadTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	if _, err := w.store.ResetStaleImageDownloads(now.Add(-2 * timeout).Unix()); err != nil {
		logutil.Warn("回收超时群图片下载租约失败", "err", err)
	}
	rows, err := w.store.ListPendingMessageImages(scanBatch)
	if err != nil {
		logutil.Warn("列出待下载群图片失败", "err", err)
		return 0, 0
	}
	if len(rows) == 0 {
		return 0, 0
	}
	fetcher := w.fetcher
	if fetcher == nil {
		fetcher = mcpserver.DefaultFetcher(cfg.LLMConfig.ImageLocalDirs...)
	}
	concurrency := cfg.Files.Concurrency
	if concurrency <= 0 {
		concurrency = 1
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	var okCount, failCount int32
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		if !w.shouldTry(row.ID, now) {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(row state.MessageImage) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := w.downloadOne(ctx, row, cfg, fetcher, timeout); err != nil {
				atomic.AddInt32(&failCount, 1)
				w.noteFailure(row.ID, err, cfg)
				return
			}
			atomic.AddInt32(&okCount, 1)
			w.noteSuccess(row.ID)
		}(row)
	}
	wg.Wait()
	return int(okCount), int(failCount)
}

func (w *Worker) shouldTry(id int64, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if at, ok := w.nextTry[id]; ok && now.Before(at) {
		return false
	}
	return true
}

func (w *Worker) noteSuccess(id int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.attempts, id)
	delete(w.nextTry, id)
}

func (w *Worker) noteFailure(id int64, err error, cfg *config.Config) {
	w.mu.Lock()
	defer w.mu.Unlock()
	attempts := w.attempts[id] + 1
	w.attempts[id] = attempts
	now := w.now()
	if attempts >= cfg.Files.MaxAttempts && cfg.Files.MaxAttempts > 0 {
		w.nextTry[id] = now.Add(exhaustedBackoff)
	} else {
		delay := time.Duration(1<<uint(attempts-1)) * time.Second
		w.nextTry[id] = now.Add(delay)
	}
	if markErr := w.store.MarkImageFailedByID(id, err.Error()); markErr != nil {
		logutil.Warn("回写群图片下载失败状态失败", "image", id, "err", markErr)
	}
	logutil.Warn("群图片下载失败", "image", id, "attempts", attempts, "err", err)
}

func (w *Worker) downloadOne(ctx context.Context, row state.MessageImage, cfg *config.Config, fetcher mcpserver.Fetcher, timeout time.Duration) error {
	sourceURL := strings.TrimSpace(row.URL)
	if sourceURL == "" {
		return errors.New("图片缺少 url")
	}
	if err := w.store.MarkImageDownloadingByID(row.ID); err != nil {
		return fmt.Errorf("标记下载中失败：%w", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, mimeType, err := fetcher.FetchImage(reqCtx, sourceURL)
	if err != nil {
		return fmt.Errorf("下载图片失败：%w", err)
	}
	if len(data) == 0 {
		return errors.New("图片内容为空")
	}
	if len(data) > mcpserver.MaxImageBytes {
		return fmt.Errorf("图片超过 %dMB 上限", mcpserver.MaxImageBytes>>20)
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = row.Mime
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(row.FileName)))
	}
	size := int64(len(data))
	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])
	width, height := imageDimensions(data)
	fileName := resolveImageFileName(row, sourceURL, mimeType)

	root := resolveRoot(cfg.Files.StorageRoot)
	tmpDir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return fmt.Errorf("创建临时目录失败：%w", err)
	}

	// 去重（大小 + 哈希同时一致）：已有下载记录且副本仍在，直接复用 local_path。
	if existing, ok, findErr := w.store.FindDownloadedImageByContent(size, shaHex); findErr != nil {
		logutil.Warn("按内容指纹查已有群图片失败，继续检查目标对象", "image", row.ID, "err", findErr)
	} else if ok && existing.LocalPath != "" && withinDir(root, existing.LocalPath) {
		if info, statErr := os.Stat(existing.LocalPath); statErr == nil && info.Mode().IsRegular() && info.Size() == size {
			return w.store.MarkImageDownloadedByID(row.ID, existing.LocalPath, shaHex, size, mimeType, width, height, fileName)
		}
	}

	blobPath := filepath.Join(root, "objects", shaHex[:2], shaHex)
	if !withinDir(root, blobPath) {
		return errors.New("目标路径越出文件存储根目录")
	}
	if info, statErr := os.Stat(blobPath); statErr == nil && info.Mode().IsRegular() && info.Size() == size {
		return w.store.MarkImageDownloadedByID(row.ID, blobPath, shaHex, size, mimeType, width, height, fileName)
	}
	if err := os.MkdirAll(filepath.Dir(blobPath), 0o755); err != nil {
		return fmt.Errorf("创建对象目录失败：%w", err)
	}
	tmp, err := os.CreateTemp(tmpDir, ".img-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败：%w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("写入本地副本失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("关闭本地副本失败：%w", err)
	}
	if err := os.Rename(tmpPath, blobPath); err != nil {
		if info, statErr := os.Stat(blobPath); statErr == nil && info.Mode().IsRegular() && info.Size() == size {
			_ = os.Remove(tmpPath)
		} else {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("落盘本地副本失败：%w", err)
		}
	}
	if err := w.store.MarkImageDownloadedByID(row.ID, blobPath, shaHex, size, mimeType, width, height, fileName); err != nil {
		return fmt.Errorf("回填本地副本信息失败：%w", err)
	}
	return nil
}

// imageDimensions 用标准库解码图片头部获取宽高；不支持的格式返回 0/0。
func imageDimensions(data []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// resolveImageFileName 决定投影与清单展示用的文件名：优先消息段给的名字，
// 其次 URL 路径，最后按 MIME 类型生成默认扩展名。
func resolveImageFileName(row state.MessageImage, sourceURL, mimeType string) string {
	name := sanitizeFileName(row.FileName)
	if name == "" {
		if parsed, err := url.Parse(sourceURL); err == nil {
			name = sanitizeFileName(filepath.Base(parsed.Path))
		}
	}
	if name == "" {
		ext := ".img"
		if mimeType != "" {
			if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
				ext = exts[0]
			}
		}
		name = fmt.Sprintf("%s%s", row.ImageRef(), ext)
	}
	if filepath.Ext(name) == "" && mimeType != "" {
		if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
			name += exts[0]
		}
	}
	return name
}

func (w *Worker) rootDir() string {
	if w == nil || w.cfg == nil {
		return ""
	}
	return resolveRoot(w.cfg().Files.StorageRoot)
}

// resolveRoot 把配置的 files.root 解析成绝对路径（与 groupfiles 一致）。
func resolveRoot(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		root = "data/files"
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(apppath.ExeDir(), root)
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return filepath.Clean(root)
}

// withinDir 校验 target 是否落在 root 目录内；拒绝路径穿越。
func withinDir(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

// sanitizeFileName 归一化平台给出的文件名：只保留 basename，剔除控制字符与非法字符。
func sanitizeFileName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, `\`, "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r == 0x7f:
			return -1
		case strings.ContainsRune(`<>:"|?*`, r):
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, ". ")
	if name == "." || name == ".." || name == "" {
		return ""
	}
	base := strings.ToUpper(name)
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		name = "_" + name
	}
	return name
}
