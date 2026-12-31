# peanuts 详细设计文档

> 代号 peanuts —— 面向 QQ 的 AI 机器人「聚合平台」。
> 状态：v0.4（实现同步稿：P0/P1 已全部实现，P2 绝大部分已实现；文档已按当前代码反向同步）。本文件是唯一设计基线，实现与文档冲突时先改文档再改代码。

### 修订记录

- **v0.5**（2026-12-31 多平台模型接入与缺陷修复同步）：
  1. §5.5 补充 `agent` Provider 工厂抽象（`openai-compatible` / `anthropic-compatible`）、`agent.RegisterProviderFactory` 扩展点与 `agent.Manager` 按配置哈希缓存/重建的热加载机制；`llm.providers.<name>.*`、`llm.default_provider`、`llm.default_model` 纳入动态配置键（保留文件/env 锁定）。
  2. §5.14 补充 `GET/POST /api/v1/providers`、`PATCH/DELETE /api/v1/providers/{name}`、`POST /api/v1/providers/{name}/test` 管理接口；§7 补充「模型接入」管理页；§8 示例配置补充 `anthropic-compatible` 说明。
  3. 修复口径同步：Anthropic `tool_result` 使用 `content` 字段、`/v1` 后缀归一化、流式 EOF 补发 `Done` 及 `cache_read_input_tokens`/`thinking` 映射；`tools.qq_send.mode=tool` 触达工具上限且未投递时补发 `ToolLimitNotice`；流式显式锚点被拒后写入 `tried` 避免立即重试。
- **v0.4**（2026-12-31 实现同步）：
  1. §5.1 默认值位置修正为 `internal/config/config.go`（`Defaults()`），动态键补齐 `agent.show_reasoning`、`tools.qq_send.mode`、`tts.*`、`schedule.*` 等。
  2. §4.1 总线 topic 与接线落地；§5.2 补充流式能力口径与通道状态 `unbound`/`disabled`。
  3. §5.4 补充会话删除（`DELETE /api/v1/sessions/{id}`：停止在途回合、等待队列排空、超时 409 冲突、清理转录与历史缓冲）与 idle 回收口径。
  4. §5.5 补充 `agent.show_reasoning`（默认 `false`，`<details>` 折叠、仅文本非空时展示、推理不落转录）；§5.6 补充 `tools.qq_send.mode`（`auto|tool`）与 `tts_send`、群工具、媒体、图文卡片、`sleep`/`finish` 等实现状态。
  5. §5.8 世界书格式/匹配/注入顺序/管理端读写；§5.10 排期、主动搭话与群节奏命令已实现；§5.12 MCP 扩展已实现。
  6. §5.13 `peer_prefs` 标为预留兼容表，DDL 与 `migrations/001–011` 对齐，备份已实现；§5.14 SSE 事件补齐为 `ready/status/log/message/usage/session`、补齐会话删除/记忆巩固/扩展/媒体/任务/备份等实际路由，embed 路径改为 `web/embed.go`。
  7. §6 目录补 `persona/worldbook/` 与 `persona/sticker-levels.md`；§7 管理台页面与实际能力同步；§8 示例与 `configs/config.example.yaml` 全量对齐；§10/§13 标注已完成项与剩余 P2/P3 缺口。
- **v0.3**（开工前终审修订）：
  1. `messages` 表补 `channel_id TEXT NOT NULL`，修复 `idx_messages_msgid(channel_id, msg_id)` 缺列导致的 migration 报错。
  2. 群聊静默窗口边界：`wake` 对「当前 `(SessionKey, SenderID)` 正处于 quietwindow 活跃攒批窗口」的消息直接放行，避免首批 `@机器人` 后不带 @ 的后续分片被 wake 截断。
  3. 配置优先级口径定死：`default → SQLite settings → config.yaml/env`（文件/env 锁最高优先级；只有未被文件/env 显式设置的动态键才由 DB 控制，管理台对文件/env 已设键只读并拒绝 `PATCH /settings`）。
  4. 示例配置删除重复的 `stickers.level`，统一用 `rules.sticker_level`。
- **v0.2**（评审修订）：
  1. 管线中间件重排：`dedup → access → tier → command → history → wake → attachment → quietwindow/fragmentmerge → trigger`，未授权流量零落盘、命令零延迟、未触发消息不下载附件不进静默窗口。
  2. 向量检索改为按 peer 流式扫描 SQLite 行 + TopK 小顶堆，向量不常驻内存；`idx_messages_msgid` 改为 `(channel_id, msg_id)`。
  3. 配置改为 `config.yaml` 只读启动基线 + SQLite `settings` 动态配置 merge；管理台不回写 YAML，env 来源字段只读。
  4. SQL 统一收口 `internal/storage`（实现各领域接口），领域包只做接口与纯逻辑。
  5. SSE 鉴权改为 `POST /events/ticket` 一次性短码（30s），长期 token 不进 URL。
  6. `msg_seq` 由 `channel.Dispatcher` 统一原子分配，`Outbound` 移除该字段。
  7. 默认值：访问控制默认 `allowlist`（owners 为空启动强警告）；记忆 P1 默认开且 `embedder.type=none`（纯 FTS5 关键词档）。
  8. P0 管理台缩薄为「登录 + 概览 + 实时日志 + 调试对话」，配置表单全部后移 P1。

---

## 1. 定位与目标

peanuts 是一个**单二进制、模块化、接口驱动**的 AI 聊天机器人平台。第一版只接入 QQ 官方机器人 API，但平台本身把「接入 / 消息管线 / 会话 / 推理 / 记忆 / 人格 / 媒体 / 排期 / 扩展 / 管理台」拆成互相只通过接口通信的模块，未来增加新通道、新模型供应商、新记忆后端、新前端页面时不需要改动其他模块。

设计目标（按优先级）：

1. **可维护、可扩展**：每层有明确契约；功能以「接口 + 实现 + 装配」三段式存在；禁止跨模块直接依赖实现。
2. **低资源占用**：部署到云服务器，常驻内存目标：空闲 30–60MB，正常对话 60–120MB；无 Python/Node/浏览器常驻进程（前端走官方 QQ API，不需要 NapCat）。
3. **功能对齐**：第一阶段覆盖 `dsh-qqbot-akane` 的全部核心能力，第二阶段参照 `dsh-roost` 补齐记忆、主动搭话、工具化发言、扩展等。
4. **可观测、可运维**：结构化日志、用量账本、Web 管理台、优雅退出、单文件配置。

### 1.1 非目标（第一版明确不做）

- 不做 OneBot v11 / NapCat 适配器（接口预留，后续只加实现）。
- 不做多租户 / 多用户系统（单管理员 + 可选多机器人实例在 P3）。
- 不做通用工作流编排、不做可视化低代码。
- 不提供进程内沙箱：扩展以进程外 MCP 的形式接入。
- 不兼容 DSH / Cordis 插件协议；旧插件能力按本设计重写，不搬代码。
- 不复刻 dsh-roost 的 AGPL 代码，只借鉴功能设计。

---

## 2. 技术选型

### 2.1 结论

| 层 | 选型 | 理由 |
|---|---|---|
| 后端 | **Go 1.26**（`go.mod` 声明 `go 1.26.0`），标准库 `net/http`（1.22+ 路由）、`log/slog`、`embed` | 单二进制、低占用、并发模型适合长连接 + 流式 |
| 存储 | **SQLite**，驱动 `modernc.org/sqlite`（纯 Go，无 CGO） | 零外部依赖、易交叉编译、单文件备份；WAL 模式 |
| 检索 | SQLite **FTS5(trigram)** + 按 peer 流式扫描算余弦（TopK 小顶堆，向量不常驻内存） | 中小规模（≤ 数十万 chunk）足够；单次查询内存恒定为 KB 级；不常驻向量库 |
| 嵌入 | `Embedder` 接口：OpenAI 兼容 `/embeddings`（默认），可选外接本地服务 | 不让主进程背 ONNX 模型；不可达时自动降级为纯关键词召回 |
| QQ 接入 | 官方机器人 API v2（REST + WebSocket），自写薄客户端 | 与 akane/roost 同路；`tencent-connect/botgo` 已停更，只参考其协议封装 |
| 前端 | **Vue 3 + Vite + TypeScript + Pinia + Vue Router + Naive UI** | 生态成熟、组件全、产物体积可控；构建产物 `embed.FS` 进二进制 |
| 配置 | YAML（`gopkg.in/yaml.v3`）+ 环境变量覆盖 `${ENV}` | 人类可读；敏感值可用环境变量注入 |
| 测试 | 标准 `testing` + 模块级 fake（fake Channel / fake Provider / 内存 SQLite） | 核心逻辑不依赖真实 QQ 与 LLM |

### 2.2 为什么不选 AstrBot / NoneBot2（评估摘要）

- **AstrBot**：功能最全（多平台适配、WebUI、插件市场、RAG），但是 Python、AGPL-3.0、体量大；深度定制等于在其管线内写插件，拿不到自己的分层架构；云服务器常驻内存明显更高。
- **NoneBot2**：内核轻、MIT、插件生态大，但只解决「事件路由 + 插件」；记忆、人格、排期、管理台全要另拼；语言是 Python，与期望的 Go + 前端栈不符。
- QQ 协议侧真正的资源大头（若走 OneBot）是 NapCat/QQ 客户端，与选哪个 Python 框架无关；走 QQ 官方 API 则 Go 单进程即可。

---

## 3. 总体架构

### 3.1 分层与依赖方向

```
┌──────────────────────────────────────────────────────────────┐
│  cmd/peanuts            入口：加载配置 → 装配 → 启动 → 等待退出      │
├──────────────────────────────────────────────────────────────┤
│  internal/app           装配层（唯一知道所有实现的地方）              │
├──────────────────────────────────────────────────────────────┤
│  ┌────────────┐  ┌────────────┐  ┌─────────────┐             │
│  │ channel    │  │ pipeline   │  │ server(Web) │             │
│  │ 接入层      │  │ 消息管线    │  │ 管理 API/UI  │             │
│  └─────┬──────┘  └─────┬──────┘  └──────┬──────┘             │
│        │  Event        │  Next          │ 调用                  │
│        ▼               ▼                ▼                     │
│  ┌──────────────────────────────────────────────────┐        │
│  │ kernel：事件总线 / 生命周期 / 定时器 / 指标            │        │
│  └──────────────────────────────────────────────────┘        │
│        │                                                      │
│        ▼                                                      │
│  ┌────────┐ ┌────────┐ ┌────────┐ ┌────────┐ ┌────────┐      │
│  │session │ │ agent  │ │ memory │ │persona │ │schedule│      │
│  │会话     │ │推理+工具│ │记忆     │ │人格     │ │排期     │      │
│  └────────┘ └────────┘ └────────┘ └────────┘ └────────┘      │
│  ┌────────┐ ┌────────┐ ┌────────┐ ┌──────────┐               │
│  │media   │ │sticker │ │command │ │extension │               │
│  └────────┘ └────────┘ └────────┘ └──────────┘               │
├──────────────────────────────────────────────────────────────┤
│  internal/storage   SQLite 访问层（唯一持有 *sql.DB 的包）          │
│  internal/config    配置结构、校验、默认值、env 展开                 │
└──────────────────────────────────────────────────────────────┘
```

硬规则（code review 检查项）：

1. **依赖倒置**：接口定义在消费方所属的领域包，实现在子包（如 `channel/qqofficial` 实现 `channel.Adapter`），装配只在 `internal/app`。
2. **禁止**：模块之间导入对方子包实现；**领域包不得导入 `database/sql`**，所有 SQL 统一收口在 `internal/storage`（在其中实现各领域的持久化接口）；领域包不得导入 `net/http` 服务端相关代码（除 `server`）。
3. **跨模块通信**只允许两种方式：函数调用（通过接口）或总线事件（`kernel/bus`）。
4. 任何可能阻塞的操作都接收 `context.Context`；禁止裸 `go func()` 不受生命周期管理（统一走 `kernel` 的 goroutine 组）。

### 3.2 线程/并发模型

- **每通道一个读循环**：`Adapter.Start` 里维护 WS 连接、心跳、重连；事件写入总线。
- **总线（Bus）**：进程内带缓冲的订阅发布，按 topic 分发（`message.inbound`、`message.outbound`、`session.event`、`usage`、`memory.job`）；订阅者慢消费时丢弃策略按 topic 配置（入站不丢、日志可丢）。
- **会话串行队列**：同一 `session_id` 的消息由单一 worker 顺序处理（keyed queue，容量 = `agent.max_queue`，满了拒绝并回复提示）；不同会话并行。
- **出站调度**：`channel.Dispatcher` 统一做分块、被动回复 msg_id 选择、限流、重试；调用方只提交 `Outbound`。
- **后台 worker**：记忆回填/巩固、媒体清理、排期唤醒——各自 context 管控，优雅退出时统一 cancel + WaitGroup 等待。
- **优雅退出**：SIGINT/SIGTERM → 停止接收新事件 → 等待在途回合完成（上限 15s）→ 关闭选配资源 → 写日志退出。

### 3.3 一次完整对话的数据流

```
QQ 服务器 ──WS──▶ qqofficial.Adapter ──Event──▶ Bus(topic: message.inbound)
   │
   ▼
Pipeline 中间件链（顺序固定，详见 §5.3）
  1. 去重(dedup)
  2. 访问控制(access)：open/allowlist/disabled + deny 黑名单；未授权/黑名单 SilentDrop（零落盘、零下载、零输出）
  3. 身份分级(tier)：owner / admin / member / stranger
  4. 命令分流(command)：/stop /ping /new ... 零延迟短路，不进静默窗口、不写群历史
  5. 历史缓冲(history)：群聊写入 ring buffer + 落盘；不触发唤醒的闲聊到此为止
  6. 唤醒判定(wake)：@ / 引用 / 唤醒词 / 私聊直通；不触发则 Drop（不下载附件、不进静默窗口）
  7. 附件预处理(attachment)：仅对已触发消息下载到 media、账本登记
  8. 静默窗口(quietwindow) / 分片合并(fragmentmerge)：仅对会触发的消息攒批
  9. 产出 Trigger{SessionKey, Sender, Text, Attachments, ReplyRef}
   │
   ▼
SessionManager：解析/创建 Session → 入会话队列
   │
   ▼
ContextBuilder：系统提示词（人格 + 规则 + 记忆召回 + 历史）
   │
   ▼
Agent.Run（循环，≤ max_tool_iterations）
  LLM Provider(流式) ──▶ 文本增量 → OutboundEmitter（节流）──▶ Dispatcher ──▶ QQ
        │
        └─ tool_calls ─▶ ToolRegistry.Execute（按 sender tier 授权）─▶ 结果回填 LLM
   │
   ▼
回合结束：写 transcript → 用量账本 → 触发记忆增量作业（异步）
```

---

## 4. 核心接口契约

以下为各领域包对外暴露的最小接口（方法签名可能按实现微调，但语义不变）。

### 4.1 kernel/bus

```go
type Event struct {
    Topic     string         // 如 "message.inbound"
    ChannelID string
    SessionID string
    Payload   any
    Time      time.Time
}

type Bus interface {
    Publish(ctx context.Context, ev Event) error
    Subscribe(topic string, fn func(context.Context, Event)) (cancel func())
}
```

已实现主题：`message.inbound` / `message.outbound`（80 字预览摘要）、`usage`（落库后的用量摘要）、`session.event`（`action = reset | stopped | deleted`）、`memory.job`、`log`（慢订阅可丢弃，不阻塞发布方）。`internal/app` 在入站放行、出站成功、执行会话操作与记录用量后发布，管理台 SSE 订阅总线转发。

### 4.2 channel（接入层）

```go
package channel

type Scope string // "c2c" | "group"

// 入站统一事件：一切协议差异在这里被抹平。
type Event struct {
    ID         string      // 平台事件 id（去重用）
    Kind       EventKind   // message | interaction | notice
    ChannelID  string
    Scope      Scope
    PeerID     string      // c2c: 用户 openid；group: group_openid
    SenderID   string      // 发送者 openid
    SenderName string      // 展示名（没有则空）
    Text       string
    Attachments []Attachment
    ReplyRef   *ReplyRef   // 被动回复锚点（msg_id / event_id）
    ReceivedAt time.Time
    Raw        []byte      // 原始帧（排障）
}

type EventKind string
const (
    KindMessage     EventKind = "message"
    KindInteraction EventKind = "interaction" // 按钮/审批回调
    KindNotice      EventKind = "notice"      // 进群、成员变更等
)

type Attachment struct {
    Kind     string // image | file | audio | video | voice
    URL      string
    Filename string
    Size     int64
    MIME     string
    ASRText  string // 平台自带语音转文字（有则用）
}

type ReplyRef struct {
    MsgID string
    EventID string
    Seq int // 仅由 Dispatcher 填充的 msg_seq（同一锚点递增；上层与工具不填）
}

// 出站统一消息：由具体适配器降级到平台能力。
type Outbound struct {
    Scope      Scope
    PeerID     string
    Kind       OutboundKind // text | markdown | media | card
    Text       string       // text/markdown/card 标题
    Media      *OutMedia
    Card       *Card
    ReplyTo    *ReplyRef    // 优先被动回复；nil 表示主动发送（msg_seq 由 Dispatcher 分配，调用方不填）
    StreamKey  string       // 非空表示可流式更新的消息（能力允许时）
}

type OutMedia struct {
    Kind     string // image | file | voice | video
    Path     string // 本地路径（由 channel 负责上传）
    URL      string
    Filename string
    MIMEType string
}

type Card struct {
    Title, Desc, URL, CoverURL string
}

type Capabilities struct {
    Markdown   bool
    Streaming  bool
    Media      []string // 支持的媒体类型
    Card       bool
    Buttons    bool
    MaxTextLen int
}

type Receipt struct {
    PlatformMsgID string
    SentAt        time.Time
    Passive       bool // 是否走了被动回复
}

type Adapter interface {
    ID() string
    Start(ctx context.Context) error   // 阻塞至 ctx 取消或不可恢复错误
    Events() <-chan Event
    Send(ctx context.Context, msg Outbound) (Receipt, error)
    Capabilities() Capabilities
    Health() Health
}

type Health struct {
    State      string    // connecting | connected | reconnecting | fatal | disconnected
    Since      time.Time
    LastError  string
    LastEventAt time.Time
}
```

### 4.3 pipeline（消息管线）

```go
package pipeline

// Message 是管线内部的可变上下文。
type Message struct {
    Ev          channel.Event
    SessionKey  string
    SenderTier  auth.Tier // owner | admin | member | stranger
    Allowed     bool
    Drop        bool
    SilentDrop  bool     // 黑名单：不回复不记录触发
    TriggerText string
    History     []HistoryItem
    ReplyRef    *channel.ReplyRef
    Attachments []attachment.Ref
    ReceivedAt  time.Time
}

type Middleware interface {
    Name() string
    Handle(ctx context.Context, m *Message, next Next) error
}
type Next func(ctx context.Context, m *Message) error

type Chain struct{ /* 组装好的中间件列表 */ }
func (c *Chain) Run(ctx context.Context, init *Message) (*Trigger, error)

type Trigger struct {
    SessionKey string
    Message    *Message
}
```

### 4.4 agent

```go
package agent

type Provider interface {
    Name() string
    ListModels(ctx context.Context) ([]ModelInfo, error)
    // Chat 流式返回：文本增量、工具调用、结束原因、用量。
    Chat(ctx context.Context, req Request) (<-chan Chunk, error)
}

type Request struct {
    Model      string
    Messages   []Message     // system/user/assistant/tool
    Tools      []ToolSpec
    MaxTokens  int
    Temperature *float64
    Stream     bool
}

type Message struct {
    Role       string // system | user | assistant | tool
    Content    string
    ToolCalls  []ToolCall
    ToolCallID string
    Name       string
    Images     []ImagePart
}

type Chunk struct {
    DeltaText string
    ToolCall  *ToolCallDelta
    Done      bool
    Finish    string        // stop | tool_calls | length | error
    Usage     *Usage
    Err       error
}

type ToolSpec struct {
    Name        string
    Description string
    Schema      json.RawMessage
}

type Runtime interface {
    Run(ctx context.Context, req RunRequest, sink StreamSink) (RunResult, error)
    Stop(sessionID string) bool
}
```

实现补充：`Chunk.Reasoning` 透传 `reasoning_content` 增量，`RunResult` 增加 `Reasoning`（每轮始终收集，是否展示由 app 层决定）；`RunRequest` 增加 `Stream` 与 `RequireTool`（`tools.qq_send.mode=tool` 时置位：runtime 收集 `qq_send` 投递内容、以换行拼接持久化为 assistant 消息并忽略最终纯文本，主动搭话同样只持久化投递内容）。

`Runtime` 内部实现 tool-calling 循环、上下文拼装、超时中止、`/stop` 取消、用量统计。`StreamSink` 是出站节流层（把增量转成 `Outbound` 交给 Dispatcher）。

### 4.5 tool

```go
package tool

type Tier int // 0 stranger, 1 member, 2 admin, 3 owner

type Tool interface {
    Name() string
    Description() string
    Schema() json.RawMessage
    MinTier() Tier
    Scopes() []string // 允许的会话范围: c2c / group / both
    Execute(ctx context.Context, call Call) (Result, error)
}

type Call struct {
    SessionID string
    ChannelID string
    Scope     channel.Scope
    PeerID    string
    SenderID  string
    Tier      Tier
    Args      json.RawMessage
}

type Result struct {
    Text      string
    IsError   bool
    Deliver   []channel.Outbound // 工具可附带出站消息（如 send_file）
    Mutations []Mutation         // 供上层记录（如撤回锚点）
}

type Registry interface {
    Register(t Tool)
    ForTier(tier Tier, scope channel.Scope) []Tool // 只暴露该档位可用的工具
    Execute(ctx context.Context, name string, call Call) (Result, error)
}
```

### 4.6 memory

```go
package memory

type Store interface {
    AppendMessage(ctx context.Context, m StoredMessage) (int64, error)
    RecentMessages(ctx context.Context, sessionID string, limit int) ([]StoredMessage, error)
    // 召回：仅同 (channel, scope, peer) 且 active 的记忆，混合检索。
    Recall(ctx context.Context, q Query) ([]Hit, error)
    // 事实/日记/笔记写入。`
    UpsertFact(ctx context.Context, f Fact) (int64, error)
    AppendDiary(ctx context.Context, d Diary) error
    ForgetPeer(ctx context.Context, channelID string, peerID string, mode ForgetMode) error
}

type Embedder interface {
    Name() string
    Dims() int
    Embed(ctx context.Context, texts []string) ([][]float32, error)
}

type Query struct {
    ChannelID string
    Scope     channel.Scope
    PeerID    string
    Text      string
    TopK      int
    Kinds     []string // 为空=全部: transcript/fact/diary/note
    TimeFrom  *time.Time
}

type Hit struct {
    ChunkID    int64
    Kind       string
    Text       string
    Score      float64 // RRF 融合分
    SessionID  string
    SeqStart   int
    SeqEnd     int
}

type Consolidator interface {
    RunOnce(ctx context.Context) error // 增量回填 / 夜间巩固入口
}
```

### 4.7 其他领域接口（简）

```go
// persona
type Loader interface {
    Load(ctx context.Context, scope channel.Scope) (Prompt, error) // 热加载 + mtime 缓存
}

// schedule
type Scheduler interface {
    Add(job Job) (JobID, error)
    Cancel(id JobID) error
    List() []Job
}

// extension（MCP 客户端）
type Manager interface {
    List(ctx context.Context) ([]ExtensionInfo, error)
    Enable(ctx context.Context, name string) error
    Disable(ctx context.Context, name string) error
    Tools(ctx context.Context) ([]ToolSpec, error) // 汇聚为可调用工具
}
```

---

## 5. 模块详细设计

### 5.1 config（配置）

采用**「只读启动基线 + SQLite 动态配置」**两段式，管理台不回写 `config.yaml`：

- **启动基线** `config.yaml`（默认 `data/config.yaml`，`--config` 指定）：只读，放端口、密钥、通道凭据、基础路径等基础设施项；支持 `${VAR}` 与 `${VAR:-default}` 环境变量展开，密钥建议走环境变量。
- **动态配置**：存 SQLite `settings` 表（key 为点分路径如 `agent.model`、`rules.wake.strong`、`agent.quiet_window.idle_ms`，value 为 JSON）。管理台修改只写这张表。
- **生效配置解析顺序（定死）**：`内置默认值 → SQLite settings → config.yaml（含 env 展开）`。文件/env 是锁死的最高优先级：同一个键在 `config.yaml` 里显式写了（或经 `${ENV}` 注入），DB 里的值不生效、管理台显示只读并拒绝 `PATCH /settings`（400）；只有**未被文件/env 显式设置**的动态键才由 SQLite settings 控制、可由管理台修改。解析结果为一份不可变 `EffectiveConfig` 快照（每键附带 `source: default|db|file|env`），模块通过快照读取，热更新时原子替换指针。
- **只读约束**：`PATCH /settings` 只接受「动态键白名单 ∩ 未被文件/env 锁定」的键，其余返回 400 并注明来源（`locked_by: file|env`）。
- 校验失败启动即退出，错误信息定位到字段路径（`channels[0].access.c2c_mode: ...`）；`tools.qq_send.mode` 仅接受 `auto|tool`，`tts.*`、`schedule.*` 等按配置结构校验。
- 默认值集中在 `internal/config/config.go` 的 `Defaults()`，与示例配置 `configs/config.example.yaml` 保持同步。
- 可热加载范围（P1 起，已实现）：全部动态配置键（模型、工具轮数/超时/队列上限/历史条数/流式节流、`agent.show_reasoning`、`agent.context.*`、唤醒词、静默窗口、梗图档位、`memory.enabled`/`memory.consolidate.*`、`media.enabled`、`tts.*`、`tools.qq_send.mode`、`schedule.*`、`channels.N.*`（含 `streaming`/`text_chunk_limit`/`owners`/`access.*` 与热启停）等）；通道凭据默认存 SQLite 并热启停，仅当 `config.yaml`/env 显式填写时锁定只读；基础设施项（监听地址、日志格式等）需重启。

配置结构草案见 §8。

### 5.2 channel/qqofficial（QQ 官方 API v2 适配器）

**协议要点**（参考 akane 既有实现与 QQ 开放平台文档，实现时逐条核对）：

- **鉴权**：`POST https://bots.qq.com/app/getAppAccessToken` `{appId, clientSecret}` → `access_token`（约 7200s 有效）+ `expires_in`。适配器内做 token 缓存与提前 60s 刷新；401 时强制刷新并重试一次。
- **API Base**：`https://api.sgroup.qq.com`，请求头 `Authorization: QQBot <token>`、`X-Union-Appid: <appId>`。
- **网关**：`GET /gateway/bot` 取 `url`；WS 连接后收 `op=10 hello`（heartbeat_interval）→ 发 `op=2 identify`（token + intents + shard）或 `op=6 resume`（session_id + seq）；周期 `op=1` 心跳（2.5× 间隔无 ack 主动断开）；按 `s` 去重；断线按 `op=7 reconnect` / `op=9 invalid session` 策略处理：可 resume 则 resume，否则清 session 重新 identify；致命 close 码（4004/4010–4014/4914/4915）停止重连；指数退避重连（1s → 2s → … 上限 60s）。
- **Intents**：群与私聊事件（`GROUP_AND_C2C_EVENT = 1 << 25`），其余按需（互动事件 `INTERACTION` 等）。
- **入站事件归一化**：
  - `C2C_MESSAGE_CREATE` → `Scope=c2c`，`PeerID=author.user_openid`，`Text=content`，附件转 `Attachment`。
  - `GROUP_AT_MESSAGE_CREATE` → `Scope=group`，`PeerID=group_openid`，`SenderID=author.member_openid`；群内非 @ 消息需平台侧开启「接收所有消息」后以对应事件到达（按平台实际事件处理）。
  - `INTERACTION_CREATE` → `KindInteraction`，带 `EventID`（用于 `event_id` 被动回复）。
  - 其他通知类事件（机器人进群等）→ `KindNotice`。
- **被动回复 / 主动发送**：
  - 被动回复：`POST /v2/users/{openid}/messages`、`POST /v2/groups/{group_openid}/messages`，带 `msg_id`（或互动事件用 `event_id`）+ `msg_seq`（同一锚点的第几条，递增）。**`msg_seq` 的分配完全下沉到 `channel.Dispatcher`**：由 Per-anchor 计数器（随 `msgid-cache` 保存）在发送前原子自增，同一轮里流式文本、`sticker_send`、`send_file` 的 `Deliver` 共用同一锚点时段号连续不重复；上层与工具不感知、不填。
  - 被动窗口：群聊约 5 分钟、私聊约 30 分钟；同一 msg_id 有回复条数限制（默认 5 条量级），实现 `msgid-cache`（按 target 缓存最近可用 msg_id 与 TTL）+ `reply-limiter`（per-msg_id 计数与冷却）。
  - 三级兜底（对齐 akane `reply-target.ts`）：显式 `ReplyTo` → 缓存中最近未超频/未过期锚点 → 全部不可用则**主动推送**（不带 msg_id）。主动推送受平台频率配额限制，Dispatcher 统一节流。
- **消息类型**：
  - 文本：`msg_type=0`。
  - Markdown：`msg_type=2`（`markdown{content}`，可用 `keyboard` 挂按钮）。默认全部按 markdown 发送（对齐 akane）。
  - 媒体：先上传富媒体接口换 `file_info`（`POST /v2/users/{openid}/files` 或 `/v2/groups/{group_openid}/files`，支持 `url` 或 base64 `file_data`，含 `file_type` 与 `srv_send_msg`），再以 `msg_type=7` 发送 `media{file_info}`。超限走文件发送。具体字段在实现时对照官方文档写死常量与契约测试。
  - 图文卡片：`msg_type=8`（P2，对齐 roost `<<card:...>>`）。
- **流式**：`qqofficial` 适配器当前 `Capabilities.Streaming=false`（官方 API 无稳定流式编辑接口）；上层仅对「C2C + 适配器声明 Streaming + `channels.N.streaming=true`」启用增量流式，群聊与非流式适配器统一退化为「节流缓冲 + 最终一次性分段 Markdown」。Dispatcher 对同一 `StreamKey` 串行化并保持同一被动锚点；非流式适配器丢弃中间增量，仅在 `StreamFinal` 时按完整文本分段发送。流式失败且尚未发出任何分片时回退为普通 `sendText`。`Capabilities.Streaming` 如实上报，上层不假设。
- **分段**：Markdown 感知切分（代码块/表格不截断，长度上限取 `Capabilities.MaxTextLen` 与配置 `text_chunk_limit` 较小值）。
- **断线与健康**：`Health()` 暴露 state / last error / last event；适配器状态为 `connecting | connected | reconnecting | fatal | disconnected`，管理台通道列表另在未启动时按凭据显示 `unbound`（未绑定）或 `disabled`（已禁用）；「接入」页实时显示。
- **扫码绑定（已实现）**：对齐 akane 上游 `qqbot-connector` 的扫码创建机器人流程。`QQConnect` 客户端对接 `https://q.qq.com/lite/create_bind_task`（随机 32 字节 key 标准 base64）与 `poll_bind_result`（status 0/1/2/3 = NONE/PENDING/COMPLETED/EXPIRED）；完成后用 key 做 AES-256-GCM 解密 `bot_encrypt_secret`（布局 nonce(12)||ciphertext||tag(16)）得到 AppSecret，`bot_appid` 兼容字符串/数字。绑定页 URL 为 `https://q.qq.com/qqbot/openclaw/connect.html?task_id=…&source=peanuts&_wv=2`。App 层状态机：`BindState()` 给出 idle/waiting/saving/bound/failed/unavailable；2s 轮询，EXPIRED 自动重建任务换码；COMPLETED 后把 `channels.N.app_id/app_secret` 写入 SQLite settings（`SetDynamicMany` 原子发布）并热启动/重启通道；`Unbind` 取消任务、删除两键并停止通道。配置文件或环境变量提供的凭据（`Source` 为 `file`/`env`）锁定为只读（`locked_by`），拒绝扫码覆盖。管理 API：`GET /api/v1/bind/qq`、`POST /api/v1/bind/qq/{start,refresh,unbind}`；Web 管理台「接入绑定」页展示二维码、轮询状态、刷新与解绑。未绑定通道不阻塞启动（配置警告 + 通道状态 `unbound` + `check` 跳过探测）。

不变量：

- `Send` 必须并发安全；同一 `Outbound.StreamKey` 的更新串行。
- `msg_seq` 只由 Dispatcher 分配，`Outbound` 无此字段；锚点切换（兜底到其他 msg_id 或主动推送）时序号重新起算。
- 被动回复失败（40034005 等过期/超频错误）自动按三级兜底重试，不向上抛给 Agent。
- 原始事件帧保存到日志 debug 级别，便于排障。

### 5.3 pipeline（消息管线）

中间件按固定顺序装配，每个中间件可读/改 `Message`，可短路（`Drop`/`SilentDrop`）。**顺序本身就是安全与性能设计**：未授权流量在最前面被丢弃且零成本；命令在最前面短路不等窗口；群聊闲聊在唤醒判定处终止，不下载附件、不进静默窗口。

| # | 中间件 | 职责 | 关闭/未命中时行为 |
|---|---|---|---|
| 1 | `dedup` | 按 `Event.ID` LRU 去重（TTL 10min） | 总是开启 |
| 2 | `access` | 访问控制：`c2c_mode/group_mode = open|allowlist|disabled` + `deny` 黑名单（优先于 mode）。未授权/黑名单 = `SilentDrop`：零输出、零落盘、零下载、不建任何定时器 | 总是开启 |
| 3 | `tier` | 身份分级：owner（配置的 openid 列表）/ admin（群管理员，若有事件字段）/ member / stranger；认不出一律 stranger | 总是开启 |
| 4 | `command` | 斜杠命令命中则执行并经 Dispatcher 回复、短路返回（见 5.11）。位于静默窗口之前，`/stop` `/ping` 零延迟；命令不进群历史 | 总是开启 |
| 5 | `history` | 群聊维护每 peer 环形缓冲（容量 `history_limit`，默认 10）并落盘到 `messages`（`meta.role='context'` 可区分）。后续若未触发唤醒，该消息只停留在历史中 | 关闭则不缓存 |
| 6 | `wake` | 触发判定：私聊直通；群聊 = @机器人 / 引用机器人消息 / 强唤醒词独立成词 / 弱唤醒词 + 呼格信号；排除片段（如「熊猫」「猫粮」）；**发送者昵称与历史永不进匹配串**。算法从 akane `wake.ts` 移植并保留其 golden 测试。**活跃窗口放行**：若当前 `(SessionKey, SenderID)` 正处于 quietwindow 活跃攒批窗口内（由 quietwindow 暴露的 `Active(sessionKey, senderID) bool` 查询），即使本条没再 @/无唤醒词也直接放行给后续合并。未触发且不在活跃窗口 → `Drop`（不进入后续任何步骤） | `enabled=false` 时群聊仅 @ 触发 |
| 7 | `attachment` | 仅对已触发消息：下载附件 → `media`（账本去重/单飞/配额，TTL 清理），生成 `attachment.Ref` | 关闭则只保留 URL |
| 8 | `quietwindow` | 空闲静默窗口：她空闲时攒同一人的连续分片，只触发一次。默认 `idle_ms=8000`、`empty_shell_ms=20000`、`max_wait_ms=30000`、`max_fragments=4`；显式 `0`=关闭。只接收已通过 access/tier/wake 的消息 | 关闭时链序与无此中间件完全一致 |
| 9 | `fragmentmerge` | 窗口内分片合并：归属、附件聚合、msg_id 锚点取第一条、文本拼接 | 随 quietwindow |
| 10 | `trigger` | 生成 `Trigger` 交给 SessionManager | — |

顺序不变量（写进测试）：

- 黑名单/未授权消息在 `access` 即被丢弃：不产生媒体文件、不写 `messages`、不启动静默窗口计时器。
- 命令在 `quietwindow` 之前短路：`/stop` 不受任何攒批延迟影响。
- 群聊未触发唤醒的消息在 `wake` 终止：不触发附件下载、不占用静默窗口、不进入会话队列（只保留 history 一条记录）。
- 例外：`(SessionKey, SenderID)` 处于 quietwindow 活跃攒批窗口内时，`wake` 直接放行（连续发言分片不带 @ 也能并入同一窗口）；窗口关闭后首条行为恢复为必须触发唤醒。
- `attachment` 在 `quietwindow` 之前：攒批合并时附件已落地，合并结果直接引用本地路径。

中间件不直接调用 LLM；不直接向 QQ 发消息（命令中间件的回复通过 `Dispatcher` 返回）。

### 5.4 session（会话管理）

- `SessionKey = <channel_id>:<scope>:<peer_id>`（例如 `qq-main:group:ABC123`），一个 QQ 群或私聊用户 = 一个长期会话，跨重启保留。
- `Session` 持久化字段：`id(uuid)`、`channel_id`、`scope`、`peer_id`、`title`、`model_override`、`preset`、`created_at`、`updated_at`。
- 解析策略：内存缓存 → 数据库恢复 → 新建；会话记录常驻数据库（数量小），不随闲置销毁（上下文按需从库组装）；`session.Manager.IdleTTL`（默认 30 分钟，`<=0` 关闭）定期回收闲置的内存缓存条目与空闲串行队列 worker，不删数据库记录、不影响转录。
- 每会话串行队列 `max_queue=20`（可动态配置）：满则拒绝并回复「稍后再试」。
- 会话操作：`/new`（重置上下文指针：后续上下文只取新 epoch 的消息）、`/compact`（开启新 epoch 并以摘要开场）、`/stop`（取消在途回合）、删除会话（管理台「会话」页或 `DELETE /api/v1/sessions/{id}`：先停止在途回合，若队列仍忙则在 5 秒内等待排空，超时返回 409 冲突；成功后清理历史环形缓冲、内存缓存与数据库转录并发布 `session.event` `action=deleted`）。

### 5.5 agent（推理运行时）

- **Provider 实现与工厂**：`llm.providers.<name>.type` 通过 `agent` 包的类型工厂创建具体实现，内置 `openai-compatible`（DeepSeek、OpenAI、本地 vLLM/Ollama 等统一走它；流式解析 SSE `data:` 行，兼容 `reasoning_content` 透传为思考态）与 `anthropic-compatible`（Anthropic Messages 协议，支持流式 SSE、tool_use/tool_result、图片与 `thinking`；`base_url` 末尾带 `/v1` 时自动归一化，避免拼接出 `/v1/v1/messages`；`tool_result` 块使用 `content` 字段）。
- **Provider 配置与热加载**：`llm.providers.<name>.{type,base_url,api_key,models}`、`llm.default_provider`、`llm.default_model` 均为动态配置键（可由 SQLite settings 管理，显式写在 `config.yaml`/env 的键保持只读锁定）。`agent.Manager` 按配置哈希缓存已创建实例，配置变更后自动重建，runtime、视觉、TTS 与连通性探测（在线 `/api/v1/providers/{name}/test` 与 `peanuts check`）均按当前生效配置动态解析，新增/修改提供方无需重启。新增自定义平台只需通过 `agent.RegisterProviderFactory` 注册工厂，无需改动调用方。
- **思考过程展示（`agent.show_reasoning`，默认 `false`，动态键可热切换）**：runtime 每轮都收集 `Reasoning`；仅当开关开启且回复正文非空时，经 `formatReasoningReply` 统一格式化为 `<details>\n<summary>思考过程</summary>\n\n<trimmed reasoning>\n\n</details>\n\n<text>` 折叠在回复前（流式与非流式/回退路径一致）。流式路径中推理增量单独到达时不触发 flush，避免只有思考没有正文时泄露空回复/工具轮；推理内容不写入转录，也不进入历史消息。
- **tool-calling 循环**：
  1. 组装请求：system（人格 + 规则）+ 历史消息（从 `messages` 取当前 epoch，最近 N 条，超阈值先压缩）+ 用户输入 + 工具定义（按 `Tier` 过滤）与历史 tool 结果；
  2. 流式请求；文本增量经 `StreamSink` 节流输出（默认 1.5s 或 80 字触发一次，`agent.stream_throttle_ms` 可调；仅 C2C 且通道/适配器支持流式时启用，群聊与非流式适配器不流式，最终分块发送）；
  3. 若返回 `tool_calls`：按序执行（授权在 `Registry` 层再校验一次），结果作为 `tool` 消息回填，继续循环；
  4. 达到 `max_tool_iterations` 或 `stop` 结束；`processing_timeout`（默认 30 分钟）超时取消并提示；`/stop` 通过 `Runtime.Stop(sessionID)` 取消。
- **上下文压缩**：当估算 token 超过 `agent.context.window_tokens` × `compress_at_ratio`（默认 0.75）时，把最旧一段交给同一 Provider 生成摘要（固定 prompt），开启新 epoch 并以摘要消息（`role=summary`）开场（历史中显示为「早前对话摘要」），保留最近 `keep_recent` 条；`/compact` 可手动触发（已实现「开新会话 + 摘要开场」）。
- **模型路由**：每会话可覆盖模型（`/model`），否则用 `llm.default_model`；`/preset` 切换工具集与提示词片段（已实现）。
- **用量账本**：每轮记录 provider/model/input_tokens/output_tokens/cached_tokens/耗时/是否错误到 `usage_logs`，供管理台趋势图。
- **失败处理**：网络/5xx 重试 2 次（指数退避）；失败给用户一句友好提示（「模型服务暂时不可用，稍后再试」），不暴露内部堆栈；日志记完整原因。

### 5.6 tool（工具与会话内能力）

内置工具清单（`MinTier` 表示最低可用档位）：

| 工具 | 档位 | 说明 | 阶段 |
|---|---|---|---|
| `qq_send` | member | 模型主动发言：一次调用 = 一条独立消息，支持文本/引用/@/媒体（图片/视频/语音/文件）/图文卡片（`msg_type=8`）；发言模式由 `tools.qq_send.mode` 控制（`auto|tool`，见下） | 已实现 |
| `send_file` | member | 发送本地文件；路径白名单（`allowed_roots` + media 目录）；单轮 `max_files` 限制 | 已实现 |
| `describe_image` | member | 视觉理解：调用配置的视觉模型（`vision.provider/model`），输入 media 里的图片 | 已实现 |
| `recall` | member | 记忆召回：`memory.Recall`，返回带时间/来源的片段 | 已实现 |
| `memory_note` / `memory_search` | owner | 让模型主动记一条 / 查旧账（对齐 roost 记忆工具） | 已实现 |
| `ask_question` | member | 向用户提问：单选=内联按钮（无按钮渠道/发送失败自动回退编号文本），多选/开放题=编号或自由文本回复；`tools.ask_question.timeout` 默认 5 分钟；`/stop` 可中止 | 已实现 |
| `approval` | owner | 高危操作请求主人确认（按钮「允许一次/拒绝」，仅主人点击有效）；一次性、nonce 校验、`tools.approval.ttl` 默认 5 分钟；不支持按钮或发送失败时 fail-closed（不执行） | 已实现 |
| `group_info` / `group_member` | member | 群信息、成员名单（只读） | 已实现 |
| `group_admin` | owner | 禁言/撤回他人/全员禁言/黑名单（写操作，经 approval 中继） | 已实现 |
| `sticker_send` | member | 按序号/标签发梗图（见 5.9） | 已实现 |
| `tts_send` | member | 语音合成：`tts.enabled=true` 时注册，调用配置 Provider 的 OpenAI 兼容 `/audio/speech` 生成语音并以媒体发送（`tts.provider` 须存在于 `llm.providers`） | 已实现 |
| `sleep` / `finish` 等 | member | 表达类（如 `<await-reply>` 语义） | 未内置，P2 按需 |

**`qq_send` 发言模式（`tools.qq_send.mode`，默认 `auto`，动态键可热切换）**：

- `auto`：最终纯文本由通道自动发送（流式/分段 Markdown）；`qq_send` 仍可用于引用、@、媒体、图文卡片或分段主动发言。
- `tool`：本轮必须通过 `qq_send` 发言。app 层 `requireToolReply` 禁用流式并忽略最终纯文本；runtime 在 system 提示末尾追加 `[发言方式]` 指令（要求用 `qq_send` 发送、直接输出的普通文本不会发送给用户），本轮成功投递的 `qq_send` 文本按 `\n` 拼接后作为 assistant 消息持久化（不持久化最终纯文本，投递为空则不持久化）；主动搭话路径同样只持久化实际投递内容。若模型出错，app 仍发送友好错误提示。

扩展工具（MCP）已实现并进入同一个 `Registry`，统一以 `mcp_<扩展名>_<工具名>` 命名，默认 `MinTier=owner`、可在管理台逐个改档与作用域（详见 5.12）。

权限不变量：**每一轮**按 `Message.SenderTier` 重新计算可见工具集；认不出身份一律 `stranger`（只聊天，无工具）；黑名单在管线层已零输出。

### 5.7 memory（记忆）

**分层与模型**：

1. **Transcript（原文）**：`messages` 表，每会话完整消息记录（含工具调用摘要、附件元数据）。
2. **Chunks（可召回记忆）**：`mem_chunks`，按「回合边界 + 静默窗口」切片（对齐 akane chunking），落地即带归属 `(channel_id, scope, peer_id)`；`vector BLOB` 存 float32 LE，`dims/model` 与向量绑定；模型或维度变更 → 标记旧向量失效并整库重建（不混存新旧向量）。
3. **Facts / Diary / Notes（已实现）**：
   - `mem_facts`：主体-谓词-客体三元组 + 自然语言陈述 + 置信度/重要度 + 状态（active/archived/forgotten）+ 来源 chunk。
   - `mem_diary`：按天/会话的日记摘要 + 衰减系数。
   - `mem_edges`（知识图谱）：由 facts 抽取的实体关系边。
4. **巩固（Consolidation）**：后台 worker。增量回填：`mem_chunks` 的 FTS 与向量补齐；夜间任务（已实现，`memory.consolidate.schedule` 默认 `0 4 * * *`，管理台与 `POST /api/v1/memory/consolidate` 可手动触发）：打分、升降级、过期压缩、抽三元组、写日记。全部走 `memory.job` topic，独立预算，不占白天对话延迟。

**检索引擎**：hybrid = 逐词 AND（FTS5 trigram 分词）+ 余弦 → RRF 融合（k=60，权重可调）→ TopK 限额（默认 6）。

- **向量查询不常驻内存**：查询时按 `(channel_id, scope, peer_id, status='active')` 走索引**流式扫描** SQLite 行（`sql.Rows` 逐行取 `vector` BLOB），边读边算余弦，用一个长度为 `TopK` 的最小堆维护候选。单次查询额外内存恒定在 KB 级，与库中 chunk 总量无关；`TopK` 条数由堆大小封顶（默认 6，上限 50）。5 万条 × 1024 维场景下不占常驻堆，也不触发 `MemoryMax=256M` 风险。
- 候选集先按 peer 过滤（索引 `idx_chunks_peer`），隐私隔离同时把扫描范围压到单 peer，天然控制查询耗时；每行映射为 `mem_chunks` 的一次顺序读取，不做 ORM 全量加载。
- **降级**：`embedder.type=none`（P1 默认）或 Embedder 不可达时自动走纯 FTS5 关键词档（首次降级日志打一次 warn，恢复后自动回到 hybrid）。

**隐私边界（硬不变量）**：召回只认同 `(channel_id, scope, peer_id)` 且 `status=active` 的记录；`scope=global` 的跨群事实必须显式标记 `shared=true`；解析不出归属的 chunk 只进索引、永不可召回；`/forget` 按人三档：断链（默认，不再提起，数据保留可恢复）/ 归档留快照 / 彻底删除（二次确认）。

**P1 实现要点（v1）**：

- **切片**：只取 `user`/`assistant`/`context` 三种角色（`tool`/`summary`/`system` 不入记忆）；`user` 消息开启新 chunk，`context` 在已有非 context 内容时另起一块，`assistant` 跟随当前回合；消息间隔超过 30 分钟或单块超过 1200 字时切分；标签为 `助手`、`群友(昵称/ID)`、用户昵称/ID/`对方`。
- **增量回填**：每个会话以 `max(seq_end)` 为游标，只切新增消息；回合结束与群上下文写入后投递回填提示，worker 每 10 分钟兜底全量扫描并补齐缺失/过期向量；归属不完整的会话写入 `status='unattributed'`（仅入索引，永不可召回）。
- **关键词档**：查询抽取小写关键词（2–24 字，最多 8 个；超过 6 字的中文长句按常见虚词切分），≥3 字的词走 FTS5 trigram 短语并 AND，短词走转义后的 `LIKE`；全库或无可走 FTS 的词时统一 `LIKE`。
- **混合档**：查询向量与按 peer 流式扫描的 active chunk 余弦匹配；仅比较 `embed_model` 与 `dims` 一致的向量，低于 `VectorFloor=0.45` 丢弃；关键词与向量两条排名经 RRF（k=60）融合，同分取较新 chunk。embedder 失败自动降级关键词档并只告警一次，恢复后下次召回自动回到 hybrid。
- **召回出口**：`recall` 工具返回带时间与来源（关键词/语义/关键词+语义）的片段，总长限 3000 字；系统提示在 `[当前会话]` 之前注入 `<memory>` 块（限 2000 字，换行折叠为 ` / `），无命中/禁用/无归属时不注入；`recall` 工具要求模型使用 2–6 个词的简短关键词并禁止编造。

### 5.8 persona（人格）

- 文件化：`persona/direct.md`（私聊）、`persona/group.md`（群聊）、`persona/lessons/*.md`（按文件名排序拼接）、`persona/worldbook/*.md`（世界书，命中才注入）、`persona/sticker-levels.md`（四档积极度改写）。
- **世界书（`persona/worldbook/*.md`，`persona.worldbook_dir`）**：每个文件以 YAML front matter 声明 `keywords`（YAML 列表或逗号分隔字符串）与 `scope`（`all|c2c|group`，默认 `all`）；按文件名排序加载；以当前用户输入做大小写不敏感的子串关键词匹配，scope 不符或无关键词命中不注入；缺少 front matter、无有效关键词或 scope 非法的条目跳过。命中条目注入为 `# 世界书\n\n### <文件名去扩展名>\n<body>`，位于 lessons 之后、记忆召回/梗图说明之前。`mtime+size` 热加载。
- 热加载：按 `mtime+size` 缓存，文件改动下一次组装生效，无需重启。
- 提示词组装顺序（`ContextBuilder`，实际实现）：
  1. 平台规则底座（默认人格/安全/输出格式约束，代码内置或 `persona/*.md` 覆盖）
  2. 人格文件正文 + lessons
  3. 世界书命中条目（`# 世界书`）
  4. 梗图库概览（`[梗图库]`，档位非 `off` 且已索引梗图时）
  5. 记忆召回片段（`<memory>` 包裹，带时间；命中时）
  6. 当前会话状态（`[当前会话]`：scope、发送者展示名与档位、时间、附件标签）
  7. 历史消息
  8. 按需指令块：主动搭话 `[主动搭话]` 或 `tools.qq_send.mode=tool` 的 `[发言方式]`
- 人格管理走管理台「人格」页（在线新建/编辑/删除 `direct.md`、`group.md`、`sticker-levels.md`、`lessons/*.md`、`worldbook/*.md`）或直接改文件。

### 5.9 media 与 sticker

- **media**：`data/media/<channel>/<yyyymmdd>/<hash>.<ext>`；下载账本 `media_ledger`（去重、单飞、大小上限 `max_mb=200`、每日配额、TTL 默认 24h 由清理 worker 删除）；下载失败降级为标签（不把死链接给模型）。
- **sticker（梗图）**：`data/stickers/<分类>/<文件名>` + 同名 `.tags` 侧车（或文件名含标签）；内存索引「序号 → 路径/标签/分类」，不把全量清单塞 prompt（防上下文膨胀），只在系统提示给「梗图库使用说明 + 分类概览」；模型通过 `sticker_send` 按序号/标签发送；积极度四档 `off/quiet/normal/active` 按人格文件改写生效（对齐 akane）。

### 5.10 schedule（排期与主动搭话，已实现）

- 通用 `Scheduler`：一次性/间隔/cron 表达式（内置轻量 cron 解析，不引重库）；任务类型：`proactive`（主动搭话）、`consolidate`（记忆巩固）、`cleanup`（清理过期媒体并释放空间）、`digest`（每日用量小结推送到目标会话）。
- 所有任务落 `jobs` 表（重启恢复、记录下次运行时间与最近运行结果）；管理台「排期」页与 `GET/POST/PATCH/DELETE /api/v1/jobs`、`POST /api/v1/jobs/{id}/run` 支持增删改与手动触发；支持 `enabled` 开关与 PATCH 局部更新；`proactive` 必须带目标（channel/scope/peer），时间/间隔/kind 非法返回 400。
- **主动搭话 / 觉醒**（对齐 roost）：三类机会（`appointment` 约定 / `miss` 想你 / `random` 随性）打分（`schedule.threshold`），受冷却 `cooldown_minutes`、每小时上限 `hourly_cap`、静默时段 `quiet_start..quiet_end`、`/silent N` 群静音、`/quiet` 安静群节奏约束；记录 `peer_state`（最近用户/机器人/主动时间、晚安时间、静音截止、节奏）与 `proactive_log`（机会分、是否开口）。「刚说完晚安 `goodnight_minutes` 分钟内不重复冒出」——命中时直接跳过、不询问模型、不计入成功次数。
- 主动搭话运行时只暴露 `qq_send` 工具并在 system 追加 `[主动搭话]` 提示（包含机会说明与约定提示）；模型可保持沉默（不调用工具）或调用 `qq_send` 发送文本/媒体/卡片，投递内容持久化为 assistant 消息，空回复不落转录；`schedule.enabled=false` 时任务仍可手动触发但主动搭话跳过。
- **群节奏与静音命令**：`/silent [N]`（群静音，上限 7 天，owner/admin）、`/quiet` `/normal` `/chatty` 调整静默窗口缩放（安静 ×2、活跃 ×0.5，`max_fragments` 不变，最小 1ms 夹紧），静音群消息进入历史和活跃时间但仍不唤醒模型，命令仍可回复。

### 5.11 command（斜杠命令）

| 命令 | 说明 | 权限 |
|---|---|---|
| `/new`（`/reset` `/clear`） | 开始新会话上下文 | member |
| `/compact` | 压缩会话历史 | member |
| `/stop` | 中止当前生成 | member |
| `/model [name]` | 查看/切换模型（per-session） | member（切换 owner 可限） |
| `/preset [name]` | 查看/切换预设 | member |
| `/status`（`/bot-status`） | 会话状态（模型、用量、上下文占比） | member |
| `/forget [break\|archive\|delete [confirm]]` | 遗忘当前会话对象的记忆（群聊需 admin/owner；delete 需二次确认） | member（群聊 admin/owner） |
| `/ping` | 延迟检测（入站→出站耗时、WS 状态） | member |
| `/help` | 命令列表 | member |
| `/silent [N]` | 群静音 N 分钟（上限 7 天，0/无参解除） | admin/owner |
| `/quiet` `/normal` `/chatty` | 群节奏档（静默窗口 ×2 / 基准 / ×0.5） | admin/owner |

命令在管线 `command` 中间件短路执行，不进入 LLM；未知 `/` 开头文本按普通消息处理。

### 5.12 extension（MCP 扩展，已实现）

- 客户端实现 MCP 的两种传输：stdio（子进程）与 Streamable HTTP；连接生命周期由 `kernel` 管理，停用/卸载/重载时回收连接与进程。
- 扩展定义落 `extensions` 表（名称仅小写字母/数字/`-`/`_`，1–32 字符）；支持声明配置 schema（string/integer/number/boolean，`enum`/`minimum`/`maximum`/`secret`/`password`/`writeOnly`），启动参数、环境变量值与 HTTP 地址中可用 `${配置项名}` 引用。
- 管理台「扩展/工具」页与 `/api/v1/extensions`（list/install/update/uninstall/enable/disable/reload）、`GET /api/v1/tools`、`PUT /api/v1/tools/{name}`：安装、启停、重载、查看暴露工具清单并配置 `MinTier` 与作用域。
- 扩展工具统一以 `mcp_<扩展名>_<工具名>` 命名并入 `tool.Registry`，默认 `MinTier=owner`；扩展发起的主动消息走 `Dispatcher`（受群聊对外静默等策略约束）。

### 5.13 storage（SQLite）

- **唯一 SQL 归属地**：`internal/storage` 是唯一持有 `*sql.DB`、执行 SQL 的包，按领域分文件实现各模块定义的持久化接口（messages、sessions、settings、memory、usage、jobs、media、peer_state、extensions）；领域包（如 `memory`）只放接口与纯逻辑（chunking、检索融合、巩固编排）。
- 打开参数：`WAL`、`busy_timeout=5000`、`foreign_keys=ON`、`synchronous=NORMAL`；单写连接池（`SetMaxOpenConns(1)` 写入 + 独立读连接或统一单连接，中小负载足够）。
- 迁移：`internal/storage/migrations/*.sql` 内嵌，`schema_migrations` 记录版本，启动自动迁移。当前为 `001_init` 至 `011_extensions`（含 FTS5 触发器、消息压缩标记、媒体过期索引、chunk 会话索引、用量时间索引、facts 索引、chunk 回填游标、记忆层状态、`peer_state`/`proactive_log`、`extensions`）。
- 备份（已实现）：管理台一键导出 `data.db` 一致性快照（`VACUUM INTO`）+ `config.yaml` + `persona/` + `stickers/` 打成 zip 存 `data/backups`；支持下载、删除、从已有备份或上传 zip 恢复（校验清单/数据库可打开/归档路径安全，覆盖前自动创建 pre-restore 备份，恢复后提示重启生效）；媒体缓存、日志与 admin token 不进备份。
- `peer_prefs` 为早期预留兼容表（当前代码未读写；会话级 `model`/`preset` 覆盖实际存 `sessions.model`/`sessions.preset`，后续如做跨会话对端偏好再用）。

核心表（DDL 草案）：

```sql
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

-- 动态配置（管理台修改只写这里；config.yaml 只读基线，见 5.1）
CREATE TABLE settings (
  key TEXT PRIMARY KEY,          -- 点分路径，如 "agent.model"、"rules.wake.strong"
  value_json TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE sessions (
  id TEXT PRIMARY KEY,
  channel_id TEXT NOT NULL,
  scope TEXT NOT NULL,                -- c2c | group
  peer_id TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  preset TEXT NOT NULL DEFAULT '',
  epoch INTEGER NOT NULL DEFAULT 0,   -- /new 递增，用于上下文分界
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(channel_id, scope, peer_id)
);

CREATE TABLE messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  epoch INTEGER NOT NULL,
  role TEXT NOT NULL,                 -- user | assistant | tool | summary | system
  sender_id TEXT NOT NULL DEFAULT '',
  sender_name TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL,
  msg_id TEXT,                        -- 平台消息 id（被动回复锚点/去重）
  reply_to TEXT,
  meta_json TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);
CREATE INDEX idx_messages_session ON messages(session_id, epoch, id);
-- 带上 channel_id，为 P3 多通道/多实例留余地
CREATE UNIQUE INDEX idx_messages_msgid ON messages(channel_id, msg_id) WHERE msg_id IS NOT NULL;

CREATE TABLE peer_prefs (               -- 早期预留兼容表，当前未读写
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  preset TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(channel_id, scope, peer_id)
);

CREATE TABLE mem_chunks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  seq_start INTEGER NOT NULL, seq_end INTEGER NOT NULL,
  kind TEXT NOT NULL DEFAULT 'transcript', -- transcript | fact | diary | note
  text TEXT NOT NULL,
  importance REAL NOT NULL DEFAULT 0,
  vector BLOB, dims INTEGER, embed_model TEXT,
  status TEXT NOT NULL DEFAULT 'active',    -- active | archived | forgotten
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE INDEX idx_chunks_peer ON mem_chunks(channel_id, scope, peer_id, status);
CREATE INDEX idx_chunks_session ON mem_chunks(session_id, seq_end);

CREATE VIRTUAL TABLE mem_chunks_fts USING fts5(
  text, content='mem_chunks', content_rowid='id', tokenize='trigram'
);
-- 由触发器同步 INSERT/UPDATE/DELETE；若运行环境 FTS5 异常则降级为 LIKE 查询

CREATE TABLE mem_facts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '',
  shared INTEGER NOT NULL DEFAULT 0,
  subject TEXT NOT NULL DEFAULT '', predicate TEXT NOT NULL DEFAULT '', object TEXT NOT NULL DEFAULT '',
  statement TEXT NOT NULL,
  confidence REAL NOT NULL DEFAULT 0.5, importance REAL NOT NULL DEFAULT 0.5,
  source_chunk_id INTEGER,
  status TEXT NOT NULL DEFAULT 'active',    -- active | archived | forgotten
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE INDEX idx_facts_peer ON mem_facts(channel_id, scope, peer_id, status);

CREATE TABLE mem_diary (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '',
  day TEXT NOT NULL,                        -- YYYY-MM-DD
  content TEXT NOT NULL, mood TEXT NOT NULL DEFAULT '', decay REAL NOT NULL DEFAULT 1.0,
  status TEXT NOT NULL DEFAULT 'active',    -- active | archived | forgotten
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
  UNIQUE(channel_id, scope, peer_id, day)
);

CREATE TABLE mem_edges (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '',
  src TEXT NOT NULL, rel TEXT NOT NULL, dst TEXT NOT NULL,
  weight REAL NOT NULL DEFAULT 1.0, source_fact_id INTEGER,
  status TEXT NOT NULL DEFAULT 'active',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE INDEX idx_mem_edges_peer_status ON mem_edges(channel_id, scope, peer_id, status);

CREATE TABLE usage_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL, channel_id TEXT NOT NULL,
  provider TEXT NOT NULL, model TEXT NOT NULL,
  input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
  cached_tokens INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0, error INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);

CREATE TABLE media_ledger (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, url_hash TEXT NOT NULL, path TEXT NOT NULL,
  size INTEGER NOT NULL, mime TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, expires_at INTEGER
);

CREATE TABLE jobs (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, spec_json TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1, last_run_at INTEGER, next_run_at INTEGER,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

CREATE TABLE mem_chunk_cursors (        -- 增量回填游标（008）
  session_id TEXT PRIMARY KEY,
  cursor INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE peer_state (               -- 主动搭话/群节奏状态（010）
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  last_user_at INTEGER, last_bot_at INTEGER, last_goodnight_at INTEGER,
  last_proactive_at INTEGER, silent_until INTEGER,
  rhythm TEXT NOT NULL DEFAULT 'normal', updated_at INTEGER NOT NULL,
  PRIMARY KEY(channel_id, scope, peer_id)
);

CREATE TABLE proactive_log (            -- 主动搭话机会记录（010）
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  channel_id TEXT NOT NULL, scope TEXT NOT NULL, peer_id TEXT NOT NULL,
  opportunity TEXT NOT NULL DEFAULT '', spoke INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX idx_proactive_log_peer ON proactive_log(channel_id, scope, peer_id, created_at);

CREATE TABLE extensions (               -- MCP 扩展（011）
  name TEXT PRIMARY KEY,
  spec_json TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
```

> 实际 DDL 以 `internal/storage/migrations/*.sql` 为准，上表为对齐后的概览（补充索引：`idx_usage_created_at`、`idx_media_expires`、`idx_chunks_session`、`idx_facts_peer`、`idx_mem_diary_peer_day`、`idx_mem_diary_peer_status`、`idx_mem_edges_peer_status`、`idx_proactive_log_peer`）。

### 5.14 server（管理 API + Web）

- 监听地址默认 `127.0.0.1:8787`；REST 鉴权：`Authorization: Bearer <admin_token>`（首次启动自动生成并打印日志/写入数据目录 `admin.token`，管理台登录页输入一次存 localStorage）。不自带 TLS：部署建议反代（Caddy/Nginx）或走内网/安全组；本地调试 `localhost` 可直接用。
- **SSE 鉴权**：浏览器原生 `EventSource` 不能带自定义请求头，采用**一次性 ticket**：`POST /api/v1/events/ticket`（Bearer 鉴权）返回 30 秒有效、单次消费的短码；前端 `GET /api/v1/events?ticket=<短码>` 建流。长期 `admin_token` 永不进 URL / 反代日志。ticket 存内存，过期或已用即失效；前端重连前重新申请。
- API 分组（`/api/v1`，标注 P0 的为 P0 交付，其余 P1+）：
  - `GET /status` 运行状态、通道健康、版本、内存【已实现】
  - `GET /logs?level=&limit=`（内存环形缓冲最近 N 条）、`POST /events/ticket`、`GET /events?ticket=`（SSE）【已实现】。SSE 事件：`ready`（建流）、`status`（周期状态快照）、`log`（实时日志）、`message`（总线 `message.inbound`/`message.outbound` 摘要）、`usage`（落库用量摘要）、`session`（`action=reset|stopped|deleted`），其余总线 topic 按原名转发。
  - `POST /debug/chat`（不经过 QQ 直接跑一轮会话，自测用）【已实现】
  - `GET /config`（生效配置 + 来源标记 `Sources`/`Locked`/`Dynamic` + 启动警告，密钥脱敏 `****`）、`PATCH /settings`（body `{set:{key:rawJSON},unset:[key]}`；白名单校验后单事务写 SQLite settings 并原子热发布；`"****"` 忽略、JSON null 等同 unset；文件/env 锁定键返回 400 + `locked_by`/`key`；修改 `channels.N.*` 时自动热启停/重启对应通道）【已实现】
  - `GET /providers`（提供方列表、默认提供方与模型、来源/锁定标记，密钥脱敏）、`POST /providers`（新增 `{name,type,base_url,api_key,models}`）、`PATCH /providers/:name`（修改，锁定字段拒绝）、`DELETE /providers/:name`（默认提供方不可删除）、`POST /providers/:name/test`（按当前配置探测连通性与模型数）【已实现】
  - `GET /channels`（运行态 + 通道相对 `sources`/`locked`）、`PATCH /channels/:id`（`enabled/app_id/app_secret/streaming/text_chunk_limit/owners/access.*`，严格 JSON，`app_secret="****"` 忽略）、`POST /channels/:id/restart`【已实现】
  - `GET /sessions`（含 pending/running/busy）、`GET /sessions/:id/messages?limit=`、`POST /sessions/:id/reset`、`POST /sessions/:id/stop`、`DELETE /sessions/:id`（停止在途回合并等待队列排空，超时 409；删除转录与缓存后发布 session 事件）【已实现】
  - `GET /persona`（文件清单 + C2C/群组装预览）、`GET /persona/file?path=`、`PUT /persona`（`{path,content}`，≤512KB，接受 `direct.md`/`group.md`/`sticker-levels.md`/`lessons/<name>.md`/`worldbook/<name>.md`）、`DELETE /persona/file?path=`（仅 lessons 与 worldbook）【已实现】
  - `GET /rules`（规则视图 + 各通道 owners/access 与来源标记，规则修改统一走 `PATCH /settings`）【已实现】
  - `GET /memory/search?q=&peer=&channel=&scope=&limit=`（active 分块关键词/混合检索）、`GET /memory/stats`、`POST /memory/consolidate`（手动触发昨日记忆巩固）、`DELETE /memory/peer/:id?mode=break|archive|delete&channel=&scope=`（断链/归档/彻底删除三档）【已实现】
  - `GET /tools`（已注册工具、MinTier、Scopes）、`PUT /tools/:name`（MCP 扩展工具的档位与作用域）【已实现】
  - `GET /extensions`、`POST /extensions`、`PUT /extensions/:name`、`DELETE /extensions/:name`、`POST /extensions/:name/{enable,disable,reload}`【已实现】
  - `GET /stickers`、`POST /stickers/upload`、`GET /stickers/file`、`PUT /stickers/tags`、`DELETE /stickers`【已实现】
  - `GET /media`、`POST /media/cleanup`、`DELETE /media/:id`【已实现】
  - `GET /usage?days=7|30|90`（用量趋势）【已实现】
  - `GET/POST /jobs`、`PATCH/DELETE /jobs/:id`、`POST /jobs/:id/run`【已实现】
  - `GET/POST /backups`、`GET /backups/:name/download`、`DELETE /backups/:name`、`POST /backups/:name/restore`、`POST /backups/restore`（上传 zip 恢复）【已实现】
  - 扫码绑定见 §5.2：`GET /bind/qq`、`POST /bind/qq/{start,refresh,unbind}`【已实现】
- 前端：`web/` 用 Vite 构建到 `web/dist`，由 `web/embed.go` 使用 `//go:embed all:dist` 嵌入并通过 `web.Dist()` 交给 `internal/server` 提供静态资源；开发模式 `vite dev` 代理 `/api` 到 Go 服务。

---

## 6. 数据目录与二进制布局

```
<data_dir>（默认 ./data，可用 --data 指定）
├── config.yaml          # 启动基线（只读；动态配置在 peanuts.db 的 settings 表）
├── admin.token          # 管理台令牌（0600）
├── peanuts.db           # SQLite 主库（+ -wal/-shm）
├── media/               # 媒体缓存（按日期分目录，TTL 清理）
├── stickers/            # 梗图库
├── persona/             # 人格文件
│   ├── direct.md        # 私聊人格
│   ├── group.md         # 群聊人格
│   ├── sticker-levels.md # 梗图积极度档位改写文案（首次启动可自动生成）
│   ├── lessons/         # 经验教训 *.md
│   └── worldbook/       # 世界书 *.md（front matter keywords/scope，命中才注入）
├── logs/                # 滚动日志文件（可选）
└── backups/             # 备份 zip（数据库快照 + config.yaml + persona/ + stickers/）
```

二进制：`peanuts` 单文件（linux/amd64, linux/arm64, windows/amd64, darwin/arm64）。子命令：
- `peanuts serve [--config path] [--data dir]`（默认）
- `peanuts version`
- `peanuts check` 校验配置并探测 LLM/QQ 连通性

---

## 7. Web 管理台（Vue 3）

技术栈：Vue 3 `<script setup>` + Vite + TypeScript + Pinia + Vue Router + Naive UI（暗色/亮色）+ ECharts（用量趋势，按需引入）。移动端适配（响应式抽屉导航、表格转卡片）。

页面与阶段（均已实现；路由见 `web/src/views/`）：

**P0 管理台薄壳**（登录 + 概览 + 实时日志 + 调试对话）已交付，P1/P2 页面随后全部补齐：

| 页面 | 内容 | 阶段 |
|---|---|---|
| 登录 | 输入 admin token，存 localStorage，401 自动回登录 | 已实现 |
| 概览 | 通道健康、WS 状态、进程内存、今日消息/Token 计数、最近日志入口、用量趋势图（7/30/90 天） | 已实现 |
| 日志 | 实时 SSE 日志（ticket 鉴权、级别筛选、检索、复制） | 已实现 |
| 调试对话 | 不经过 QQ 直接发一轮对话自测（`POST /debug/chat`） | 已实现 |
| 接入绑定 | QQ 二维码扫码绑定/刷新/解绑、连接状态；通道配置（流式、分段、通道重启等） | 已实现 |
| 模型接入 | 新增/编辑/删除/测试 LLM 提供方（`openai-compatible` / `anthropic-compatible`），切换默认提供方与默认模型；改动即时生效，文件/env 锁定字段只读 | 已实现 |
| 设置 | 模型/Provider、智能体与上下文（工具轮数、超时、队列、历史、流式节流、展示思考过程、发言模式、压缩参数、上下文窗口）、功能开关（记忆/巩固/媒体）、语音合成 TTS、主动搭话参数；文件/env 来源字段只读 | 已实现 |
| 人格 | `direct.md`/`group.md`/`sticker-levels.md`/lessons/worldbook 新建、编辑、删除与提示词预览 | 已实现 |
| 群规则 | 唤醒词三表、静默窗口四值、访问控制（owners/黑白名单）、群节奏档 | 已实现 |
| 记忆 | 搜索、状态与统计、按人遗忘（断链/归档/删除）、手动巩固昨日记忆 | 已实现 |
| 工具 / 扩展 | 工具清单与档位、MCP 扩展安装/编辑/启停/重载/卸载与配置 schema 表单 | 已实现 |
| 梗图 / 媒体 | 梗图库上传、标签、删除、档位改写；媒体缓存清理与条目删除 | 已实现 |
| 排期 | 任务列表增删改、手动触发、主动搭话参数、静默时段 | 已实现 |
| 会话 | 会话列表、消息记录、新建上下文/重置、停止、删除会话 | 已实现 |
| 备份 | 一键备份、下载、删除、从已有备份或上传 zip 恢复 | 已实现 |

---

## 8. 配置示例（草案，已与 `configs/config.example.yaml` 对齐）

```yaml
server:
  listen: 127.0.0.1:8787
  # admin_token 留空则首次启动自动生成并写入 <data>/admin.token（0600）；也可显式填写
log:
  level: info          # debug | info | warn | error
  format: text         # text | json
llm:
  default_provider: deepseek
  default_model: deepseek-chat
  providers:
    deepseek:
      type: openai-compatible
      base_url: https://api.deepseek.com/v1
      api_key: ${DEEPSEEK_API_KEY}
      models: [deepseek-chat, deepseek-reasoner]
    # 其他可选 type：anthropic-compatible（Anthropic Messages 兼容，填 base_url；
    # 也可在管理台「模型接入」页面新增/修改，无需编辑本文件）。
    # anthropic:
    #   type: anthropic-compatible
    #   base_url: ${ANTHROPIC_BASE_URL:-https://api.anthropic.com}
    #   api_key: ${ANTHROPIC_API_KEY:-}
    #   models: [claude-sonnet-4-5]
agent:
  max_tool_iterations: 8
  processing_timeout: 30m
  max_queue: 20
  history_limit: 10
  stream_throttle_ms: 1500
  show_reasoning: false     # 开启后推理模型的思考内容以 <details> 折叠块展示在回复前（默认关闭）
  context:
    compress_at_ratio: 0.75
    keep_recent: 20
    window_tokens: 64000
channels:
  - id: qq-main
    kind: qqofficial
    enabled: true
    # 机器人凭据无需手动填写：启动后在管理台「接入绑定」页扫码，凭据写入 SQLite settings 并热启动通道。
    # 也可显式填写以下两项（文件/env 来源优先级最高，会锁定为只读）：
    # app_id: "1234567890"
    # app_secret: "your-app-secret"
    streaming: true
    text_chunk_limit: 4500
    access:
      c2c_mode: allowlist     # open | allowlist | disabled；默认 allowlist（owners 为空启动打强警告）
      c2c_allow: []
      c2c_deny: []
      group_mode: allowlist
      group_allow: []
      group_deny: []
    owners: []                # 主人 openid 列表；为空时启动日志强警告（此时任何工具都不会以 owner 档暴露）
rules:
  wake:
    enabled: true
    strong: []
    weak: []
    excludes: []
  quiet_window:
    idle_ms: 8000
    empty_shell_ms: 20000
    max_wait_ms: 30000
    max_fragments: 4
  sticker_level: normal       # off | quiet | normal | active（梗图积极度，唯一配置位置）
persona:
  enabled: true
  direct_file: persona/direct.md
  group_file: persona/group.md
  lessons_dir: persona/lessons
  worldbook_dir: persona/worldbook        # 世界书目录：*.md 以 front matter 声明 keywords/scope
  sticker_levels_file: persona/sticker-levels.md
presets: {}                   # 会话预设：/preset 切换工具白名单与提示词片段（未列 tools 或为空 = 不限制）
memory:
  enabled: true
  embedder:
    type: none                # 默认 none = 纯 FTS5 关键词档，零外部依赖；配好 embedding 后改 openai-compatible 无感升级混合检索
    base_url: ${EMBED_BASE_URL:-}
    api_key: ${EMBED_API_KEY:-}
    model: ${EMBED_MODEL:-}
    dims: 1024
  retrieval:
    top_k: 6
    rrf_k: 60
  consolidate:
    enabled: true
    schedule: "0 4 * * *"     # 凌晨 4 点
media:
  enabled: true
  max_mb: 200
  ttl_hours: 24
  daily_limit: 200            # 每通道每日最多下载附件数；0 为不限制
  vision:
    enabled: false
    provider: deepseek
    model: ""
tts:
  enabled: false              # 开启后注册 tts_send 语音工具
  provider: ""                # 引用 llm.providers 中支持 /audio/speech 的服务；开启时必填
  model: tts-1
  voice: alloy
  format: mp3                 # mp3 | opus | aac | flac | wav
  speed: 1.0                  # 0.25 - 4.0
  max_chars: 500              # 1 - 2000
stickers:
  dir: data/stickers          # 仅梗图目录；档位见 rules.sticker_level
tools:
  qq_send:
    mode: auto                # auto = 最终纯文本自动发送（qq_send 仍可用于引用/卡片/分段）；tool = 必须调用 qq_send，纯文本不发送
  send_file:
    restrict_paths: true
    extra_roots: []
    max_files: 4
  ask_question:
    timeout: 5m               # 每次提问等待回答的超时时间
  approval:
    ttl: 5m                   # 主人确认卡片有效期，超时自动拒绝
schedule:
  enabled: false              # 主动搭话总开关：关闭时任务仍可手动触发，但主动搭话会跳过
  threshold: 60               # 机会分阈值（1-100）
  cooldown_minutes: 180       # 两次主动尝试的最短冷却（0 为不限）
  hourly_cap: 1               # 每小时最多成功主动发言次数（0 为不限）
  quiet_start: 1              # 静默时段起始小时（含，0-23）；与结束相同表示关闭
  quiet_end: 8                # 静默时段结束小时（不含，0-23）
  goodnight_minutes: 90       # 说完晚安后的保护时长（0 为关闭）
```

---

## 9. 部署与资源预算

- **构建**：`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o build/peanuts ./cmd/peanuts`（产物统一放 `build/`，已 gitignore）；前端 `cd web && pnpm build` 后由 `web/embed.go` 嵌入二进制。
- **systemd**：`deploy/peanuts.service`（`Restart=always`、`MemoryMax=256M`、`WorkingDirectory=/opt/peanuts`、`EnvironmentFile` 放密钥）。
- **Docker**：多阶段构建（node 构建前端 → golang 构建 → `FROM gcr.io/distroless/static-debian12` 或 alpine，体积约 20–30MB 镜像），`deploy/Dockerfile` + `docker-compose.yml`，挂载 `./data`。
- **内存预算**（目标值，P0 已完成实测校准，见下）：

| 项 | 空闲 | 正常对话 | 高峰（记忆巩固 + 多会话并发） |
|---|---|---|---|
| Go 进程 RSS | 30–60MB | 60–120MB | 150–250MB |
| SQLite | 含在进程内 | 含在进程内 | 含在进程内 |
| 前端静态资源 | embed（~1–2MB 二进制增量） | — | — |
| 外部服务 | 无（不需要 QQ 客户端/Python/Node 常驻） | — | LLM/嵌入为外部 API 调用 |

- **P0 实测（2026-12-30，Windows amd64，`CGO_ENABLED=0` 静态二进制 12.4MB 含内嵌前端，`channels: []`，无请求）**：空闲 30s 时进程 WorkingSet 16.5MB（Private 49.9MB，含可执行映像映射），`/api/v1/status` 报告 `heap_alloc=2.2MB`、`sys=11.0MB`、8 goroutines；调试对话两轮后 WorkingSet 15.4MB、`heap_alloc=1.6MB`。满足空闲 ≤ 80MB。Linux 宿主机与真实 QQ 通道流量待上线复测（差异仅为适配器少量 goroutine 与收发缓冲）。
- 网络出站：`api.sgroup.qq.com`、`bots.qq.com`、LLM/Embedding 上游。
- 向量不常驻内存：召回按 peer 流式扫描 + TopK 小顶堆，单次查询内存 KB 级（见 §5.7），因此 `mem_chunks` 增长不影响常驻内存水位。

---

## 10. 里程碑与验收

### P0 — 可运行骨架（先跑通闭环）

范围：config（config.yaml 基线 + SQLite settings 读取骨架）、storage(migrate)、kernel(bus/生命周期)、channel/qqofficial（token、WS 网关、入站归一化、文本与 markdown 出站、被动回复三级兜底、msgid-cache、reply-limiter、分段、Dispatcher 统一分配 msg_seq）、pipeline 基础链（按 §5.3 顺序：dedup → access → tier → command → history → wake（仅 @ 触发）→ trigger）、session（映射、串行队列、epoch）、agent（openai-compatible 流式 + tool loop 骨架）、内置命令 `/new /stop /status /model /ping /help`、server API 子集（`GET /status`、`GET /logs`、`POST /events/ticket` + `GET /events`、`POST /debug/chat`）、Web 薄壳（登录 / 概览 / 日志 / 调试对话）。

验收：
1. 单二进制启动，扫码绑定机器人（或显式配置 AppID/Secret）+ DeepSeek Key 后，QQ 私聊与群 @ 可正常多轮对话，流式生效、断线自动重连。
2. 重启后会话映射与消息历史保留。
3. 被动回复超时/超频自动降级主动推送，不丢回复；同一轮多条出站 `msg_seq` 连续不重复。
4. `/new /stop /status /model` 生效；`/stop` 能中断在途生成且不受任何攒批延迟影响。
5. 管理台可看通道健康与实时日志、用调试对话自测；P0 配置全部走 `config.yaml` + 环境变量。
6. 黑名单/未授权消息零落盘零回复（管线顺序用例覆盖）。
7. 空闲内存 ≤ 80MB（实测记录）。

### P1 — 对齐 dsh-qqbot-akane

范围：唤醒词引擎（两级词表 + 排除片段 + 呼格判定，移植 golden 测试）、静默窗口/分片合并、群历史缓冲与上下文注入、访问控制完整（allowlist/黑名单零输出）、人格文件热加载 + lessons + 梗图档位改写、斜杠命令补齐、`send_file`（白名单）、`describe_image`（视觉）、`ask_question`、`approval`、梗图库 + `sticker_send` + 积极度四档、记忆 v1（默认 `enabled=true` + `embedder.type=none` 纯 FTS5 关键词档：transcript chunks + FTS5 + 可选向量 + RRF + `recall` 工具 + 增量回填 + 按 peer 流式扫描 TopK 堆）、媒体账本/TTL 清理、**管理台配置表单**（接入/设置/群规则/人格/会话，写 SQLite 动态配置键，文件/env 来源字段只读，热生效）、REST 其余 P0 外接口；补齐单测与 golden 用例。

验收：列一张「akane 特性 → peanuts 对应配置/工具/命令」对照表逐项勾选；核心中间件（wake/quietwindow/fragmentmerge/access）在 fake Channel 上跑端到端用例。

> 实现状态：P1 已全部实现。此外已提前落地世界书（`persona/worldbook/*.md` 关键词/scope 注入与管理端新建/编辑/删除）、思考过程折叠展示（`agent.show_reasoning`）、`qq_send` 发言模式（`tools.qq_send.mode=auto|tool`）、QQ 扫码绑定（`internal/channel/qqofficial/qrconnect.go`、`internal/app/bind.go`、`/api/v1/bind/qq*`、管理台「接入绑定」页，详见 §5.2），以及全部 P2 功能（见下）。

### P2 — 对齐 dsh-roost 关键能力（已实现，除注明外）

范围：三层记忆（facts/diary/graph + 夜间巩固 + `/forget` 三档 + `memory_note/search`）、主动搭话/觉醒（机会打分 + 冷却 + 静默时段 + `/silent` + 群节奏）、`qq_send` 工具化发言与引用/@/媒体/卡片（`msg_type=8`）与 `tools.qq_send.mode=tool` 模式、上下文压缩完善（开新 epoch + 摘要开场）、群管只读与写操作（带审批中继）、MCP 扩展管理器 + 管理台扩展页、用量趋势图（7/30/90 天）、TTS 接口（可插拔 Provider，默认关，`tts_send` 工具）、一键备份/恢复。

> 进度：以上全部已实现并有单测/管理端测试覆盖。仅 `sleep`/`finish` 等表达类工具未内置（按需再补，见 §5.6）；`peer_prefs` 为预留兼容表（见 §5.13）。

### P3 — 扩展与多实例

OneBot v11 适配器（仅新增 `channel/onebot11` 实现）、多机器人实例（多通道并存、per-bot 数据隔离）、定时任务增强、插件市场/导入导出。

---

## 11. 目录结构（最终形态）

```
peanuts/
├── go.mod
├── cmd/peanuts/main.go
├── internal/
│   ├── app/                  # 装配（wire）
│   ├── config/               # 配置结构/默认值/校验/env 展开
│   ├── kernel/               # bus、生命周期、goroutine 组、定时器、环形日志
│   ├── channel/
│   │   ├── channel.go        # 接口与类型
│   │   ├── dispatcher.go     # 出站调度：分段/限流/重试/锚点解析
│   │   └── qqofficial/       # 鉴权、gateway、rest、events、media、ratelimit
│   ├── pipeline/             # chain + 各中间件（顺序固定：dedup/access/tier/command/
│   │                         #   history/wake/attachment/quietwindow/fragmentmerge/trigger）
│   ├── session/              # manager、queue、epoch、evict
│   ├── agent/
│   │   ├── runtime.go        # tool loop、压缩、用量
│   │   └── provider/openai/  # SSE 解析、模型清单
│   ├── tool/                 # registry + 内置工具
│   ├── memory/               # 接口与纯逻辑：chunking、retrieval(rrf/流式扫描)、consolidate、recall、embedder
│   │                         #   （SQLite 持久化实现位于 internal/storage）
│   ├── persona/              # 文件加载、提示词组装
│   ├── media/                # 下载、账本、清理、vision
│   ├── sticker/              # 图库索引、档位
│   ├── schedule/             # 调度器、proactive
│   ├── command/              # 命令注册与实现
│   ├── extension/            # MCP client
│   ├── storage/              # 唯一 SQL 归属：sqlite 打开、迁移、各领域持久化实现
│   │                         #   （messages/sessions/settings/memory/usage/jobs/media/peer_state/extensions + migrations/*.sql）
│   └── server/               # routes、sse、auth、admin_*（静态资源由 web.Dist() 注入）
├── web/                      # Vue3 + Vite + TS
│   ├── embed.go              # //go:embed all:dist
│   ├── src/{views,components,api,stores,router}
│   └── dist/                 # 构建产物（gitignore）
├── configs/config.example.yaml
├── deploy/                   # Dockerfile、docker-compose.yml、peanuts.service、peanuts.env.example
├── build/                    # 编译产物目录（gitignore）
├── docs/DESIGN.md
└── data/                     # 运行期数据（gitignore）
```

---

## 12. 测试与质量门禁

- `go vet ./...` + `go test ./...` 每个 PR 必过；前端改动需 `cd web && pnpm build` 通过（`vue-tsc --noEmit && vite build`）。本机门禁：`gofmt -l .`（排除历史未格式化文件 `internal/channel/chunker.go`）、`go vet ./...`、`go test ./... -count=1 -timeout 480s`、`go build -o build/peanuts.exe ./cmd/peanuts`（Linux 为 `build/peanuts`）。
- 单元测试重点：wake 引擎（akane golden 用例）、quietwindow 状态机、reply-target 三级兜底、reply-limiter、chunker、openai SSE 解析、RRF 融合、privacy scope 过滤、access 判定矩阵。
- **管线顺序不变量**（§5.3）：黑名单/未授权零落盘零下载零回复；命令不受 quietwindow 延迟；未触发唤醒不下载附件不启动窗口（活跃攒批窗口内同发送者分片除外，由 wake 放行）；`attachment` 先于 `quietwindow`。
- **Dispatcher**：`msg_seq` 同锚点单调递增不重复、锚点切换重新起算、`Outbound` 不含该字段。
- **配置**：优先级 merge（default → db → file/env，文件/env 锁最高）、文件/env 已设键在 `PATCH /settings` 被拒绝并标 `locked_by`、动态键白名单。
- **SSE ticket**：一次性、30s 过期、过期/已用拒绝；长期 token 不出现在 URL。
- **向量扫描**：流式扫描 + TopK 堆的结果与暴力全算余弦对照一致；单 peer 万级 chunk 的查询耗时基准。
- 每个外部边界（Channel、Provider、Embedder）用 fake 驱动端到端管线测试。
- 配置 schema 校验用例。
- 提交规范：按功能拆分提交；提交信息中文。

---

## 13. 风险与待确认事项

| 风险/问题 | 影响 | 对策 |
|---|---|---|
| QQ 官方 API 细节（群非 @ 消息事件、流式接口、富媒体字段、按钮/卡片格式）随平台迭代 | 适配器行为偏差 | 实现前逐条核对官方文档；适配器层隔离变化；`Capabilities` 如实声明；契约测试用录制帧 |
| 主动推送配额收紧 | 被动窗口过期后的兜底受限 | 优先被动回复；减少无效主动发送；主动发送统一走 Dispatcher 配额管理 |
| FTS5 trigram 在 `modernc.org/sqlite` 的可用性 | 关键词检索降级 | P0 写一个启动探测，失败自动走 LIKE 降级；必要时换驱动或分词方案 |
| 群聊「接收所有消息」需群主在手机 QQ 开启 | 群里不 @ 不触发 | 属平台限制，文档明示，不指望代码解决 |
| 上下文压缩摘要质量 | 长对话人格漂移 | 摘要固定 prompt + 保留最近消息 + 人格始终在 system；可手动 `/compact` 与「重置」 |
| 生态弱于 NoneBot | 扩展少 | 走 MCP 扩展 + HTTP webhook；核心工具内置齐全 |
| 参考项目许可（dsh-roost AGPL-3.0） | 许可污染 | 只借鉴功能设计，不复制代码；peanuts 代码自主实现 |
| 单 peer 记忆量极大时向量流式扫描耗时上升 | 召回延迟 | 单 peer 实际规模通常千级 chunk，全库扫描被 `idx_chunks_peer` 限制在 peer 内；`Retrieval` 保持接口可插拔，P2 可换 sqlite-vec/VSS 扩展实现而不改调用方 |
| 项目名/模块路径 | 后续改名成本 | 建议 `module peanuts` 本地模块名，仓库路径定后再调 |

**已定决策（v0.2 评审吸收，v0.3 微调，v0.4 实现同步）**：

1. 管线顺序：`dedup → access → tier → command → history → wake → attachment → quietwindow/fragmentmerge → trigger`；`wake` 对 quietwindow 活跃攒批窗口内的同发送者分片放行。
2. 向量检索：按 peer 流式扫描 + TopK 小顶堆，非常驻内存；`idx_messages_msgid(channel_id, msg_id)`（`messages` 表含 `channel_id` 列）。
3. 配置：`default → SQLite settings → config.yaml/env`（文件/env 锁最高优先级）；管理台只写未锁定的动态键，不回写 YAML；默认值在 `internal/config/config.go` `Defaults()`。
4. SQL 统一收口 `internal/storage`，领域包不导入 `database/sql`。
5. SSE 用一次性 ticket（30s、单次）；`msg_seq` 由 Dispatcher 原子分配；总线事件经 SSE 输出为 `message`/`usage`/`session`。
6. 访问控制默认 `allowlist`，`owners` 为空时启动强警告。
7. 记忆默认 `enabled=true` + `embedder.type=none`（纯 FTS5 关键词档），配好 embedding 无感升级混合检索。
8. 管理台已从 P0 薄壳扩展到完整页面（见 §7），配置表单覆盖全部动态键，文件/env 来源字段只读。
9. 梗图档位唯一配置位置：`rules.sticker_level`；人格文件目录含 `persona/worldbook/*.md` 世界书。
10. `agent.show_reasoning` 默认 `false`：开启后仅当回复正文非空时以 `<details><summary>思考过程</summary>` 折叠展示，流式/非流式一致，推理不落转录。
11. `tools.qq_send.mode` 默认 `auto`：`tool` 模式禁用流式、忽略最终纯文本，仅发送并持久化 `qq_send` 实际投递内容；system 追加 `[发言方式]` 指令。
12. 世界书按文件名排序、`mtime+size` 热加载，front matter `keywords`（列表或逗号字符串）+ `scope`（`all|c2c|group`，默认 `all`），大小写不敏感子串命中当前输入才注入；非法条目跳过。
13. 范围：P0/P1 与绝大部分 P2 已实现；`sleep`/`finish` 等表达类工具按需未内置；`peer_prefs` 保留为兼容表不读写。

**状态**：v0.4 已按实现反向同步（P0/P1 全部完成，P2 除按需项外全部完成；剩余 P3：OneBot v11 适配器、多机器人实例、插件市场）。实现进度见 git 提交记录与 `docs/DESIGN.md` §10。
