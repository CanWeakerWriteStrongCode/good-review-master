package state

import "testing"

func TestMessageImagesUpsertDownloadAndProjectScope(t *testing.T) {
	st, _ := openTemp(t)
	if err := st.Scope("ws1").SaveProfile(WorkspaceProfile{
		Platform: "qq", AccountKind: "official_bot", Account: "a",
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Project{{ProjectID: "p1", Name: "p1"}, {ProjectID: "p2", Name: "p2"}} {
		if _, err := st.SaveProject(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.MapGroup("p1", "ws1", "g1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("p1", "ws1", "g2", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MapGroup("p2", "ws1", "g3", nil); err != nil {
		t.Fatal(err)
	}

	row, err := st.UpsertMessageImage(MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 0,
		SenderID: "u1", SenderName: "张三", TS: 100, URL: "https://example.com/a.png",
		FileName: "截图.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.ID <= 0 || row.ImageRef() != "i1" || row.Status != ImageStatusPending {
		t.Fatalf("新图片记录不对：%+v", row)
	}
	if err := st.MarkImageDownloadedByID(row.ID, "/blobs/a", "sha-a", 12, "image/png", 640, 480, "截图.png"); err != nil {
		t.Fatal(err)
	}
	// 重复入站只更新元数据，不把已下载终态覆盖回 pending。
	again, err := st.UpsertMessageImage(MessageImage{
		WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1", AssetIndex: 0,
		SenderID: "u1", SenderName: "张三", TS: 100, URL: "https://example.com/a2.png",
		FileName: "截图2.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != row.ID || again.Status != ImageStatusDownloaded || again.LocalPath != "/blobs/a" ||
		again.SHA256 != "sha-a" || again.Width != 640 || again.Height != 480 || again.URL != "https://example.com/a2.png" {
		t.Fatalf("重复入站覆盖了下载结果：%+v", again)
	}
	if got, ok, err := st.FindDownloadedImageByContent(12, "sha-a"); err != nil || !ok || got.ID != row.ID {
		t.Fatalf("按内容指纹查图片失败：%+v, %v, %v", got, ok, err)
	}

	// 同项目其他群、其他项目都不可见，但本群窗口可按短号读到。
	if got, ok, err := st.ProjectImageByRef("p1", "ws1", "g1", row.ImageRef()); err != nil || !ok || got.ID != row.ID {
		t.Fatalf("p1/ws1/g1 应能读到本窗口图片：%+v, %v, %v", got, ok, err)
	}
	if _, ok, err := st.ProjectImageByRef("p1", "ws1", "g2", row.ImageRef()); err != nil || ok {
		t.Fatalf("同项目其他群不应读到 g1 图片：ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.ProjectImageByRef("p2", "ws1", "g3", row.ImageRef()); err != nil || ok {
		t.Fatalf("p2/ws1/g3 不应读到 p1/ws1/g1 的图片：ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.ProjectImageByRef("p1", "ws1", "g1", "i999999"); err != nil || ok {
		t.Fatalf("不存在的图片不应返回：ok=%v err=%v", ok, err)
	}

	keys := []MessageKey{{WorkspaceID: "ws1", GroupID: "g1", MessageID: "m1"}}
	byKey, err := st.ProjectMessageImages("p1", "ws1", "g1", keys)
	if err != nil || len(byKey[keys[0]]) != 1 {
		t.Fatalf("ProjectMessageImages = %+v, %v", byKey, err)
	}
	if other, err := st.ProjectMessageImages("p1", "ws1", "g2", keys); err != nil || len(other) != 0 {
		t.Fatalf("同项目其他群的 ProjectMessageImages 应为空：%+v, %v", other, err)
	}
	if other, err := st.ProjectMessageImages("p2", "ws1", "g3", keys); err != nil || len(other) != 0 {
		t.Fatalf("p2 ProjectMessageImages 应为空：%+v, %v", other, err)
	}

	downloaded, err := st.ListDownloadedProjectImages("p1", "ws1", "g1")
	if err != nil || len(downloaded) != 1 || downloaded[0].ID != row.ID {
		t.Fatalf("ListDownloadedProjectImages = %+v, %v", downloaded, err)
	}
	if other, err := st.ListDownloadedProjectImages("p1", "ws1", "g2"); err != nil || len(other) != 0 {
		t.Fatalf("同项目其他群 ListDownloadedProjectImages 应为空：%+v, %v", other, err)
	}
	if other, err := st.ListDownloadedProjectImages("p2", "ws1", "g3"); err != nil || len(other) != 0 {
		t.Fatalf("p2 ListDownloadedProjectImages 应为空：%+v, %v", other, err)
	}
}
