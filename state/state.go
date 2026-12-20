// Package state 是本程序的档案库（PostgreSQL）。
//
// 所有工作空间共用同一个库，靠每张表的 workspace_id 列隔离。
// 消息与身份信息同步写：一条消息处理完成（Ack）之前必须已经落库，
// 不再保留“写队列满了就丢库写”的旧语义。读路径优先走 Ristretto 缓存，miss 再回源。
//
// 启动时连接失败直接返回错误，由调用方中止启动；运行期的读/写失败才降级：
// 只记日志，调用方继续用内存缓存。档案丢了大不了没有历史，不能让一次数据库抖动把回复也一起弄没。
//
// 按表拆文件，一个文件一类数据：
//
//	schema.go     表结构（只负责把空库建出来）
//	messages.go   messages（消息台账，也是发给大模型的 message_id 来源）
//	images.go     image_notes（全局图库，不带 workspace_id）
//	anchors.go    anchors（上次发出去的窗口首尾，前缀缓存的命门）
//	directory.go  members / groups / 两张 *_info_history
//	persona.go    workspace_profile（群人格在 groups.persona_keyword 列上）
//	jobs.go       asset_tag_jobs（assets 的补标签欠条）
//	ops.go        send_ledger / alerts / settings / 工作空间列表
//	processed.go  processed_items（消息处理台账，把重投变幂等）
//
// 所有方法都挂在 Store（共享连接）或 Scope（带 workspace_id 的视图）上，
// 没有额外的 Repo 接口：调用方拿到的仍然是 *state.Scope。
package state

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"good-review-master/config"
	"good-review-master/kv"
	"good-review-master/logutil"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	// warnRows / warnBytes 启动统计的告警阈值（清理是人工决定）。
	warnRows  = 100_000
	warnBytes = 100 << 20

	// kvBudget 是进程内缓存的近似内存预算。
	kvBudget = 64 << 20

	// maxOpenConns / maxIdleConns PostgreSQL 连接池大小。
	// 写路径仍按业务键用 ON CONFLICT 幂等，多连接并发安全。
	maxOpenConns = 8
	maxIdleConns = 4
)

// Store 共享的 PostgreSQL 档案库。Scope 负责补上 workspace_id。
type Store struct {
	db   *gorm.DB
	path string // 仅用于日志的库标识（host:port/dbname，不含密码）
	kv   kv.KV

	closed   atomic.Bool
	failures atomic.Int64
}

// Scope 一个工作空间的视图。所有方法都自动带上 workspace_id。
type Scope struct {
	store       *Store
	workspaceID string
}

// Store 返回作用域所属的共享库。
// 面板做跨账号批量查询时，一两个视图的 scope 就能反查到同一个库，
// 不用把 *Store 一路传下去。纯内存运行时为 nil。
func (s *Scope) Store() *Store {
	if s == nil {
		return nil
	}
	return s.store
}

// Open 连接 PostgreSQL 并按当前 schema 建表（空库）。
func Open(cfg config.DatabaseConf) (*Store, error) {
	dsn := buildDSN(cfg)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, fmt.Errorf("连接 PostgreSQL 失败：%w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("获取 PostgreSQL 的连接失败：%w", err)
	}
	sqlDB.SetMaxOpenConns(maxOpenConns)
	sqlDB.SetMaxIdleConns(maxIdleConns)
	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("连接 PostgreSQL 失败：%w", err)
	}
	where := databaseLabel(cfg)
	if err := migrate(db, where); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	store := &Store{db: db, path: where, kv: kv.Noop{}}
	if cache, err := kv.NewRistretto(kvBudget); err != nil {
		logutil.Warn("初始化 Ristretto 缓存失败，退化为每次回源", "err", err)
	} else {
		store.kv = cache
	}
	return store, nil
}

// buildDSN 拼 PostgreSQL 连接串。search_path 走启动参数，连接池里每个连接都生效。
func buildDSN(cfg config.DatabaseConf) string {
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := cfg.Port
	if port <= 0 {
		port = 5432
	}
	sslMode := strings.TrimSpace(cfg.SSLMode)
	if sslMode == "" {
		sslMode = "disable"
	}
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(strings.TrimSpace(cfg.User), cfg.Password),
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
		Path:   "/" + strings.TrimSpace(cfg.DBName),
	}
	q := u.Query()
	q.Set("sslmode", sslMode)
	if schema := strings.TrimSpace(cfg.Schema); schema != "" {
		q.Set("search_path", schema)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// databaseLabel 日志里显示的库标识：host:port/dbname[.schema]，绝不包含密码。
func databaseLabel(cfg config.DatabaseConf) string {
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := cfg.Port
	if port <= 0 {
		port = 5432
	}
	label := fmt.Sprintf("%s/%s", net.JoinHostPort(host, strconv.Itoa(port)), strings.TrimSpace(cfg.DBName))
	if schema := strings.TrimSpace(cfg.Schema); schema != "" {
		label += "." + schema
	}
	return label
}

// Scope 返回某个工作空间的视图。Store 为 nil 时返回 nil，调用方方法可安全空调用。
func (s *Store) Scope(workspaceID string) *Scope {
	if s == nil {
		return nil
	}
	return &Scope{store: s, workspaceID: workspaceID}
}

// KV 返回进程内缓存（测试与面板用）。
func (s *Store) KV() kv.KV {
	if s == nil {
		return kv.Noop{}
	}
	return s.kv
}

func (s *Store) noteFailure(action string, err error) {
	if n := s.failures.Add(1); n%100 == 1 {
		logutil.Error("数据库"+action+"失败，继续用内存缓存", "err", err, "db", s.path, "failures", n)
	}
}

// Report 统计消息条数与库体积，超阈值时用 warn 提示人工清理。
func (s *Store) Report() {
	if s == nil {
		return
	}
	rows, size := s.Stats()
	logutil.Info("档案库统计", "db", s.path, "messages", rows, "db_bytes", size)

	perWorkspace, err := s.countByWorkspace()
	if err != nil {
		s.noteFailure("统计各工作空间条数", err)
	} else {
		for workspaceID, count := range perWorkspace {
			logutil.Info("工作空间档案", "workspace", workspaceID, "messages", count)
		}
	}
	if rows > warnRows || size > warnBytes {
		logutil.Warn("档案库数据偏多，确认是否需要清理",
			"db", s.path, "messages", rows, "db_bytes", size,
			"提示", "确认无用的历史数据后按 workspace_id 手工 DELETE 或清理旧表")
	}
}

func (s *Store) countByWorkspace() (map[string]int64, error) {
	rows, err := s.db.Raw(`SELECT workspace_id, COUNT(*) FROM messages GROUP BY workspace_id`).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int64)
	for rows.Next() {
		var workspaceID string
		var count int64
		if err := rows.Scan(&workspaceID, &count); err != nil {
			return nil, err
		}
		out[workspaceID] = count
	}
	return out, rows.Err()
}

// Stats 返回库里的消息总条数与数据库占用字节数。
func (s *Store) Stats() (rows int64, bytes int64) {
	if s == nil {
		return 0, 0
	}
	if err := s.db.Raw(`SELECT COUNT(*) FROM messages`).Scan(&rows).Error; err != nil {
		s.noteFailure("统计消息条数", err)
	}
	if err := s.db.Raw(`SELECT pg_database_size(current_database())`).Scan(&bytes).Error; err != nil {
		s.noteFailure("统计数据库体积", err)
	}
	return rows, bytes
}

// Close 关闭数据库与缓存。可重复调用。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	if s.closed.Swap(true) {
		return nil
	}
	if err := s.kv.Close(); err != nil {
		logutil.Warn("关闭 KV 缓存失败", "err", err)
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
