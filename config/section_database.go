package config

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// databaseSection PostgreSQL 连接配置（config.yaml 的 database 段）。
//
// 密码不在本段：放 secret.yaml 的 database_password（可用环境变量
// GOOD_REVIEW_DATABASE_PASSWORD 覆盖）。程序只使用 PostgreSQL，不再读写 SQLite。
type databaseSection struct {
	// Host PG 主机地址。
	Host string `yaml:"host"`
	// Port PG 端口，默认 5432。
	Port int `yaml:"port"`
	// DBName 数据库名，默认 good_review。
	DBName string `yaml:"dbname"`
	// User 登录角色，默认 good_review。
	User string `yaml:"user"`
	// SSLMode libpq 的 sslmode，本地默认 disable。
	SSLMode string `yaml:"sslmode"`
	// Schema 可选：连接后把 search_path 固定到该 schema（默认 public；测试/e2e 用它隔离）。
	Schema string `yaml:"schema"`
}

const (
	defaultDatabaseHost    = "127.0.0.1"
	defaultDatabasePort    = 5432
	defaultDatabaseName    = "good_review"
	defaultDatabaseUser    = "good_review"
	defaultDatabaseSSLMode = "disable"
)

// schemaNamePattern 约束 database.schema：它会进 DSN 的 search_path，只允许普通标识符。
var schemaNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func (s *databaseSection) Name() string { return "database" }

func (s *databaseSection) Unmarshal(document *yaml.Node) error {
	return decodeSection(document, s.Name(), s)
}

func (s *databaseSection) SetDefaults() {
	s.Host = strings.TrimSpace(s.Host)
	if s.Host == "" {
		s.Host = defaultDatabaseHost
	}
	if s.Port == 0 {
		s.Port = defaultDatabasePort
	}
	s.DBName = strings.TrimSpace(s.DBName)
	if s.DBName == "" {
		s.DBName = defaultDatabaseName
	}
	s.User = strings.TrimSpace(s.User)
	if s.User == "" {
		s.User = defaultDatabaseUser
	}
	s.SSLMode = strings.ToLower(strings.TrimSpace(s.SSLMode))
	if s.SSLMode == "" {
		s.SSLMode = defaultDatabaseSSLMode
	}
	s.Schema = strings.ToLower(strings.TrimSpace(s.Schema))
}

func (s *databaseSection) Validate() error {
	if s.Port <= 0 || s.Port > 65535 {
		return positiveInt("database.port", s.Port, "PostgreSQL 端口")
	}
	if s.DBName == "" {
		return fmt.Errorf("database.dbname 不能为空")
	}
	if s.User == "" {
		return fmt.Errorf("database.user 不能为空")
	}
	switch s.SSLMode {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		return fmt.Errorf("database.sslmode 非法（当前 %q）：可选 disable/allow/prefer/require/verify-ca/verify-full", s.SSLMode)
	}
	if s.Schema != "" && !schemaNamePattern.MatchString(s.Schema) {
		return fmt.Errorf("database.schema 只能包含小写字母、数字与下划线，且不能以数字开头（当前 %q）", s.Schema)
	}
	return nil
}

func (s *databaseSection) convert(password string) DatabaseConf {
	return DatabaseConf{
		Host:     s.Host,
		Port:     s.Port,
		DBName:   s.DBName,
		User:     s.User,
		Password: strings.TrimSpace(password),
		SSLMode:  s.SSLMode,
		Schema:   s.Schema,
	}
}
