// Package objectstore 提供只读的 S3 兼容对象存储客户端（阿里云 OSS S3 端点、MinIO 等）。
//
// 底层使用 minio-go/v7（AWS Signature V4 签名、连接重试、ListObjectsV2 分页等由上游维护），
// 对外保持 ListObjects / GetObject 接口与错误脱敏语义不变：
// SecretAccessKey 只参与签名计算，绝不出现在 URL、请求头值或错误信息里。
package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const (
	defaultRegion      = "us-east-1"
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
	SecurityToken   string            // 可选 STS 临时凭证 Token
	PathStyle       bool              // true=/<bucket>/<key>；false=<bucket>.<host>/<key>
	Transport       http.RoundTripper // 可选自定义底层传输（默认 http.DefaultTransport）
}

// Client S3 兼容只读客户端（内部为 minio-go/v7）。
type Client struct {
	cfg Config
	mc  *minio.Client
}

// ObjectInfo 一个非目录标记的对象条目。
type ObjectInfo struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
}

// New 创建客户端；region 为空默认 us-east-1。
func New(cfg Config) (*Client, error) {
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	if cfg.Region = strings.TrimSpace(cfg.Region); cfg.Region == "" {
		cfg.Region = defaultRegion
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("对象存储 bucket 不能为空")
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("对象存储 endpoint 必须是合法的 http(s) URL（且不能内嵌账号密码）")
	}
	secure := u.Scheme == "https"
	lookup := minio.BucketLookupDNS
	if cfg.PathStyle {
		lookup = minio.BucketLookupPath
	}

	basePrefix := strings.Trim(u.Path, "/")
	var transport http.RoundTripper = cfg.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	if basePrefix != "" {
		transport = prefixTransport{basePath: "/" + basePrefix, next: transport}
	}
	mc, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, cfg.SecurityToken),
		Secure:       secure,
		Region:       cfg.Region,
		BucketLookup: lookup,
		Transport:    transport,
		MaxRetries:   2, // 只读接口适度重试即可，避免故障时等待过久
	})
	if err != nil {
		return nil, fmt.Errorf("初始化对象存储客户端失败：%w", err)
	}
	return &Client{cfg: cfg, mc: mc}, nil
}

// prefixTransport 支持 endpoint 带子路径前缀（如反代 /s3 前缀）。
type prefixTransport struct {
	basePath string
	next     http.RoundTripper
}

func (t prefixTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	p := strings.TrimPrefix(clone.URL.Path, "/")
	rawEscaped := strings.TrimPrefix(clone.URL.EscapedPath(), "/")
	clone.URL.Path = t.basePath + "/" + p
	clone.URL.RawPath = t.basePath + "/" + rawEscaped
	return t.next.RoundTrip(clone)
}

// ListObjects 递归列出 prefix 下的对象（不含以 / 结尾的目录占位对象），最多 maxItems 条（<=0 默认 2000）。
func (c *Client) ListObjects(ctx context.Context, prefix string, maxItems int) ([]ObjectInfo, error) {
	if maxItems <= 0 {
		maxItems = 2000
	}
	ctx, cancel := context.WithTimeout(ctx, defaultListTimeout)
	defer cancel()

	out := make([]ObjectInfo, 0, min(maxItems, 1000))
	ch := c.mc.ListObjects(ctx, c.cfg.Bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true, // 不使用 delimiter='/'，目录占位对象由我们自行过滤
		MaxKeys:   1000, // SDK 自动处理 continuation-token 分页
	})
	for item := range ch {
		if item.Err != nil {
			return nil, c.mapError(item.Err)
		}
		if strings.HasSuffix(item.Key, "/") || item.Key == "" {
			continue
		}
		out = append(out, ObjectInfo{
			Key:          item.Key,
			Size:         item.Size,
			ETag:         strings.Trim(item.ETag, `"`),
			LastModified: item.LastModified,
		})
		if len(out) >= maxItems {
			break
		}
	}
	return out, nil
}

// GetObject 下载对象到内存，超过 maxBytes 立即报错不继续读。
func (c *Client) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("对象 key 不能为空")
	}
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}
	ctx, cancel := context.WithTimeout(ctx, defaultGetTimeout)
	defer cancel()

	obj, err := c.mc.GetObject(ctx, c.cfg.Bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, c.mapError(err)
	}
	defer obj.Close()

	// 通过 Read 触发 GET；LimitReader 在读超上限时立即停止，不继续拉全量。
	data, err := io.ReadAll(io.LimitReader(obj, maxBytes+1))
	if err != nil {
		return nil, c.mapError(err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("对象大小超过上限 %d MB", maxBytes>>20)
	}
	return data, nil
}

func (c *Client) mapError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errors.New("对象存储请求超时或已取消")
	}
	er := minio.ToErrorResponse(err)
	msg := strings.TrimSpace(er.Message)
	if len(msg) > 300 {
		msg = msg[:300]
	}
	msg = scrubError(msg, c.cfg.SecretAccessKey)
	if er.Code != "" && er.StatusCode > 0 {
		return fmt.Errorf("对象存储返回错误（HTTP %d %s）：%s", er.StatusCode, er.Code, msg)
	}
	if er.Code != "" {
		return fmt.Errorf("对象存储返回错误（HTTP %d）：%s", er.StatusCode, er.Code)
	}
	return fmt.Errorf("连接对象存储失败：%s", scrubError(err.Error(), c.cfg.SecretAccessKey))
}

func scrubError(msg, secret string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "***")
	}
	return msg
}
