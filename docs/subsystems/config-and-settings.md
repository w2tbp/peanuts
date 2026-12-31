# 配置与热更新子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：配置结构、默认值、校验、`${VAR}` 展开、默认值/SQLite `settings`/`config.yaml` 三层合并、动态键白名单与文件/env 锁定判定、热发布快照。
- **不负责**：各业务模块对配置值的具体消费（由消费方读取当前快照）；管理台回写 `config.yaml`（永不回写）。
- **源码**：
  - `internal/config/config.go`：`Config`、`ProviderConfig`（`EffectiveBaseURL` / `UsesAnthropic`）、`SupportedProviderTypes()`、`Defaults()`。
  - `internal/config/manager.go`：`Load`、`Manager`、`Snapshot`、`resolve`、`validate`、`CheckDynamic`、`ApplyDynamic`、`SetDynamic`、`SetDynamicMany`、`UnsetDynamic`、`DynamicKeysFor`、`ChannelIDs`、`ValidChannelID`、`LockedError`。
  - `internal/config/migrate.go`：`MigrateLegacyChannelKeys`（旧 `channels.N.*` → `channels.<id>.*`）。
  - `internal/config/merge.go`：三层合并与来源标记。
  - `internal/storage/settings.go`：`settings` 表读写。
  - `internal/app/admin.go`：`Config()`、`UpdateSettings()`（管理端门面与 `channels.<id>.*` 热启停，下标别名规范化）。
  - `internal/app/admin_channels.go`：`CreateChannel` / `DeleteChannel`（`bots.<id>` 目录）；`internal/app/bots.go`：per-bot 人格路由与规则覆盖。

## 2. 运行时路径

1. 启动：`config.Load(file, Options)` 解析 YAML（含 `${VAR}` / `${VAR:-default}`）→ 读取 SQLite `settings` → `resolve()` 按 `内置默认值 → SQLite settings → config.yaml/env` 合并并校验 → 原子保存 `Snapshot`（`Manager.Current()`）。
2. 读取：模块通过 `cfgMgr.Current().Config()` 取当前快照；`Snapshot.Source(key)` / `Sources()` 给出 `default|db|file|env`。
3. 写入：`PATCH /api/v1/settings` → `App.UpdateSettings` 把 `channels.N.*` 下标别名规范化为 `channels.<id>.*` → `CheckDynamic` / `ApplyDynamic` 校验动态键白名单与锁定 → 单事务写入 `settings` 并热发布新快照；涉及运行时相关的 `channels.<id>.*` 时按 ID 同步热启停或重启对应通道；`channels.<id>.rules.*` 规则覆盖由消息处理实时读取快照，不触发 QQ 网关重连。
4. 提供方相关动态键：`llm.providers.<name>.{type,base_url,api_key,models}`、`llm.default_provider`、`llm.default_model`（见 `ProviderNameFromKey` / `DynamicKeysFor`），消费方 `agent.Manager` 按配置哈希自动重建。
5. 多机器人目录：管理台 `POST /api/v1/channels` 写 `bots.<id>`（仅字母数字 `-` `_`），`resolve` 在合并动态键前把它追加到 `channels` 数组；`DELETE /api/v1/channels/{id}` 只删 SQLite 来源的目录条目与其 `channels.<id>.*`。启动时 `MigrateLegacyChannelKeys` 把旧下标键改写成 ID 键，下标形式仍作为兼容别名被接受。

## 3. 状态与存储

- SQLite 表：`settings(key TEXT PK, value_json TEXT, updated_at INTEGER)`；`schema_migrations` 记录迁移版本。
- 内存：`Manager.snap`（不可变快照原子替换）；`LockedError` 携带 `locked_by` 来源。
- `config.yaml` 只读基线，文件内容与 DB 值不互相改写。

## 3.1 配置结构与示例

完整字段、默认值与注释以 `configs/config.example.yaml` 为准（示例配置本身可被 `peanuts check` 直接加载校验），默认值集中在 `internal/config/config.go` 的 `Defaults()`。顶层结构：

- `server`：`listen`（默认 `127.0.0.1:8787`）、`admin_token`（留空则首次启动生成并写 `<data>/admin.token`）。
- `log`：`level`（`debug|info|warn|error`）、`format`（`text|json`）。
- `llm`：`default_provider`、`default_model`、`providers.<name>.{type,base_url,api_key,models}`；`type` 取 `openai-compatible`（必填 `base_url`）或 `anthropic-compatible`（必填 `base_url`、`api_key`）；未显式写 `default_provider/default_model` 时自动取唯一提供方及其首个模型。
- `agent`：`max_tool_iterations`（8）、`processing_timeout`（30m）、`max_queue`（20）、`history_limit`（10）、`stream_throttle_ms`（1500）、`show_reasoning`（false）、`context.{compress_at_ratio,keep_recent,window_tokens}`。
- `channels[]`：`id`、`kind`、`enabled`、`app_id`/`app_secret`（通常扫码写入 SQLite）、`streaming`、`text_chunk_limit`、`access.{c2c_mode,c2c_allow,c2c_deny,group_mode,group_allow,group_deny}`、`owners`、可选 `rules`（`wake.*` / `quiet_window.*` / `sticker_level` 的按机器人覆盖）。可配置多个条目；管理台新增的通道以 `bots.<id>` 存在 SQLite。
- `rules`：`wake.{enabled,strong,weak,excludes}`、`quiet_window.{idle_ms,empty_shell_ms,max_wait_ms,max_fragments}`、`sticker_level`（`off|quiet|normal|active`）。
- `persona`：`enabled`、`direct_file`、`group_file`、`lessons_dir`、`worldbook_dir`、`sticker_levels_file`。
- `presets`：会话预设表（`/preset` 切换工具白名单与提示词片段；未列或为空 = 不限制）。
- `memory`：`enabled`、`embedder.{type,base_url,api_key,model,dims}`（默认 `none`）、`retrieval.{top_k,rrf_k}`、`consolidate.{enabled,schedule}`。
- `media`：`enabled`、`max_mb`、`ttl_hours`、`daily_limit`、`vision.{enabled,provider,model}`。
- `tts`：`enabled`、`provider`（开启时必填，须存在于 `llm.providers`）、`model`、`voice`、`format`（`mp3|opus|aac|flac|wav`）、`speed`（0.25–4.0）、`max_chars`（1–2000）。
- `stickers`：`dir`（档位唯一配置位置为 `rules.sticker_level`）。
- `tools`：`qq_send.mode`（`auto|tool`）、`send_file.{restrict_paths,extra_roots,max_files}`、`ask_question.timeout`、`approval.ttl`。
- `schedule`：`enabled`、`threshold`、`cooldown_minutes`、`hourly_cap`、`quiet_start`、`quiet_end`、`goodnight_minutes`。

## 4. 约束与失败行为

- 优先级定死：`default → SQLite settings → config.yaml/env`；文件/env 显式设置的动态键锁定为只读，`PATCH /settings` 返回 400 并注明 `locked_by: file|env`。
- `PATCH /settings` 只接受动态键白名单 ∩ 未锁定键；`"****"` 掩码忽略，JSON `null` 等同 unset。通道键按 ID 索引（`channels.<id>.*`），未知 ID 拒绝；`bots.<id>` 仅接受合法 ID（字母、数字、`-`、`_`，且不能为纯数字，避免与旧下标别名 `channels.N.*` 混淆），且 `config.yaml` 中的通道不能通过管理台删除。
- 密钥类字段在读取接口一律脱敏为 `****`，不得写入日志或提交到 git。
- 启动校验失败直接退出，错误信息定位字段路径（如 `channels[0].access.c2c_mode`）；`tools.qq_send.mode` 仅接受 `auto|tool`。
- 基础设施项（监听地址、日志级别/格式等）改动需重启；通道凭据默认存 SQLite 并热启停，文件/env 提供时只读。

## 5. 验证

- 测试：`internal/config/manager_test.go`、`manager_dynamic_test.go`、`migrate_test.go`、`provider_dynamic_test.go`、`tts_test.go`、`internal/app/admin_test.go`、`admin_providers_test.go`、`multibot_test.go`。
- 最小命令：`go test ./internal/config ./internal/app`。
