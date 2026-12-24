package objectstore

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// verifySigV4 在服务端侧按收到的原始请求独立重算 SigV4，模拟 MinIO/OSS 验签。
func verifySigV4(t *testing.T, r *http.Request, ak, sk string) error {
	t.Helper()
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return fmt.Errorf("缺少 AWS4 签名头：%q", auth)
	}
	var cred, signedHeaders, gotSig string
	for _, part := range strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ",") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "Credential="):
			cred = strings.TrimPrefix(part, "Credential=")
		case strings.HasPrefix(part, "SignedHeaders="):
			signedHeaders = strings.TrimPrefix(part, "SignedHeaders=")
		case strings.HasPrefix(part, "Signature="):
			gotSig = strings.TrimPrefix(part, "Signature=")
		}
	}
	credParts := strings.Split(cred, "/")
	if len(credParts) != 5 || credParts[0] != ak || credParts[4] != "aws4_request" {
		return fmt.Errorf("Credential 不匹配：%q", cred)
	}
	scope := strings.Join(credParts[1:], "/")
	amzDate := r.Header.Get("x-amz-date")
	if amzDate[:8] != credParts[1] {
		return fmt.Errorf("x-amz-date 与 scope 日期不一致")
	}
	uri := r.URL.EscapedPath()
	if uri == "" {
		uri = "/"
	}
	var canonHdr strings.Builder
	for _, h := range strings.Split(signedHeaders, ";") {
		v := r.Header.Get(h)
		if h == "host" {
			v = r.Host
		}
		canonHdr.WriteString(h + ":" + strings.TrimSpace(v) + "\n")
	}
	payloadHash := r.Header.Get("x-amz-content-sha256")
	canonReq := strings.Join([]string{
		r.Method, uri, r.URL.RawQuery, canonHdr.String(), signedHeaders, payloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256", amzDate, scope, hexSHA256([]byte(canonReq)),
	}, "\n")
	day := hmacSHA256([]byte("AWS4"+sk), []byte(credParts[1]))
	reg := hmacSHA256(day, []byte(credParts[2]))
	svc := hmacSHA256(reg, []byte(credParts[3]))
	signingKey := hmacSHA256(svc, []byte("aws4_request"))
	wantSig := fmt.Sprintf("%x", hmacSHA256(signingKey, []byte(stringToSign)))
	if wantSig != gotSig {
		return fmt.Errorf("签名不匹配：got %s want %s\nCanonicalRequest:\n%s", gotSig, wantSig, canonReq)
	}
	return nil
}

func TestS3SigV4ListPaginationAndGet(t *testing.T) {
	const ak = "minioadmin-ak"
	const sk = "minio-secret-key-123"
	var gotPaths []string
	var gotQueries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := verifySigV4(t, r, ak, sk); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if r.Header.Get("x-amz-security-token") != "sts-token-xyz" {
			http.Error(w, "missing security token", http.StatusForbidden)
			return
		}
		gotPaths = append(gotPaths, r.URL.EscapedPath())
		gotQueries = append(gotQueries, r.URL.Query())
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// ListObjectsV2: /mybucket
		if r.URL.Path == "/mybucket" {
			prefix := r.URL.Query().Get("prefix")
			if prefix != "团队/docs/" {
				http.Error(w, "bad prefix "+prefix, http.StatusBadRequest)
				return
			}
			if r.URL.Query().Get("continuation-token") == "page2" {
				io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>团队/docs/b.txt</Key><Size>4</Size><ETag>"etag-b"</ETag><LastModified>2026-12-01T02:03:04Z</LastModified></Contents></ListBucketResult>`)
				return
			}
			io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>page2</NextContinuationToken><Contents><Key>团队/docs/</Key><Size>0</Size></Contents><Contents><Key>团队/docs/a 中.md</Key><Size>3</Size><ETag>&quot;etag-a&quot;</ETag><LastModified>2026-12-01T01:02:03.123Z</LastModified></Contents></ListBucketResult>`)
			return
		}
		if r.URL.Path == "/mybucket/团队/docs/a 中.md" {
			io.WriteString(w, "# 正文内容")
			return
		}
		// 返回 S3 XML 错误，Message 里故意带 SK 以测试脱敏
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>denied for `+sk+`</Message></Error>`)
	}))
	defer srv.Close()

	c, err := New(Config{
		Endpoint:        srv.URL,
		Region:          "us-east-1",
		Bucket:          "mybucket",
		AccessKeyID:     ak,
		SecretAccessKey: sk,
		SecurityToken:   "sts-token-xyz",
		PathStyle:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return fixed }

	items, err := c.ListObjects(context.Background(), "团队/docs/", 10)
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	if len(items) != 2 || items[0].Key != "团队/docs/a 中.md" || items[0].ETag != "etag-a" || items[1].Key != "团队/docs/b.txt" {
		t.Fatalf("分页/目录占位/ETag 解析不符合预期：%+v", items)
	}
	if items[0].LastModified.IsZero() {
		t.Fatalf("LastModified 未解析：%+v", items[0])
	}
	data, err := c.GetObject(context.Background(), "团队/docs/a 中.md", 1024)
	if err != nil || string(data) != "# 正文内容" {
		t.Fatalf("GetObject: %q %v", data, err)
	}
	if _, err := c.GetObject(context.Background(), "团队/docs/a 中.md", 2); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("超过 maxBytes 应报错：%v", err)
	}
	if _, err := c.GetObject(context.Background(), "团队/docs/secret.md", 1024); err == nil ||
		!strings.Contains(err.Error(), "AccessDenied") || strings.Contains(err.Error(), sk) {
		t.Fatalf("S3 错误未脱敏：%v", err)
	}
	// 确认中文对象路径确实以转义形式发送，但服务端 Path 解码正确
	joinedPaths := strings.Join(gotPaths, ",")
	if !strings.Contains(joinedPaths, "%E5%9B%A2%E9%98%9F") {
		t.Fatalf("请求路径未正确转义中文：%v", joinedPaths)
	}
	if gotQueries[0].Get("list-type") != "2" {
		t.Fatalf("缺少 list-type=2：%v", gotQueries)
	}
}

func TestS3VirtualHostStyle(t *testing.T) {
	c, err := New(Config{
		Endpoint:        "https://s3.oss-cn-hangzhou.aliyuncs.com",
		Region:          "cn-hangzhou",
		Bucket:          "docs-bucket",
		AccessKeyID:     "LTAIxxx",
		SecretAccessKey: "sk-xxx",
		PathStyle:       false,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://docs-bucket.s3.oss-cn-hangzhou.aliyuncs.com/docs/a.md?list-type=2", nil)
	c.sign(req, emptyPayloadHash(), time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC))
	if err := verifySigV4(t, req, "LTAIxxx", "sk-xxx"); err != nil {
		t.Fatalf("virtual host 签名自检失败：%v", err)
	}
	if virtualHost("example.com:9000", "b") != "b.example.com:9000" {
		t.Fatal("带端口的 virtualHost 拼接错误")
	}
}
