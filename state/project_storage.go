package state

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"good-review-master/secretbox"
)

// 项目知识类型：云对象存储文档（S3 兼容）取代旧的 local_docs 本地目录。
const KnowledgeTypeObjectStorage = "object_storage"

// 对象存储 provider（三者均走 S3 兼容 API + SigV4 签名）。
const (
	StorageProviderAliyunOSS = "aliyun_oss"
	StorageProviderMinIO     = "minio"
	StorageProviderS3        = "s3"
)

// 桶寻址方式：auto（默认）、path（MinIO 常用）、virtual（阿里云 OSS 默认）。
const (
	StoragePathStyleAuto    = "auto"
	StoragePathStylePath    = "path"
	StoragePathStyleVirtual = "virtual"
)

const (
	MaxStorageEndpointLength   = 512
	MaxStoragePrefixLength     = 512
	MaxStorageRegionLength     = 64
	MaxStorageAccessKeyLength  = 128
	MaxStorageSecretKeyLength  = 256
	MaxStorageSecurityTokenLen = 4096
)

var (
	bucketNamePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	storageRegionRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	aliyunS3EndpointRe = regexp.MustCompile(`(?:^|\.)oss-([a-z0-9-]+?)(?:-internal)?\.aliyuncs\.com$`)
)

// ProjectObjectStorage 是 knowledge.storage 的结构（provider/endpoint/bucket/prefix + AK/SK）。
// SecretAccessKey / SecurityToken 在 state.db 中以 secretbox 密文（enc:v1:...）保存；
// 管理端接口只返回 has_secret_key / has_security_token，不回传明文。
type ProjectObjectStorage struct {
	Provider        string `json:"provider,omitempty"`
	Endpoint        string `json:"endpoint,omitempty"` // OSS S3 端点 https://s3.oss-cn-hangzhou.aliyuncs.com 或 MinIO http://host:9000
	Region          string `json:"region,omitempty"`   // OSS 地域如 cn-hangzhou；MinIO/S3 默认 us-east-1
	Bucket          string `json:"bucket,omitempty"`
	Prefix          string `json:"prefix,omitempty"` // 桶内目录前缀（规范化为以 / 结尾），空 = 整个桶
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	SecurityToken   string `json:"security_token,omitempty"` // 可选 STS 临时凭证 Token
	PathStyle       string `json:"path_style,omitempty"`     // auto / path / virtual
}

// EffectivePrefix 返回带末尾 / 的前缀（空前缀返回空串，表示桶根目录）。
func (s ProjectObjectStorage) EffectivePrefix() string {
	return NormalizePrefixSimple(s.Prefix)
}

// EffectiveRegion 返回签名使用的 Region（空时按 provider/endpoint 推断）。
func (s ProjectObjectStorage) EffectiveRegion() string {
	if r := strings.TrimSpace(s.Region); r != "" {
		return r
	}
	return DefaultObjectStorageRegion(s.Provider, s.Endpoint)
}

// UsePathStyle 按 path_style 或 provider 推断是否使用 path-style 寻址。
func (s ProjectObjectStorage) UsePathStyle() bool {
	switch strings.TrimSpace(s.PathStyle) {
	case StoragePathStylePath:
		return true
	case StoragePathStyleVirtual:
		return false
	}
	switch strings.TrimSpace(s.Provider) {
	case StorageProviderMinIO, StorageProviderS3:
		return true
	case StorageProviderAliyunOSS:
		// OSS 默认 virtual-hosted；桶名含下划线不符合 DNS 命名时需走 path-style。
		return strings.Contains(s.Bucket, "_")
	}
	return false
}

// StorageURI 返回不含凭据的展示/状态标识，如 s3://bucket/docs/。
func (s ProjectObjectStorage) StorageURI() string {
	p := strings.TrimSuffix(s.EffectivePrefix(), "/")
	if p == "" {
		return "s3://" + s.Bucket
	}
	return "s3://" + s.Bucket + "/" + p
}

// NormalizePrefixSimple 简单整理已规范前缀的末尾斜杠。
func NormalizePrefixSimple(prefix string) string {
	p := strings.Trim(strings.TrimSpace(prefix), "/")
	if p == "" {
		return ""
	}
	return p + "/"
}

// NormalizeObjectStoragePrefix 校验并规范化桶内前缀（去掉首尾 / 后统一补末尾 /）。
func NormalizeObjectStoragePrefix(prefix string) (string, error) {
	if strings.ContainsRune(prefix, '\\') {
		return "", errors.New("storage.prefix 请使用 / 作为分隔符，不要包含反斜杠")
	}
	trimmed := strings.Trim(strings.TrimSpace(prefix), "/")
	if trimmed == "" {
		return "", nil
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("storage.prefix 不能包含空目录段、. 或 ..")
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return "", errors.New("storage.prefix 不能包含控制字符")
			}
		}
	}
	out := trimmed + "/"
	if len(out) > MaxStoragePrefixLength {
		return "", fmt.Errorf("storage.prefix 长度不能超过 %d 个字符", MaxStoragePrefixLength)
	}
	return out, nil
}

// DefaultObjectStorageRegion 按 endpoint / provider 推断默认签名 Region。
// 阿里云 OSS S3 端点（https://s3.oss-cn-hangzhou.aliyuncs.com）可直接解析出 cn-hangzhou。
func DefaultObjectStorageRegion(provider, endpoint string) string {
	lower := strings.ToLower(strings.TrimSpace(endpoint))
	if m := aliyunS3EndpointRe.FindStringSubmatch(lower); len(m) == 2 {
		return strings.TrimSuffix(m[1], "-internal")
	}
	if provider == StorageProviderAliyunOSS {
		return "" // OSS 跨地域会签名校验失败，要求显式填写 region
	}
	return "us-east-1"
}

// ValidateObjectStorage 校验对象存储配置（SecretAccessKey 须为已解密后的明文）。
func ValidateObjectStorage(s *ProjectObjectStorage) error {
	if s == nil {
		return errors.New("object_storage 需要配置 storage")
	}
	provider := strings.TrimSpace(s.Provider)
	switch provider {
	case StorageProviderAliyunOSS, StorageProviderMinIO, StorageProviderS3:
	default:
		return fmt.Errorf("不支持的 storage.provider：%s（可选 aliyun_oss / minio / s3）", provider)
	}
	endpoint := strings.TrimSpace(s.Endpoint)
	if endpoint == "" {
		return errors.New("请填写 storage.endpoint（如 https://s3.oss-cn-hangzhou.aliyuncs.com 或 http://minio:9000）")
	}
	if len(endpoint) > MaxStorageEndpointLength {
		return fmt.Errorf("storage.endpoint 长度不能超过 %d 个字符", MaxStorageEndpointLength)
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("storage.endpoint 必须是合法的 http:// 或 https:// URL")
	}
	if u.User != nil {
		return errors.New("storage.endpoint 不能内嵌用户名或密码")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("storage.endpoint 不能包含查询参数或 # 片段")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." {
			return errors.New("storage.endpoint 路径不能包含 ..")
		}
	}

	region := s.EffectiveRegion()
	if region == "" || len(region) > MaxStorageRegionLength || !storageRegionRe.MatchString(region) {
		return errors.New("请填写合法的 storage.region（如 cn-hangzhou；OSS 跨地域会导致签名失败）")
	}

	bucket := strings.TrimSpace(s.Bucket)
	if len(bucket) < 3 || len(bucket) > 63 || !bucketNamePattern.MatchString(bucket) ||
		strings.Contains(bucket, "..") || net.ParseIP(bucket) != nil {
		return errors.New("storage.bucket 不符合 S3 桶命名规范（3-63 位小写字母/数字/中划线/点，不以点或中划线开头结尾）")
	}

	if _, err := NormalizeObjectStoragePrefix(s.Prefix); err != nil {
		return err
	}

	ak := strings.TrimSpace(s.AccessKeyID)
	if ak == "" {
		return errors.New("请填写 storage.access_key_id（AccessKey ID）")
	}
	if len(ak) > MaxStorageAccessKeyLength || containsSpaceOrControl(ak) {
		return errors.New("storage.access_key_id 长度需不超过 128 字符且不能包含空白或控制字符")
	}
	sk := s.SecretAccessKey
	if sk == "" || sk != strings.TrimSpace(sk) {
		return errors.New("请填写 storage.secret_access_key（SecretAccessKey，首尾不能为空白）")
	}
	if len(sk) > MaxStorageSecretKeyLength || containsControl(sk) {
		return fmt.Errorf("storage.secret_access_key 长度不能超过 %d 字符且不能包含换行/控制字符", MaxStorageSecretKeyLength)
	}
	if token := s.SecurityToken; token != "" {
		if len(token) > MaxStorageSecurityTokenLen || containsControl(token) {
			return errors.New("storage.security_token 过长或包含控制字符")
		}
	}

	switch ps := strings.TrimSpace(s.PathStyle); ps {
	case "", StoragePathStyleAuto, StoragePathStylePath, StoragePathStyleVirtual:
	default:
		return fmt.Errorf("不支持的 storage.path_style：%s（可选 auto / path / virtual）", ps)
	}
	return nil
}

func containsSpaceOrControl(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func containsControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// EncryptProjectKnowledgeSecrets 对项目知识里的敏感字段做 AES-256-GCM 加密（幂等：已加密的不重复加密）。
// 同时覆盖对象存储 SK/STS Token 与代码仓库 Token/SSH 私钥。
func EncryptProjectKnowledgeSecrets(cfg ProjectKnowledgeConfig, key []byte) (ProjectKnowledgeConfig, error) {
	out := cloneKnowledgeSecretFields(cfg)
	var err error
	enc := func(v string) string {
		if v == "" || secretbox.IsEncrypted(v) {
			return v
		}
		var e string
		e, err = secretbox.Encrypt(key, v)
		return e
	}
	if out.Storage != nil {
		out.Storage.SecretAccessKey = enc(out.Storage.SecretAccessKey)
		out.Storage.SecurityToken = enc(out.Storage.SecurityToken)
	}
	if out.RepoCredential != nil {
		out.RepoCredential.Token = enc(out.RepoCredential.Token)
		out.RepoCredential.PrivateKey = enc(out.RepoCredential.PrivateKey)
	}
	if err != nil {
		return ProjectKnowledgeConfig{}, fmt.Errorf("项目凭据加密失败：%w", err)
	}
	return out, nil
}

// DecryptProjectKnowledgeSecrets 解密项目知识里的敏感字段；历史明文值原样保留。
func DecryptProjectKnowledgeSecrets(cfg ProjectKnowledgeConfig, key []byte) (ProjectKnowledgeConfig, error) {
	out := cloneKnowledgeSecretFields(cfg)
	dec := func(v string) (string, error) { return secretbox.Decrypt(key, v) }
	if out.Storage != nil {
		var err error
		if out.Storage.SecretAccessKey, err = dec(out.Storage.SecretAccessKey); err != nil {
			return ProjectKnowledgeConfig{}, err
		}
		if out.Storage.SecurityToken, err = dec(out.Storage.SecurityToken); err != nil {
			return ProjectKnowledgeConfig{}, err
		}
	}
	if out.RepoCredential != nil {
		var err error
		if out.RepoCredential.Token, err = dec(out.RepoCredential.Token); err != nil {
			return ProjectKnowledgeConfig{}, err
		}
		if out.RepoCredential.PrivateKey, err = dec(out.RepoCredential.PrivateKey); err != nil {
			return ProjectKnowledgeConfig{}, err
		}
	}
	return out, nil
}

func cloneKnowledgeSecretFields(cfg ProjectKnowledgeConfig) ProjectKnowledgeConfig {
	out := cfg
	if cfg.Storage != nil {
		st := *cfg.Storage
		out.Storage = &st
	}
	if cfg.RepoCredential != nil {
		rc := *cfg.RepoCredential
		out.RepoCredential = &rc
	}
	return out
}
