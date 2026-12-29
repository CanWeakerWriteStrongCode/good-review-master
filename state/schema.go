package state

// 本文件只管"表长什么样、怎么把一份空库建出来"。
// 读写各表的代码在 messages.go / images.go / anchors.go / directory.go /
// persona.go / jobs.go / ops.go，一张表一个文件。
//
// 方言是 PostgreSQL（PG 14+）。版本记在 schema_meta 表里（原来的 PRAGMA user_version）。

import (
	"fmt"

	"good-review-master/logutil"

	"gorm.io/gorm"
)

const (
	// schemaVersion 当前表结构版本，写在 schema_meta.version 里。
	//
	// 改表结构时把它 +1：只新增表/索引时，把 IF NOT EXISTS 的 DDL 写进 migrate 的
	// statements/indexes，旧库会在启动时原地补齐；若修改已有表的列或需要一次性修数据，
	// 需要另外补显式迁移步骤。
	schemaVersion = 32

	// minUpgradeVersion 支持原地升级的最低 PostgreSQL 结构版本。
	// PostgreSQL 结构从 20 开始，更旧的版本没有可靠的列定义，按要求重建。
	minUpgradeVersion = 20
)

// migrate 创建空库，或把旧版结构原地增量升级到 schemaVersion。
//
// 整个建表/升级在单个事务里执行，并用事务级咨询锁串行化多进程同时启动；
// 只做可重复执行的加法（CREATE TABLE/INDEX IF NOT EXISTS、重建触发器），
// 成功后把 schema_meta.version 更新为当前版本；失败整体回滚，版本号不变。
// 版本高于当前程序的库直接拒绝（旧程序不认识新结构，不能继续写）。
func migrate(db *gorm.DB, where string) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// 事务级咨询锁：多进程同时启动时只让一个执行建表/升级，其余等锁后读到新版本直接返回。
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?)`, int64(0x676f6f645f726576)).Error; err != nil {
			return fmt.Errorf("获取数据库结构迁移锁失败：%w", err)
		}

		var metaExists bool
		if err := tx.Raw(`SELECT to_regclass('schema_meta') IS NOT NULL`).Scan(&metaExists).Error; err != nil {
			return fmt.Errorf("读取数据库结构版本失败：%w", err)
		}
		version := 0
		if metaExists {
			var versions []int
			if err := tx.Raw(`SELECT version FROM schema_meta WHERE id = 1`).Scan(&versions).Error; err != nil {
				return fmt.Errorf("读取数据库结构版本失败：%w", err)
			}
			if len(versions) > 0 {
				version = versions[0]
			}
			if version == schemaVersion {
				return nil
			}
			if version > schemaVersion {
				return fmt.Errorf("数据库 %s 的结构版本（version=%d）高于当前程序支持的 %d，请升级程序后再启动",
					where, version, schemaVersion)
			}
			if version > 0 && version < minUpgradeVersion {
				return fmt.Errorf("数据库 %s 是旧版结构（version=%d，当前 %d），不支持从该版本原地升级："+
					"请重建数据库后重启", where, version, schemaVersion)
			}
			// schema_meta 存在但没有版本行、却已有业务表：来源不明，不猜结构。
			if version == 0 && tableExists(tx, "messages") {
				return fmt.Errorf("数据库 %s 已有旧结构（schema_meta 缺少版本记录），不支持原地升级："+
					"请重建数据库后重启", where)
			}
		} else if tableExists(tx, "messages") {
			// 没有版本表但已经有业务表，也算旧结构，无法判断列定义。
			return fmt.Errorf("数据库 %s 已有旧结构（缺少 schema_meta），不支持原地升级："+
				"请重建数据库后重启", where)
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
			kind               TEXT NOT NULL DEFAULT 'task',
			project_id         TEXT NOT NULL,
			workspace_id       TEXT NOT NULL,
			group_id           TEXT NOT NULL,
			source_message_id  TEXT NOT NULL,
			requester_id       BIGINT NOT NULL DEFAULT 0,
			requester_name     TEXT NOT NULL DEFAULT '',
			title              TEXT NOT NULL DEFAULT '',
			brief              TEXT NOT NULL,
			status             TEXT NOT NULL DEFAULT 'planning',
			plan               TEXT NOT NULL DEFAULT '',
			plan_version       INTEGER NOT NULL DEFAULT 0,
			doc_name           TEXT NOT NULL DEFAULT '',
			approved_by        BIGINT NOT NULL DEFAULT 0,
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
			task_id    BIGINT NOT NULL,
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
			`CREATE TABLE IF NOT EXISTS message_images (
			id           BIGSERIAL PRIMARY KEY,
			workspace_id TEXT NOT NULL,
			group_id     TEXT NOT NULL,
			message_id   TEXT NOT NULL,
			asset_index  INTEGER NOT NULL DEFAULT 0,
			sender_id    TEXT NOT NULL DEFAULT '',
			sender_name  TEXT NOT NULL DEFAULT '',
			ts           BIGINT NOT NULL DEFAULT 0,
			url          TEXT NOT NULL DEFAULT '',
			file_name    TEXT NOT NULL DEFAULT '',
			mime         TEXT NOT NULL DEFAULT '',
			size         BIGINT NOT NULL DEFAULT 0,
			width        INTEGER NOT NULL DEFAULT 0,
			height       INTEGER NOT NULL DEFAULT 0,
			sha256       TEXT NOT NULL DEFAULT '',
			local_path   TEXT NOT NULL DEFAULT '',
			status       TEXT NOT NULL DEFAULT 'pending',
			error        TEXT NOT NULL DEFAULT '',
			fetched_at   BIGINT NOT NULL DEFAULT 0,
			created_at   BIGINT NOT NULL,
			updated_at   BIGINT NOT NULL,
			UNIQUE (workspace_id, group_id, message_id, asset_index)
		)`,
			`CREATE TABLE IF NOT EXISTS task_artifacts (
			id               BIGSERIAL PRIMARY KEY,
			artifact_id      TEXT NOT NULL UNIQUE,
			task_id          BIGINT NOT NULL,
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
			// 云 Harness 平台多租户模型（v24 新增，纯加法）：平台表只存 tenant_id/app_id，
			// 不感知 good-review 的群/项目业务语义；默认租户/App 在平台启动时 seed。
			`CREATE TABLE IF NOT EXISTS tenants (
			id         TEXT PRIMARY KEY,
			name       TEXT NOT NULL DEFAULT '',
			status     TEXT NOT NULL DEFAULT 'active',
			created_at BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS apps (
			id          TEXT NOT NULL,
			tenant_id   TEXT NOT NULL REFERENCES tenants(id),
			name        TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL DEFAULT 'active',
			created_at  BIGINT NOT NULL,
			PRIMARY KEY (tenant_id, id)
		)`,
			// 云 Harness 平台会话/Run/事件模型（v25 新增，纯加法）。
			`CREATE TABLE IF NOT EXISTS platform_sessions (
			id                 BIGSERIAL PRIMARY KEY,
			session_id         TEXT NOT NULL UNIQUE,
			tenant_id          TEXT NOT NULL,
			app_id             TEXT NOT NULL,
			session_key        TEXT NOT NULL,
			external_ref       TEXT NOT NULL DEFAULT '',
			template_id        TEXT NOT NULL DEFAULT '',
			status             TEXT NOT NULL DEFAULT 'creating',
			sandbox_id         TEXT NOT NULL DEFAULT '',
			workspace_dir      TEXT NOT NULL DEFAULT '',
			harness_session_id TEXT NOT NULL DEFAULT '',
			workspace_key      TEXT NOT NULL DEFAULT '',
			metadata_json      TEXT NOT NULL DEFAULT '{}',
			created_at         BIGINT NOT NULL,
			updated_at         BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS platform_runs (
			id              BIGSERIAL PRIMARY KEY,
			run_id          TEXT NOT NULL UNIQUE,
			queue_seq       BIGSERIAL UNIQUE,
			session_id      TEXT NOT NULL,
			status          TEXT NOT NULL DEFAULT 'queued',
			input_json      TEXT NOT NULL DEFAULT '{}',
			result_json     TEXT NOT NULL DEFAULT '{}',
			error           TEXT NOT NULL DEFAULT '',
			idempotency_key TEXT NOT NULL DEFAULT '',
			started_at      BIGINT NOT NULL DEFAULT 0,
			finished_at     BIGINT NOT NULL DEFAULT 0,
			created_at      BIGINT NOT NULL,
			updated_at      BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS platform_session_events (
			id           BIGSERIAL PRIMARY KEY,
			session_id   TEXT NOT NULL,
			run_id       TEXT NOT NULL DEFAULT '',
			seq          BIGINT NOT NULL,
			type         TEXT NOT NULL,
			payload_json TEXT NOT NULL DEFAULT '{}',
			created_at   BIGINT NOT NULL
		)`,
			// 云 Harness 平台模板/知识源/审计/产物（v26 新增，纯加法）。
			`CREATE TABLE IF NOT EXISTS platform_templates (
			id               BIGSERIAL PRIMARY KEY,
			template_id      TEXT NOT NULL UNIQUE,
			tenant_id        TEXT NOT NULL DEFAULT '',
			name             TEXT NOT NULL,
			version          INTEGER NOT NULL,
			image            TEXT NOT NULL,
			entrypoint_json  TEXT NOT NULL DEFAULT '[]',
			presets_json     TEXT NOT NULL DEFAULT '{}',
			resources_json   TEXT NOT NULL DEFAULT '{}',
			playbook_json    TEXT NOT NULL DEFAULT '{}',
			sandbox_json     TEXT NOT NULL DEFAULT '{}',
			status           TEXT NOT NULL DEFAULT 'active',
			created_at       BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS platform_knowledge_sources (
			id               BIGSERIAL PRIMARY KEY,
			source_id        TEXT NOT NULL UNIQUE,
			tenant_id        TEXT NOT NULL,
			app_id           TEXT NOT NULL,
			type             TEXT NOT NULL,
			name             TEXT NOT NULL,
			config_encrypted TEXT NOT NULL,
			status           TEXT NOT NULL DEFAULT 'active',
			created_at       BIGINT NOT NULL,
			updated_at       BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS platform_audit_logs (
			id          BIGSERIAL PRIMARY KEY,
			tenant_id   TEXT NOT NULL DEFAULT '',
			app_id      TEXT NOT NULL DEFAULT '',
			session_id  TEXT NOT NULL DEFAULT '',
			actor       TEXT NOT NULL DEFAULT '',
			action      TEXT NOT NULL,
			target      TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL DEFAULT 'success',
			detail_json TEXT NOT NULL DEFAULT '{}',
			created_at  BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS platform_artifacts (
			id          BIGSERIAL PRIMARY KEY,
			artifact_id TEXT NOT NULL UNIQUE,
			session_id  TEXT NOT NULL,
			name        TEXT NOT NULL,
			storage_key TEXT NOT NULL,
			size_bytes  BIGINT NOT NULL DEFAULT 0,
			created_at  BIGINT NOT NULL
		)`,
			// 云 Harness 平台 API Key / Webhook / 用量（v27 新增，纯加法）。
			`CREATE TABLE IF NOT EXISTS platform_api_keys (
			id           BIGSERIAL PRIMARY KEY,
			api_key_id   TEXT NOT NULL UNIQUE,
			tenant_id    TEXT NOT NULL,
			app_id       TEXT NOT NULL,
			name         TEXT NOT NULL,
			key_hash     TEXT NOT NULL,
			prefix       TEXT NOT NULL DEFAULT '',
			scopes_json  TEXT NOT NULL DEFAULT '[]',
			expires_at   BIGINT NOT NULL DEFAULT 0,
			last_used_at BIGINT NOT NULL DEFAULT 0,
			status       TEXT NOT NULL DEFAULT 'active',
			created_at   BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS platform_webhooks (
			id               BIGSERIAL PRIMARY KEY,
			webhook_id       TEXT NOT NULL UNIQUE,
			tenant_id        TEXT NOT NULL,
			app_id           TEXT NOT NULL,
			url              TEXT NOT NULL,
			secret_encrypted TEXT NOT NULL,
			events_json      TEXT NOT NULL DEFAULT '[]',
			status           TEXT NOT NULL DEFAULT 'active',
			created_at       BIGINT NOT NULL,
			updated_at       BIGINT NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS platform_usage_records (
			id          BIGSERIAL PRIMARY KEY,
			tenant_id   TEXT NOT NULL,
			app_id      TEXT NOT NULL,
			session_id  TEXT NOT NULL DEFAULT '',
			metric      TEXT NOT NULL,
			value       DOUBLE PRECISION NOT NULL DEFAULT 0,
			unit        TEXT NOT NULL DEFAULT '',
			recorded_at BIGINT NOT NULL
		)`,
			// 云 Harness 平台远程沙箱实例与快照（v28 新增，纯加法）。
			`CREATE TABLE IF NOT EXISTS platform_sandbox_instances (
			id           BIGSERIAL PRIMARY KEY,
			sandbox_id   TEXT NOT NULL UNIQUE,
			session_id   TEXT NOT NULL,
			provider   TEXT NOT NULL,
			provider_ref TEXT NOT NULL DEFAULT '',
			status     TEXT NOT NULL DEFAULT 'running',
			endpoint   TEXT NOT NULL DEFAULT '',
			image      TEXT NOT NULL DEFAULT '',
			started_at BIGINT NOT NULL DEFAULT 0,
			stopped_at BIGINT NOT NULL DEFAULT 0,
			reason     TEXT NOT NULL DEFAULT '',
			expires_at BIGINT NOT NULL DEFAULT 0,
			updated_at BIGINT NOT NULL DEFAULT 0
		)`,
			`CREATE TABLE IF NOT EXISTS platform_snapshots (
			id           BIGSERIAL PRIMARY KEY,
			snapshot_id  TEXT NOT NULL UNIQUE,
			session_id   TEXT NOT NULL,
			provider     TEXT NOT NULL,
			provider_ref TEXT NOT NULL DEFAULT '',
			size_bytes   BIGINT NOT NULL DEFAULT 0,
			expires_at   BIGINT NOT NULL DEFAULT 0,
			created_at   BIGINT NOT NULL
		)`,
			// 云 Harness 平台多租户配额与 Webhook 重试上限（v29 新增，纯加法）。
			`CREATE TABLE IF NOT EXISTS platform_quotas (
			id                       BIGSERIAL PRIMARY KEY,
			tenant_id                TEXT NOT NULL,
			app_id                   TEXT NOT NULL DEFAULT '',
			max_concurrent_sessions  INT NOT NULL DEFAULT 0,
			max_concurrent_sandboxes INT NOT NULL DEFAULT 0,
			max_session_ttl_seconds  INT NOT NULL DEFAULT 0,
			max_cpu_millicores       INT NOT NULL DEFAULT 0,
			max_memory_mb            INT NOT NULL DEFAULT 0,
			api_qps                  DOUBLE PRECISION NOT NULL DEFAULT 0,
			max_webhook_attempts     INT NOT NULL DEFAULT 0,
			updated_at               BIGINT NOT NULL DEFAULT 0,
			UNIQUE (tenant_id, app_id)
		)`,
			`ALTER TABLE platform_webhooks ADD COLUMN IF NOT EXISTS max_attempts INT NOT NULL DEFAULT 0`,
			// schema_meta 只存一行：结构版本。最后插入，保证前面的表都建成功。
			`CREATE TABLE IF NOT EXISTS schema_meta (
			id      INTEGER PRIMARY KEY CHECK (id = 1),
			version INTEGER NOT NULL
		)`,
		}
		for _, statement := range statements {
			if err := tx.Exec(statement).Error; err != nil {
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
			`CREATE INDEX IF NOT EXISTS idx_message_images_group ON message_images(workspace_id, group_id, ts)`,
			`CREATE INDEX IF NOT EXISTS idx_message_images_sha ON message_images(sha256)`,
			`CREATE INDEX IF NOT EXISTS idx_task_artifacts_task ON task_artifacts(task_id)`,
			`CREATE INDEX IF NOT EXISTS idx_task_artifacts_project ON task_artifacts(project_id)`,
			`CREATE INDEX IF NOT EXISTS idx_apps_tenant ON apps(tenant_id)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_sessions_key ON platform_sessions(tenant_id, app_id, session_key)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_sessions_tenant_updated ON platform_sessions(tenant_id, app_id, updated_at)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_runs_idem ON platform_runs(session_id, idempotency_key) WHERE idempotency_key <> ''`,
			`CREATE INDEX IF NOT EXISTS idx_platform_runs_session_created ON platform_runs(session_id, created_at)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_runs_status ON platform_runs(status)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_session_events_seq ON platform_session_events(session_id, seq)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_templates_ver ON platform_templates(tenant_id, name, version)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_templates_tenant ON platform_templates(tenant_id, name, status)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_knowledge_sources_name ON platform_knowledge_sources(tenant_id, app_id, type, name)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_knowledge_sources_app ON platform_knowledge_sources(tenant_id, app_id, status)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_audit_logs_tenant_time ON platform_audit_logs(tenant_id, created_at)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_audit_logs_session_time ON platform_audit_logs(session_id, created_at)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_artifacts_session ON platform_artifacts(session_id, created_at)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_api_keys_hash ON platform_api_keys(key_hash)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_api_keys_tenant ON platform_api_keys(tenant_id, app_id, created_at)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_webhooks_tenant ON platform_webhooks(tenant_id, app_id, status)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_usage_tenant_time ON platform_usage_records(tenant_id, app_id, recorded_at)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_sandbox_session ON platform_sandbox_instances(session_id, status)`,
			`CREATE INDEX IF NOT EXISTS idx_platform_sandbox_status ON platform_sandbox_instances(status)`,
		}
		for _, statement := range indexes {
			if err := tx.Exec(statement).Error; err != nil {
				return fmt.Errorf("创建数据库索引失败：%w", err)
			}
		}

		if err := createGroupStatTriggers(tx); err != nil {
			return err
		}

		// v22：工作区从二维 projects/<project_id>/ 切成群窗口三维目录；
		// v23：群窗口目录段由平台 group_id 改成群短号 g<groups.id>（如 g12）。
		// 旧根会话的 cwd 固定在旧路径，开发阶段不保留旧会话，一次性清空映射，
		// 由插件在下次收到群消息时按新窗口重建根会话。
		if version > 0 && version < 23 {
			if err := tx.Exec(`UPDATE group_settings SET harness_session_id = '' WHERE harness_session_id <> ''`).Error; err != nil {
				return fmt.Errorf("清理旧 harness 会话映射失败：%w", err)
			}
		}

		// v30：tasks 去掉 task_id 业务键，关联列改 BIGINT（tasks.id）；requester_id/approved_by
		// 改存 members.id。开发阶段不保留旧任务数据，直接清空后原地改列。
		if version > 0 && version < 30 {
			for _, stmt := range []string{
				`DELETE FROM task_artifacts`,
				`DELETE FROM task_events`,
				`DELETE FROM tasks`,
				`ALTER TABLE tasks DROP COLUMN IF EXISTS task_id`,
				`ALTER TABLE tasks ALTER COLUMN requester_id DROP DEFAULT`,
				`ALTER TABLE tasks ALTER COLUMN approved_by DROP DEFAULT`,
				`ALTER TABLE tasks ALTER COLUMN requester_id TYPE BIGINT USING 0`,
				`ALTER TABLE tasks ALTER COLUMN approved_by TYPE BIGINT USING 0`,
				`ALTER TABLE tasks ALTER COLUMN requester_id SET DEFAULT 0`,
				`ALTER TABLE tasks ALTER COLUMN approved_by SET DEFAULT 0`,
				`ALTER TABLE task_events ALTER COLUMN task_id DROP DEFAULT`,
				`ALTER TABLE task_events ALTER COLUMN task_id TYPE BIGINT USING 0`,
				`ALTER TABLE task_artifacts ALTER COLUMN task_id DROP DEFAULT`,
				`ALTER TABLE task_artifacts ALTER COLUMN task_id TYPE BIGINT USING 0`,
			} {
				if err := tx.Exec(stmt).Error; err != nil {
					return fmt.Errorf("迁移 v30 任务表结构失败：%w", err)
				}
			}
		}

		// v31：platform_* 表统一补自增主键 id（仅作表内行号，方便查看）；原来叫 id 的业务键列
		// 改名为语义列（session_id / run_id / template_id / ...），外联仍用原业务值。已有数据原地改列。
		if version > 0 && version < 31 {
			for _, item := range [][2]string{
				{"platform_sessions", "session_id"},
				{"platform_runs", "run_id"},
				{"platform_templates", "template_id"},
				{"platform_knowledge_sources", "source_id"},
				{"platform_artifacts", "artifact_id"},
				{"platform_api_keys", "api_key_id"},
				{"platform_webhooks", "webhook_id"},
				{"platform_sandbox_instances", "sandbox_id"},
				{"platform_snapshots", "snapshot_id"},
			} {
				table, col := item[0], item[1]
				// 只有旧结构（id 是 TEXT 业务键）才需要改列；新结构或重复升级跳过。
				var idType string
				if err := tx.Raw(`SELECT data_type FROM information_schema.columns
					WHERE table_schema = current_schema() AND table_name = ? AND column_name = 'id'`, table).Scan(&idType).Error; err != nil {
					return fmt.Errorf("读取 v31 平台表 %s 结构失败：%w", table, err)
				}
				if idType != "text" {
					continue
				}
				for _, stmt := range []string{
					fmt.Sprintf(`ALTER TABLE %s RENAME COLUMN id TO %s`, table, col),
					fmt.Sprintf(`ALTER TABLE %s DROP CONSTRAINT %s_pkey`, table, table),
					fmt.Sprintf(`ALTER TABLE %s ADD COLUMN id BIGSERIAL PRIMARY KEY`, table),
					fmt.Sprintf(`ALTER TABLE %s ADD CONSTRAINT uq_%s_%s UNIQUE (%s)`, table, table, col, col),
				} {
					if err := tx.Exec(stmt).Error; err != nil {
						return fmt.Errorf("迁移 v31 平台表 %s 失败：%w", table, err)
					}
				}
			}
			var quotaIDType string
			if err := tx.Raw(`SELECT data_type FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = 'platform_quotas' AND column_name = 'id'`).Scan(&quotaIDType).Error; err != nil {
				return fmt.Errorf("读取 v31 platform_quotas 结构失败：%w", err)
			}
			if quotaIDType == "" {
				for _, stmt := range []string{
					`ALTER TABLE platform_quotas DROP CONSTRAINT platform_quotas_pkey`,
					`ALTER TABLE platform_quotas ADD COLUMN id BIGSERIAL PRIMARY KEY`,
					`ALTER TABLE platform_quotas ADD CONSTRAINT uq_platform_quotas_tenant_app UNIQUE (tenant_id, app_id)`,
				} {
					if err := tx.Exec(stmt).Error; err != nil {
						return fmt.Errorf("迁移 v31 platform_quotas 失败：%w", err)
					}
				}
			}
		}

		// v32：外部工作区键与沙箱空闲到期时间（开发阶段直接清空旧沙箱台账，代码只按 expires_at 判过期）。
		if version > 0 && version < 32 {
			for _, stmt := range []string{
				`ALTER TABLE platform_sandbox_instances ADD COLUMN IF NOT EXISTS expires_at BIGINT NOT NULL DEFAULT 0`,
				`ALTER TABLE platform_sessions ADD COLUMN IF NOT EXISTS workspace_key TEXT NOT NULL DEFAULT ''`,
				`CREATE INDEX IF NOT EXISTS idx_platform_sessions_workspace_key ON platform_sessions(workspace_key)`,
				`DELETE FROM platform_sandbox_instances`,
			} {
				if err := tx.Exec(stmt).Error; err != nil {
					return fmt.Errorf("迁移 v32 沙箱生命周期/工作区字段失败：%w", err)
				}
			}
		}

		// workspace_key 索引必须在老库完成 ADD COLUMN 之后创建（新库基础 DDL 已带该列），统一放在这里建。
		if err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_platform_sessions_workspace_key ON platform_sessions(workspace_key)`).Error; err != nil {
			return fmt.Errorf("创建 workspace_key 索引失败：%w", err)
		}

		// 空库插入版本行；旧库则把版本号推进到当前版本（失败会随事务回滚）。
		if err := tx.Exec(`INSERT INTO schema_meta (id, version) VALUES (1, ?)
			ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version`, schemaVersion).Error; err != nil {
			return fmt.Errorf("写入数据库结构版本失败：%w", err)
		}
		if version > 0 && version != schemaVersion {
			logutil.Info("数据库结构已原地升级", "database", where, "from", version, "to", schemaVersion)
		}
		return nil
	})
}

// CurrentSchemaVersion 返回当前程序支持的数据库结构版本。
// 供迁移工具等外部命令校验目标库版本，避免在 schema.go 之外硬编码版本号。
func CurrentSchemaVersion() int { return schemaVersion }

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
