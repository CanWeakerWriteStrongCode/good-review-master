package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	"good-review-master/mcpserver"
	"good-review-master/secretbox"
	"good-review-master/state"
)

func Test对象存储云文档ListSearchRead与Scope隔离(t *testing.T) {
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fx := seedScopeFixture(t, st)

	objects := map[string]string{
		"team-docs/guide/intro.md": "# 接入指南\n\n本产品采用 OAuth 鉴权与令牌轮换。",
		"team-docs/guide/api.txt":  "接口限流规则：每秒 100 次请求。",
		"team-docs/data.pdf":       "binary-pdf",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if strings.TrimRight(r.URL.Path, "/") == "/docs-bucket" {
			w.Header().Set("Content-Type", "application/xml")
			var sb strings.Builder
			sb.WriteString(`<ListBucketResult><IsTruncated>false</IsTruncated>`)
			for k, v := range objects {
				if !strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
					continue
				}
				sb.WriteString(fmt.Sprintf(`<Contents><Key>%s</Key><Size>%d</Size><ETag>"e"</ETag></Contents>`, k, len(v)))
			}
			sb.WriteString(`</ListBucketResult>`)
			_, _ = w.Write([]byte(sb.String()))
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/docs-bucket/")
		v, ok := objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("ETag", `"e"`)
		w.Header().Set("Last-Modified", "Tue, 01 Dec 2026 01:02:03 GMT")
		_, _ = w.Write([]byte(v))
	}))
	defer srv.Close()

	encCfg, err := state.EncryptProjectKnowledgeSecrets(state.ProjectKnowledgeConfig{
		Type: state.KnowledgeTypeObjectStorage,
		Storage: &state.ProjectObjectStorage{
			Provider: state.StorageProviderMinIO, Endpoint: srv.URL, Bucket: "docs-bucket", Prefix: "team-docs",
			AccessKeyID: "doc-ak", SecretAccessKey: "doc-secret-sk", PathStyle: "path",
		},
	}, secretbox.DeriveKey("doc-service-test-key"))
	if err != nil {
		t.Fatal(err)
	}
	p1, ok, err := st.GetProject("p1")
	if err != nil || !ok {
		t.Fatal("读取 p1 失败")
	}
	raw, _ := json.Marshal(encCfg)
	p1.Knowledge = string(raw)
	if _, err := st.SaveProject(p1); err != nil {
		t.Fatal(err)
	}

	svc := New(st, func() *config.Config { return &config.Config{CredentialKey: "doc-service-test-key"} })
	scope := mcpserver.KnowledgeScope{Scope: fx.root1Scope}

	docs, err := svc.ListDocs(context.Background(), scope, "", 50)
	if err != nil || len(docs) != 3 {
		t.Fatalf("ListDocs = %+v, %v", docs, err)
	}
	subDocs, err := svc.ListDocs(context.Background(), scope, "guide/", 50)
	if err != nil || len(subDocs) != 2 {
		t.Fatalf("ListDocs 子前缀 = %+v, %v", subDocs, err)
	}

	// 正文检索（关键词只出现在 intro.md 正文，不在文件名里）
	found, err := svc.SearchDocs(context.Background(), scope, "令牌轮换", 10)
	if err != nil || len(found) != 1 || found[0].Path != "guide/intro.md" || !strings.Contains(found[0].Snippet, "令牌轮换") {
		t.Fatalf("SearchDocs 正文命中异常：%+v %v", found, err)
	}
	nameHit, err := svc.SearchDocs(context.Background(), scope, "api.txt", 10)
	if err != nil || len(nameHit) != 1 || nameHit[0].Path != "guide/api.txt" {
		t.Fatalf("SearchDocs 文件名命中异常：%+v %v", nameHit, err)
	}

	got, err := svc.ReadDoc(context.Background(), scope, "guide/intro.md", 15)
	if err != nil || !got.Truncated || len([]rune(got.Content)) != 15 {
		t.Fatalf("ReadDoc 截断不符合预期：%+v %v", got, err)
	}
	// 路径穿越拒绝
	if _, err := svc.ReadDoc(context.Background(), scope, "../secret.txt", 0); err == nil {
		t.Fatal("路径穿越 .. 应被拒绝")
	}
	// 二进制文件明确提示不支持正文直读
	if _, err := svc.ReadDoc(context.Background(), scope, "data.pdf", 0); err == nil || !strings.Contains(err.Error(), "二进制") {
		t.Fatalf("二进制文档应返回明确错误：%v", err)
	}
	// 未配置对象存储的项目（p2）无法读取，scope 隔离生效
	if _, err := svc.ListDocs(context.Background(), mcpserver.KnowledgeScope{Scope: fx.task2Scope}, "", 50); err == nil ||
		!strings.Contains(err.Error(), "未配置云对象存储") {
		t.Fatalf("未配置对象存储的项目应报错：%v", err)
	}
}
