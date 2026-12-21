package imagefiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/logutil"
	"good-review-master/state"
)

func TestMain(m *testing.M) {
	original, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	temp, err := os.MkdirTemp("", "imagefiles-test-")
	if err != nil {
		panic(err)
	}
	if err := os.Chdir(temp); err != nil {
		panic(err)
	}
	logutil.SetupLogger()
	code := m.Run()
	logutil.Close()
	_ = os.Chdir(original)
	_ = os.RemoveAll(temp)
	os.Exit(code)
}

func testPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x++ {
		for y := 0; y < height; y++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 80, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type imageEnv struct {
	worker *Worker
	store  *state.Store
	root   string
	now    time.Time
}

func newImageEnv(t *testing.T, configure func(*config.Config)) *imageEnv {
	t.Helper()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Scope("ws1").SaveProfile(state.WorkspaceProfile{
		Platform: "qq", AccountKind: "official_bot", Account: "a",
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	cfg := &config.Config{
		Files: config.FilesConf{
			StorageRoot:        root,
			DownloadTimeoutSec: 2,
			MaxAttempts:        2,
			Concurrency:        2,
			ScanIntervalSec:    1,
		},
	}
	if configure != nil {
		configure(cfg)
	}
	worker := New(st, func() *config.Config { return cfg })
	env := &imageEnv{worker: worker, store: st, root: root, now: time.Unix(1_700_000_000, 0)}
	worker.now = func() time.Time { return env.now }
	return env
}

func TestDownloadImageContentAddressedAndDedup(t *testing.T) {
	env := newImageEnv(t, nil)
	pngData := testPNG(t, 6, 4)
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngData)
	}))
	defer srv.Close()

	first, err := env.store.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 0,
		SenderID: "u1", SenderName: "张三", TS: 100,
		URL: srv.URL + "/pic.png", FileName: "截图.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	downloaded, failed := env.worker.ScanOnce(context.Background())
	if downloaded != 1 || failed != 0 {
		t.Fatalf("ScanOnce = (%d, %d), want (1, 0)", downloaded, failed)
	}
	got, ok, err := env.store.MessageImageOf("ws1", "g1", "m1", 0)
	if err != nil || !ok {
		t.Fatalf("MessageImageOf: %v, %v", ok, err)
	}
	sum := sha256.Sum256(pngData)
	shaHex := hex.EncodeToString(sum[:])
	wantPath := filepath.Join(env.root, "objects", shaHex[:2], shaHex)
	if got.Status != state.ImageStatusDownloaded || got.LocalPath != wantPath || got.SHA256 != shaHex {
		t.Fatalf("下载结果不对：%+v", got)
	}
	if got.Size != int64(len(pngData)) || got.Mime != "image/png" || got.Width != 6 || got.Height != 4 ||
		got.FileName != "截图.png" || got.FetchedAt == 0 {
		t.Fatalf("图片元数据不对：%+v", got)
	}
	if data, err := os.ReadFile(wantPath); err != nil || !bytes.Equal(data, pngData) {
		t.Fatalf("本地副本内容不对：err=%v", err)
	}
	if first.ID == 0 {
		t.Fatal("first id = 0")
	}

	// 另一条消息的相同图片复用同一份磁盘对象。
	if _, err := env.store.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g2", MessageID: "m2", AssetIndex: 0,
		URL: srv.URL + "/dup.png", FileName: "dup.png",
	}); err != nil {
		t.Fatal(err)
	}
	if downloaded, failed := env.worker.ScanOnce(context.Background()); downloaded != 1 || failed != 0 {
		t.Fatalf("第二次 ScanOnce = (%d, %d)", downloaded, failed)
	}
	dup, ok, err := env.store.MessageImageOf("ws1", "g2", "m2", 0)
	if err != nil || !ok || dup.LocalPath != wantPath || dup.Status != state.ImageStatusDownloaded {
		t.Fatalf("同内容图片应复用 local_path：%+v, %v", dup, err)
	}
	if atomic.LoadInt32(&requests) != 2 {
		t.Fatalf("requests = %d, want 2", requests)
	}
}

func TestDownloadImageLocalWhitelist(t *testing.T) {
	dir := t.TempDir()
	allowedPath := filepath.Join(dir, "media.png")
	pngData := testPNG(t, 3, 3)
	if err := os.WriteFile(allowedPath, pngData, 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, pngData, 0o600); err != nil {
		t.Fatal(err)
	}
	env := newImageEnv(t, func(cfg *config.Config) {
		cfg.LLMConfig.ImageLocalDirs = []string{dir}
	})
	fileURL := "file://" + filepath.ToSlash(allowedPath)
	if _, err := env.store.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", URL: fileURL, FileName: "local.png",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m2", URL: outside, FileName: "secret.png",
	}); err != nil {
		t.Fatal(err)
	}
	downloaded, failed := env.worker.ScanOnce(context.Background())
	if downloaded != 1 || failed != 1 {
		t.Fatalf("ScanOnce = (%d, %d), want (1, 1)", downloaded, failed)
	}
	okRow, _, _ := env.store.MessageImageOf("ws1", "g1", "m1", 0)
	if okRow.Status != state.ImageStatusDownloaded || okRow.Width != 3 || okRow.Height != 3 {
		t.Fatalf("白名单内本地图片应下载成功：%+v", okRow)
	}
	badRow, _, _ := env.store.MessageImageOf("ws1", "g1", "m2", 0)
	if badRow.Status != state.ImageStatusFailed || !strings.Contains(badRow.Error, "image_local_dirs") {
		t.Fatalf("白名单外本地图片应失败：%+v", badRow)
	}
}

func TestDownloadImageRetryAndFailureStatus(t *testing.T) {
	env := newImageEnv(t, nil)
	pngData := testPNG(t, 2, 2)
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(pngData)
	}))
	defer srv.Close()
	if _, err := env.store.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", URL: srv.URL + "/retry.png",
	}); err != nil {
		t.Fatal(err)
	}
	if downloaded, failed := env.worker.ScanOnce(context.Background()); downloaded != 0 || failed != 1 {
		t.Fatalf("失败扫描 = (%d, %d), want (0, 1)", downloaded, failed)
	}
	row, _, _ := env.store.MessageImageOf("ws1", "g1", "m1", 0)
	if row.Status != state.ImageStatusFailed || row.Error == "" {
		t.Fatalf("失败状态未记录：%+v", row)
	}
	// 退避期内不重试。
	fail.Store(false)
	if downloaded, failed := env.worker.ScanOnce(context.Background()); downloaded != 0 || failed != 0 {
		t.Fatalf("退避期内不应重试：(%d, %d)", downloaded, failed)
	}
	env.now = env.now.Add(3 * time.Second)
	if downloaded, failed := env.worker.ScanOnce(context.Background()); downloaded != 1 || failed != 0 {
		t.Fatalf("退避后重试 = (%d, %d), want (1, 0)", downloaded, failed)
	}
	row, _, _ = env.store.MessageImageOf("ws1", "g1", "m1", 0)
	if row.Status != state.ImageStatusDownloaded || row.Error != "" || row.Size != int64(len(pngData)) {
		t.Fatalf("重试成功后状态不对：%+v", row)
	}
}
