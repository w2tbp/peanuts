# QQ 通道与投递子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：通道抽象（事件/出站/能力/健康）、出站分段与 markdown 感知切分、被动回复锚点与 `msg_seq` 统一分配、超时/超频三级兜底、主动推送节流、QQ 官方 API v2 适配器（token、WS 网关、事件归一化、REST 发送）与扫码绑定协议。
- **不负责**：消息是否应回复（由管线/会话决定）；具体文本内容生成（agent）；凭据的配置优先级（config 层）。
- **源码**：
  - `internal/channel/channel.go`：`Scope`、`Event`、`Outbound`、`Capabilities`、`Receipt`、`Health`、`Adapter`。
  - `internal/channel/dispatcher.go`：`Dispatcher.Send`、`sendStandard`、`sendStream`、`openStreamDelivery`、`sendWithFallback`、`tryPassive`、`activePush`、`Remember`。
  - `internal/channel/anchors.go`：锚点缓存与 `Claim`/`ClaimLatest`；`chunker.go`：分段；`errors.go`：`ErrPassiveReplyRejected` 等；`group.go`：群相关辅助。
  - `internal/channel/qqofficial/`：`adapter.go`、`token.go`、`gateway.go`、`events.go`、`rest.go`、`group.go`、`qrconnect.go`。
  - `internal/app/bind.go`：按 `channelID` 索引的扫码绑定状态机（`map[channelID]*bindSession`）与热启停；`internal/app/admin_channels.go`：通道增删；`internal/app/stream.go`：流式桥接。

## 2. 运行时路径

1. 入站：`qqofficial/gateway.go` WS 收帧 → `events.go` 归一化为 `channel.Event`（`C2C_MESSAGE_CREATE` / `GROUP_AT_MESSAGE_CREATE` / `INTERACTION_CREATE` / 通知）→ `app.handleInbound`。
2. 出站：`App.sendText` / 流式桥接 / 工具 `qq_send` → `Dispatcher.Send(ctx, Outbound)`：
   - `msg_seq` 在发送前按锚点原子递增（`Outbound` 不携带该字段）。
   - 显式 `ReplyTo` → 被动回复；`ErrPassiveReplyRejected` 时记录失败并写入 `tried`，再 `ClaimLatest` 选最近可用锚点；全部不可用则 `activePush`（不带 `msg_id`），受 `waitActiveSlot` 节流。
   - 流式：同一 `StreamKey` 串行化；非流式适配器（`qqofficial` 当前 `Capabilities.Streaming=false`）丢弃增量，`StreamFinal` 时按完整文本分段发送；失败且尚未发出分片时回退普通发送。
3. 扫码绑定：`GET/POST /api/v1/bind/qq[/{id}][/{action}]` → `App.BindState/StartBind/RefreshBind/Unbind`（均带 `channelID`，空 ID 兼容选第一个启用的 qqofficial 通道）→ `qrconnect`（`create_bind_task` / `poll_bind_result` / AES-256-GCM 解密）→ 凭据写入 SQLite `channels.<id>.app_id/app_secret` → 只热启动/重启该通道。

## 3. 状态与存储

- 内存：`Dispatcher` 锚点池（按 `(scope, peer)`）、被动回复计数器/冷却（`limiter`）、`msg_seq` 计数、`streamEntry` 串行锁、主动推送节流令牌。
- SQLite：绑定凭据存 `settings`（`channels.<id>.app_id` / `app_secret`）；管理台新增的机器人存 `bots.<id>`；`messages` 记录 `msg_id` 等元数据（`internal/storage` 写入）。
- 通道健康：`Health()` 状态 `connecting | connected | reconnecting | fatal | disconnected`，未启动时管理台按凭据显示 `unbound` / `disabled`。

## 3.1 协议与接口要点

- 核心接口：`channel.Event{ID, Kind(message|interaction|notice), ChannelID, Scope, PeerID, SenderID, SenderName, Text, Attachments, ReplyRef, ReceivedAt, Raw}`；`channel.Outbound{Scope, PeerID, Kind(text|markdown|media|card), Text, Media, Card, ReplyTo, StreamKey}`；`Capabilities{Markdown, Streaming, Media, Card, Buttons, MaxTextLen}`；`Adapter{ID, Start, Events, Send, Capabilities, Health}`；`Receipt{PlatformMsgID, SentAt, Passive}`；`Health{State, Since, LastError, LastEventAt}`。`ReplyRef.Seq` 仅由 Dispatcher 填充，上层与工具不填。
- QQ 鉴权：`POST https://bots.qq.com/app/getAppAccessToken` 取 `access_token`（约 7200s）并缓存、提前 60s 刷新；API Base `https://api.sgroup.qq.com`，请求头 `Authorization: QQBot <token>`、`X-Union-Appid: <appId>`。
- 网关：`GET /gateway/bot` 取 WS 地址；处理 `op=10 hello`、`op=2 identify`、`op=6 resume`、`op=1` 心跳（2.5× 间隔无 ack 断开）、按 `s` 去重；`op=7 reconnect` / `op=9 invalid session` 按策略 resume 或重连；致命 close 码（4004/4010–4014/4914/4915）停止重连；指数退避 1s→60s。Intents：群与私聊事件 `GROUP_AND_C2C_EVENT = 1 << 25`，互动事件等按需。
- 入站归一化：`C2C_MESSAGE_CREATE`（`Scope=c2c`，`PeerID=user_openid`）、`GROUP_AT_MESSAGE_CREATE`（`Scope=group`，`PeerID=group_openid`，`SenderID=member_openid`）、`INTERACTION_CREATE`（`KindInteraction`，带 `EventID`）、其他通知类事件为 `KindNotice`。原始帧在 debug 级别记录。
- 出站能力：文本 `msg_type=0`、Markdown `msg_type=2`（可挂 `keyboard` 按钮）、媒体先上传换 `file_info` 再 `msg_type=7`、图文卡片 `msg_type=8`；被动回复路径 `POST /v2/users/{openid}/messages` 与 `POST /v2/groups/{group_openid}/messages`，带 `msg_id`/`event_id` + `msg_seq`。被动窗口群聊约 5 分钟、私聊约 30 分钟，同一锚点回复条数有限；`msgid-cache` 缓存最近锚点与 TTL，`reply-limiter` 做 per-msg_id 计数与冷却。
- `qqofficial` 当前 `Capabilities.Streaming=false`（官方 API 无稳定流式编辑接口）；仅「C2C + 适配器声明 Streaming + 通道 `streaming=true`」走增量流式，其余退化为节流缓冲 + 最终分段 Markdown。分段按 Markdown 感知切分（代码块/表格不截断），长度上限取 `Capabilities.MaxTextLen` 与 `text_chunk_limit` 较小值。

## 4. 约束与失败行为

- 架构硬规则：`internal/channel/qqofficial` 仅允许被 `internal/app/` 与自身引用，业务层只依赖 `internal/channel` 抽象。
- `Send` 必须并发安全；同一 `StreamKey` 串行；锚点切换时 `msg_seq` 重新起算。
- 被动回复失败（过期/超频）按三级兜底自动重试，不向 Agent 抛错；显式锚点被拒必须写入 `tried`，即使 `AnchorCooldown <= 0` 也不得立即重试同一锚点。
- token 提前刷新；401 强制刷新后读/写请求统一重试一次，二次 401 返回错误。
- 致命 WS close 码停止重连；其余指数退避重连（1s 起、上限 60s），可 resume 则 resume。
- 未绑定通道不阻塞启动（警告 + `unbound` 状态 + `check` 跳过探测）；文件/env 提供的凭据锁定只读，拒绝扫码覆盖。
- 每个机器人一个独立 `bindSession`：刷新/取消只影响同 ID 的任务；删除机器人时取消其任务并清理 `channels.<id>.*` 设置，但保留人格与记忆数据。

## 5. 验证

- 测试：`internal/channel/channel_test.go`、`dispatcher_test.go`、`stream_test.go`、`internal/channel/qqofficial/gateway_test.go`、`events` 相关、`rest_test.go`、`qrconnect_test.go`、`group_test.go`、`internal/app/bind_test.go`、`multibot_test.go`、`internal/app/stream_test.go`、`internal/app/qqsend_test.go`。
- 最小命令：`go test ./internal/channel/... ./internal/app`。
