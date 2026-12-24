package projectworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/logutil"
	"good-review-master/secretbox"
	"good-review-master/state"
)

// TestMain 初始化日志并把 cwd 移到临时目录，避免 worker 日志写进仓库。
func TestMain(m *testing.M) {
	original, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	temp, err := os.MkdirTemp("", "projectworkspace-test-")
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

type workspaceEnv struct {
	worker        *Worker
	store         *state.Store
	workspaceRoot string
	filesRoot     string
	now           int64
}

func newWorkspaceEnv(t *testing.T) *workspaceEnv {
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
	if err := st.Scope("ws2").SaveProfile(state.WorkspaceProfile{
		Platform: "qq", AccountKind: "official_bot", Account: "b",
	}); err != nil {
		t.Fatal(err)
	}
	workspaceRoot := t.TempDir()
	filesRoot := t.TempDir()
	cfg := &config.Config{
		Files:         config.FilesConf{StorageRoot: filesRoot},
		Harness:       config.HarnessConf{WorkspaceRoot: workspaceRoot},
		CredentialKey: "worker-test-credential-key",
	}
	w := New(st, func() *config.Config { return cfg }, workspaceRoot)
	env := &workspaceEnv{
		worker:        w,
		store:         st,
		workspaceRoot: workspaceRoot,
		filesRoot:     filesRoot,
		now:           1_700_000_000,
	}
	w.now = func() time.Time { return time.Unix(env.now, 0) }
	return env
}

func (e *workspaceEnv) saveProjectKnowledge(t *testing.T, projectID string, knowledge state.ProjectKnowledgeConfig) {
	t.Helper()
	if _, ok, err := e.store.GetProject(projectID); err != nil {
		t.Fatal(err)
	} else if !ok {
		if _, err := e.store.SaveProject(state.Project{ProjectID: projectID, Name: projectID}); err != nil {
			t.Fatal(err)
		}
	}
	project, _, err := e.store.GetProject(projectID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(knowledge)
	if err != nil {
		t.Fatal(err)
	}
	project.Knowledge = string(raw)
	if _, err := e.store.SaveProject(project); err != nil {
		t.Fatal(err)
	}
}

func (e *workspaceEnv) mapGroup(t *testing.T, projectID, workspaceID, groupID string) {
	t.Helper()
	if _, err := e.store.MapGroup(projectID, workspaceID, groupID, nil); err != nil {
		t.Fatal(err)
	}
}

func (e *workspaceEnv) groupSeg(workspaceID, groupID string) string {
	return GroupDirSegment(e.store, workspaceID, groupID)
}

func (e *workspaceEnv) syncOnce(t *testing.T) (int, int) {
	t.Helper()
	e.now += 60
	return e.worker.SyncOnce(context.Background())
}

func readManifest(t *testing.T, workspaceRoot, workspaceID, projectID, groupID string) Manifest {
	t.Helper()
	var m Manifest
	data, err := os.ReadFile(filepath.Join(KnowledgeDir(workspaceRoot, workspaceID, projectID, groupID), ManifestFileName))
	if err != nil {
		t.Fatalf("读取 manifest 失败：%v", err)
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("解析 manifest 失败：%v", err)
	}
	return m
}

func readSyncState(t *testing.T, workspaceRoot, workspaceID, projectID, groupID string) SyncState {
	t.Helper()
	var s SyncState
	data, err := os.ReadFile(filepath.Join(KnowledgeDir(workspaceRoot, workspaceID, projectID, groupID), SyncStateFileName))
	if err != nil {
		t.Fatalf("读取 .sync.json 失败：%v", err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("解析 .sync.json 失败：%v", err)
	}
	return s
}

func assertWindowDirs(t *testing.T, workspaceRoot, workspaceID, projectID, groupID string) {
	t.Helper()
	windowDir := WindowDir(workspaceRoot, workspaceID, projectID, groupID)
	for _, sub := range []string{CodeDirName, OutputDirName, KnowledgeDirName} {
		if info, err := os.Stat(filepath.Join(windowDir, sub)); err != nil || !info.IsDir() {
			t.Fatalf("群窗口 %s/%s/%s 缺少 %s/ 目录：err=%v", workspaceID, projectID, groupID, sub, err)
		}
	}
}

func TestFiles按群窗口投影隔离与清理(t *testing.T) {
	env := newWorkspaceEnv(t)
	if _, err := env.store.SaveProject(state.Project{ProjectID: "proj_a", Name: "项目A"}); err != nil {
		t.Fatal(err)
	}
	env.mapGroup(t, "proj_a", "ws1", "g1")
	env.mapGroup(t, "proj_a", "ws1", "g2")
	sc := env.store.Scope("ws1")
	sc.SaveGroup("g1", "研发群")
	sc.SaveGroup("g2", "运营群")
	sc.SaveMember("g1", "u1", "张三", "张三")
	sc.SaveMember("g2", "u2", "李四", "李四")
	msgID1 := sc.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "见附件", Time: 100})
	msgID2 := sc.SaveMessage(conversation.Message{MessageID: "m2", GroupID: "g2", UserID: "u2", Content: "另一个群", Time: 110})
	if msgID1 == 0 || msgID2 == 0 {
		t.Fatal("消息写入失败")
	}

	writeBlob := func(groupID, messageID, userID, sender, name, content string, fileIndex int) (state.MessageFile, string) {
		sum := sha256.Sum256([]byte(content))
		shaHex := hex.EncodeToString(sum[:])
		blob := filepath.Join(env.filesRoot, "objects", shaHex[:2], shaHex)
		if err := os.MkdirAll(filepath.Dir(blob), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(blob, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		row, err := env.store.UpsertMessageFile(state.MessageFile{
			WorkspaceID: "ws1", GroupID: groupID, MessageID: messageID, FileIndex: fileIndex,
			SenderID: userID, SenderName: sender, TS: 100,
			FileName: name, PlatformFileID: "pf-" + groupID + "-" + name,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := env.store.MarkFileDownloadedByID(row.ID, blob, shaHex, int64(len(content)), "text/markdown"); err != nil {
			t.Fatal(err)
		}
		return row, blob
	}
	first, firstBlob := writeBlob("g1", "m1", "u1", "张三", "接口设计.md", "hello 设计", 0)
	groupTwoFile, _ := writeBlob("g2", "m2", "u2", "李四", "群二文件.md", "group two content", 0)

	synced, failed := env.syncOnce(t)
	if synced != 2 || failed != 0 {
		t.Fatalf("SyncOnce = (%d, %d)，want (2, 0)", synced, failed)
	}
	assertWindowDirs(t, env.workspaceRoot, "ws1", "proj_a", "g1")
	assertWindowDirs(t, env.workspaceRoot, "ws1", "proj_a", "g2")

	manifest1 := readManifest(t, env.workspaceRoot, "ws1", "proj_a", "g1")
	manifest2 := readManifest(t, env.workspaceRoot, "ws1", "proj_a", "g2")
	if manifest1.WorkspaceID != "ws1" || manifest1.ProjectID != "proj_a" || manifest1.GroupID != "g1" {
		t.Fatalf("manifest 窗口标识不对：%+v", manifest1)
	}
	if len(manifest1.Files) != 1 || len(manifest2.Files) != 1 {
		t.Fatalf("manifest.Files 数量不对：g1=%+v g2=%+v", manifest1.Files, manifest2.Files)
	}
	entry := manifest1.Files[0]
	wantName := MaterialFileName(first.ID, "接口设计.md")
	wantPath := RelativeMaterialPath(FilesDirName, wantName)
	if entry.Path != wantPath || entry.FileID != state.FormatRef(state.RefFile, first.ID) ||
		entry.MsgID != state.FormatRef(state.RefMessage, msgID1) || entry.Sender != "张三" ||
		entry.TS != 100 || entry.Size != int64(len("hello 设计")) || entry.SHA256 == "" {
		t.Fatalf("manifest 文件条目不对：%+v", entry)
	}
	if !strings.HasPrefix(entry.Group, "g") || entry.Source != "group_file" || entry.Kind != "file" {
		t.Fatalf("manifest 来源信息不对：%+v", entry)
	}
	if manifest2.Files[0].FileID != state.FormatRef(state.RefFile, groupTwoFile.ID) {
		t.Fatalf("g2 窗口不应包含 g1 文件：%+v", manifest2.Files)
	}
	projected1 := filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_a", "g1"), filepath.FromSlash(entry.Path))
	if data, err := os.ReadFile(projected1); err != nil || string(data) != "hello 设计" {
		t.Fatalf("投影文件不可读：%q, %v", string(data), err)
	}
	projected2 := filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_a", "g2"), filepath.FromSlash(manifest2.Files[0].Path))
	if data, err := os.ReadFile(projected2); err != nil || string(data) != "group two content" {
		t.Fatalf("g2 投影文件不可读：%q, %v", string(data), err)
	}
	if _, err := os.Stat(filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_a", "g1"), "knowledge", FilesDirName, MaterialFileName(groupTwoFile.ID, "群二文件.md"))); !os.IsNotExist(err) {
		t.Fatalf("g1 窗口不应出现 g2 文件：%v", err)
	}
	if _, err := os.Stat(filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_a", "g2"), "knowledge", FilesDirName, wantName)); !os.IsNotExist(err) {
		t.Fatalf("g2 窗口不应出现 g1 文件：%v", err)
	}
	if srcInfo, err := os.Stat(firstBlob); err == nil {
		if dstInfo, err := os.Stat(projected1); err == nil && !os.SameFile(srcInfo, dstInfo) {
			// 跨卷/文件系统不支持硬链接时会退化为复制，内容一致即可。
			if data, _ := os.ReadFile(projected1); string(data) != "hello 设计" {
				t.Fatal("复制退化后内容不一致")
			}
		}
	}

	// 第二次扫描幂等，不重复复制；新文件加入后只更新对应窗口。
	second, _ := writeBlob("g1", "m1", "u1", "张三", "补充.txt", "second", 1)
	if synced, failed := env.syncOnce(t); synced != 2 || failed != 0 {
		t.Fatalf("第二次 SyncOnce = (%d, %d)", synced, failed)
	}
	manifest1 = readManifest(t, env.workspaceRoot, "ws1", "proj_a", "g1")
	if len(manifest1.Files) != 2 {
		t.Fatalf("第二次 g1 manifest.Files 数量 = %d，want 2", len(manifest1.Files))
	}
	stateDoc := readSyncState(t, env.workspaceRoot, "ws1", "proj_a", "g1")
	if !stateDoc.Sources[SourceFiles].OK || stateDoc.Sources[SourceFiles].Count != 2 {
		t.Fatalf("sync state files 不对：%+v", stateDoc.Sources[SourceFiles])
	}
	if manifest2 = readManifest(t, env.workspaceRoot, "ws1", "proj_a", "g2"); len(manifest2.Files) != 1 {
		t.Fatalf("g2 窗口应保持 1 个文件：%+v", manifest2.Files)
	}

	// g1 源文件状态变为 failed 后只清理 g1 窗口，g2 不受影响。
	if err := env.store.MarkFileFailedByID(first.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := env.store.MarkFileFailedByID(second.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if _, failed := env.syncOnce(t); failed != 0 {
		t.Fatalf("清理扫描失败：failed=%d", failed)
	}
	manifest1 = readManifest(t, env.workspaceRoot, "ws1", "proj_a", "g1")
	if len(manifest1.Files) != 0 {
		t.Fatalf("清理后 g1 manifest.Files 应为空：%+v", manifest1.Files)
	}
	if _, err := os.Stat(projected1); !os.IsNotExist(err) {
		t.Fatalf("旧投影文件应被删除，err=%v", err)
	}
	if manifest2 = readManifest(t, env.workspaceRoot, "ws1", "proj_a", "g2"); len(manifest2.Files) != 1 {
		t.Fatalf("g2 窗口不受 g1 清理影响：%+v", manifest2.Files)
	}
	if data, err := os.ReadFile(projected2); err != nil || string(data) != "group two content" {
		t.Fatalf("g2 投影文件应保留：%q, %v", string(data), err)
	}
}

func TestImages按群窗口投影描述与清理(t *testing.T) {
	env := newWorkspaceEnv(t)
	if _, err := env.store.SaveProject(state.Project{ProjectID: "proj_img", Name: "图片项目"}); err != nil {
		t.Fatal(err)
	}
	env.mapGroup(t, "proj_img", "ws1", "g1")
	env.mapGroup(t, "proj_img", "ws1", "g2")
	sc := env.store.Scope("ws1")
	sc.SaveGroup("g1", "研发群")
	sc.SaveGroup("g2", "运营群")
	sc.SaveMember("g1", "u1", "张三", "张三")
	msgID := sc.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "看图", Time: 100})
	if msgID == 0 {
		t.Fatal("消息写入失败")
	}
	content := []byte("png-image-bytes")
	sum := sha256.Sum256(content)
	shaHex := hex.EncodeToString(sum[:])
	blob := filepath.Join(env.filesRoot, "objects", shaHex[:2], shaHex)
	if err := os.MkdirAll(filepath.Dir(blob), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blob, content, 0o644); err != nil {
		t.Fatal(err)
	}
	row, err := env.store.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 0,
		SenderID: "u1", SenderName: "张三", TS: 100, URL: "https://example.com/a.png",
		FileName: "设计图.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.MarkImageDownloadedByID(row.ID, blob, shaHex, int64(len(content)), "image/png", 320, 240, "设计图.png"); err != nil {
		t.Fatal(err)
	}
	if err := env.store.SaveImageNote(conversation.ImageNote{
		ImageID: conversation.ImageID{SHA: shaHex, Size: int64(len(content))},
		MIME:    "image/png", Width: 320, Height: 240, Note: "一张设计图", Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}

	if synced, failed := env.syncOnce(t); synced != 2 || failed != 0 {
		t.Fatalf("SyncOnce = (%d, %d), want (2, 0)", synced, failed)
	}
	manifest := readManifest(t, env.workspaceRoot, "ws1", "proj_img", "g1")
	if len(manifest.Images) != 1 {
		t.Fatalf("manifest.Images = %+v", manifest.Images)
	}
	entry := manifest.Images[0]
	wantName := MaterialImageFileName(row.ID, "设计图.png")
	wantPath := RelativeMaterialPath(ImagesDirName, wantName)
	if entry.Kind != "image" || entry.Source != "group_image" || entry.Path != wantPath ||
		entry.ImageID != row.ImageRef() || entry.MsgID != state.FormatRef(state.RefMessage, msgID) ||
		entry.Sender != "张三" || entry.TS != 100 || entry.Description != "一张设计图" ||
		entry.Width != 320 || entry.Height != 240 || entry.SHA256 != shaHex {
		t.Fatalf("manifest 图片条目不对：%+v", entry)
	}
	if !strings.HasPrefix(entry.Group, "g") {
		t.Fatalf("manifest 图片群短号不对：%+v", entry)
	}
	projected := filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_img", "g1"), filepath.FromSlash(entry.Path))
	if data, err := os.ReadFile(projected); err != nil || string(data) != string(content) {
		t.Fatalf("投影图片不可读：%q, %v", string(data), err)
	}
	otherManifest := readManifest(t, env.workspaceRoot, "ws1", "proj_img", "g2")
	if len(otherManifest.Images) != 0 {
		t.Fatalf("g2 窗口不应投影 g1 图片：%+v", otherManifest.Images)
	}
	stateDoc := readSyncState(t, env.workspaceRoot, "ws1", "proj_img", "g1")
	if !stateDoc.Sources[SourceImages].OK || stateDoc.Sources[SourceImages].Count != 1 {
		t.Fatalf("sync state images 不对：%+v", stateDoc.Sources[SourceImages])
	}

	// 源图片状态变为 failed 后清理投影与 manifest 条目。
	if err := env.store.MarkImageFailedByID(row.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if _, failed := env.syncOnce(t); failed != 0 {
		t.Fatalf("清理扫描失败：failed=%d", failed)
	}
	manifest = readManifest(t, env.workspaceRoot, "ws1", "proj_img", "g1")
	if len(manifest.Images) != 0 {
		t.Fatalf("清理后 manifest.Images 应为空：%+v", manifest.Images)
	}
	if _, err := os.Stat(projected); !os.IsNotExist(err) {
		t.Fatalf("旧图片投影应被删除，err=%v", err)
	}
}

func TestDocs从对象存储增量同步失败保留与清理(t *testing.T) {
	env := newWorkspaceEnv(t)
	var mu sync.Mutex
	objects := map[string][2]string{
		"docs/a.md":      {"# A", "etag-a1"},
		"docs/sub/b.txt": {"B", "etag-b1"},
		"docs/.git/cfg":  {"secret", "etag-git"},
	}
	failList := false
	getCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/docs-bucket" {
			if failList {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`<Error><Code>SlowDown</Code><Message>please retry</Message></Error>`))
				return
			}
			var sb strings.Builder
			sb.WriteString(`<ListBucketResult><IsTruncated>false</IsTruncated>`)
			keys := make([]string, 0, len(objects))
			for k := range objects {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				v := objects[k]
				sb.WriteString(fmt.Sprintf(`<Contents><Key>%s</Key><Size>%d</Size><ETag>&quot;%s&quot;</ETag></Contents>`, k, len(v[0]), v[1]))
			}
			sb.WriteString(`</ListBucketResult>`)
			_, _ = w.Write([]byte(sb.String()))
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, "/docs-bucket/docs/")
		v, ok := objects["docs/"+rel]
		if !ok || strings.Contains(r.URL.Path, "/.git/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		getCount++
		_, _ = w.Write([]byte(v[0]))
	}))
	defer srv.Close()

	// 密文 SK 落库，验证 worker 同步前能正确解密并签名。
	rawKnowledge, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		Type: state.KnowledgeTypeObjectStorage,
		Storage: &state.ProjectObjectStorage{
			Provider: state.StorageProviderMinIO, Endpoint: srv.URL, Region: "us-east-1",
			Bucket: "docs-bucket", Prefix: "docs", AccessKeyID: "test-ak", SecretAccessKey: "test-sk",
			PathStyle: "path",
		},
	}, secretbox.DeriveKey("worker-test-credential-key"))
	if err != nil {
		t.Fatal(err)
	}
	env.saveProjectKnowledge(t, "proj_docs", rawKnowledge)
	env.mapGroup(t, "proj_docs", "ws1", "g1")
	env.mapGroup(t, "proj_docs", "ws1", "g2")
	if synced, failed := env.syncOnce(t); synced != 2 || failed != 0 {
		t.Fatalf("SyncOnce = (%d, %d)", synced, failed)
	}
	for _, groupID := range []string{"g1", "g2"} {
		manifest := readManifest(t, env.workspaceRoot, "ws1", "proj_docs", groupID)
		if len(manifest.Docs) != 2 {
			t.Fatalf("%s manifest.Docs = %+v", groupID, manifest.Docs)
		}
		docsDir := filepath.Join(KnowledgeDir(env.workspaceRoot, "ws1", "proj_docs", groupID), DocsDirName)
		if _, err := os.Stat(filepath.Join(docsDir, ".git")); !os.IsNotExist(err) {
			t.Fatalf("%s .git 不应被同步：%v", groupID, err)
		}
		for _, entry := range manifest.Docs {
			full := filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_docs", groupID), filepath.FromSlash(entry.Path))
			if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() || entry.SHA256 == "" || entry.Kind != "doc" || entry.Source != "object_storage" {
				t.Fatalf("%s 文档投影条目不对：%+v, err=%v", groupID, entry, err)
			}
		}
	}

	// ETag 未变化时不重新下载。
	mu.Lock()
	getCount = 0
	mu.Unlock()
	if _, failed := env.syncOnce(t); failed != 0 {
		t.Fatalf("未变更重复同步失败：%d", failed)
	}
	mu.Lock()
	if getCount != 0 {
		mu.Unlock()
		t.Fatalf("ETag 未变时不应重复下载，实际下载 %d 次", getCount)
	}

	// 修改并删除源对象后各窗口增量更新。
	objects["docs/a.md"] = [2]string{"# A2", "etag-a2"}
	delete(objects, "docs/sub/b.txt")
	mu.Unlock()
	if _, failed := env.syncOnce(t); failed != 0 {
		t.Fatalf("增量同步失败：%d", failed)
	}
	for _, groupID := range []string{"g1", "g2"} {
		docsDir := filepath.Join(KnowledgeDir(env.workspaceRoot, "ws1", "proj_docs", groupID), DocsDirName)
		if data, err := os.ReadFile(filepath.Join(docsDir, "a.md")); err != nil || string(data) != "# A2" {
			t.Fatalf("%s 更新后内容不对：%q, %v", groupID, string(data), err)
		}
		if _, err := os.Stat(filepath.Join(docsDir, "sub", "b.txt")); !os.IsNotExist(err) {
			t.Fatalf("%s 删除的源文档投影应被清理：%v", groupID, err)
		}
		if _, err := os.Stat(filepath.Join(docsDir, "sub")); !os.IsNotExist(err) {
			t.Fatalf("%s 空目录应被清理：%v", groupID, err)
		}
	}

	// 对象存储列表不可用（503）时保留上一版副本、manifest 条目和错误状态。
	mu.Lock()
	failList = true
	mu.Unlock()
	if synced, failed := env.syncOnce(t); synced != 0 || failed != 2 {
		t.Fatalf("远端 503 扫描 = (%d, %d)，want (0, 2)", synced, failed)
	}
	stateDoc := readSyncState(t, env.workspaceRoot, "ws1", "proj_docs", "g1")
	if stateDoc.Sources[SourceDocs].OK || stateDoc.Sources[SourceDocs].Error == "" {
		t.Fatalf("docs 失败状态未记录：%+v", stateDoc.Sources[SourceDocs])
	}
	manifest := readManifest(t, env.workspaceRoot, "ws1", "proj_docs", "g1")
	if len(manifest.Docs) != 1 {
		t.Fatalf("失败时应保留旧 manifest.Docs：%+v", manifest.Docs)
	}
	docsDir := filepath.Join(KnowledgeDir(env.workspaceRoot, "ws1", "proj_docs", "g1"), DocsDirName)
	if data, err := os.ReadFile(filepath.Join(docsDir, "a.md")); err != nil || string(data) != "# A2" {
		t.Fatalf("失败时应保留旧副本：%q, %v", string(data), err)
	}

	// 知识类型切换为 rag 后各窗口清理 docs 投影。
	env.saveProjectKnowledge(t, "proj_docs", state.ProjectKnowledgeConfig{Type: "rag", BaseURL: "http://rag.example.com"})
	if synced, failed := env.syncOnce(t); synced != 2 || failed != 0 {
		t.Fatalf("切换 rag 同步 = (%d, %d)", synced, failed)
	}
	for _, groupID := range []string{"g1", "g2"} {
		docsDir := filepath.Join(KnowledgeDir(env.workspaceRoot, "ws1", "proj_docs", groupID), DocsDirName)
		if _, err := os.Stat(docsDir); !os.IsNotExist(err) {
			t.Fatalf("%s 切换 rag 后 docs 目录应被清理：%v", groupID, err)
		}
	}
}

func gitAvailable(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("未安装 git，跳过 git 同步测试")
	}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=tester@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v 失败：%v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initGitRepo(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	runGitTest(t, dir, "init")
	runGitTest(t, dir, "config", "user.name", "Tester")
	runGitTest(t, dir, "config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "add", "-A")
	runGitTest(t, dir, "commit", "-m", "init")
	return dir
}

func TestCode按群窗口独立克隆更新失败保留与清理(t *testing.T) {
	gitAvailable(t)
	env := newWorkspaceEnv(t)
	repoDir := initGitRepo(t, "v1")
	env.saveProjectKnowledge(t, "proj_code", state.ProjectKnowledgeConfig{RepoURL: repoDir})
	env.mapGroup(t, "proj_code", "ws1", "g1")
	env.mapGroup(t, "proj_code", "ws1", "g2")
	if synced, failed := env.syncOnce(t); synced != 2 || failed != 0 {
		t.Fatalf("首次 clone SyncOnce = (%d, %d)", synced, failed)
	}
	codeDir1 := filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_code", "g1"), CodeDirName)
	codeDir2 := filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_code", "g2"), CodeDirName)
	for _, codeDir := range []string{codeDir1, codeDir2} {
		if data, err := os.ReadFile(filepath.Join(codeDir, "README.md")); err != nil || string(data) != "v1" {
			t.Fatalf("clone 内容不对：%q, %v", string(data), err)
		}
	}
	manifest := readManifest(t, env.workspaceRoot, "ws1", "proj_code", "g1")
	if manifest.Code == nil || manifest.Code.Path != "code" || manifest.Code.Commit == "" || manifest.Code.RepoURL != repoDir {
		t.Fatalf("manifest code 不对：%+v", manifest.Code)
	}
	oldCommit := manifest.Code.Commit
	stateDoc := readSyncState(t, env.workspaceRoot, "ws1", "proj_code", "g1")
	if !stateDoc.Sources[SourceCode].OK || stateDoc.Sources[SourceCode].Commit != oldCommit {
		t.Fatalf("sync state code 不对：%+v", stateDoc.Sources[SourceCode])
	}

	// 源仓库新增提交后每个窗口各自更新；g1 的本地脏修改被强制覆盖并记录冲突状态。
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "new.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "-A")
	runGitTest(t, repoDir, "commit", "-m", "v2")
	if err := os.WriteFile(filepath.Join(codeDir1, "README.md"), []byte("local dirty"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := env.worker.SyncProject(context.Background(), "proj_code"); err != nil {
		t.Fatalf("更新同步失败：%v", err)
	}
	for _, codeDir := range []string{codeDir1, codeDir2} {
		if data, err := os.ReadFile(filepath.Join(codeDir, "README.md")); err != nil || string(data) != "v2" {
			t.Fatalf("更新后内容不对：%q, %v", string(data), err)
		}
		if data, err := os.ReadFile(filepath.Join(codeDir, "new.txt")); err != nil || string(data) != "new" {
			t.Fatalf("新文件未同步：%q, %v", string(data), err)
		}
	}
	stateDoc = readSyncState(t, env.workspaceRoot, "ws1", "proj_code", "g1")
	if !stateDoc.Sources[SourceCode].ConflictOverwritten {
		t.Fatalf("应记录本地修改被覆盖：%+v", stateDoc.Sources[SourceCode])
	}
	goodCommit := stateDoc.Sources[SourceCode].Commit
	if goodCommit == "" || goodCommit == oldCommit {
		t.Fatalf("commit 未更新：before=%q after=%q", oldCommit, goodCommit)
	}

	// 远端不可用（fetch 失败）时各窗口保留上一版工作副本并记错误。
	hiddenRepo := repoDir + "-hidden"
	if err := os.Rename(repoDir, hiddenRepo); err != nil {
		t.Fatal(err)
	}
	if synced, failed := env.syncOnce(t); synced != 0 || failed != 2 {
		t.Fatalf("远端失败扫描 = (%d, %d)，want (0, 2)", synced, failed)
	}
	for _, codeDir := range []string{codeDir1, codeDir2} {
		if data, err := os.ReadFile(filepath.Join(codeDir, "README.md")); err != nil || string(data) != "v2" {
			t.Fatalf("失败后旧副本应保留：%q, %v", string(data), err)
		}
	}
	stateDoc = readSyncState(t, env.workspaceRoot, "ws1", "proj_code", "g1")
	if stateDoc.Sources[SourceCode].OK || stateDoc.Sources[SourceCode].Error == "" {
		t.Fatalf("code 失败状态未记录：%+v", stateDoc.Sources[SourceCode])
	}
	manifest = readManifest(t, env.workspaceRoot, "ws1", "proj_code", "g1")
	if manifest.Code == nil || manifest.Code.Commit != goodCommit {
		t.Fatalf("失败后 manifest 应保留旧 commit：%+v", manifest.Code)
	}

	// repo_url 改成不存在的仓库：重新 clone 失败也要保留旧副本。
	env.saveProjectKnowledge(t, "proj_code", state.ProjectKnowledgeConfig{RepoURL: filepath.Join(t.TempDir(), "missing-repo")})
	if _, failed := env.syncOnce(t); failed != 2 {
		t.Fatalf("新地址 clone 失败应计入 failed")
	}
	if data, err := os.ReadFile(filepath.Join(codeDir1, "README.md")); err != nil || string(data) != "v2" {
		t.Fatalf("clone 失败后旧副本应保留：%q, %v", string(data), err)
	}

	// 清空 repo_url 后删除受管的代码工作副本，窗口保留空 code/ 目录。
	env.saveProjectKnowledge(t, "proj_code", state.ProjectKnowledgeConfig{})
	if synced, failed := env.syncOnce(t); synced != 2 || failed != 0 {
		t.Fatalf("清空 repo_url 同步 = (%d, %d)", synced, failed)
	}
	for _, codeDir := range []string{codeDir1, codeDir2} {
		if isGitRepo(codeDir) {
			t.Fatalf("清空 repo_url 后不应保留旧 git 副本：%s", codeDir)
		}
		if _, err := os.Stat(filepath.Join(codeDir, "README.md")); !os.IsNotExist(err) {
			t.Fatalf("清空 repo_url 后旧文件应被清理：%v", err)
		}
		if info, err := os.Stat(codeDir); err != nil || !info.IsDir() {
			t.Fatalf("窗口应保留空 code/ 目录：%v", err)
		}
	}
	manifest = readManifest(t, env.workspaceRoot, "ws1", "proj_code", "g1")
	if manifest.Code != nil {
		t.Fatalf("清空后 manifest.Code 应为空：%+v", manifest.Code)
	}
}

func TestCode按RepoRef与RepoPath同步(t *testing.T) {
	gitAvailable(t)
	env := newWorkspaceEnv(t)
	repoDir := t.TempDir()
	runGitTest(t, repoDir, "init")
	runGitTest(t, repoDir, "config", "user.name", "Tester")
	runGitTest(t, repoDir, "config", "user.email", "tester@example.com")
	writeRepoFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	removeRepoFile := func(rel string) {
		t.Helper()
		if err := os.Remove(filepath.Join(repoDir, filepath.FromSlash(rel))); err != nil {
			t.Fatal(err)
		}
	}
	writeRepoFile("README.md", "v1-root")
	writeRepoFile("docs/guide.md", "v1-docs")
	writeRepoFile("docs/api/ref.md", "v1-api")
	writeRepoFile("src/main.go", "v1-src")
	runGitTest(t, repoDir, "add", "-A")
	runGitTest(t, repoDir, "commit", "-m", "v1")
	commit1 := runGitTest(t, repoDir, "rev-parse", "HEAD")
	runGitTest(t, repoDir, "tag", "-a", "v1", "-m", "release v1")

	runGitTest(t, repoDir, "checkout", "-b", "feature/v2")
	writeRepoFile("docs/guide.md", "v2-docs")
	removeRepoFile("docs/api/ref.md")
	writeRepoFile("src/main.go", "v2-src")
	writeRepoFile("src/new.go", "v2-new")
	runGitTest(t, repoDir, "add", "-A")
	runGitTest(t, repoDir, "commit", "-m", "v2")
	commit2 := runGitTest(t, repoDir, "rev-parse", "HEAD")

	// 用提交哈希首次克隆并只同步 docs/ 子目录。
	env.saveProjectKnowledge(t, "proj_ref", state.ProjectKnowledgeConfig{
		RepoURL: repoDir, RepoRef: commit1, RepoPath: "docs",
	})
	env.mapGroup(t, "proj_ref", "ws1", "g1")
	if synced, failed := env.syncOnce(t); synced != 1 || failed != 0 {
		t.Fatalf("提交哈希 + 子目录首次同步 = (%d, %d)", synced, failed)
	}
	codeDir := filepath.Join(WindowDir(env.workspaceRoot, "ws1", "proj_ref", "g1"), CodeDirName)
	assertFile := func(rel, want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(codeDir, filepath.FromSlash(rel)))
		if err != nil || string(data) != want {
			t.Fatalf("%s 内容 = %q, %v；want %q", rel, string(data), err, want)
		}
	}
	assertAbsent := func(rel string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(codeDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("%s 不应存在：%v", rel, err)
		}
	}
	assertFile("docs/guide.md", "v1-docs")
	assertFile("docs/api/ref.md", "v1-api")
	assertAbsent("src")
	assertAbsent("README.md")
	manifest := readManifest(t, env.workspaceRoot, "ws1", "proj_ref", "g1")
	if manifest.Code == nil || manifest.Code.Path != "code" || manifest.Code.Commit != commit1 ||
		manifest.Code.RepoRef != commit1 || manifest.Code.RepoPath != "docs" {
		t.Fatalf("manifest code 不对：%+v", manifest.Code)
	}
	stateDoc := readSyncState(t, env.workspaceRoot, "ws1", "proj_ref", "g1")
	if !stateDoc.Sources[SourceCode].OK || stateDoc.Sources[SourceCode].RepoRef != commit1 ||
		stateDoc.Sources[SourceCode].RepoPath != "docs" {
		t.Fatalf("sync state code 不对：%+v", stateDoc.Sources[SourceCode])
	}

	// 切换分支并切换子目录：旧子目录被清理，只保留新子目录。
	env.saveProjectKnowledge(t, "proj_ref", state.ProjectKnowledgeConfig{
		RepoURL: repoDir, RepoRef: "feature/v2", RepoPath: "src",
	})
	if err := env.worker.SyncProject(context.Background(), "proj_ref"); err != nil {
		t.Fatalf("切换分支/子目录同步失败：%v", err)
	}
	assertFile("src/main.go", "v2-src")
	assertFile("src/new.go", "v2-new")
	assertAbsent("docs")
	assertAbsent("README.md")
	manifest = readManifest(t, env.workspaceRoot, "ws1", "proj_ref", "g1")
	if manifest.Code == nil || manifest.Code.Commit != commit2 ||
		manifest.Code.RepoRef != "feature/v2" || manifest.Code.RepoPath != "src" {
		t.Fatalf("切换后 manifest code 不对：%+v", manifest.Code)
	}

	// 切回标签并清空 repo_path：恢复完整工作副本。
	env.saveProjectKnowledge(t, "proj_ref", state.ProjectKnowledgeConfig{
		RepoURL: repoDir, RepoRef: "v1", RepoPath: "",
	})
	if err := env.worker.SyncProject(context.Background(), "proj_ref"); err != nil {
		t.Fatalf("切换标签/清空子目录同步失败：%v", err)
	}
	assertFile("README.md", "v1-root")
	assertFile("docs/guide.md", "v1-docs")
	assertFile("src/main.go", "v1-src")
	assertAbsent("src/new.go")
	manifest = readManifest(t, env.workspaceRoot, "ws1", "proj_ref", "g1")
	if manifest.Code == nil || manifest.Code.Commit != commit1 ||
		manifest.Code.RepoRef != "v1" || manifest.Code.RepoPath != "" {
		t.Fatalf("标签同步后 manifest code 不对：%+v", manifest.Code)
	}

	// repo_path 不存在或不是目录：本次同步失败且保留上一版副本。
	env.saveProjectKnowledge(t, "proj_ref", state.ProjectKnowledgeConfig{
		RepoURL: repoDir, RepoRef: "v1", RepoPath: "missing/dir",
	})
	if err := env.worker.SyncProject(context.Background(), "proj_ref"); err == nil {
		t.Fatalf("不存在的 repo_path 应同步失败")
	}
	assertFile("README.md", "v1-root")
	assertFile("docs/guide.md", "v1-docs")
	stateDoc = readSyncState(t, env.workspaceRoot, "ws1", "proj_ref", "g1")
	if stateDoc.Sources[SourceCode].OK || stateDoc.Sources[SourceCode].Error == "" {
		t.Fatalf("repo_path 失败状态未记录：%+v", stateDoc.Sources[SourceCode])
	}
	env.saveProjectKnowledge(t, "proj_ref", state.ProjectKnowledgeConfig{
		RepoURL: repoDir, RepoRef: "v1", RepoPath: "README.md",
	})
	if err := env.worker.SyncProject(context.Background(), "proj_ref"); err == nil {
		t.Fatalf("指向文件的 repo_path 应同步失败")
	}
	assertFile("README.md", "v1-root")
}

func TestLegacy2D布局目录清理(t *testing.T) {
	env := newWorkspaceEnv(t)
	env.saveProjectKnowledge(t, "proj_keep", state.ProjectKnowledgeConfig{})
	env.mapGroup(t, "proj_keep", "ws1", "g1")

	legacyKnowledge := filepath.Join(env.workspaceRoot, KnowledgeDirName, "proj_old")
	legacyProject := filepath.Join(env.workspaceRoot, ProjectsDirName, "proj_old")
	fallbackGroup := filepath.Join(env.workspaceRoot, "groups", "ws1_unmapped")
	for _, dir := range []string{legacyKnowledge, legacyProject, fallbackGroup} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("legacy"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if synced, failed := env.syncOnce(t); synced != 1 || failed != 0 {
		t.Fatalf("SyncOnce = (%d, %d)，want (1, 0)", synced, failed)
	}
	if _, err := os.Stat(legacyKnowledge); !os.IsNotExist(err) {
		t.Fatalf("旧根 knowledge 目录应被清理：%v", err)
	}
	if _, err := os.Stat(legacyProject); !os.IsNotExist(err) {
		t.Fatalf("旧二维 projects/<project_id> 目录应被清理：%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(fallbackGroup, "marker.txt")); err != nil || string(data) != "legacy" {
		t.Fatalf("groups/ 兜底目录不应被清理：%q, %v", string(data), err)
	}
	assertWindowDirs(t, env.workspaceRoot, "ws1", "proj_keep", "g1")
}

func Test项目删除与解除映射清理窗口归档保留(t *testing.T) {
	env := newWorkspaceEnv(t)
	for _, id := range []string{"proj_keep", "proj_del", "proj_arch", "proj_unmap"} {
		env.saveProjectKnowledge(t, id, state.ProjectKnowledgeConfig{})
	}
	type mapping struct{ project, workspace, group string }
	mappings := []mapping{
		{"proj_keep", "ws1", "g1"},
		{"proj_del", "ws1", "g2"},
		{"proj_arch", "ws1", "g3"},
		{"proj_unmap", "ws1", "g4"},
		{"proj_keep", "ws2", "g5"},
	}
	for _, m := range mappings {
		env.mapGroup(t, m.project, m.workspace, m.group)
	}
	if synced, failed := env.syncOnce(t); synced != len(mappings) || failed != 0 {
		t.Fatalf("首次扫描 = (%d, %d)，want (%d, 0)", synced, failed, len(mappings))
	}
	for _, m := range mappings {
		assertWindowDirs(t, env.workspaceRoot, m.workspace, m.project, m.group)
	}
	archWay := WindowDir(env.workspaceRoot, "ws1", "proj_arch", "g3")
	archBefore := readManifest(t, env.workspaceRoot, "ws1", "proj_arch", "g3")

	if err := env.store.ArchiveProject("proj_arch"); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DeleteProject("proj_del"); err != nil {
		t.Fatal(err)
	}
	if err := env.store.UnmapGroup("ws1", "g4"); err != nil {
		t.Fatal(err)
	}
	if synced, failed := env.syncOnce(t); synced != 2 || failed != 0 {
		t.Fatalf("二次扫描 = (%d, %d)，want (2, 0)", synced, failed)
	}

	if _, err := os.Stat(WindowDir(env.workspaceRoot, "ws1", "proj_del", "g2")); !os.IsNotExist(err) {
		t.Fatalf("已删除项目窗口应被清理：%v", err)
	}
	if _, err := os.Stat(WindowDir(env.workspaceRoot, "ws1", "proj_unmap", "g4")); !os.IsNotExist(err) {
		t.Fatalf("解除映射的群窗口应被清理：%v", err)
	}
	if _, err := os.Stat(archWay); err != nil {
		t.Fatalf("归档项目窗口应保留：%v", err)
	}
	archAfter := readManifest(t, env.workspaceRoot, "ws1", "proj_arch", "g3")
	if archAfter.GeneratedAt != archBefore.GeneratedAt {
		t.Fatalf("归档项目窗口不应被更新：before=%d after=%d", archBefore.GeneratedAt, archAfter.GeneratedAt)
	}
	for _, m := range []mapping{{"proj_keep", "ws1", "g1"}, {"proj_keep", "ws2", "g5"}} {
		assertWindowDirs(t, env.workspaceRoot, m.workspace, m.project, m.group)
	}

	managedPath := filepath.Join(env.workspaceRoot, managedStateFileName)
	data, err := os.ReadFile(managedPath)
	if err != nil {
		t.Fatalf("读取受管窗口状态失败：%v", err)
	}
	var managed managedState
	if err := json.Unmarshal(data, &managed); err != nil {
		t.Fatalf("解析受管窗口状态失败：%v", err)
	}
	want := []string{
		"projects/ws1/proj_arch/g3",
		"projects/ws1/proj_keep/g1",
		"projects/ws2/proj_keep/g5",
	}
	sort.Strings(want)
	if strings.Join(managed.Windows, ",") != strings.Join(want, ",") {
		t.Fatalf("受管窗口列表 = %+v，want %+v", managed.Windows, want)
	}
}

// 群窗口目录段用群短号 g<groups.id>（如 g12），不再用平台长 group_id；
// 旧布局目录会在同步前整体迁移到新目录，保留已有 code/output/knowledge 内容。
func Test窗口目录使用群短号并迁移旧目录(t *testing.T) {
	env := newWorkspaceEnv(t)
	env.saveProjectKnowledge(t, "proj_short", state.ProjectKnowledgeConfig{})
	const longGroupID = "8528FBB0C8E9C1100E4716893CE6A667"
	env.mapGroup(t, "proj_short", "ws1", longGroupID)
	groupSeg := env.groupSeg("ws1", longGroupID)
	if !strings.HasPrefix(groupSeg, "g") || len(groupSeg) >= len(longGroupID) {
		t.Fatalf("群目录分段应为短号 g<id>，实际 %q", groupSeg)
	}

	legacyDir := WindowDir(env.workspaceRoot, "ws1", "proj_short", longGroupID)
	legacyMarker := filepath.Join(legacyDir, KnowledgeDirName, "keep.txt")
	if err := os.MkdirAll(filepath.Dir(legacyMarker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyMarker, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 模拟插件抢在 worker 前把新目录建成了空壳（只有空的 code/output/knowledge）：
	// worker 迁移时应清掉空壳，把旧目录整体改名过来，旧内容不能丢。
	newDir := WindowDir(env.workspaceRoot, "ws1", "proj_short", groupSeg)
	for _, sub := range []string{CodeDirName, OutputDirName, KnowledgeDirName} {
		if err := os.MkdirAll(filepath.Join(newDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// 模拟旧版本 worker 写下的受管窗口列表：旧目录在清理范围内，但必须先被迁移而不是删掉。
	if err := writeJSONAtomic(filepath.Join(env.workspaceRoot, managedStateFileName),
		managedState{Windows: []string{"projects/ws1/proj_short/" + longGroupID}}, 0o644); err != nil {
		t.Fatal(err)
	}

	if synced, failed := env.syncOnce(t); synced != 1 || failed != 0 {
		t.Fatalf("SyncOnce = (%d, %d)，want (1, 0)", synced, failed)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("旧平台 group_id 目录应已迁移：%v", err)
	}
	if data, err := os.ReadFile(filepath.Join(newDir, KnowledgeDirName, "keep.txt")); err != nil || string(data) != "legacy" {
		t.Fatalf("迁移后旧内容应保留：%q, %v", string(data), err)
	}
	assertWindowDirs(t, env.workspaceRoot, "ws1", "proj_short", groupSeg)
	if _, err := os.Stat(filepath.Join(newDir, KnowledgeDirName, ManifestFileName)); err != nil {
		t.Fatalf("新目录应写入 manifest：%v", err)
	}
	managedData, err := os.ReadFile(filepath.Join(env.workspaceRoot, managedStateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var managed managedState
	if err := json.Unmarshal(managedData, &managed); err != nil {
		t.Fatal(err)
	}
	want := "projects/ws1/proj_short/" + groupSeg
	if len(managed.Windows) != 1 || managed.Windows[0] != want {
		t.Fatalf("受管窗口列表 = %+v，want [%s]", managed.Windows, want)
	}
}
