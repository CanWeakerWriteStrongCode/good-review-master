// Package groupfiles 是群内文件附件的后台下载 worker。
//
// 群聊消息里的 file 消息段在 sync 时已写入 state.db 的 message_files（只记元数据）；
// 本 worker 定期扫描所有待下载的群文件，把平台 URL 的字节拉下来存成平台本地副本，
// 回填 local_path / sha256 / size / status，供项目知识工具读取。
//
// 存储模型是「小型网盘」：按内容寻址，不按项目/群/工作空间分目录。下载完成后
// 计算字节数与 sha256，**大小与哈希同时一致**即视为同一个文件（跨群、跨机器人
// 很常见），只存一份磁盘副本；所有 message_files 行通过 local_path 指向同一文件。
// 项目只是数据库里的逻辑归属，通过 project_groups → message_files.local_path 定位。
//
// 约定：
//   - 只下载，不执行；压缩包不自动解压；
//   - 类型白名单、大小上限、超时、重试与并发来自 config.files；
//   - 目标路径固定在 <root>/objects/<sha256 前两位>/<sha256>（内容寻址，不带原文件名/扩展名），
//     写入前校验路径必须落在存储根目录内（拒绝路径穿越）；
//   - 平台 URL 会过期，只用于首次下载；本地副本是后续读取与检索的事实源。
package groupfiles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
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
	"good-review-master/state"
)

const (
	// scanBatch 一轮最多处理的待下载文件数。
	scanBatch = 50
	// permanentBackoff 类型/大小等永久失败后的重试间隔（不会每轮都重算）。
	permanentBackoff = 6 * time.Hour
	// exhaustedBackoff 重试次数用尽后的重试间隔。
	exhaustedBackoff = time.Hour
)

// errPermanent 标记"重试也不会成功"的失败（类型不在白名单、超过大小上限等）。
var errPermanent = errors.New("永久失败")

// Worker 群文件后台下载器。
type Worker struct {
	store *state.Store
	cfg   config.Snapshot
	now   func() time.Time

	mu       sync.Mutex
	attempts map[int64]int
	nextTry  map[int64]time.Time
}

// New 创建下载 worker。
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
	logutil.Info("群文件下载 worker 已启动", "interval", interval.String(), "root", w.rootDir())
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
		logutil.Info("群文件下载扫描完成", "downloaded", downloaded, "failed", failed)
	}
}

// ScanOnce 扫描一轮待下载文件并并发下载；返回成功与失败的条数。
// 导出供测试直接驱动，不需要等定时器。
func (w *Worker) ScanOnce(ctx context.Context) (downloaded, failed int) {
	if w == nil || w.store == nil || w.cfg == nil {
		return 0, 0
	}
	cfg := w.cfg()
	now := w.now()
	// 回收上次进程崩溃遗留的 downloading 租约。
	if _, err := w.store.ResetStaleFileDownloads(
		now.Add(-2 * time.Duration(cfg.Files.DownloadTimeoutSec) * time.Second).Unix()); err != nil {
		logutil.Warn("回收超时群文件下载租约失败", "err", err)
	}
	rows, err := w.store.ListPendingMessageFiles(scanBatch)
	if err != nil {
		logutil.Warn("列出待下载群文件失败", "err", err)
		return 0, 0
	}
	if len(rows) == 0 {
		return 0, 0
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
		go func(row state.MessageFile) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := w.downloadOne(ctx, row, cfg); err != nil {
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
	switch {
	case errors.Is(err, errPermanent):
		w.nextTry[id] = now.Add(permanentBackoff)
	case attempts >= cfg.Files.MaxAttempts:
		w.nextTry[id] = now.Add(exhaustedBackoff)
	default:
		// 1s, 2s, 4s ... 指数退避。
		delay := time.Duration(1<<uint(attempts-1)) * time.Second
		w.nextTry[id] = now.Add(delay)
	}
	if markErr := w.store.MarkFileFailedByID(id, err.Error()); markErr != nil {
		logutil.Warn("回写群文件下载失败状态失败", "file", id, "err", markErr)
	}
	logutil.Warn("群文件下载失败", "file", id, "attempts", attempts, "err", err)
}

// downloadOne 下载单个群文件并回填本地副本信息。
// 落盘采用内容寻址：大小 + sha256 相同的文件跨群/跨机器人复用同一份副本。
func (w *Worker) downloadOne(ctx context.Context, row state.MessageFile, cfg *config.Config) error {
	fileName := row.FileName
	if strings.TrimSpace(fileName) == "" {
		fileName = fileNameFromURL(row.SourceURL)
	}
	fileName = sanitizeFileName(fileName)
	if fileName == "" {
		return fmt.Errorf("%w：文件名为空", errPermanent)
	}
	if cfg.Files.MaxSizeBytes > 0 && row.Size > cfg.Files.MaxSizeBytes {
		return fmt.Errorf("%w：文件大小 %d 超过上限 %d", errPermanent, row.Size, cfg.Files.MaxSizeBytes)
	}
	if !typeAllowed(fileName, cfg.Files.AllowedTypes) {
		return fmt.Errorf("%w：文件类型不在白名单（%s）", errPermanent, fileName)
	}

	root := resolveRoot(cfg.Files.StorageRoot)
	tmpDir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return fmt.Errorf("创建临时目录失败：%w", err)
	}

	// 占住下载租约：同一条文件不会被并发的另一次扫描重复下载。
	if err := w.store.MarkFileDownloadingByID(row.ID); err != nil {
		return fmt.Errorf("标记下载中失败：%w", err)
	}

	timeout := time.Duration(cfg.Files.DownloadTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, row.SourceURL, nil)
	if err != nil {
		return fmt.Errorf("构造下载请求失败：%w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("下载失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("下载失败：HTTP %d", resp.StatusCode)
	}

	temp, err := os.CreateTemp(tmpDir, ".dl-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败：%w", err)
	}
	tempPath := temp.Name()
	cleanup := func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}
	hash := sha256.New()
	limit := cfg.Files.MaxSizeBytes
	var reader io.Reader = resp.Body
	if limit > 0 {
		// 多读 1 字节：超过上限就能被发现。
		reader = io.LimitReader(resp.Body, limit+1)
	}
	size, err := io.Copy(io.MultiWriter(temp, hash), reader)
	if err != nil {
		cleanup()
		return fmt.Errorf("写入本地副本失败：%w", err)
	}
	if limit > 0 && size > limit {
		cleanup()
		return fmt.Errorf("%w：文件实际大小超过上限 %d", errPermanent, limit)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("关闭本地副本失败：%w", err)
	}

	shaHex := hex.EncodeToString(hash.Sum(nil))
	mimeType := row.Mime
	if mimeType == "" {
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			if parsed, _, err := mime.ParseMediaType(ct); err == nil {
				mimeType = parsed
			}
		}
	}
	if mimeType == "" {
		mimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(fileName)))
	}

	// 去重（大小 + 哈希同时一致）：已有下载记录且副本仍在，直接复用它的 local_path。
	if existing, ok, findErr := w.store.FindDownloadedFileByContent(size, shaHex); findErr != nil {
		logutil.Warn("按内容指纹查已有群文件失败，继续检查目标对象", "file", row.ID, "err", findErr)
	} else if ok && existing.LocalPath != "" && withinDir(root, existing.LocalPath) {
		if info, statErr := os.Stat(existing.LocalPath); statErr == nil && info.Mode().IsRegular() && info.Size() == size {
			_ = os.Remove(tempPath)
			return w.store.MarkFileDownloadedByID(row.ID, existing.LocalPath, shaHex, size, mimeType)
		}
	}

	// 内容寻址路径：<root>/objects/<sha256 前两位>/<sha256>。
	// 路径只用内容指纹，不带原文件名/扩展名：同内容不同文件名并发下载也会落到同一目标，
	// 谁先写入谁生效，后到的复用，天然去重。
	blobPath := filepath.Join(root, "objects", shaHex[:2], shaHex)
	if !withinDir(root, blobPath) {
		cleanup()
		return fmt.Errorf("%w：目标路径越出文件存储根目录", errPermanent)
	}
	if info, statErr := os.Stat(blobPath); statErr == nil && info.Mode().IsRegular() && info.Size() == size {
		// 磁盘上已有同一份对象（可能来自尚未回写 DB 的并发下载），复用不再写。
		_ = os.Remove(tempPath)
		return w.store.MarkFileDownloadedByID(row.ID, blobPath, shaHex, size, mimeType)
	}
	if err := os.MkdirAll(filepath.Dir(blobPath), 0o755); err != nil {
		cleanup()
		return fmt.Errorf("创建对象目录失败：%w", err)
	}
	if err := os.Rename(tempPath, blobPath); err != nil {
		// 并发下另一个下载可能已写到同一对象：存在且大小一致就复用。
		if info, statErr := os.Stat(blobPath); statErr == nil && info.Mode().IsRegular() && info.Size() == size {
			_ = os.Remove(tempPath)
		} else {
			cleanup()
			return fmt.Errorf("落盘本地副本失败：%w", err)
		}
	}
	if err := w.store.MarkFileDownloadedByID(row.ID, blobPath, shaHex, size, mimeType); err != nil {
		return fmt.Errorf("回填本地副本信息失败：%w", err)
	}
	return nil
}

// rootDir 解析并返回文件存储根目录（绝对路径）。
func (w *Worker) rootDir() string {
	if w == nil || w.cfg == nil {
		return ""
	}
	return resolveRoot(w.cfg().Files.StorageRoot)
}

// resolveRoot 把配置的 files.root 解析成绝对路径：相对路径按工作目录解析。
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

// safeSegment 校验路径分段：拒绝空串、.、.. 与路径分隔符。
func safeSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	if strings.ContainsAny(seg, `/\`) {
		return false
	}
	if strings.ContainsRune(seg, 0) {
		return false
	}
	return true
}

// withinDir 校验 target 是否落在 root 目录内（root 已清理）；拒绝路径穿越。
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

// sanitizeFileName 归一化平台给出的文件名：只保留 basename，剔除控制字符与
// 文件系统非法字符，去掉结尾的点/空格，拒绝 . 与 ..。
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
	// Windows 保留设备名：加前缀避免写入设备。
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

// fileNameFromURL 从下载 URL 的路径部分取文件名（没有时返回空串）。
func fileNameFromURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	base := filepath.Base(parsed.Path)
	if base == "/" || base == "." || base == ".." {
		return ""
	}
	return base
}

// typeAllowed 判断文件名扩展名是否在白名单内；白名单含 "*" 时放行全部。
func typeAllowed(fileName string, allowed []string) bool {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(fileName), "."))
	for _, item := range allowed {
		item = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(item, ".")))
		if item == "*" {
			return true
		}
		if item != "" && item == ext {
			return true
		}
	}
	return false
}
