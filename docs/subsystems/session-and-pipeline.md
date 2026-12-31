# 管线与会话调度子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：固定顺序入站消息管线、会话解析与 epoch、每会话串行队列与优雅排空、空闲回收、定时任务与主动搭话调度、应用生命周期编排。
- **不负责**：通道协议细节（channel）；推理内容生成（agent）；具体持久化 SQL（storage）。
- **源码**：
  - `internal/pipeline/`：`message.go`（`Message`、`Trigger`、`Middleware`、`Chain`）、`dedup.go`、`access.go`、`tier.go`、`command.go`、`history.go`、`wake.go`、`wakewords.go`、`attachment.go`、`quietwindow.go`、`fragmentmerge.go`、`trigger.go`。
  - `internal/session/manager.go`：`NewManager`、`GetOrCreate`、`Submit`/`SubmitWait`、`Shutdown`、`Close`、`janitor`、`evictIdleCacheLocked`、`evictIdleQueue`。
  - `internal/schedule/`：`types.go`（`KindProactive/Consolidate/Cleanup/Digest`、`JobSpec`、`PeerState`）、`scheduler.go`、`proactive.go`。
  - `internal/cron/cron.go`：轻量 cron 解析。
  - `internal/app/app.go`：`New`、`Run`、`Close`、`setupChannels`；`channel.go`、`group.go`、`schedule.go`、`jobs.go`。

## 2. 运行时路径

1. 入站：`App.handleInbound` 把 `channel.Event` 转成 `pipeline.Message`，`Chain.Run` 依次执行：
   `dedup → access → tier → command → history → wake → attachment → quietwindow → fragmentmerge → trigger`。
   - `command` 在静默窗口之前短路（`/stop`、`/ping` 零延迟），命令不进群历史。
   - `wake` 对 quietwindow 活跃攒批窗口内的同发送者分片直接放行。
   - `trigger` 生成的 `Trigger` 交给会话层。
2. 会话执行：`session.Manager.Submit(sessionID, job)` 入队；每会话单 worker 串行执行，超出 `max_queue` 拒绝并提示。
3. 排期：`Scheduler.Run(runCtx)` 按 `jobs` 表到期触发；`proactive` 经机会打分/冷却/静默时段/`peer_state` 约束后生成主动回合；其余 kind 分发到巩固、媒体清理、用量摘要。
4. 生命周期：`App.Run` 启动通道、扩展、管理服务、调度、媒体清理、记忆 worker；`App.Close` 幂等关闭：`baseCancel` → 关 quietwindow → 15s `sessions.Shutdown` 排空 → 等 `wg` → `bus.Close` → 关扩展/等待退役 provider → 关 DB。

## 2.1 接口契约

- `pipeline.Message{Ev channel.Event, SessionKey, SenderTier auth.Tier, Allowed, Drop, SilentDrop, TriggerText, History []HistoryItem, ReplyRef, Attachments, ReceivedAt}`；`Middleware{Name(), Handle(ctx, *Message, Next) error}`；`Chain.Run(ctx, init) (*Trigger, error)`；`Trigger{SessionKey, Message}`。
- `auth.Tier`：`stranger < member < admin < owner`。
- `schedule.Scheduler`：任务落 `jobs` 表，支持一次性/间隔/cron；kind 为 `proactive`（需带目标）、`consolidate`、`cleanup`、`digest`（需带目标）；管理台与 `/api/v1/jobs*` 支持增删改与手动触发。
- 斜杠命令清单与权限见 [tools-and-commands.md](tools-and-commands.md)。

## 3. 状态与存储

- SQLite：`sessions`（`epoch`、`model`、`preset`）、`messages`（当前 epoch 转录与 history）、`jobs`（排期与最近结果）、`peer_state`、`proactive_log`。
- 内存：`session.Manager` 会话缓存与 `map[sessionID]*sessionQueue`（pending/running）、`IdleTTL` 默认 30 分钟回收空闲缓存与 worker；pipeline 的 dedup LRU、群历史环形缓冲、quietwindow 计时器。

## 4. 约束与失败行为

- 顺序不变量：未授权/黑名单在 `access` 静默丢弃（零落盘/零下载/零计时器）；未触发唤醒的群消息在 `wake` 终止；`attachment` 在 `quietwindow` 之前完成。
- 多机器人：唤醒词表由 `WakeOptions.WordsFor(channelID)` 提供，`pipeline.Wake` 按词表签名缓存编译结果，每个机器人可用 `channels.<id>.rules.wake.*` 覆盖全局唤醒规则；入站事件携带 `ChannelID`，后续会话/记忆/投递均按该 ID 隔离。
- 删除会话：先停回合、5s 内等待队列排空，超时返回 409 冲突；成功后清理缓冲/缓存/转录并发布 `session.event`。
- 排空上下文必须与入口 `baseCtx` 解耦；`wg.Add` 紧贴 goroutine 启动前。
- 未知/无法归属身份一律 `stranger`，只聊天无工具。
- `schedule.enabled=false` 时任务仍可手动触发，但主动搭话跳过；`/silent` 上限 7 天；晚安后 `goodnight_minutes` 内不主动开口。

## 5. 验证

- 测试：`internal/pipeline/pipeline_test.go`、`wakewords_golden_test.go`、`quietwindow_test.go`、`fragmentmerge_test.go`、`attachment_test.go`、`internal/session/manager_test.go`、`manager_internal_test.go`、`internal/schedule/proactive_test.go`、`scheduler_test.go`、`internal/app/lifecycle_test.go`、`quiet_test.go`、`schedule_test.go`、`compact_test.go`、`history_test.go`。
- 最小命令：`go test ./internal/pipeline ./internal/session ./internal/schedule ./internal/app`。
