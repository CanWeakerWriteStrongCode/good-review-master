package objectstore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func hmacSHA256Sum(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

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
		"AWS4-HMAC-SHA256", amzDate, scope, sha256Hex([]byte(canonReq)),
	}, "\n")
	day := hmacSHA256Sum([]byte("AWS4"+sk), []byte(credParts[1]))
	reg := hmacSHA256Sum(day, []byte(credParts[2]))
	svc := hmacSHA256Sum(reg, []byte(credParts[3]))
	signingKey := hmacSHA256Sum(svc, []byte("aws4_request"))
	wantSig := fmt.Sprintf("%x", hmacSHA256Sum(signingKey, []byte(stringToSign)))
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
		if strings.TrimRight(r.URL.Path, "/") == "/mybucket" {
			prefix := r.URL.Query().Get("prefix")
			if prefix != "团队/docs/" {
				http.Error(w, "bad prefix "+prefix, http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			if r.URL.Query().Get("continuation-token") == "page2" {
				_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>团队/docs/b.txt</Key><Size>4</Size><ETag>"etag-b"</ETag><LastModified>2026-12-01T02:03:04Z</LastModified></Contents></ListBucketResult>`)
				return
			}
			_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>page2</NextContinuationToken><Contents><Key>团队/docs/</Key><Size>0</Size></Contents><Contents><Key>团队/docs/a 中.md</Key><Size>3</Size><ETag>&quot;etag-a&quot;</ETag><LastModified>2026-12-01T01:02:03.123Z</LastModified></Contents></ListBucketResult>`)
			return
		}
		if r.URL.Path == "/mybucket/团队/docs/a 中.md" {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("ETag", `"etag-a"`)
			w.Header().Set("Last-Modified", "Tue, 01 Dec 2026 01:02:03 GMT")
			_, _ = io.WriteString(w, "# 正文内容")
			return
		}
		// 返回 S3 XML 错误，Message 里故意带 SK 以测试脱敏
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>denied for `+sk+`</Message></Error>`)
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

	items, err := c.ListObjects(context.Background(), "团队/docs/", 10)
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	if len(items) != 2 || items[0].Key != "团队/docs/a 中.md" || items[0].ETag != "etag-a" || items[1].Key != "团队/docs/b.txt" {
		t.Fatalf("分页/目录占位/ETag 解析不符合预期：%+v", items)
	}
	if items[0].LastModified.IsZero() {
		t.Fatalf("LastModified 未解析：%+v", items)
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
	joinedPaths := strings.Join(gotPaths, ",")
	if !strings.Contains(joinedPaths, "%E5%9B%A2%E9%98%9F") {
		t.Fatalf("请求路径未正确转义中文：%v", joinedPaths)
	}
	if gotQueries[0].Get("list-type") != "2" {
		t.Fatalf("缺少 list-type=2：%v", gotQueries)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3VirtualHostStyle(t *testing.T) {
	const ak, sk = "LTAIxxx", "sk-xxx"
	var seenHost, seenPath string
	transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		seenHost, seenPath = r.Host, r.URL.Path
		if err := verifySigV4(t, r, ak, sk); err != nil {
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"Content-Type": []string{"application/xml"}}, Body: io.NopCloser(strings.NewReader("<Error><Code>AccessDenied</Code><Message>" + err.Error() + "</Message></Error>")), Request: r}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/xml"}}, Body: io.NopCloser(strings.NewReader(`<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>docs/a.md</Key><Size>3</Size></Contents></ListBucketResult>`)), Request: r}, nil
	})

	c, err := New(Config{
		Endpoint:        "https://s3.oss-cn-hangzhou.aliyuncs.com",
		Region:          "cn-hangzhou",
		Bucket:          "docs-bucket",
		AccessKeyID:     ak,
		SecretAccessKey: sk,
		PathStyle:       false,
		Transport:       transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	items, err := c.ListObjects(context.Background(), "docs/", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("virtual host ListObjects 失败: %v items=%v", err, items)
	}
	if seenHost != "docs-bucket.s3.oss-cn-hangzhou.aliyuncs.com" || seenPath != "/" {
		t.Fatalf("virtual host 路径错误: host=%s path=%s", seenHost, seenPath)
	}
}

func TestEndpointBasePathPrefix(t *testing.T) {
	const ak, sk = "ak", "sk"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 模拟反向代理剥离 /s3 前缀后转发给 S3：验签的 URI 应为代理后路径。
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/s3")
		r2.URL.RawPath = ""
		if err := verifySigV4(t, r2, ak, sk); err != nil {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<Error><Code>SignatureDoesNotMatch</Code><Message>`+err.Error()+`</Message></Error>`)
			return
		}
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL + "/s3", Bucket: "mybucket", AccessKeyID: ak, SecretAccessKey: sk, PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListObjects(context.Background(), "", 10); err != nil {
		t.Fatalf("带路径前缀 endpoint 列表失败: %v", err)
	}
}
