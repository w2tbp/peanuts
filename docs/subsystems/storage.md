# 存储子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：SQLite 连接与 PRAGMA、嵌入式迁移（`schema_migrations`）、各领域表的持久化实现（messages、sessions、settings、memory、usage、jobs、media、peer_state、extensions）、FTS5 探测与降级标志、数据库备份/恢复底层支持。
- **不负责**：切片/检索融合/巩固等纯逻辑（`memory`）；备份 zip 打包与校验流程编排（`backup`）；配置合并策略（`config`）。
- **源码**：
  - `internal/storage/sqlite.go`：`DB`、`Open`、`Close`（`*sql.DB` 唯一持有者）、`migrate`、`loadMigrations`、`FTSEnabled`。
  - `internal/storage/migrations/*.sql`：编号 `001_init` 至 `013_kb_fts`。
  - `internal/storage/sessions.go`、`settings.go`、`memory*.go`、`kb.go`、`usage*.go`、`jobs.go`、`media.go`、`peer_state.go`、`extensions.go`、`backup.go`、`sqlite.go`。
  - `internal/backup/`：`backup.go`、`manager.go`、`restore.go`、`io.go`（数据备份与恢复服务）。
  - `internal/usage/usage.go`：用量模型（无持久化逻辑）。

## 2. 运行时路径

1. 启动：`App.New` 调用 `storage.Open(path)` → 设置 WAL、`busy_timeout=5000`、`foreign_keys=ON`、`synchronous=NORMAL`（单写连接池）→ 按内嵌顺序执行未应用迁移，记录 `schema_migrations` → 探测 FTS5。
2. 领域访问：各领域包只调用 `internal/storage` 暴露的接口/方法，不直接持有 `*sql.DB`。
3. 备份：管理台 `POST /api/v1/backups` → `backup.Manager` 用 `VACUUM INTO` 生成一致性快照，并打包 `config.yaml` + `persona/` + `stickers/` 为 zip；恢复先校验清单/数据库可打开/归档路径安全，覆盖前自动创建 pre-restore 备份，恢复后提示重启生效。

## 3. 状态与存储

- 连接参数：WAL、`busy_timeout=5000`、`foreign_keys=ON`、`synchronous=NORMAL`；单写连接，中小负载足够。
- 迁移文件：`001_init`（核心表）、`002_mem_fts`（FTS5 触发器）、`003_message_compacted`、`004_media_ledger_index`、`005_mem_chunks_session`、`006_usage_created_at`、`007_mem_facts_index`、`008_mem_chunk_cursors`、`009_mem_layers`、`010_peer_state`、`011_extensions`、`012_kb`（知识库文档与切片表）、`013_kb_fts`（知识库 FTS5 trigram 虚拟表与触发器）。
- 核心表：
  - `meta`、`settings(key, value_json, updated_at)`。
  - `sessions(id, channel_id, scope, peer_id, title, model, preset, epoch, created_at, updated_at)`，唯一约束 `(channel_id, scope, peer_id)`。
  - `messages(id, channel_id, session_id, epoch, role, sender_id, sender_name, content, msg_id, reply_to, meta_json, created_at)`；索引 `(session_id, epoch, id)` 与 `(channel_id, msg_id)` 唯一索引。
  - `peer_prefs`：早期预留兼容表，当前不读写。
  - `mem_chunks`（`vector BLOB`、`dims`、`embed_model`、`status`、`kind`）、`mem_chunks_fts`（FTS5 trigram，触发器同步，异常时降级 LIKE）、`mem_facts`、`mem_diary`、`mem_edges`、`mem_chunk_cursors`。
  - `usage_logs`（provider/model/input/output/cached/duration_ms/error）。
  - `media_ledger`（`url_hash`、`path`、`size`、`mime`、`expires_at`）。
  - `jobs(id, kind, spec_json, enabled, last_run_at, next_run_at, ...)`。
  - `peer_state`（最近用户/机器人/晚安/主动时间、`silent_until`、`rhythm`）、`proactive_log`。
  - `extensions(name, spec_json, created_at, updated_at)`。
  - `kb_docs`（文档元数据、SHA-256 `content_hash`、章节/切片计数与 `indexing`/`ready`/`failed` 状态）、`kb_chunks`（按 `(kb_id, chapter_num)` 与 `(doc_id, chunk_index)` 索引，含 `vector BLOB`、`embed_model`、`dims`）、`kb_chunks_fts`（FTS5 trigram 虚拟表，不可用时自动降级 LIKE，与 `mem_chunks` 隐私隔离表独立）。

## 4. 约束与失败行为

- 架构硬规则：`database/sql` 仅允许出现在 `internal/storage/`，其余包不得直接操作 SQL 连接。
- 迁移只增不改：已发布的 `internal/storage/migrations/*.sql` 不可修改，结构变更一律新增递增编号迁移。
- 读失败 = 未知，不是空：读取失败保留原值并向上报错，不得当作空值覆盖写回。
- FTS5 不可用时 `FTSEnabled()` 为 false，检索自动降级为 LIKE；向量/关键词召回仍以 peer 过滤 + active 状态为前提。
- 备份不含媒体缓存、日志与 `admin.token`；恢复失败不得破坏现有数据库（校验先行 + pre-restore 备份）。
- 严禁把 SQLite 数据库文件、日志、本地配置提交到 git。

## 5. 验证

- 测试：`internal/storage/storage_test.go`、`admin_test.go`、`backup_test.go`、`memory_test.go`、`memory_facts_test.go`、`memory_layers_test.go`、`kb_test.go`、`media_test.go`、`usage_test.go`、`usage_trend` 相关、`schedule_test.go`、`extensions_test.go`、`internal/backup/backup_test.go`、`restore_test.go`。
- 最小命令：`go test ./internal/storage ./internal/backup`。
