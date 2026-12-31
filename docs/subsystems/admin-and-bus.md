# 管理台与事件总线子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)；前端规范见 [web/AGENTS.md](../../web/AGENTS.md)。

## 1. 责任与源码真相

- **负责**：内存事件总线、日志环形缓冲、HTTP 管理 API（鉴权、配置/通道/提供方/会话/人格/记忆/工具/扩展/梗图/媒体/用量/排期/备份/绑定）、SSE 事件流、静态 SPA 托管。
- **不负责**：业务规则本身（app 门面调用各子系统）；SQL 执行（storage）；前端业务逻辑（`web/`）。
- **源码**：
  - `internal/kernel/bus.go`：`Bus`、`MemoryBus`、`NewBus`、`Publish`、`Subscribe`、`Close`；`logring.go`：`LogRing`。
  - `internal/server/server.go`：`New`、`Handler`、`Run`、`withAuth`、`statusSnapshot`、`handleTicket`/`handleEvents`、`staticHandler`、`ticketStore`。
  - `internal/server/admin*.go` 与 `admin_providers.go`/`admin_backups.go`/`admin_extensions.go`/`admin_jobs.go`/`admin_media.go`/`admin_usage.go`：各路由处理器。
  - `internal/app/admin.go`、`admin_providers.go`、`admin_channels.go`、`admin_backups.go`、`admin_media.go`、`admin_usage.go`、`extensions.go`、`jobs.go`、`bind.go`、`bus.go`：实现 `server.*Admin` 接口的管理门面。
  - `internal/backup/`：`Manager`、`Create`、`restore.go`。
  - `web/src/`：`api.ts`、`types.ts`、`utils/config.ts`、`components/`、`views/`；`web/embed.go` 嵌入 `web/dist`。

## 2. 运行时路径

1. 请求鉴权：除 `GET /api/v1/events`（一次性 ticket）与静态资源外，全部经 `withAuth` 校验 `Authorization: Bearer <admin_token>`（`data/admin.token`）。
2. 管理 API：`server` 路由 → `App` 门面（`Config`/`UpdateSettings`/`Channels`/`CreateChannel`/`DeleteChannel`/`PatchChannel`/`Providers`/`CreateProvider`/`UpdateProvider`/`DeleteProvider`/`ProbeProvider`/`Sessions`/`Persona*`/`Memory*`/`Extensions*`/`Jobs*`/`Backups*`/`Bind*` 等）→ 各子系统。绑定与人格接口按 `channelID` 区分机器人（`bind/qq/{id}*`、`persona*?channel_id=<id>`），`Binder`/`PersonaAdmin` 方法签名均带 `channelID`。
3. 实时通道：`POST /api/v1/events/ticket` 签发 30s 单次 ticket → `GET /api/v1/events?ticket=` 建立 SSE；`App` 在入站放行、出站成功、会话操作（reset/stopped/deleted）、用量落库等节点发布 `MemoryBus` 主题，SSE 按主题转发为 `ready/status/log/message/usage/session/...`。
4. 日志：`slog` 同时写标准输出与 `LogRing`；`GET /api/v1/logs` 返回环形缓冲；SSE `log` 事件实时追加（慢订阅可丢弃）。
5. 前端：Vite 构建到 `web/dist`，`web/embed.go` 用 `//go:embed all:dist` 嵌入，`server.staticHandler()` 提供 SPA 静态托管；路由页见 `web/src/router.ts`（含「模型接入」`#/providers` 与「机器人」`#/bots`）。`web/src/stores/bots.ts` 保存当前选中的机器人，绑定页/人格页共用该上下文，选择持久化在 localStorage。

## 2.1 总线契约与管理台页面

- 总线：`kernel.Bus` 提供 `Publish(ctx, Event)` 与 `Subscribe(topic, fn)`（返回 cancel）；`Event{Topic, ChannelID, SessionID, Payload, Time}`。已实现主题：`message.inbound`、`message.outbound`（80 字预览摘要）、`usage`、`session.event`（`action = reset|stopped|deleted`）、`memory.job`、`log`（慢订阅可丢弃，不阻塞发布方）。
- Web 管理台（Vue 3 + Pinia + Vue Router + Naive UI；路由见 `web/src/router.ts`，页面在 `web/src/views/`）：

| 页面 | 内容 |
|---|---|
| 登录 | 输入 admin token 存 localStorage，401 自动回登录 |
| 概览 | 通道健康、WS 状态、进程内存、今日消息/Token 计数、最近日志入口、用量趋势图（7/30/90 天） |
| 日志 | 实时 SSE 日志（ticket 鉴权、级别筛选、检索、复制） |
| 调试对话 | 不经过 QQ 直接发一轮对话自测（`POST /debug/chat`） |
| 机器人 | 在线新增/删除机器人（纯数字 ID 被拒）、通道状态与来源、跳转到该机器人的绑定/人格/规则配置 |
| 接入绑定 | 切换当前机器人并扫码绑定/刷新/解绑、连接状态；通道配置（流式、分段、通道重启等） |
| 模型接入 | 新增/编辑/删除/测试 LLM 提供方（`openai-compatible` / `anthropic-compatible`），切换默认提供方与默认模型；即时生效，锁定字段只读 |
| 设置 | 模型/Provider、智能体与上下文、功能开关（记忆/巩固/媒体）、TTS、主动搭话参数；文件/env 来源字段只读 |
| 人格 | 按机器人（含「全局默认人格」入口）选择 `direct.md`/`group.md`/`sticker-levels.md`/lessons/worldbook 新建、编辑、删除与提示词预览；编辑目标为视图本地状态，切换前确认，避免串写 |
| 群规则 | 全局唤醒词三表/静默窗口四值/群节奏档、按通道访问控制（owners/黑白名单）与 `channels.<id>.rules.*` 专属规则覆盖 |
| 记忆 | 搜索、状态与统计、按人遗忘（断链/归档/删除）、手动巩固昨日记忆 |
| 工具 / 扩展 | 工具清单与档位、MCP 扩展安装/编辑/启停/重载/卸载与配置 schema 表单 |
| 梗图 / 媒体 | 梗图库上传、标签、删除、档位改写；媒体缓存清理与条目删除 |
| 排期 | 任务列表增删改、手动触发、主动搭话参数、静默时段 |
| 会话 | 会话列表、消息记录、新建上下文/重置、停止、删除会话 |
| 备份 | 一键备份、下载、删除、从已有备份或上传 zip 恢复 |

- 移动端适配：响应式抽屉导航、表格转卡片；暗色/亮色主题。

## 3. 状态与存储

- 内存：`MemoryBus` 订阅表；`LogRing` 固定容量环形缓冲；`ticketStore` 内存单次票据（30s）。
- SQLite/文件：`settings`（配置/提供方/通道凭据/`bots.<id>` 目录）、其余业务表；`data/admin.token`（0600）；`data/bots/<id>/persona/`（per-bot 人格文件）；`data/backups/`（备份 zip，含 DB 快照 + config.yaml + persona/ + stickers/）。
- 前端：`localStorage` 存 admin token 与当前选中的机器人 ID；`api.ts` 统一 401 处理。

## 4. 约束与失败行为

- 架构硬规则：`net/http` 服务端符号（`Handler` / `Serve` / `ListenAndServe` / `ResponseWriter`）仅允许出现在 `internal/server/`（`*_test.go` 的 `httptest` 除外）；`database/sql` 仅允许出现在 `internal/storage/`。
- 密钥脱敏：管理端读取接口只返回掩码 `****`；写入收到掩码忽略，不覆盖原密钥；真实密钥/密码严禁写入日志或 git。
- 锁定字段：文件/env 锁定的键在 `GET /config` 标记来源，`PATCH /settings` 拒绝并返回 `locked_by`；提供方 CRUD 同样拒绝锁定字段。
- API 错误：参数非法/字段锁定 400（锁定响应带 `locked_by`/`key`）、冲突 409、未授权 401、不存在 404；`DELETE /providers/{name}` 不允许删除默认提供方；`POST /channels` 重复/非法 ID 返回 409/400，`DELETE /channels/{id}` 对 `config.yaml` 通道返回 409；人格接口的未知 `channel_id` 返回 404；`DELETE /sessions/{id}` 排空超时 409；备份恢复先校验并生成 pre-restore 备份，提示重启生效。
- 优雅退出：`App.Close` 幂等等待后台任务后停止扩展、provider、总线与 DB；SSE 连接随 `runCtx` 取消关闭。
- `web/` 改动必须通过 `cd web && npm run build`（`vue-tsc --noEmit && vite build`）。

## 5. 验证

- 测试：`internal/kernel/kernel_test.go`、`internal/server/server_test.go`、`admin_test.go`、`admin_backups_test.go`、`internal/app/admin_test.go`、`admin_providers_test.go`、`multibot_test.go`、`admin_media_test.go`、`admin_usage_test.go`、`bus_test.go`、`backup_test.go`、`internal/backup/backup_test.go`、`restore_test.go`、`internal/storage/backup_test.go`、`internal/storage/admin_test.go`。
- 前端检查：`cd web && npm run build`。
- 最小命令：`go test ./internal/kernel ./internal/server ./internal/app ./internal/backup`。
