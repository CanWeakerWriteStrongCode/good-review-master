package config

import (
	"strings"
	"testing"
)

func TestDatabase默认值(t *testing.T) {
	cfg, err := loadWith(t, baseConfig, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	d := cfg.Database
	if d.Host != "127.0.0.1" || d.Port != 5432 || d.DBName != "good_review" ||
		d.User != "good_review" || d.SSLMode != "disable" || d.Schema != "" {
		t.Fatalf("database 默认值不对：%+v", d)
	}
}

func TestDatabase显式配置与密码(t *testing.T) {
	cfg, err := loadWith(t, baseConfig+`
database:
  host: "db.example.com"
  port: 5433
  dbname: "review"
  user: "reviewer"
  sslmode: "require"
  schema: "tenant_a"
`, baseSecret+"database_password: \"s3cret\"\n")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	d := cfg.Database
	if d.Host != "db.example.com" || d.Port != 5433 || d.DBName != "review" ||
		d.User != "reviewer" || d.SSLMode != "require" || d.Schema != "tenant_a" {
		t.Fatalf("显式 database 配置未生效：%+v", d)
	}
	if d.Password != "s3cret" {
		t.Fatalf("database_password 应从 secret.yaml 读取，实际 %q", d.Password)
	}

	t.Setenv("GOOD_REVIEW_DATABASE_PASSWORD", "env-password")
	cfg, err = loadWith(t, baseConfig, "")
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	if cfg.Database.Password != "env-password" {
		t.Fatalf("环境变量应覆盖数据库密码，实际 %q", cfg.Database.Password)
	}
}

func TestDatabase校验(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"端口越界", "database:\n  port: 70000\n", "database.port"},
		{"sslmode 非法", "database:\n  sslmode: \"bogus\"\n", "database.sslmode"},
		{"schema 非法", "database:\n  schema: \"../evil\"\n", "database.schema"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadWith(t, baseConfig+tc.body, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应报 %s 校验错误，实际 err=%v", tc.want, err)
			}
		})
	}
}
