# 人格、世界书与记忆子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：人格文件加载与热更新、lessons 拼接、世界书关键词注入、梗图积极度档位改写；长期记忆切片/检索/巩固/遗忘；梗图库索引与分级匹配。
- **不负责**：提示词最终拼装与工具循环（agent）；SQL 执行（storage）；记忆工具协议（tool）。
- **源码**：
  - `internal/persona/persona.go`：`FileLoader`、`Load`/`LoadWithLevel`/`LoadWithLevelText`、`ParseStickerLevels`、`ApplyStickerLevel`、`worldbook`、`parseWorldbook`。
  - `internal/memory/`：`service.go`（`NewService`、`Recall`、`EnqueueBackfill`、`BackfillSession`、`BackfillVectors`、`Run`、`runDue`）、`chunking.go`、`retrieval.go`、`embedder.go`、`consolidate.go`、`facts.go`、`types.go`。
  - `internal/sticker/`：`library.go`、`edit.go`。
  - `internal/tool/`：`recall.go`、`memorynote.go`、`memorysearch.go`、`stickersend.go`。
  - `internal/app/admin.go`：`PersonaView`/`ReadPersonaFile`/`WritePersonaFile`/`DeletePersonaFile`（带 `channelID`）、`MemorySearch`/`MemoryStats`/`DeleteMemoryPeer`/`ConsolidateMemory`/`ForgetPeer`；`admin_media.go`：梗图管理；`bots.go`：`botPersonaRouter`、`personaPathsFor`、`channelRules`。
  - `internal/agent/runtime.go`：`buildSystem` 组装顺序（人格/lessons → 世界书 → 梗图概览 → `<memory>` → `[当前会话]` → 历史 → 按需指令块）。

## 2. 运行时路径

1. 人格/世界书：`agent.Runtime` 按 `req.Session.ChannelID` 经 `PersonaFor` 选 `botPersonaRouter.For(channelID)` 的 `FileLoader`，按 `mtime+size` 缓存读取人格文件；bot 文件在 `data/bots/<id>/persona/`，缺失的文件/目录回退全局 `persona/`，每个 bot 一个缓存条目，写入/删除后清缓存。世界书以当前用户输入做大小写不敏感子串匹配，`scope` 为 `all|c2c|group`，命中按 `# 世界书\n\n### <名>\n<body>` 注入。
2. 记忆写入：回合结束后 `EnqueueBackfill(sessionID)`；后台 `Service.Run` 每 10 分钟兜底补齐；`chunking.go` 按回合/30 分钟/1200 字切片，写入 `mem_chunks` 与 FTS/向量。
3. 记忆召回：`Service.Recall` 先按 `(channel_id, scope, peer_id)` 过滤 `status=active`，关键词档（FTS5 + LIKE）与向量档（按 peer 流式扫描、TopK 最小堆、`VectorFloor=0.45`）经 RRF(k=60) 融合；`recall` 工具与 system `<memory>` 块消费。
4. 巩固与遗忘：`RunConsolidation` 按 `memory.consolidate.schedule`（默认 `0 4 * * *`）或 `POST /api/v1/memory/consolidate` 触发（打分、抽三元组、写日记）；`/forget` 与 `DELETE /api/v1/memory/peer/{id}` 走 break/archive/delete 三档。
5. 梗图：`sticker.Library` 扫描 `data/stickers`，system 仅注入分类概览；`sticker_send` 按序号/标签发送；积极度 `off|quiet|normal|active` 由 `StickerLevelFor(channelID)` 取 `channelRules(channelID).StickerLevel`（全局 `rules.sticker_level` 被 `channels.<id>.rules.sticker_level` 覆盖时以专属值为准），再由人格文件改写。唤醒词表同理经 `WakeOptions.WordsFor` 按机器人取 `channelRules`。

## 3. 状态与存储

- 文件：全局默认 `data/persona/{direct.md,group.md,sticker-levels.md}`、`persona/lessons/*.md`、`persona/worldbook/*.md`；每 bot 覆盖 `data/bots/<id>/persona/` 下同名结构；`data/stickers/<分类>/<文件名>`（+ `.tags`）。
- SQLite：`messages`（原转录）、`mem_chunks`（含 `vector BLOB`、`embed_model`、`dims`、`status`）、`mem_chunk_cursors`（增量回填游标）、`mem_facts`、`mem_diary`、`mem_edges`、FTS5 索引（迁移 `002_mem_fts`、`005`、`007`、`008`、`009`）。
- 内存：`botPersonaRouter` 按 `channelID` 缓存 `FileLoader`（签名含各文件路径，文件新增/删除后立即重建）；`memory.Service` 降级告警一次性标记。

## 4. 约束与失败行为

- 隐私边界硬不变量：只召回同 `(channel_id, scope, peer_id)` 且 `status=active` 的记录；`scope=global` 跨群事实必须 `shared=true`；无法归属的 chunk 写入 `unattributed`，只入索引永不可召回。`channel_id` 即机器人 ID，因此会话、`messages`、`mem_chunks`、`mem_facts`、`peer_state` 天然按机器人隔离。
- `embedder.type=none` 或 Embedder 不可达时自动降级纯 FTS5 关键词档，仅告警一次，恢复后自动回到 hybrid；向量维度/模型变更整库重建，不混存。
- 切片只取 `user`/`assistant`/`context`；`tool`/`summary`/`system` 不入记忆。
- 世界书缺少合法 front matter / 关键词 / scope 时跳过；人格文件热加载失败保留已有缓存并记日志，不覆盖写回。
- 梗图全量清单不塞 prompt；删除/归档通过管理端显式确认。

## 5. 验证

- 测试：`internal/persona/persona_test.go`、`internal/memory/chunking_test.go`、`retrieval_test.go`、`embedder_test.go`、`consolidate_test.go`、`facts_test.go`、`service_test.go`、`internal/sticker/library_test.go`、`edit_test.go`、`internal/app/persona_test.go`、`multibot_test.go`、`memory_test.go`、`sticker_test.go`、`internal/tool/recall_test.go`、`memorynote_test.go`、`memorysearch_test.go`、`stickersend_test.go`。
- 最小命令：`go test ./internal/persona ./internal/memory ./internal/sticker ./internal/app`。
