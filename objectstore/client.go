// Package objectstore 提供只读的 S3 兼容对象存储客户端（阿里云 OSS S3 端点、MinIO 等）。
//
// 仅实现 ListObjectsV2 与 GetObject，使用 AWS Signature Version 4 签名，全部请求通过
// Authorization 头与 x-amz-* 头鉴权，SecretAccessKey 只参与 HMAC 计算，不出现在 URL、
// 请求头值或错误信息里。GET 请求负载为空，天然规避 OSS 不支持的 aws-chunked 编码。
package objectstore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	serviceName        = "s3"
	defaultRegion      = "us-east-1"
	maxListPageSize    = 1000
	maxErrorBodyBytes  = 8192
	defaultListTimeout = 30 * time.Second
	defaultGetTimeout  = 60 * time.Second
)

// Config S3 兼容客户端配置（凭据须为已解密后的明文）。
type Config struct {
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	SecurityToken   string // 可选 STS 临时凭证 Token
	PathStyle       bool   // true=/<bucket>/<key>；false=<bucket>.<host>/<key>
}

// Client S3 兼容只读客户端。
type Client struct {
	cfg        Config
	baseURL    *url.URL
	httpClient *http.Client
	now        func() time.Time
}

// ObjectInfo 一个非目录标记的对象条目。
type ObjectInfo struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
}

// New 创建客户端；region 为空默认 us-east-1，调用方（如 state 层）负责按 provider 填默认 region。
func New(cfg Config) (*Client, error) {
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	if cfg.Region = strings.TrimSpace(cfg.Region); cfg.Region == "" {
		cfg.Region = defaultRegion
	}
	if cfg.Bucket == "" {
		return nil, errors.New("对象存储 bucket 不能为空")
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("对象存储 endpoint 必须是合法的 http(s) URL（且不能内嵌账号密码）")
	}
	return &Client{
		cfg:     cfg,
		baseURL: u,
		httpClient: &http.Client{
			// 具体超时由每次请求的 context 控制，避免大文件下载被固定总超时切断。
			Transport: http.DefaultTransport,
		},
		now: time.Now,
	}, nil
}

// ListObjects 递归列出 prefix 下的对象（不含以 / 结尾的目录占位对象），最多 maxItems 条（<=0 默认 2000）。
func (c *Client) ListObjects(ctx context.Context, prefix string, maxItems int) ([]ObjectInfo, error) {
	if maxItems <= 0 {
		maxItems = 2000
	}
	out := make([]ObjectInfo, 0, min(maxItems, maxListPageSize))
	token := ""
	for len(out) < maxItems {
		pageSize := min(maxListPageSize, maxItems-len(out))
		params := []kv{
			{k: "list-type", v: "2"},
			{k: "max-keys", v: strconv.Itoa(pageSize)},
		}
		if prefix != "" {
			params = append(params, kv{k: "prefix", v: prefix})
		}
		if token != "" {
			params = append(params, kv{k: "continuation-token", v: token})
		}
		resp, err := c.do(ctx, http.MethodGet, "", params, defaultListTimeout)
		if err != nil {
			return nil, err
		}
		body, err := readAllLimited(resp.Body, 8<<20)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("读取对象存储列表响应失败：%w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, c.apiError(resp.StatusCode, body)
		}
		var result listBucketResult
		if err := xml.Unmarshal(body, &result); err != nil {
			return nil, fmt.Errorf("解析对象存储列表响应失败：%w", err)
		}
		for _, item := range result.Contents {
			if strings.HasSuffix(item.Key, "/") || item.Key == "" {
				continue // 目录占位对象不投影
			}
			etag := strings.Trim(item.ETag, `"`)
			out = append(out, ObjectInfo{
				Key:          item.Key,
				Size:         item.Size,
				ETag:         etag,
				LastModified: parseS3Time(item.LastModified),
			})
			if len(out) >= maxItems {
				return out, nil
			}
		}
		if !result.IsTruncated || strings.TrimSpace(result.NextContinuationToken) == "" || result.NextContinuationToken == token {
			break
		}
		token = result.NextContinuationToken
	}
	return out, nil
}

type kv struct{ k, v string }

type listBucketResult struct {
	Contents []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		ETag         string `xml:"ETag"`
		LastModified string `xml:"LastModified"`
	} `xml:"Contents"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

type s3ErrorXML struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

// GetObject 下载对象到内存，超过 maxBytes 立即报错不继续读。
func (c *Client) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("对象 key 不能为空")
	}
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}
	resp, err := c.do(ctx, http.MethodGet, key, nil, defaultGetTimeout)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := readAllLimited(resp.Body, maxErrorBodyBytes)
		return nil, c.apiError(resp.StatusCode, body)
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("对象大小超过上限 %d MB", maxBytes>>20)
	}
	data, err := readAllLimited(resp.Body, maxBytes+1)
	if err != nil {
		return nil, fmt.Errorf("读取对象内容失败：%w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("对象大小超过上限 %d MB", maxBytes>>20)
	}
	return data, nil
}

func (c *Client) do(ctx context.Context, method, key string, params []kv, timeout time.Duration) (*http.Response, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)

	u := *c.baseURL
	// baseURL 自身路径前缀（反向代理子路径场景）+ bucket/key。
	basePrefix := strings.Trim(u.Path, "/")
	rawSegments := make([]string, 0)
	decSegments := make([]string, 0)
	if basePrefix != "" {
		for _, seg := range strings.Split(basePrefix, "/") {
			rawSegments = append(rawSegments, awsEscape(seg))
			decSegments = append(decSegments, seg)
		}
	}
	host := u.Host
	if c.cfg.PathStyle {
		rawSegments = append(rawSegments, awsEscape(c.cfg.Bucket))
		decSegments = append(decSegments, c.cfg.Bucket)
	} else {
		host = virtualHost(host, c.cfg.Bucket)
	}
	if key != "" {
		for _, seg := range strings.Split(key, "/") {
			rawSegments = append(rawSegments, awsEscape(seg))
			decSegments = append(decSegments, seg)
		}
	}
	u.Host = host
	u.Path = "/" + strings.Join(decSegments, "/")
	u.RawPath = "/" + strings.Join(rawSegments, "/")
	u.RawQuery = buildCanonicalQuery(params)
	u.ForceQuery = false

	req, err := http.NewRequestWithContext(reqCtx, method, u.String(), nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("User-Agent", "good-review-objectstore/1.0")
	c.sign(req, emptyPayloadHash(), c.now().UTC())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		cancel()
		if reqCtx.Err() != nil {
			return nil, errors.New("对象存储请求超时或已取消")
		}
		return nil, fmt.Errorf("连接对象存储失败：%s", scrubError(err.Error(), c.cfg.SecretAccessKey))
	}
	// 不能在返回前调用 cancel()，否则 resp.Body 读取会被取消；在 Close 时释放定时器。
	resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// buildCanonicalQuery 返回按 SigV4 规则排序并编码的查询串，同时直接赋给 URL.RawQuery。
func buildCanonicalQuery(params []kv) string {
	type pair struct{ ek, ev string }
	pairs := make([]pair, 0, len(params))
	for _, p := range params {
		pairs = append(pairs, pair{ek: awsEscape(p.k), ev: awsEscape(p.v)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].ek == pairs[j].ek {
			return pairs[i].ev < pairs[j].ev
		}
		return pairs[i].ek < pairs[j].ek
	})
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, p.ek+"="+p.ev)
	}
	return strings.Join(parts, "&")
}

// sign 按 AWS Signature V4 对请求签名。
func (c *Client) sign(req *http.Request, payloadHash string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)
	if c.cfg.SecurityToken != "" {
		req.Header.Set("x-amz-security-token", c.cfg.SecurityToken)
	}
	host := req.URL.Host
	headerKeys := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if c.cfg.SecurityToken != "" {
		headerKeys = append(headerKeys, "x-amz-security-token")
	}
	sort.Strings(headerKeys)
	var canonHeaders strings.Builder
	for _, k := range headerKeys {
		v := ""
		if k == "host" {
			v = host
		} else {
			v = strings.TrimSpace(req.Header.Get(k))
		}
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(v)
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(headerKeys, ";")

	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		req.URL.RawQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := dateStamp + "/" + c.cfg.Region + "/" + serviceName + "/aws4_request"
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hexSHA256([]byte(canonicalRequest)),
	}, "\n")

	signingKey := hmacSHA256(
		hmacSHA256(
			hmacSHA256(
				hmacSHA256([]byte("AWS4"+c.cfg.SecretAccessKey), []byte(dateStamp)),
				[]byte(c.cfg.Region),
			),
			[]byte(serviceName),
		),
		[]byte("aws4_request"),
	)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.cfg.AccessKeyID+"/"+scope+
		", SignedHeaders="+signedHeaders+", Signature="+signature)
}

func (c *Client) apiError(status int, body []byte) error {
	var parsed s3ErrorXML
	_ = xml.Unmarshal(body, &parsed)
	msg := strings.TrimSpace(parsed.Message)
	if len(msg) > 300 {
		msg = msg[:300]
	}
	msg = scrubError(msg, c.cfg.SecretAccessKey)
	if parsed.Code != "" && msg != "" {
		return fmt.Errorf("对象存储返回错误（HTTP %d %s）：%s", status, parsed.Code, msg)
	}
	if parsed.Code != "" {
		return fmt.Errorf("对象存储返回错误（HTTP %d %s）", status, parsed.Code)
	}
	return fmt.Errorf("对象存储返回错误（HTTP %d）", status)
}

func virtualHost(hostport, bucket string) string {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return net.JoinHostPort(bucket+"."+h, p)
	}
	return bucket + "." + hostport
}

func awsEscape(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

func hmacSHA256(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

func hexSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func emptyPayloadHash() string {
	return hexSHA256(nil)
}

func parseS3Time(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

func scrubError(msg, secret string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "***")
	}
	return msg
}

func readAllLimited(r io.Reader, limit int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, limit))
}
