package groupfiles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/logutil"
	"good-review-master/state"
)

// TestMain 初始化日志并把 cwd 切到临时目录：worker 的日志写 cwd/log，不污染源码树。
func TestMain(m *testing.M) {
	original, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	temp, err := os.MkdirTemp("", "groupfiles-test-")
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

func newWorkerEnv(t *testing.T) (*Worker, *state.Store, string) {
	t.Helper()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if _, err := st.SaveProject(state.Project{ProjectID: "proj_a", Name: "项目A"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Scope("qq_official_bot_a").SaveProfile(state.WorkspaceProfile{
		Platform: "qq", AccountKind: "official_bot", Account: "a",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("proj_a", "qq_official_bot_a", "g1", nil); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	cfg := &config.Config{
		Files: config.FilesConf{
			StorageRoot:        root,
			MaxSizeBytes:       16,
			AllowedTypes:       []string{"md", "txt"},
			DownloadTimeoutSec: 2,
			MaxAttempts:        2,
			Concurrency:        2,
			ScanIntervalSec:    1,
		},
	}
	worker := New(st, func() *config.Config { return cfg })
	fixed := time.Unix(1_700_000_000, 0)
	worker.now = func() time.Time { return fixed }
	return worker, st, root
}

func Test下载已映射群文件并回填本地副本(t *testing.T) {
	worker, st, root := newWorkerEnv(t)
	body := "hello 方案"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/方案.md" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	file, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1",
		SenderID: "u1", SenderName: "张三", TS: 100,
		FileName: "方案.md", SourceURL: srv.URL + "/方案.md",
	})
	if err != nil {
		t.Fatal(err)
	}

	downloaded, failed := worker.ScanOnce(context.Background())
	if downloaded != 1 || failed != 0 {
		t.Fatalf("ScanOnce = (%d, %d)，want (1, 0)", downloaded, failed)
	}
	got, ok, err := st.FileByID(file.FileID())
	if err != nil || !ok {
		t.Fatalf("FileByID: %v, %v", ok, err)
	}
	if got.Status != state.FileStatusDownloaded {
		t.Fatalf("状态 = %q，错误 = %q", got.Status, got.Error)
	}
	sum := sha256.Sum256([]byte(body))
	shaHex := hex.EncodeToString(sum[:])
	wantPath := filepath.Join(root, "objects", shaHex[:2], shaHex)
	if got.LocalPath != wantPath {
		t.Fatalf("local_path = %q，want %q", got.LocalPath, wantPath)
	}
	content, err := os.ReadFile(wantPath)
	if err != nil || string(content) != body {
		t.Fatalf("本地副本内容 = %q, %v", content, err)
	}
	if got.SHA256 != shaHex {
		t.Fatalf("sha256 = %q，want %q", got.SHA256, shaHex)
	}
	if got.Size != int64(len(body)) || got.Mime != "text/markdown" {
		t.Fatalf("size/mime = %d/%q", got.Size, got.Mime)
	}
	if got.FetchedAt == 0 {
		t.Fatal("fetched_at 未写入")
	}
}

// Test统一网盘目录不按项目分目录 下载路径是内容寻址 objects/<sha 前缀>/<sha><ext>，
// 不含 project_id / workspace / group；未映射到项目的群文件也会下载。
func Test统一网盘目录不按项目分目录(t *testing.T) {
	worker, st, root := newWorkerEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("unmapped"))
	}))
	defer srv.Close()

	unmapped, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g_unmapped", MessageID: "m1",
		FileName: "a.md", SourceURL: srv.URL + "/a.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	downloaded, failed := worker.ScanOnce(context.Background())
	if downloaded != 1 || failed != 0 {
		t.Fatalf("ScanOnce = (%d, %d)，未映射群也应下载", downloaded, failed)
	}
	got, ok, err := st.FileByID(unmapped.FileID())
	if err != nil || !ok || got.Status != state.FileStatusDownloaded {
		t.Fatalf("未映射群文件应下载成功：%+v, %v", got, err)
	}
	sum := sha256.Sum256([]byte("unmapped"))
	shaHex := hex.EncodeToString(sum[:])
	wantPath := filepath.Join(root, "objects", shaHex[:2], shaHex)
	if got.LocalPath != wantPath {
		t.Fatalf("local_path = %q，want %q", got.LocalPath, wantPath)
	}
	rel, _ := filepath.Rel(root, got.LocalPath)
	if strings.Contains(rel, "proj_a") || strings.Contains(rel, "qq_official_bot_a") || strings.Contains(rel, "g_unmapped") {
		t.Fatalf("存储路径不应包含项目/账号/群信息：%q", rel)
	}

	// 项目通过数据库映射找到文件地址：映射群后 ListProjectFiles 返回 local_path。
	if _, err := st.MapGroup("proj_a", "qq_official_bot_a", "g_unmapped", nil); err != nil {
		t.Fatal(err)
	}
	files, err := st.ListProjectFiles("proj_a", "qq_official_bot_a", "g_unmapped", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range files {
		if f.FileID() == unmapped.FileID() && f.LocalPath == wantPath {
			found = true
		}
	}
	if !found {
		t.Fatalf("项目应通过映射查到文件地址：%+v", files)
	}
}

// Test跨群同内容文件只存一份 大小与 sha256 同时一致即同一个文件：
// 不同机器人账号、不同群、不同文件名，只要内容一样就共用一份磁盘副本。
func Test跨群同内容文件只存一份(t *testing.T) {
	worker, st, root := newWorkerEnv(t)
	body := "shared content"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/diff.md" {
			// 与 body 等长但内容不同：验证不能只按大小去重。
			_, _ = w.Write([]byte("shared contenX"))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	first, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1",
		FileName: "方案.md", SourceURL: srv.URL + "/a.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 另一个机器人账号、另一个群、另一个文件名，内容完全相同。
	second, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_b", GroupID: "g2", MessageID: "m2",
		FileName: "方案副本.md", SourceURL: srv.URL + "/b.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 内容不同但大小相同的文件（不能只按大小去重）。
	different, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_b", GroupID: "g2", MessageID: "m3",
		FileName: "other.md", SourceURL: srv.URL + "/diff.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	downloaded, failed := worker.ScanOnce(context.Background())
	if downloaded != 3 || failed != 0 {
		t.Fatalf("ScanOnce = (%d, %d)，want (3, 0)", downloaded, failed)
	}
	got1, _, _ := st.FileByID(first.FileID())
	got2, _, _ := st.FileByID(second.FileID())
	gotDiff, _, _ := st.FileByID(different.FileID())
	if got1.Status != state.FileStatusDownloaded || got2.Status != state.FileStatusDownloaded || gotDiff.Status != state.FileStatusDownloaded {
		t.Fatalf("状态不对：%+v / %+v / %+v", got1, got2, gotDiff)
	}
	if got1.LocalPath == "" || got1.LocalPath != got2.LocalPath {
		t.Fatalf("同内容文件应共用同一 local_path：%q vs %q", got1.LocalPath, got2.LocalPath)
	}
	if got1.SHA256 != got2.SHA256 || got1.Size != got2.Size {
		t.Fatalf("指纹应一致：%+v vs %+v", got1, got2)
	}
	if gotDiff.Size != got1.Size {
		t.Fatalf("两条不同内容应等长以验证哈希参与去重：%d vs %d", gotDiff.Size, got1.Size)
	}
	if gotDiff.LocalPath == got1.LocalPath || gotDiff.SHA256 == got1.SHA256 {
		t.Fatalf("等长但内容不同不应被当成同一文件：%+v vs %+v", gotDiff, got1)
	}
	// 磁盘上 objects 下只应有两个内容文件（一份共享 + 一份等长不同内容）。
	count := 0
	_ = filepath.WalkDir(filepath.Join(root, "objects"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			count++
		}
		return nil
	})
	if count != 2 {
		t.Fatalf("应落盘两份（共享一份 + 不同内容一份），实际 objects 下有 %d 个文件", count)
	}
}

// Test不同类型同内容按哈希复用 同内容不同扩展名（.md / .txt）也复用同一副本，
// 不因文件名不同而重复落盘。
func Test同内容不同扩展名复用同一副本(t *testing.T) {
	worker, st, root := newWorkerEnv(t)
	// 白名单只有 md/txt。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("same bytes"))
	}))
	defer srv.Close()

	a, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1",
		FileName: "a.md", SourceURL: srv.URL + "/a.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g2", MessageID: "m2",
		FileName: "b.txt", SourceURL: srv.URL + "/b.txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if downloaded, failed := worker.ScanOnce(context.Background()); downloaded != 2 || failed != 0 {
		t.Fatalf("ScanOnce = (%d, %d)", downloaded, failed)
	}
	ga, _, _ := st.FileByID(a.FileID())
	gb, _, _ := st.FileByID(b.FileID())
	if ga.LocalPath == "" || ga.LocalPath != gb.LocalPath {
		t.Fatalf("同内容不同扩展名应复用同一副本：%q vs %q", ga.LocalPath, gb.LocalPath)
	}
	count := 0
	_ = filepath.WalkDir(filepath.Join(root, "objects"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			count++
		}
		return nil
	})
	if count != 1 {
		t.Fatalf("应只落盘一份，实际 %d", count)
	}
}

func Test类型大小与路径穿越被拒(t *testing.T) {
	worker, st, root := newWorkerEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big.md":
			_, _ = w.Write([]byte(strings.Repeat("x", 64)))
		case "/tool.exe":
			_, _ = w.Write([]byte("MZ"))
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	cases := []struct {
		name     string
		fileName string
		path     string
		wantErr  string
		size     int64
	}{
		{"类型不在白名单", "tool.exe", "/tool.exe", "白名单", 0},
		{"声明大小超限", "huge.md", "/ok.md", "超过上限", 100},
		{"实际大小超限", "big.md", "/big.md", "超过上限", 0},
	}
	for _, tc := range cases {
		if _, err := st.UpsertMessageFile(state.MessageFile{
			WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m-" + tc.name,
			FileName: tc.fileName, SourceURL: srv.URL + tc.path, Size: tc.size,
		}); err != nil {
			t.Fatal(err)
		}
	}

	downloaded, failed := worker.ScanOnce(context.Background())
	if downloaded != 0 || failed != len(cases) {
		t.Fatalf("ScanOnce = (%d, %d)，want (0, %d)", downloaded, failed, len(cases))
	}
	for _, tc := range cases {
		got, ok, _ := st.MessageFileOf("qq_official_bot_a", "g1", "m-"+tc.name, 0)
		if !ok || got.Status != state.FileStatusFailed || !strings.Contains(got.Error, tc.wantErr) {
			t.Fatalf("%s：期望 failed 含 %q，实际 %+v", tc.name, tc.wantErr, got)
		}
	}

	// 重试退避：永久失败不会下一轮立刻重算。
	if worker.shouldTry(1, worker.now()) {
		t.Fatal("永久失败后应退避，不应立即重试")
	}
	// 失败类型不会落盘：objects 目录下不应产生任何对象文件。
	if entries, _ := os.ReadDir(filepath.Join(root, "objects")); len(entries) != 0 {
		t.Fatalf("被拒的文件不应落盘：%v", entries)
	}

	// 路径穿越：文件名里的 ../ 被剥成 basename，最终仍落在项目目录内。
	traversal, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m-traversal",
		FileName: "../../../evil.md", SourceURL: srv.URL + "/evil.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	worker.mu.Lock()
	delete(worker.nextTry, traversal.ID)
	worker.mu.Unlock()
	downloaded, failed = worker.ScanOnce(context.Background())
	if downloaded != 1 || failed != 0 {
		t.Fatalf("路径穿越文件名应被清洗后正常下载：(%d, %d)", downloaded, failed)
	}
	got, _, _ := st.FileByID(traversal.FileID())
	if got.Status != state.FileStatusDownloaded {
		t.Fatalf("状态 = %q，%q", got.Status, got.Error)
	}
	sum := sha256.Sum256([]byte("ok"))
	shaHex := hex.EncodeToString(sum[:])
	if !withinDir(root, got.LocalPath) || got.LocalPath != filepath.Join(root, "objects", shaHex[:2], shaHex) {
		t.Fatalf("路径穿越未被挡住：%q", got.LocalPath)
	}
	if _, err := os.Stat(filepath.Join(root, "evil.md")); !os.IsNotExist(err) {
		t.Fatalf("不应写到项目数据根之外：%v", err)
	}
}

func Test下载失败可重试且次数用尽后退避(t *testing.T) {
	worker, st, _ := newWorkerEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	row, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1",
		FileName: "a.md", SourceURL: srv.URL + "/a.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	base := worker.now()
	// 第一次失败：状态 failed，记录错误。
	_, failed := worker.ScanOnce(context.Background())
	if failed != 1 {
		t.Fatalf("第一次应失败 1 条，实际 %d", failed)
	}
	got, _, _ := st.FileByID(row.FileID())
	if got.Status != state.FileStatusFailed || !strings.Contains(got.Error, "HTTP 500") {
		t.Fatalf("失败状态不对：%+v", got)
	}
	// 退避期内不再重试。
	if downloaded, failed := worker.ScanOnce(context.Background()); downloaded != 0 || failed != 0 {
		t.Fatalf("退避期内不应重试：(%d, %d)", downloaded, failed)
	}
	// 退避期过后重试，达到 MaxAttempts=2 后用尽退避。
	worker.now = func() time.Time { return base.Add(3 * time.Second) }
	if _, failed := worker.ScanOnce(context.Background()); failed != 1 {
		t.Fatalf("第二次应失败 1 条，实际 %d", failed)
	}
	worker.mu.Lock()
	attempts := worker.attempts[row.ID]
	next := worker.nextTry[row.ID]
	worker.mu.Unlock()
	if attempts != 2 {
		t.Fatalf("尝试次数 = %d，want 2", attempts)
	}
	if !next.After(base.Add(3 * time.Second)) {
		t.Fatalf("次数用尽后应退避，nextTry = %v", next)
	}
}

func Test下载成功后重置重试计数(t *testing.T) {
	worker, st, _ := newWorkerEnv(t)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "temporary", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	row, err := st.UpsertMessageFile(state.MessageFile{
		WorkspaceID: "qq_official_bot_a", GroupID: "g1", MessageID: "m1",
		FileName: "a.md", SourceURL: srv.URL + "/a.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	base := worker.now()
	if _, failed := worker.ScanOnce(context.Background()); failed != 1 {
		t.Fatal("首次应失败")
	}
	worker.now = func() time.Time { return base.Add(5 * time.Second) }
	downloaded, failed := worker.ScanOnce(context.Background())
	if downloaded != 1 || failed != 0 {
		t.Fatalf("重试应成功：(%d, %d)", downloaded, failed)
	}
	got, _, _ := st.FileByID(row.FileID())
	if got.Status != state.FileStatusDownloaded || got.Error != "" {
		t.Fatalf("成功后状态不对：%+v", got)
	}
	worker.mu.Lock()
	_, hasAttempts := worker.attempts[row.ID]
	_, hasNext := worker.nextTry[row.ID]
	worker.mu.Unlock()
	if hasAttempts || hasNext {
		t.Fatal("成功后应清除重试计数")
	}
}

func Test清洗工具函数(t *testing.T) {
	// 文件名清洗。
	cases := map[string]string{
		"方案.md":      "方案.md",
		`a\b\c.txt`:  "c.txt",
		"../../x.md": "x.md",
		"a<b>c?.md":  "a_b_c_.md",
		"name. . ":   "name",
		"":           "",
		"..":         "",
		"CON.md":     "_CON.md",
		"a\x00b.md":  "ab.md",
	}
	for in, want := range cases {
		if got := sanitizeFileName(in); got != want {
			t.Fatalf("sanitizeFileName(%q) = %q，want %q", in, got, want)
		}
	}
	// 白名单。
	if !typeAllowed("A.MD", []string{"md"}) || !typeAllowed("any.bin", []string{"*"}) {
		t.Fatal("类型白名单匹配不对")
	}
	if typeAllowed("a.exe", []string{"md", "txt"}) {
		t.Fatal("白名单外类型不应放行")
	}
	// 路径边界。
	root := filepath.Join(t.TempDir(), "root")
	if !withinDir(root, filepath.Join(root, "a", "b.md")) {
		t.Fatal("根目录内路径应放行")
	}
	if withinDir(root, filepath.Join(root, "..", "x.md")) {
		t.Fatal("越界路径必须拒绝")
	}
	if withinDir(root, root+"-evil/x.md") {
		t.Fatal("同前缀目录必须拒绝")
	}
}
