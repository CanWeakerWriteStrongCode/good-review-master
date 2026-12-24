package state

import (
	"testing"

	"good-review-master/secretbox"
)

func TestValidateObjectStorage(t *testing.T) {
	validOSS := func() *ProjectObjectStorage {
		return &ProjectObjectStorage{
			Provider:        StorageProviderAliyunOSS,
			Endpoint:        "https://s3.oss-cn-hangzhou.aliyuncs.com",
			Region:          "cn-hangzhou",
			Bucket:          "my-docs-bucket",
			Prefix:          "docs/",
			AccessKeyID:     "LTAI5tTestAK",
			SecretAccessKey: "sk-123456",
		}
	}
	if err := ValidateObjectStorage(validOSS()); err != nil {
		t.Fatalf("合法 OSS 配置被拒：%v", err)
	}
	if got := DefaultObjectStorageRegion("aliyun_oss", "https://s3.oss-cn-hangzhou.aliyuncs.com"); got != "cn-hangzhou" {
		t.Fatalf("OSS S3 endpoint 推断 region = %q", got)
	}
	if got := DefaultObjectStorageRegion("aliyun_oss", "https://s3.oss-cn-shanghai-internal.aliyuncs.com"); got != "cn-shanghai" {
		t.Fatalf("OSS 内网 endpoint 推断 region = %q", got)
	}
	cases := []struct {
		name string
		mut  func(s *ProjectObjectStorage)
	}{
		{"缺 endpoint", func(s *ProjectObjectStorage) { s.Endpoint = "" }},
		{"ftp endpoint", func(s *ProjectObjectStorage) { s.Endpoint = "ftp://example.com" }},
		{"endpoint 内嵌密码", func(s *ProjectObjectStorage) { s.Endpoint = "https://u:p@example.com" }},
		{"endpoint 带 query", func(s *ProjectObjectStorage) { s.Endpoint = "https://example.com?a=1" }},
		{"坏 bucket", func(s *ProjectObjectStorage) { s.Bucket = "Bad_Bucket" }},
		{"IP 形式 bucket", func(s *ProjectObjectStorage) { s.Bucket = "192.168.1.1" }},
		{"前缀路径穿越", func(s *ProjectObjectStorage) { s.Prefix = "../secret/" }},
		{"前缀双斜杠段", func(s *ProjectObjectStorage) { s.Prefix = "a//b/" }},
		{"前缀反斜杠", func(s *ProjectObjectStorage) { s.Prefix = `docs\a` }},
		{"缺 AK", func(s *ProjectObjectStorage) { s.AccessKeyID = " " }},
		{"缺 SK", func(s *ProjectObjectStorage) { s.SecretAccessKey = "" }},
		{"SK 含换行", func(s *ProjectObjectStorage) { s.SecretAccessKey = "abc\ndef" }},
		{"非法 provider", func(s *ProjectObjectStorage) { s.Provider = "qiniu" }},
		{"非法 path_style", func(s *ProjectObjectStorage) { s.PathStyle = "weird" }},
	}
	for _, tc := range cases {
		s := validOSS()
		tc.mut(s)
		if err := ValidateObjectStorage(s); err == nil {
			t.Errorf("%s：应被拒绝", tc.name)
		}
	}
	ossPath := validOSS()
	ossPath.PathStyle = "auto"
	if ossPath.UsePathStyle() {
		t.Fatal("OSS auto 默认应走 virtual-hosted")
	}
	ossPath.Bucket = "bucket_with_underscore"
	if !ossPath.UsePathStyle() {
		t.Fatal("含下划线的 OSS 桶 auto 应回退 path-style")
	}
}

func TestProjectKnowledgeSecretsRoundTrip(t *testing.T) {
	key := secretbox.DeriveKey("k1")
	in := ProjectKnowledgeConfig{
		Storage: &ProjectObjectStorage{SecretAccessKey: "sk", SecurityToken: "tok"},
		RepoCredential: &ProjectRepoCredential{
			Type: RepoCredentialTypeToken, Token: "ghp",
		},
	}
	enc, err := EncryptProjectKnowledgeSecrets(in, key)
	if err != nil {
		t.Fatal(err)
	}
	if enc.Storage.SecretAccessKey == "sk" || in.Storage.SecretAccessKey != "sk" {
		t.Fatal("不应修改原结构体的明文")
	}
	// 幂等
	enc2, err := EncryptProjectKnowledgeSecrets(enc, key)
	if err != nil || enc2.Storage.SecretAccessKey != enc.Storage.SecretAccessKey {
		t.Fatal("重复加密应保持密文不变")
	}
	dec, err := DecryptProjectKnowledgeSecrets(enc2, key)
	if err != nil || dec.Storage.SecretAccessKey != "sk" || dec.Storage.SecurityToken != "tok" || dec.RepoCredential.Token != "ghp" {
		t.Fatalf("解密往返失败：%+v %v", dec, err)
	}
}
