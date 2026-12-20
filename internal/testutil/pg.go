package testutil

// 测试用 PostgreSQL 隔离：每次调用 Database(t) 在测试库（<生产库名>_test）里
// 新建一个随机 schema，把 search_path 指向它；测试结束自动 DROP SCHEMA ... CASCADE。
// 单测之间因此互不影响，也不会碰生产库的数据。
//
// 连接信息来自仓库根的 config.yaml（database 段）与 secret.yaml（database_password），
// 可用环境变量 GOOD_REVIEW_DATABASE_PASSWORD / GOOD_REVIEW_TEST_PG_HOST/PORT/USER/DBNAME 覆盖。
// 本机连不上测试库时 t.Skip，避免在无 PG 的环境里让每个测试都报连接错误。

import (
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"good-review-master/config"

	_ "github.com/jackc/pgx/v5/stdlib"
	"gopkg.in/yaml.v3"
)

var schemaSeq atomic.Int64

type rawConfig struct {
	Database struct {
		Host    string `yaml:"host"`
		Port    int    `yaml:"port"`
		DBName  string `yaml:"dbname"`
		User    string `yaml:"user"`
		SSLMode string `yaml:"sslmode"`
	} `yaml:"database"`
}

// baseTestDatabase 从仓库根配置读测试库连接信息，库名默认改成 <dbname>_test。
func baseTestDatabase() config.DatabaseConf {
	cfg := config.DatabaseConf{
		Host:    "127.0.0.1",
		Port:    5432,
		DBName:  "good_review",
		User:    "good_review",
		SSLMode: "disable",
	}
	root := repoRoot()
	var raw rawConfig
	if data, err := os.ReadFile(filepath.Join(root, "config.yaml")); err == nil {
		_ = yaml.Unmarshal(data, &raw)
	}
	if raw.Database.Host != "" {
		cfg.Host = raw.Database.Host
	}
	if raw.Database.Port > 0 {
		cfg.Port = raw.Database.Port
	}
	if raw.Database.DBName != "" {
		cfg.DBName = raw.Database.DBName
	}
	if raw.Database.User != "" {
		cfg.User = raw.Database.User
	}
	if raw.Database.SSLMode != "" {
		cfg.SSLMode = raw.Database.SSLMode
	}
	var secret struct {
		DatabasePassword string `yaml:"database_password"`
	}
	if data, err := os.ReadFile(filepath.Join(root, "secret.yaml")); err == nil {
		_ = yaml.Unmarshal(data, &secret)
	}
	cfg.Password = strings.TrimSpace(secret.DatabasePassword)
	if value := strings.TrimSpace(os.Getenv("GOOD_REVIEW_DATABASE_PASSWORD")); value != "" {
		cfg.Password = value
	}
	if value := strings.TrimSpace(os.Getenv("GOOD_REVIEW_TEST_PG_HOST")); value != "" {
		cfg.Host = value
	}
	if value := strings.TrimSpace(os.Getenv("GOOD_REVIEW_TEST_PG_PORT")); value != "" {
		if port, err := strconv.Atoi(value); err == nil && port > 0 {
			cfg.Port = port
		}
	}
	if value := strings.TrimSpace(os.Getenv("GOOD_REVIEW_TEST_PG_USER")); value != "" {
		cfg.User = value
	}
	if value := strings.TrimSpace(os.Getenv("GOOD_REVIEW_TEST_PG_DBNAME")); value != "" {
		cfg.DBName = value
	} else {
		cfg.DBName += "_test"
	}
	return cfg
}

// repoRoot 从本文件位置向上找到仓库根（go.mod 所在目录）。
func repoRoot() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "."
	}
	dir := filepath.Dir(file)
	for i := 0; i < 5; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	return "."
}

// dsn 构造测试库连接串；schema 非空时作为 search_path 启动参数。
func dsn(cfg config.DatabaseConf, schema string) string {
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(cfg.User, cfg.Password),
		Host:   net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		Path:   "/" + cfg.DBName,
	}
	q := u.Query()
	q.Set("sslmode", cfg.SSLMode)
	if schema != "" {
		q.Set("search_path", schema)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Database 创建一个随机 schema 的测试数据库配置，测试结束时自动删除该 schema。
func Database(t *testing.T) config.DatabaseConf {
	t.Helper()
	cfg := baseTestDatabase()

	admin, err := sql.Open("pgx", dsn(cfg, ""))
	if err != nil {
		t.Skipf("PostgreSQL 测试库不可用（%s:%d/%s）：%v", cfg.Host, cfg.Port, cfg.DBName, err)
	}
	if err := admin.Ping(); err != nil {
		_ = admin.Close()
		t.Skipf("PostgreSQL 测试库不可用（%s:%d/%s）：%v", cfg.Host, cfg.Port, cfg.DBName, err)
	}
	schema := fmt.Sprintf("test_%d_%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000, schemaSeq.Add(1))
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		_ = admin.Close()
		t.Fatalf("创建测试 schema 失败：%v", err)
	}
	t.Cleanup(func() {
		cleanup, err := sql.Open("pgx", dsn(cfg, ""))
		if err != nil {
			return
		}
		defer cleanup.Close()
		_, _ = cleanup.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
	})
	t.Cleanup(func() { _ = admin.Close() })

	cfg.Schema = schema
	return cfg
}
