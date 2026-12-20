package state

// 本文件只管"表长什么样、怎么把一份空库建出来"。
// 读写各表的代码在 messages.go / images.go / anchors.go / directory.go /
// persona.go / jobs.go / ops.go，一张表一个文件。
//
// 方言是 PostgreSQL（PG 14+）。版本记在 schema_meta 表里（原来的 PRAGMA user_version）。

import (
	"fmt"

	"gorm.io/gorm"
)

const (
	// schemaVersion 当前表结构版本，写在 schema_meta.version 里。
	//
	// 改表结构时把它 +1；旧库不做升级，换个库/重建后重新建。
	schemaVersion = 20
)

// migrate 把一份新建的空库建成当前结构。
//
// 不做升级：旧库（版本号不一致、或已有业务表但没有 schema_meta）直接报错，重建数据库。
func migrate(db *gorm.DB, where string) error {
	var metaExists bool
	if err := db.Raw(`SELECT to_regclass('schema_meta') IS NOT NULL`).Scan(&metaExists).Error; err != nil {
		return fmt.Errorf("读取数据库结构版本失败：%w", err)
	}
	if metaExists {
		var version int
		if err := db.Raw(`SELECT version FROM schema_meta WHERE id = 1`).Scan(&version).Error; err != nil {
			return fmt.Errorf("读取数据库结构版本失败：%w", err)
		}
		if version == schemaVersion {
			return nil
		}
		return fmt.Errorf("数据库 %s 是旧版结构（version=%d，当前 %d），开发阶段只支持全新库："+
			"重建数据库后重启即可重新生成", where, version, schemaVersion)
	}
	// 没有版本表但已经有业务表，也算旧结构，不做原地升级。
	if tableExists(db, "messages") {
		return fmt.Errorf("数据库 %s 已有旧结构（缺少 schema_meta），开发阶段只支持全新库："+
			"重建数据库后重启即可重新生成", where)
	}

	statements := []string{
		`CREATE TABLE IF NOT EXISTS messages (
			id           BIGSERIAL PRIMARY KEY,
			workspace_id TEXT NOT NULL,
			group_id     TEXT NOT NULL,
			message_id   TEXT NOT NULL,
			user_id      TEXT NOT NULL,
			content      TEXT NOT NULL,
			mentions     TEXT NOT NULL DEFAULT '[]',
			mentions_resolved INTEGER NOT NULL DEFAULT 1,
			images       TEXT NOT NULL DEFAULT '[]',
			image_ids    TEXT NOT NULL DEFAULT '[]',
			reply_to     TEXT NOT NULL DEFAULT '',
			ref_idx      TEXT NOT NULL DEFAULT '',
			ts           BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id, message_id)
		)`,
		// 每张表都以 id 自增列作主键，原来的业务键降为 UNIQUE，
		// 写入口的"先 UPDATE 再 INSERT"按那组业务键定位（见各表的写入方法）。
		`CREATE TABLE IF NOT EXISTS anchors (
			id              BIGSERIAL PRIMARY KEY,
			workspace_id    TEXT NOT NULL,
			group_id        TEXT NOT NULL,
			window_first_id TEXT NOT NULL DEFAULT '',
			window_last_id  TEXT NOT NULL DEFAULT '',
			updated_at      BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id)
		)`,
		`CREATE TABLE IF NOT EXISTS members (
			id           BIGSERIAL PRIMARY KEY,
			workspace_id TEXT NOT NULL,
			group_id     TEXT NOT NULL,
			user_id      TEXT NOT NULL,
			name         TEXT NOT NULL DEFAULT '',
			display_name TEXT NOT NULL DEFAULT '',
			extra        TEXT NOT NULL DEFAULT '{}',
			updated_at   BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id, user_id)
		)`,
		`CREATE TABLE IF NOT EXISTS groups (
			id              BIGSERIAL PRIMARY KEY,
			workspace_id    TEXT NOT NULL,
			group_id        TEXT NOT NULL,
			name            TEXT NOT NULL DEFAULT '',
			type            TEXT NOT NULL DEFAULT 'group',
			persona_keyword TEXT NOT NULL DEFAULT '',
			message_count   BIGINT NOT NULL DEFAULT 0,
			member_count    BIGINT NOT NULL DEFAULT 0,
			last_ts         BIGINT NOT NULL DEFAULT 0,
			extra           TEXT NOT NULL DEFAULT '{}',
			updated_at      BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id)
		)`,
		`CREATE TABLE IF NOT EXISTS workspace_profile (
			id              BIGSERIAL PRIMARY KEY,
			workspace_id    TEXT NOT NULL UNIQUE,
			platform        TEXT NOT NULL DEFAULT '',
			account_kind    TEXT NOT NULL DEFAULT '',
			account         TEXT NOT NULL DEFAULT '',
			name            TEXT NOT NULL DEFAULT '',
			self_user_id    TEXT NOT NULL DEFAULT '',
			impl            TEXT NOT NULL DEFAULT '',
			identity_scheme TEXT NOT NULL DEFAULT '',
			identity_scope  TEXT NOT NULL DEFAULT '',
			extra           TEXT NOT NULL DEFAULT '{}',
			created_at      BIGINT NOT NULL,
			updated_at      BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS member_info_history (
			id                BIGSERIAL PRIMARY KEY,
			workspace_id      TEXT NOT NULL,
			group_id          TEXT NOT NULL,
			user_id           TEXT NOT NULL,
			name              TEXT NOT NULL DEFAULT '',
			display_name      TEXT NOT NULL DEFAULT '',
			source            TEXT NOT NULL DEFAULT '',
			source_message_id TEXT NOT NULL DEFAULT '',
			extra             TEXT NOT NULL DEFAULT '{}',
			changed_at        BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS group_info_history (
			id                BIGSERIAL PRIMARY KEY,
			workspace_id      TEXT NOT NULL,
			group_id          TEXT NOT NULL,
			name              TEXT NOT NULL DEFAULT '',
			source            TEXT NOT NULL DEFAULT '',
			source_message_id TEXT NOT NULL DEFAULT '',
			extra             TEXT NOT NULL DEFAULT '{}',
			changed_at        BIGINT NOT NULL
		)`,
		// image_notes 是全局图库：不带 workspace_id，业务键是内容哈希 + 字节大小。
		`CREATE TABLE IF NOT EXISTS image_notes (
			id             BIGSERIAL PRIMARY KEY,
			sha256         TEXT NOT NULL,
			byte_size      BIGINT NOT NULL,
			mime           TEXT NOT NULL DEFAULT '',
			width          INTEGER NOT NULL DEFAULT 0,
			height         INTEGER NOT NULL DEFAULT 0,
			animated       INTEGER NOT NULL DEFAULT 0,
			note           TEXT NOT NULL DEFAULT '',
			info_level     TEXT NOT NULL DEFAULT 'unknown',
			has_text       INTEGER NOT NULL DEFAULT 0,
			status         TEXT NOT NULL DEFAULT 'ok',
			attempts       INTEGER NOT NULL DEFAULT 0,
			model          TEXT NOT NULL DEFAULT '',
			prompt_version TEXT NOT NULL DEFAULT '',
			updated_at     BIGINT NOT NULL,
			UNIQUE (sha256, byte_size)
		)`,
		// status：pending 待补 / running 已被某个进程领走（updated_at 当租约） /
		// failed 这次失败、还在重试名额内 / done 补好了 / missing 原始地址没了（终态）。
		`CREATE TABLE IF NOT EXISTS asset_tag_jobs (
			id           BIGSERIAL PRIMARY KEY,
			workspace_id TEXT NOT NULL,
			group_id     TEXT NOT NULL,
			message_id   TEXT NOT NULL,
			asset_index  INTEGER NOT NULL DEFAULT 0,
			kind         TEXT NOT NULL DEFAULT 'image',
			url          TEXT NOT NULL DEFAULT '',
			status       TEXT NOT NULL DEFAULT 'pending',
			attempts     INTEGER NOT NULL DEFAULT 0,
			last_error   TEXT NOT NULL DEFAULT '',
			created_at   BIGINT NOT NULL,
			updated_at   BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id, message_id, asset_index)
		)`,
		`CREATE TABLE IF NOT EXISTS send_ledger (
			id           BIGSERIAL PRIMARY KEY,
			workspace_id TEXT NOT NULL,
			action_id    TEXT NOT NULL,
			message_id   TEXT NOT NULL DEFAULT '',
			text         TEXT NOT NULL DEFAULT '',
			sent         BOOLEAN NOT NULL DEFAULT FALSE,
			send_ok      BOOLEAN NOT NULL DEFAULT FALSE,
			updated_at   BIGINT NOT NULL,
			UNIQUE (workspace_id, action_id)
		)`,
		`CREATE TABLE IF NOT EXISTS alerts (
			id           BIGSERIAL PRIMARY KEY,
			workspace_id TEXT NOT NULL DEFAULT '',
			kind         TEXT NOT NULL,
			detail       TEXT NOT NULL DEFAULT '{}',
			created_at   BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS settings (
			id         BIGSERIAL PRIMARY KEY,
			key        TEXT NOT NULL UNIQUE,
			value      TEXT NOT NULL,
			updated_at BIGINT NOT NULL
		)`,
		// processed_items 记“这条消息已经处理完”，item_id 就是 pipeline.Item.ID
		// （node|key|消息ID）。消息可能被重投：进程重启、入站重推、将来接 MQ 后的
		// 至少一次投递。域处理前查一次，就能把重投变成幂等。
		//
		// 只记“成功之后”，不记“开始处理”：崩溃时宁可重做一次（代价是重复调用），
		// 也不要留下“已认领但没做完”的行——那会把重投彻底拦掉，等于丢消息。
		`CREATE TABLE IF NOT EXISTS processed_items (
			id           BIGSERIAL PRIMARY KEY,
			item_id      TEXT NOT NULL,
			workspace_id TEXT NOT NULL DEFAULT '',
			node         TEXT NOT NULL DEFAULT '',
			created_at   BIGINT NOT NULL,
			UNIQUE (item_id)
		)`,
		`CREATE TABLE IF NOT EXISTS projects (
			id          BIGSERIAL PRIMARY KEY,
			project_id  TEXT NOT NULL UNIQUE,
			name        TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL DEFAULT 'active',
			knowledge   TEXT NOT NULL DEFAULT '{}',
			publish     TEXT NOT NULL DEFAULT '{}',
			extra       TEXT NOT NULL DEFAULT '{}',
			created_at  BIGINT NOT NULL,
			updated_at  BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS project_groups (
			id              BIGSERIAL PRIMARY KEY,
			project_id      TEXT NOT NULL,
			workspace_id    TEXT NOT NULL,
			group_id        TEXT NOT NULL,
			dispatch_admins TEXT NOT NULL DEFAULT '[]',
			created_at      BIGINT NOT NULL,
			updated_at      BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id)
		)`,
		`CREATE TABLE IF NOT EXISTS group_settings (
			id                 BIGSERIAL PRIMARY KEY,
			workspace_id       TEXT NOT NULL,
			group_id           TEXT NOT NULL,
			chat_enabled       INTEGER NOT NULL DEFAULT 0,
			task_enabled       INTEGER NOT NULL DEFAULT 0,
			command_admins     TEXT NOT NULL DEFAULT '[]',
			harness_session_id TEXT NOT NULL DEFAULT '',
			created_at         BIGINT NOT NULL,
			updated_at         BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id)
		)`,
		`CREATE TABLE IF NOT EXISTS workspace_settings (
			id           BIGSERIAL PRIMARY KEY,
			workspace_id TEXT NOT NULL UNIQUE,
			record_only  INTEGER NOT NULL DEFAULT 0,
			created_at   BIGINT NOT NULL,
			updated_at   BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tasks (
			id                 BIGSERIAL PRIMARY KEY,
			task_id            TEXT NOT NULL UNIQUE,
			kind               TEXT NOT NULL DEFAULT 'task',
			project_id         TEXT NOT NULL,
			workspace_id       TEXT NOT NULL,
			group_id           TEXT NOT NULL,
			source_message_id  TEXT NOT NULL,
			requester_id       TEXT NOT NULL,
			requester_name     TEXT NOT NULL DEFAULT '',
			title              TEXT NOT NULL DEFAULT '',
			brief              TEXT NOT NULL,
			status             TEXT NOT NULL DEFAULT 'planning',
			plan               TEXT NOT NULL DEFAULT '',
			plan_version       INTEGER NOT NULL DEFAULT 0,
			doc_name           TEXT NOT NULL DEFAULT '',
			approved_by        TEXT NOT NULL DEFAULT '',
			approved_at        BIGINT NOT NULL DEFAULT 0,
			parent_session_id  TEXT NOT NULL DEFAULT '',
			external_id        TEXT NOT NULL DEFAULT '',
			subagent_name      TEXT NOT NULL DEFAULT '',
			result_summary     TEXT NOT NULL DEFAULT '',
			artifacts          TEXT NOT NULL DEFAULT '[]',
			error              TEXT NOT NULL DEFAULT '',
			usage              TEXT NOT NULL DEFAULT '{}',
			receipt_message_id TEXT NOT NULL DEFAULT '',
			report_message_id  TEXT NOT NULL DEFAULT '',
			created_at         BIGINT NOT NULL,
			started_at         BIGINT NOT NULL DEFAULT 0,
			ended_at           BIGINT NOT NULL DEFAULT 0,
			updated_at         BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id, source_message_id)
		)`,
		`CREATE TABLE IF NOT EXISTS task_events (
			id         BIGSERIAL PRIMARY KEY,
			task_id    TEXT NOT NULL,
			kind       TEXT NOT NULL,
			detail     TEXT NOT NULL DEFAULT '{}',
			created_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS message_files (
			id               BIGSERIAL PRIMARY KEY,
			workspace_id     TEXT NOT NULL,
			group_id         TEXT NOT NULL,
			message_id       TEXT NOT NULL,
			file_index       INTEGER NOT NULL DEFAULT 0,
			sender_id        TEXT NOT NULL DEFAULT '',
			sender_name      TEXT NOT NULL DEFAULT '',
			ts               BIGINT NOT NULL DEFAULT 0,
			file_name        TEXT NOT NULL DEFAULT '',
			mime             TEXT NOT NULL DEFAULT '',
			size             BIGINT NOT NULL DEFAULT 0,
			source_url       TEXT NOT NULL DEFAULT '',
			platform_file_id TEXT NOT NULL DEFAULT '',
			sha256           TEXT NOT NULL DEFAULT '',
			local_path       TEXT NOT NULL DEFAULT '',
			status           TEXT NOT NULL DEFAULT 'pending',
			error            TEXT NOT NULL DEFAULT '',
			fetched_at       BIGINT NOT NULL DEFAULT 0,
			created_at       BIGINT NOT NULL,
			updated_at       BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id, message_id, file_index)
		)`,
		`CREATE TABLE IF NOT EXISTS task_artifacts (
			id               BIGSERIAL PRIMARY KEY,
			artifact_id      TEXT NOT NULL UNIQUE,
			task_id          TEXT NOT NULL,
			project_id       TEXT NOT NULL,
			doc_name         TEXT NOT NULL,
			file_name        TEXT NOT NULL,
			mime             TEXT NOT NULL DEFAULT '',
			size             BIGINT NOT NULL DEFAULT 0,
			sha256           TEXT NOT NULL DEFAULT '',
			local_path       TEXT NOT NULL,
			provider         TEXT NOT NULL DEFAULT 'feishu_docs',
			cloud_doc_id     TEXT NOT NULL DEFAULT '',
			cloud_url        TEXT NOT NULL DEFAULT '',
			permission_scope TEXT NOT NULL DEFAULT '',
			publish_status   TEXT NOT NULL DEFAULT 'pending',
			error            TEXT NOT NULL DEFAULT '',
			created_at       BIGINT NOT NULL,
			published_at     BIGINT NOT NULL DEFAULT 0,
			updated_at       BIGINT NOT NULL,
			UNIQUE (task_id, doc_name)
		)`,
		// schema_meta 只存一行：结构版本。最后插入，保证前面的表都建成功。
		`CREATE TABLE IF NOT EXISTS schema_meta (
			id      INTEGER PRIMARY KEY CHECK (id = 1),
			version INTEGER NOT NULL
		)`,
	}
	for _, statement := range statements {
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("初始化数据库表结构失败：%w", err)
		}
	}

	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_messages_ts ON messages(workspace_id, group_id, ts)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_mention_pending ON messages(workspace_id, group_id, mentions_resolved)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_ref ON messages(workspace_id, group_id, ref_idx)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_reply_to ON messages(workspace_id, group_id, reply_to)`,
		`CREATE INDEX IF NOT EXISTS idx_member_info_history ON member_info_history(workspace_id, group_id, user_id, changed_at)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_member_info_history_source
			ON member_info_history(workspace_id, group_id, user_id, source_message_id)
			WHERE source_message_id <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_group_info_history ON group_info_history(workspace_id, group_id, changed_at)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_group_info_history_source
			ON group_info_history(workspace_id, group_id, source_message_id)
			WHERE source_message_id <> ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_workspace_profile_identity
			ON workspace_profile(platform, account_kind, account)
			WHERE platform <> '' AND account_kind <> '' AND account <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_asset_tag_jobs_pending ON asset_tag_jobs(status, updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_alerts_created ON alerts(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_processed_items_created ON processed_items(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_project_groups_project ON project_groups(project_id)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_project ON tasks(project_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_task_events_task ON task_events(task_id, id)`,
		`CREATE INDEX IF NOT EXISTS idx_message_files_group ON message_files(workspace_id, group_id, ts)`,
		`CREATE INDEX IF NOT EXISTS idx_message_files_sha ON message_files(sha256)`,
		`CREATE INDEX IF NOT EXISTS idx_task_artifacts_task ON task_artifacts(task_id)`,
		`CREATE INDEX IF NOT EXISTS idx_task_artifacts_project ON task_artifacts(project_id)`,
	}
	for _, statement := range indexes {
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("创建数据库索引失败：%w", err)
		}
	}

	if err := createGroupStatTriggers(db); err != nil {
		return err
	}

	if err := db.Exec(`INSERT INTO schema_meta (id, version) VALUES (1, ?)`, schemaVersion).Error; err != nil {
		return fmt.Errorf("写入数据库结构版本失败：%w", err)
	}
	return nil
}

// createGroupStatTriggers 让 messages / members 的新插入自动维护 groups 的计数列。
//
// 用触发器而不是在 Go 里再发一条 UPDATE：插入和计数在同一个语句里原子完成，
// 不多一次往返；而且 AFTER INSERT 只在真的插了新行时触发，
// 重复消息走"先 UPDATE"分支不会把条数算两遍。
//
// PostgreSQL 触发器是"函数 + 绑定"两步。先 UPDATE、没命中再 INSERT，插入撞唯一键
// （并发下另一个连接刚建好同一个群）时捕获 unique_violation 再 UPDATE 一次：
// 这样顺序写入不会为了"试插"白烧序列号，并发下也不会漏计或报错。
func createGroupStatTriggers(db *gorm.DB) error {
	statements := []string{
		`CREATE OR REPLACE FUNCTION trg_messages_group_stats_fn() RETURNS trigger AS $$
		BEGIN
			UPDATE groups SET
				message_count = message_count + 1,
				last_ts = GREATEST(last_ts, NEW.ts),
				updated_at = CAST(EXTRACT(EPOCH FROM now()) AS BIGINT)
			WHERE workspace_id = NEW.workspace_id AND group_id = NEW.group_id;
			IF NOT FOUND THEN
				BEGIN
					INSERT INTO groups
						(workspace_id, group_id, name, type, message_count, member_count, last_ts, extra, updated_at)
					VALUES (
						NEW.workspace_id, NEW.group_id, '',
						CASE WHEN NEW.group_id LIKE 'private:%' THEN 'private' ELSE 'group' END,
						1, 0, NEW.ts, '{}', CAST(EXTRACT(EPOCH FROM now()) AS BIGINT)
					);
				EXCEPTION WHEN unique_violation THEN
					UPDATE groups SET
						message_count = message_count + 1,
						last_ts = GREATEST(last_ts, NEW.ts),
						updated_at = CAST(EXTRACT(EPOCH FROM now()) AS BIGINT)
					WHERE workspace_id = NEW.workspace_id AND group_id = NEW.group_id;
				END;
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql`,
		`DROP TRIGGER IF EXISTS trg_messages_group_stats ON messages`,
		`CREATE TRIGGER trg_messages_group_stats
			AFTER INSERT ON messages
			FOR EACH ROW EXECUTE FUNCTION trg_messages_group_stats_fn()`,
		`CREATE OR REPLACE FUNCTION trg_members_group_stats_fn() RETURNS trigger AS $$
		BEGIN
			UPDATE groups SET member_count = member_count + 1
			WHERE workspace_id = NEW.workspace_id AND group_id = NEW.group_id;
			IF NOT FOUND THEN
				BEGIN
					INSERT INTO groups
						(workspace_id, group_id, name, type, message_count, member_count, last_ts, extra, updated_at)
					VALUES (
						NEW.workspace_id, NEW.group_id, '',
						CASE WHEN NEW.group_id LIKE 'private:%' THEN 'private' ELSE 'group' END,
						0, 1, 0, '{}', CAST(EXTRACT(EPOCH FROM now()) AS BIGINT)
					);
				EXCEPTION WHEN unique_violation THEN
					UPDATE groups SET member_count = member_count + 1
					WHERE workspace_id = NEW.workspace_id AND group_id = NEW.group_id;
				END;
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql`,
		`DROP TRIGGER IF EXISTS trg_members_group_stats ON members`,
		`CREATE TRIGGER trg_members_group_stats
			AFTER INSERT ON members
			FOR EACH ROW EXECUTE FUNCTION trg_members_group_stats_fn()`,
	}
	for _, statement := range statements {
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("创建群统计触发器失败：%w", err)
		}
	}
	return nil
}

// tableExists 表在不在（建库前的“这是不是空库”判断用）。
func tableExists(db *gorm.DB, table string) bool {
	var count int
	if err := db.Raw(`SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = ?`, table).Scan(&count).Error; err != nil {
		return false
	}
	return count > 0
}
