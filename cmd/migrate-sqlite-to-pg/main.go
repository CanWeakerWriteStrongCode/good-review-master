// 把旧的 SQLite state.db 数据完整迁移到 PostgreSQL（新库由 state.Open 自动建表）。
//
// 用法（在仓库根目录执行）：
//
//	go run ./cmd/migrate-sqlite-to-pg -source state.db -config config.yaml -secret secret.yaml
//
// 目标库已有数据时默认拒绝执行，加 -force 先清空业务表再重导。
// 迁移保留每张表的 id 原值，导入完成后重置所有自增序列，并关闭/恢复
// messages、members 的统计触发器，避免导入时把 groups 的计数重复累加。
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"good-review-master/config"
	"good-review-master/state"

	"github.com/glebarez/sqlite"
	_ "github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// tables 按依赖无关的顺序列出全部业务表（21 张）。schema_meta 由 state.Open 维护，不在源库。
var tables = []string{
	"messages",
	"anchors",
	"members",
	"groups",
	"workspace_profile",
	"member_info_history",
	"group_info_history",
	"image_notes",
	"asset_tag_jobs",
	"send_ledger",
	"alerts",
	"settings",
	"processed_items",
	"projects",
	"project_groups",
	"group_settings",
	"workspace_settings",
	"tasks",
	"task_events",
	"message_files",
	"task_artifacts",
}

// boolColumns 是 PostgreSQL 里是 BOOLEAN 的列（SQLite 源库里存的是 0/1）。
var boolColumns = map[string]map[string]bool{
	"send_ledger": {"sent": true, "send_ok": true},
}

func main() {
	source := flag.String("source", "state.db", "SQLite 源库文件")
	configPath := flag.String("config", "config.yaml", "config.yaml 路径（读取 database 段）")
	secretPath := flag.String("secret", "secret.yaml", "secret.yaml 路径（读取 database_password）")
	force := flag.Bool("force", false, "目标库已有数据时先清空再迁移")
	flag.Parse()

	if err := run(*source, *configPath, *secretPath, *force); err != nil {
		fmt.Fprintln(os.Stderr, "迁移失败：", err)
		os.Exit(1)
	}
}

func run(source, configPath, secretPath string, force bool) error {
	cfg, err := config.Load(config.Sources{Config: configPath, Secret: secretPath})
	if err != nil {
		return fmt.Errorf("加载配置失败：%w", err)
	}
	target := cfg.Database
	fmt.Printf("目标数据库：%s:%d/%s user=%s schema=%s\n", target.Host, target.Port, target.DBName, target.User, target.Schema)

	sqliteGorm, err := gorm.Open(sqlite.Open(source), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return fmt.Errorf("打开 SQLite 源库 %s 失败：%w", source, err)
	}
	src, err := sqliteGorm.DB()
	if err != nil {
		return fmt.Errorf("获取 SQLite 连接失败：%w", err)
	}
	defer func() { _ = src.Close() }()
	if err := verifySourceTables(src); err != nil {
		return err
	}

	pg, err := sql.Open("pgx", buildDSN(target))
	if err != nil {
		return fmt.Errorf("连接 PostgreSQL 失败：%w", err)
	}
	defer func() { _ = pg.Close() }()
	if err := pg.Ping(); err != nil {
		return fmt.Errorf("连接 PostgreSQL 失败：%w", err)
	}

	var metaExists bool
	if err := pg.QueryRow(`SELECT to_regclass('schema_meta') IS NOT NULL`).Scan(&metaExists); err != nil {
		return fmt.Errorf("读取数据库结构状态失败：%w", err)
	}
	if !metaExists {
		store, err := state.Open(target)
		if err != nil {
			return fmt.Errorf("初始化 PostgreSQL 表结构失败：%w", err)
		}
		if err := store.Close(); err != nil {
			return fmt.Errorf("关闭初始化连接失败：%w", err)
		}
	} else {
		var version int
		if err := pg.QueryRow(`SELECT version FROM schema_meta WHERE id = 1`).Scan(&version); err != nil {
			return fmt.Errorf("读取 schema_meta.version 失败：%w", err)
		}
		if version != state.CurrentSchemaVersion() {
			return fmt.Errorf("目标库结构版本为 %d，不是当前程序支持的 %d；请重建数据库后再迁移",
				version, state.CurrentSchemaVersion())
		}
		total, err := countTargetRows(pg)
		if err != nil {
			return err
		}
		if total > 0 {
			if !force {
				return fmt.Errorf("目标库已有 %d 行业务数据；确认要覆盖请加 -force（会先清空业务表）", total)
			}
			if _, err := pg.Exec(`TRUNCATE TABLE ` + strings.Join(quoteIdents(tables), ", ") + ` RESTART IDENTITY`); err != nil {
				return fmt.Errorf("清空目标库失败：%w", err)
			}
			fmt.Println("已清空目标库业务表（-force）")
		}
	}

	tx, err := pg.Begin()
	if err != nil {
		return fmt.Errorf("开启事务失败：%w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 暂停触发器：导入 messages / members 时不应该把 groups 的计数再累加一遍
	// （groups 表本身连同计数一起原样导入）。
	if _, err := tx.Exec(`ALTER TABLE messages DISABLE TRIGGER USER`); err != nil {
		return fmt.Errorf("暂停 messages 触发器失败：%w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE members DISABLE TRIGGER USER`); err != nil {
		return fmt.Errorf("暂停 members 触发器失败：%w", err)
	}

	type result struct {
		table     string
		sourceRow int64
		pgRow     int64
	}
	results := make([]result, 0, len(tables))
	for _, table := range tables {
		copied, err := copyTable(src, tx, table)
		if err != nil {
			return fmt.Errorf("迁移表 %s 失败：%w", table, err)
		}
		results = append(results, result{table: table, pgRow: copied})
	}

	if _, err := tx.Exec(`ALTER TABLE messages ENABLE TRIGGER USER`); err != nil {
		return fmt.Errorf("恢复 messages 触发器失败：%w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE members ENABLE TRIGGER USER`); err != nil {
		return fmt.Errorf("恢复 members 触发器失败：%w", err)
	}

	for _, table := range tables {
		quoted := quoteIdent(table)
		stmt := fmt.Sprintf(`SELECT setval(
			pg_get_serial_sequence('%s', 'id'),
			COALESCE((SELECT MAX(id) FROM %s), 1),
			(SELECT MAX(id) FROM %s) IS NOT NULL)`, quoted, quoted, quoted)
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("重置 %s 自增序列失败：%w", table, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交事务失败：%w", err)
	}

	fmt.Println("迁移完成，逐表核对：")
	total := int64(0)
	for _, item := range results {
		var srcCount int64
		if err := src.QueryRow(`SELECT COUNT(*) FROM ` + quoteIdent(item.table)).Scan(&srcCount); err != nil {
			return fmt.Errorf("统计源表 %s 失败：%w", item.table, err)
		}
		var dstCount int64
		if err := pg.QueryRow(`SELECT COUNT(*) FROM ` + quoteIdent(item.table)).Scan(&dstCount); err != nil {
			return fmt.Errorf("统计目标表 %s 失败：%w", item.table, err)
		}
		total += dstCount
		status := "OK"
		if srcCount != dstCount {
			status = "MISMATCH"
		}
		fmt.Printf("  %-22s sqlite=%-6d postgres=%-6d %s\n", item.table, srcCount, dstCount, status)
		if srcCount != dstCount {
			return fmt.Errorf("表 %s 行数不一致：sqlite=%d postgres=%d", item.table, srcCount, dstCount)
		}
	}
	fmt.Printf("全部 %d 张表、%d 行数据迁移完成\n", len(results), total)
	return nil
}

func verifySourceTables(src *sql.DB) error {
	rows, err := src.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return fmt.Errorf("读取 SQLite 表清单失败：%w", err)
	}
	defer rows.Close()
	found := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("读取 SQLite 表清单失败：%w", err)
		}
		found[name] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读取 SQLite 表清单失败：%w", err)
	}
	var missing []string
	for _, table := range tables {
		if !found[table] {
			missing = append(missing, table)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("SQLite 源库缺少表：%s", strings.Join(missing, ", "))
	}
	return nil
}

func countTargetRows(pg *sql.DB) (int64, error) {
	var total int64
	for _, table := range tables {
		var count int64
		if err := pg.QueryRow(`SELECT COUNT(*) FROM ` + quoteIdent(table)).Scan(&count); err != nil {
			return 0, fmt.Errorf("统计目标表 %s 失败：%w", table, err)
		}
		total += count
	}
	return total, nil
}

// copyTable 把 source 里某张表的全部行（保留 id）写入 tx。
func copyTable(src *sql.DB, tx *sql.Tx, table string) (int64, error) {
	rows, err := src.Query(`SELECT * FROM ` + quoteIdent(table) + ` ORDER BY id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	quotedCols := make([]string, len(cols))
	placeholders := make([]string, len(cols))
	for i, col := range cols {
		quotedCols[i] = quoteIdent(col)
		placeholders[i] = "$" + strconv.Itoa(i+1)
	}
	insert := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`,
		quoteIdent(table), strings.Join(quotedCols, ", "), strings.Join(placeholders, ", "))
	stmt, err := tx.Prepare(insert)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	bools := boolColumns[table]
	var copied int64
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return 0, err
		}
		for i, col := range cols {
			isBool := bools != nil && bools[col]
			values[i] = normalizeValue(values[i], isBool)
		}
		if _, err := stmt.Exec(values...); err != nil {
			return 0, fmt.Errorf("插入第 %d 行失败：%w", copied+1, err)
		}
		copied++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return copied, nil
}

func normalizeValue(v any, isBool bool) any {
	if v == nil {
		return nil
	}
	if isBool {
		switch x := v.(type) {
		case int64:
			return x != 0
		case bool:
			return x
		case []byte:
			return parseBoolText(string(x))
		case string:
			return parseBoolText(x)
		default:
			return fmt.Sprintf("%v", v) == "1"
		}
	}
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return v
}

func parseBoolText(text string) bool {
	text = strings.TrimSpace(strings.ToLower(text))
	return text == "1" || text == "true" || text == "t"
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func quoteIdents(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = quoteIdent(name)
	}
	return out
}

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
