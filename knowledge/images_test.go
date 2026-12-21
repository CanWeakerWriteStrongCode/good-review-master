package knowledge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/internal/testutil"
	"good-review-master/mcpserver"
	"good-review-master/projectworkspace"
	"good-review-master/state"
)

func testKnowledgeServiceWithFilesRoot(t *testing.T, root string) (*Service, *state.Store) {
	t.Helper()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("打开测试数据库：%v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &config.Config{Files: config.FilesConf{StorageRoot: root}}
	return New(st, func() *config.Config { return cfg }), st
}

// 最小 PNG 头，够 http.DetectContentType 识别成 image/png。
var testPNGImage = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x00}

func TestMessageImages附件与ReadImage作用域隔离(t *testing.T) {
	filesRoot := t.TempDir()
	svc, st := testKnowledgeServiceWithFilesRoot(t, filesRoot)
	fx := seedScopeFixture(t, st)
	sc := st.Scope("ws1")
	sc.SaveGroup("g1", "研发群")
	sc.SaveMember("g1", "u1", "张三", "张三")
	msgID := sc.SaveMessage(conversation.Message{MessageID: "m1", GroupID: "g1", UserID: "u1", Content: "看截图", Time: 100})
	if msgID == 0 {
		t.Fatal("消息写入失败")
	}

	sum := sha256.Sum256(testPNGImage)
	shaHex := hex.EncodeToString(sum[:])
	blob := filepath.Join(filesRoot, "objects", shaHex[:2], shaHex)
	if err := os.MkdirAll(filepath.Dir(blob), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blob, testPNGImage, 0o644); err != nil {
		t.Fatal(err)
	}
	img, err := st.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 0,
		SenderID: "u1", SenderName: "张三", TS: 100, FileName: "截图.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkImageDownloadedByID(img.ID, blob, shaHex, int64(len(testPNGImage)), "image/png", 10, 20, "截图.png"); err != nil {
		t.Fatal(err)
	}
	pending, err := st.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 1,
		SenderID: "u1", SenderName: "张三", TS: 100, FileName: "未下载.png",
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	scope := mcpserver.KnowledgeScope{Scope: fx.root1Scope}
	result, err := svc.SearchMessages(ctx, scope, mcpserver.MessageSearchFilter{Query: "截图"})
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if result.Count != 1 || len(result.Messages[0].Attachments) != 2 {
		t.Fatalf("消息图片附件数量不对：%+v", result.Messages)
	}
	downloadedAtt := result.Messages[0].Attachments[0]
	wantPath := projectworkspace.RelativeMaterialPath(projectworkspace.ImagesDirName,
		projectworkspace.MaterialImageFileName(img.ID, "截图.png"))
	if downloadedAtt.ImageID != img.ImageRef() || downloadedAtt.FileName != "截图.png" || downloadedAtt.Path != wantPath {
		t.Fatalf("已下载图片附件不对：%+v", downloadedAtt)
	}
	pendingAtt := result.Messages[0].Attachments[1]
	if pendingAtt.ImageID != pending.ImageRef() || pendingAtt.Path != "" {
		t.Fatalf("未下载图片附件不应带 path：%+v", pendingAtt)
	}

	data, mimeType, err := svc.ReadImage(ctx, scope, img.ImageRef())
	if err != nil {
		t.Fatalf("ReadImage: %v", err)
	}
	if mimeType != "image/png" || !bytes.Equal(data, testPNGImage) {
		t.Fatalf("ReadImage 返回内容不对：mime=%q len=%d", mimeType, len(data))
	}
	// 跨项目 scope 拒绝读取。
	otherScope := mcpserver.KnowledgeScope{Scope: fx.root2Scope}
	if _, _, err := svc.ReadImage(ctx, otherScope, img.ImageRef()); err == nil || !strings.Contains(err.Error(), "不存在或不属于当前会话窗口") {
		t.Fatalf("跨项目 ReadImage 应拒绝：%v", err)
	}
	// 同项目其他群 scope 同样拒绝读取本群图片与消息。
	sameProjectOtherGroup := mcpserver.KnowledgeScope{Scope: fx.root3Scope}
	if _, _, err := svc.ReadImage(ctx, sameProjectOtherGroup, img.ImageRef()); err == nil || !strings.Contains(err.Error(), "不存在或不属于当前会话窗口") {
		t.Fatalf("同项目其他群 ReadImage 应拒绝：%v", err)
	}
	if leaked, err := svc.SearchMessages(ctx, sameProjectOtherGroup, mcpserver.MessageSearchFilter{Query: "截图"}); err != nil || leaked.Count != 0 {
		t.Fatalf("同项目其他群不应搜到本群图片消息：%+v, %v", leaked, err)
	}
	// 未下载、非法短号拒绝。
	if _, _, err := svc.ReadImage(ctx, scope, pending.ImageRef()); err == nil || !strings.Contains(err.Error(), "尚未下载") {
		t.Fatalf("未下载图片应拒绝：%v", err)
	}
	for _, bad := range []string{"", "x1", "i999999"} {
		if _, _, err := svc.ReadImage(ctx, scope, bad); err == nil {
			t.Fatalf("image_id=%q 应拒绝", bad)
		}
	}
	// local_path 越出 files.root 拒绝。
	escapePath := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(escapePath, testPNGImage, 0o644); err != nil {
		t.Fatal(err)
	}
	escape, err := st.UpsertMessageImage(state.MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 2, FileName: "escape.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkImageDownloadedByID(escape.ID, escapePath, shaHex, int64(len(testPNGImage)), "image/png", 0, 0, "escape.png"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ReadImage(ctx, scope, escape.ImageRef()); err == nil || !strings.Contains(err.Error(), "越出") {
		t.Fatalf("越出 files.root 的图片应拒绝：%v", err)
	}
}
