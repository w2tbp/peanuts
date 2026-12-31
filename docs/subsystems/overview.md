# 项目总览、部署与质量门禁

规则入口见 [AGENTS.md](../../AGENTS.md)，子系统工程契约见 [README.md](README.md)。本文件承载全局架构、技术选型、数据目录、部署资源预算、里程碑验收、测试门禁与风险决策；具体子系统的责任边界与实现细节见对应契约文档。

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

## 2. 技术选型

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

### 2.1 为什么不选 AstrBot / NoneBot2（评估摘要）

- **AstrBot**：功能最全（多平台适配、WebUI、插件市场、RAG），但是 Python、AGPL-3.0、体量大；深度定制等于在其管线内写插件，拿不到自己的分层架构；云服务器常驻内存明显更高。
- **NoneBot2**：内核轻、MIT、插件生态大，但只解决「事件路由 + 插件」；记忆、人格、排期、管理台全要另拼；语言是 Python，与期望的 Go + 前端栈不符。
- QQ 协议侧真正的资源大头（若走 OneBot）是 NapCat/QQ 客户端，与选哪个 Python 框架无关；走 QQ 官方 API 则 Go 单进程即可。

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

硬规则（code review 检查项，完整清单见 [AGENTS.md](../../AGENTS.md)）：

1. **依赖倒置**：接口定义在消费方所属的领域包，实现在子包（如 `channel/qqofficial` 实现 `channel.Adapter`），装配只在 `internal/app`。
2. **禁止**：模块之间导入对方子包实现；**领域包不得导入 `database/sql`**，所有 SQL 统一收口在 `internal/storage`（在其中实现各领域的持久化接口）；领域包不得导入 `net/http` 服务端相关代码（除 `server`）。
3. **跨模块通信**只允许两种方式：函数调用（通过接口）或总线事件（`kernel/bus`）。
4. 任何可能阻塞的操作都接收 `context.Context`；禁止裸 `go func()` 不受生命周期管理（统一走 `kernel` 的 goroutine 组）。

### 3.2 线程/并发模型

- **每通道一个读循环**：`Adapter.Start` 里维护 WS 连接、心跳、重连；事件写入总线。
- **总线（Bus）**：进程内带缓冲的订阅发布，按 topic 分发（`message.inbound`、`message.outbound`、`session.event`、`usage`、`memory.job`、`log`）；订阅者慢消费时丢弃策略按 topic 配置（入站不丢、日志可丢）。
- **会话串行队列**：同一 `session_id` 的消息由单一 worker 顺序处理（keyed queue，容量 = `agent.max_queue`，满了拒绝并回复提示）；不同会话并行。
- **出站调度**：`channel.Dispatcher` 统一做分块、被动回复 msg_id 选择、限流、重试；调用方只提交 `Outbound`。
- **后台 worker**：记忆回填/巩固、媒体清理、排期唤醒——各自 context 管控，优雅退出时统一 cancel + WaitGroup 等待。
- **优雅退出**：SIGINT/SIGTERM → 停止接收新事件 → 等待在途回合完成（上限 15s）→ 关闭选配资源 → 写日志退出。

### 3.3 一次完整对话的数据流

```
QQ 服务器 ──WS──▶ qqofficial.Adapter ──Event──▶ Bus(topic: message.inbound)
   │
   ▼
Pipeline 中间件链（顺序固定，详见 session-and-pipeline.md）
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

核心接口契约（`kernel/bus`、`channel`、`pipeline`、`agent`、`tool`、`memory`、`persona`、`schedule`、`extension`）分别见以下子系统文档：

- [channel-qq.md](channel-qq.md)
- [session-and-pipeline.md](session-and-pipeline.md)
- [agent-runtime.md](agent-runtime.md)
- [persona-and-memory.md](persona-and-memory.md)
- [tools-and-commands.md](tools-and-commands.md)
- [media-tts-mcp.md](media-tts-mcp.md)
- [admin-and-bus.md](admin-and-bus.md)
- [storage.md](storage.md)

## 4. 数据目录与二进制布局

```
<data_dir>（默认 ./data，可用 --data 指定）
├── config.yaml          # 启动基线（只读；动态配置在 peanuts.db 的 settings 表）
├── admin.token          # 管理台令牌（0600）
├── peanuts.db           # SQLite 主库（+ -wal/-shm）
├── media/               # 媒体缓存（按日期分目录，TTL 清理）
├── stickers/            # 梗图库
├── persona/             # 全局人格文件（bot 缺失文件时的回退）
│   ├── direct.md        # 私聊人格
│   ├── group.md         # 群聊人格
│   ├── sticker-levels.md # 梗图积极度档位改写文案（首次启动可自动生成）
│   ├── lessons/         # 经验教训 *.md
│   └── worldbook/       # 世界书 *.md（front matter keywords/scope，命中才注入）
├── bots/<id>/persona/   # 每个机器人独立人格（dir/group/lessons/worldbook/sticker-levels）
├── logs/                # 滚动日志文件（可选）
└── backups/             # 备份 zip（数据库快照 + config.yaml + persona/ + stickers/）
```

二进制：`peanuts` 单文件（linux/amd64, linux/arm64, windows/amd64, darwin/arm64）。子命令：

- `peanuts serve [--config path] [--data dir]`（默认）
- `peanuts version`
- `peanuts check` 校验配置并探测 LLM/QQ 连通性

仓库目录结构：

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
│   ├── agent/                # LLM Provider 工厂、热加载 Manager、openai/anthropic 客户端、tool loop、压缩、用量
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
├── docs/                     # 规则入口、代码规范、子系统契约与设计说明
├── AGENTS.md / LESSONS.md    # 项目规则入口与踩坑库
└── data/                     # 运行期数据（gitignore）
```

## 5. 部署与资源预算

- **构建**：`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o build/peanuts ./cmd/peanuts`（产物统一放 `build/`，已 gitignore）；前端 `cd web && npm run build` 后由 `web/embed.go` 嵌入二进制。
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
- 向量不常驻内存：召回按 peer 流式扫描 + TopK 小顶堆，单次查询内存 KB 级（见 [persona-and-memory.md](persona-and-memory.md)），因此 `mem_chunks` 增长不影响常驻内存水位。

## 6. 里程碑与验收

### 6.1 P0 — 可运行骨架（先跑通闭环）

范围：config（config.yaml 基线 + SQLite settings 读取骨架）、storage(migrate)、kernel(bus/生命周期)、channel/qqofficial（token、WS 网关、入站归一化、文本与 markdown 出站、被动回复三级兜底、msgid-cache、reply-limiter、分段、Dispatcher 统一分配 msg_seq）、pipeline 基础链（dedup → access → tier → command → history → wake（仅 @ 触发）→ trigger）、session（映射、串行队列、epoch）、agent（openai-compatible 流式 + tool loop 骨架）、内置命令 `/new /stop /status /model /ping /help`、server API 子集（`GET /status`、`GET /logs`、`POST /events/ticket` + `GET /events`、`POST /debug/chat`）、Web 薄壳（登录 / 概览 / 日志 / 调试对话）。

验收：

1. 单二进制启动，扫码绑定机器人（或显式配置 AppID/Secret）+ DeepSeek Key 后，QQ 私聊与群 @ 可正常多轮对话，流式生效、断线自动重连。
2. 重启后会话映射与消息历史保留。
3. 被动回复超时/超频自动降级主动推送，不丢回复；同一轮多条出站 `msg_seq` 连续不重复。
4. `/new /stop /status /model` 生效；`/stop` 能中断在途生成且不受任何攒批延迟影响。
5. 管理台可看通道健康与实时日志、用调试对话自测；P0 配置全部走 `config.yaml` + 环境变量。
6. 黑名单/未授权消息零落盘零回复（管线顺序用例覆盖）。
7. 空闲内存 ≤ 80MB（实测记录）。

### 6.2 P1 — 对齐 dsh-qqbot-akane

范围：唤醒词引擎（两级词表 + 排除片段 + 呼格判定，移植 golden 测试）、静默窗口/分片合并、群历史缓冲与上下文注入、访问控制完整（allowlist/黑名单零输出）、人格文件热加载 + lessons + 梗图档位改写、斜杠命令补齐、`send_file`（白名单）、`describe_image`（视觉）、`ask_question`、`approval`、梗图库 + `sticker_send` + 积极度四档、记忆 v1（默认 `enabled=true` + `embedder.type=none` 纯 FTS5 关键词档：transcript chunks + FTS5 + 可选向量 + RRF + `recall` 工具 + 增量回填 + 按 peer 流式扫描 TopK 堆）、媒体账本/TTL 清理、**管理台配置表单**（接入/设置/群规则/人格/会话，写 SQLite 动态配置键，文件/env 来源字段只读，热生效）、REST 其余 P0 外接口；补齐单测与 golden 用例。

验收：列一张「akane 特性 → peanuts 对应配置/工具/命令」对照表逐项勾选；核心中间件（wake/quietwindow/fragmentmerge/access）在 fake Channel 上跑端到端用例。

> 实现状态：P1 已全部实现。此外已提前落地世界书（`persona/worldbook/*.md` 关键词/scope 注入与管理端新建/编辑/删除）、思考过程折叠展示（`agent.show_reasoning`）、`qq_send` 发言模式（`tools.qq_send.mode=auto|tool`）、QQ 扫码绑定（`internal/channel/qqofficial/qrconnect.go`、`internal/app/bind.go`、`/api/v1/bind/qq*`、管理台「接入绑定」页，详见 [channel-qq.md](channel-qq.md)），以及全部 P2 功能（见下）。

### 6.3 P2 — 对齐 dsh-roost 关键能力（已实现，除注明外）

范围：三层记忆（facts/diary/graph + 夜间巩固 + `/forget` 三档 + `memory_note/search`）、主动搭话/觉醒（机会打分 + 冷却 + 静默时段 + `/silent` + 群节奏）、`qq_send` 工具化发言与引用/@/媒体/卡片（`msg_type=8`）与 `tools.qq_send.mode=tool` 模式、上下文压缩完善（开新 epoch + 摘要开场）、群管只读与写操作（带审批中继）、MCP 扩展管理器 + 管理台扩展页、用量趋势图（7/30/90 天）、TTS 接口（可插拔 Provider，默认关，`tts_send` 工具）、一键备份/恢复。

> 进度：以上全部已实现并有单测/管理端测试覆盖。仅 `sleep`/`finish` 等表达类工具未内置（按需再补，见 [agent-runtime.md](agent-runtime.md)）；`peer_prefs` 为预留兼容表（见 [storage.md](storage.md)）。

### 6.4 P3 — 扩展与多实例

OneBot v11 适配器（仅新增 `channel/onebot11` 实现）、定时任务增强、插件市场/导入导出。

> 多机器人实例已提前落地：管理台 `bots.<id>` 目录在线增删、`channels.<id>.*` 动态键（含旧下标键启动迁移）、per-channel 扫码绑定状态机、`<data>/bots/<id>/persona` 人格与按 bot 规则覆盖；会话/消息/记忆表以 `channel_id` 为复合键天然隔离。见 [config-and-settings.md](config-and-settings.md)、[channel-qq.md](channel-qq.md)、[persona-and-memory.md](persona-and-memory.md)。

## 7. 测试与质量门禁

- `go vet ./...` + `go test ./...` 每个 PR 必过；可用单一 Go 任务入口 `go run ./scripts/dev test` 一键执行（含前端构建），构建/运行/部署任务见 [scripts/README.md](../../scripts/README.md)（生产服务器无 Go 时可直接 `cd deploy && docker compose up -d --build`）。完整门禁见 [AGENTS.md](../../AGENTS.md) 与 [docs/code-standards.md](../code-standards.md)：`gofmt -l` 无输出、`go vet ./...`、`go test -race ./...`（需要 cgo 工具链时按环境说明）、前端改动执行 `cd web && npm run build`（`vue-tsc --noEmit && vite build`）；构建命令 `CGO_ENABLED=0 go build -o build/peanuts ./cmd/peanuts`（Windows 为 `build/peanuts.exe`）。
- 单元测试重点：wake 引擎（akane golden 用例）、quietwindow 状态机、reply-target 三级兜底、reply-limiter、chunker、openai/anthropic SSE 解析、RRF 融合、privacy scope 过滤、access 判定矩阵。
- **管线顺序不变量**：黑名单/未授权零落盘零下载零回复；命令不受 quietwindow 延迟；未触发唤醒不下载附件不启动窗口（活跃攒批窗口内同发送者分片除外，由 wake 放行）；`attachment` 先于 `quietwindow`。
- **Dispatcher**：`msg_seq` 同锚点单调递增不重复、锚点切换重新起算、`Outbound` 不含该字段。
- **配置**：优先级 merge（default → db → file/env，文件/env 锁最高）、文件/env 已设键在 `PATCH /settings` 被拒绝并标 `locked_by`、动态键白名单。
- **SSE ticket**：一次性、30s 过期、过期/已用拒绝；长期 token 不出现在 URL。
- **向量扫描**：流式扫描 + TopK 堆的结果与暴力全算余弦对照一致；单 peer 万级 chunk 的查询耗时基准。
- 每个外部边界（Channel、Provider、Embedder）用 fake 驱动端到端管线测试；配置 schema 校验用例。
- 架构硬规则由 `internal/arch_test.go` 在 `go test ./...` 中自动校验（`database/sql`、`net/http` 服务端符号、`channel/qqofficial` 引用边界）。
- 提交规范：按功能拆分提交；提交信息中文（详见 [docs/code-standards.md](../code-standards.md)）。

## 8. 风险与待确认事项

| 风险/问题 | 影响 | 对策 |
|---|---|---|
| QQ 官方 API 细节（群非 @ 消息事件、流式接口、富媒体字段、按钮/卡片格式）随平台迭代 | 适配器行为偏差 | 实现前逐条核对官方文档；适配器层隔离变化；`Capabilities` 如实声明；契约测试用录制帧 |
| 主动推送配额收紧 | 被动窗口过期后的兜底受限 | 优先被动回复；减少无效主动发送；主动发送统一走 Dispatcher 配额管理 |
| FTS5 trigram 在 `modernc.org/sqlite` 的可用性 | 关键词检索降级 | 启动探测（`DB.FTSEnabled()`），失败自动走 LIKE 降级；必要时换驱动或分词方案 |
| 群聊「接收所有消息」需群主在手机 QQ 开启 | 群里不 @ 不触发 | 属平台限制，文档明示，不指望代码解决 |
| 上下文压缩摘要质量 | 长对话人格漂移 | 摘要固定 prompt + 保留最近消息 + 人格始终在 system；可手动 `/compact` 与「重置」 |
| 生态弱于 NoneBot | 扩展少 | 走 MCP 扩展 + HTTP webhook；核心工具内置齐全 |
| 参考项目许可（dsh-roost AGPL-3.0） | 许可污染 | 只借鉴功能设计，不复制代码；peanuts 代码自主实现 |
| 单 peer 记忆量极大时向量流式扫描耗时上升 | 召回延迟 | 单 peer 实际规模通常千级 chunk，全库扫描被 `idx_chunks_peer` 限制在 peer 内；`Retrieval` 保持接口可插拔，后续可换 sqlite-vec/VSS 扩展实现而不改调用方 |
| 项目名/模块路径 | 后续改名成本 | 建议 `module peanuts` 本地模块名，仓库路径定后再调 |

### 8.1 已定决策

1. 管线顺序：`dedup → access → tier → command → history → wake → attachment → quietwindow/fragmentmerge → trigger`；`wake` 对 quietwindow 活跃攒批窗口内的同发送者分片放行。
2. 向量检索：按 peer 流式扫描 + TopK 小顶堆，非常驻内存；`idx_messages_msgid(channel_id, msg_id)`（`messages` 表含 `channel_id` 列）。
3. 配置：`default → SQLite settings → config.yaml/env`（文件/env 锁最高优先级）；管理台只写未锁定的动态键，不回写 YAML；默认值在 `internal/config/config.go` `Defaults()`。
4. SQL 统一收口 `internal/storage`，领域包不导入 `database/sql`。
5. SSE 用一次性 ticket（30s、单次）；`msg_seq` 由 Dispatcher 原子分配；总线事件经 SSE 输出为 `message`/`usage`/`session`。
6. 访问控制默认 `allowlist`，`owners` 为空时启动强警告。
7. 记忆默认 `enabled=true` + `embedder.type=none`（纯 FTS5 关键词档），配好 embedding 无感升级混合检索。
8. 管理台已从 P0 薄壳扩展到完整页面（见 [admin-and-bus.md](admin-and-bus.md)），配置表单覆盖全部动态键，文件/env 来源字段只读。
9. 梗图档位唯一配置位置：`rules.sticker_level`；人格文件目录含 `persona/worldbook/*.md` 世界书。
10. `agent.show_reasoning` 默认 `false`：开启后仅当回复正文非空时以 `<details><summary>思考过程</summary>` 折叠展示，流式/非流式一致，推理不落转录。
11. `tools.qq_send.mode` 默认 `auto`：`tool` 模式禁用流式、忽略最终纯文本，仅发送并持久化 `qq_send` 实际投递内容；system 追加 `[发言方式]` 指令。
12. 世界书按文件名排序、`mtime+size` 热加载，front matter `keywords`（列表或逗号字符串）+ `scope`（`all|c2c|group`，默认 `all`），大小写不敏感子串命中当前输入才注入；非法条目跳过。
13. 范围：P0/P1 与绝大部分 P2 已实现；`sleep`/`finish` 等表达类工具按需未内置；`peer_prefs` 保留为兼容表不读写。

**状态**：P0/P1 全部完成，P2 除按需项外全部完成，且已完成多平台模型热接入（`openai-compatible` / `anthropic-compatible`）；剩余 P3：OneBot v11 适配器、多机器人实例、插件市场。实现进度见 git 提交记录与各子系统契约。
