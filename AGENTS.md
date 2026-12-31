# AGENTS.md — Peanuts 项目规则入口

本文件只放“应该怎么做”：规则、红线与索引。架构总览见 [docs/subsystems/overview.md](docs/subsystems/overview.md)，子系统工程契约见 [docs/subsystems/README.md](docs/subsystems/README.md)，代码与测试规范见 [docs/code-standards.md](docs/code-standards.md)，踩坑记录见 [LESSONS.md](LESSONS.md)。

## 1. 项目与技术栈（不得擅自更换或新增重依赖）

- **定位**：单二进制 QQ AI 助手平台（支持多平台 LLM、群聊规则、人格/世界书、长期记忆、MCP 扩展、语音合成与内嵌 Web 管理台）。
- **后端**：Go 1.26+；HTTP 仅用 stdlib `net/http`（不引入 Web 框架）；存储用纯 Go `modernc.org/sqlite`（无 CGO）；WebSocket 用 `github.com/gorilla/websocket`；配置解析用 `gopkg.in/yaml.v3`。
- **前端**：Vue 3 + TypeScript + Vite + Vue Router + Pinia + Naive UI，构建产物通过 `web/embed.go` 嵌入后端二进制。前端专属规范见 [web/AGENTS.md](web/AGENTS.md)。
- **新增第三方依赖前必须说明理由并获用户确认**。

## 2. 目录与模块边界

```text
cmd/peanuts/          # 入口与 CLI 子命令（serve / check / version / help）
internal/app/         # 应用装配、生命周期、管理端门面、总线与流式桥接
internal/agent/       # LLM Provider 工厂、热加载 Manager、openai/anthropic 客户端、推理循环
internal/auth/        # 权限分层与访问控制（Tier / owners / 黑白名单）
internal/backup/      # 数据备份与恢复服务
internal/channel/     # 通道抽象、Dispatcher（锚点/流式/退避）与 qqofficial 适配器
internal/command/     # 斜杠/文本指令解析与执行
internal/config/      # 配置模型、Defaults()、分层合并与动态键热更新
internal/cron/        # 定时任务表达式与触发器
internal/extension/   # MCP 扩展接入
internal/interaction/ # 交互态与辅助编排
internal/kernel/      # 内存事件总线（MemoryBus）
internal/media/       # 媒体缓存与视觉识图
internal/memory/      # 长期记忆检索与巩固
internal/persona/     # 人格文件与世界书（worldbook）关键词注入
internal/pipeline/    # 入站管线（访问控制、群静默/唤醒、附件、触发分发）
internal/schedule/    # 群静默节奏与主动搭话调度
internal/server/      # HTTP 路由、鉴权、SSE 事件流与 SPA 静态托管
internal/session/     # 会话队列、epoch、空闲回收（idle_evict）与优雅排空
internal/sticker/     # 表情包图库与分级匹配
internal/storage/     # SQLite 连接、嵌入式迁移与持久化实现
internal/tool/        # 内置工具（含 qq_send）
internal/tts/         # 语音合成服务
internal/usage/       # Token 用量记录与汇总
web/                  # 管理台前端源码（Vite）
docs/                 # 架构文档与子系统工程契约
```

### 架构硬规则（不可违反）

1. **`database/sql` 仅允许出现在 `internal/storage/`**，其余包不得直接操作 SQL 连接。
2. **`net/http` 服务端符号（`http.Handler` / `Serve` / `ListenAndServe` / `ResponseWriter`）仅允许出现在 `internal/server/`**（`*_test.go` 中的 `httptest` 除外）。
3. **`internal/channel/qqofficial` 仅允许被 `internal/app/` 与 `internal/channel/qqofficial/` 引用**，业务层只能依赖 `internal/channel` 抽象。

## 3. 核心不变量

- **配置分层与锁定**：动态键写入 SQLite `settings` 并热生效；在 `config.yaml` 或环境变量中显式设置的键为只读锁定（`file`/`env`），接口与前端均不得覆写。
- **密钥脱敏**：所有管理端读取接口只返回掩码（`****`）；写入时收到掩码忽略、不覆盖原密钥；真实密钥与密码严禁写入日志或 git。
- **模型热生效**：运行时、视觉识图、TTS、连通性探测均经 `agent.Manager` / 动态函数按当前配置快照解析，新增或切换提供方无需重启。
- **优雅退出**：先停入站与调度，再在 15s 排空窗口内等待在途回合结束，最后关闭 `providerMgr`、`extMgr` 与 `db`。
- **思考过程不入历史**：`agent.show_reasoning` 仅控制展示折叠，推理内容绝不写入会话转录或历史消息。

## 4. AI Agent 工作流与裁决顺序

- **决策优先级（冲突时先指出，不擅自拍板）**：
  1. 用户当前明确指令
  2. [docs/subsystems/](docs/subsystems/README.md) 子系统工程契约与 [docs/subsystems/overview.md](docs/subsystems/overview.md) 项目总览
  3. 现有代码实现
  4. Agent 自行推导的方案
- **自主权边界**：
  - 可自行执行：阅读代码、制定方案、编写与修改代码、运行本地测试与前端构建。
  - 须先获确认：破坏性数据操作、修改已发布迁移文件、新增第三方依赖、大规模重构、`git push`。
- **动代码前**：先读 [LESSONS.md](LESSONS.md) 与涉及子系统的契约文档；**改行为时必须在同一提交更新对应文档**。
- **提交前验收门禁**：`gofmt -l` 无输出、`go vet ./...`、`go test -race ./...`；改动 `web/` 时追加 `cd web && npm run build`。未执行的检查必须在汇报中明确列出，不得省略。

## 5. 文档索引

| 文档 | 内容 |
| :--- | :--- |
| [AGENTS.md](AGENTS.md) | 规则入口、架构边界、核心不变量 |
| [web/AGENTS.md](web/AGENTS.md) | 管理台前端开发与交互规范 |
| [LESSONS.md](LESSONS.md) | 项目踩坑教训库 |
| [docs/code-standards.md](docs/code-standards.md) | 变更纪律、测试纪律、Go 风格与提交规范 |
| [docs/subsystems/README.md](docs/subsystems/README.md) | 子系统工程契约模板、索引与维护规则 |
| [docs/subsystems/overview.md](docs/subsystems/overview.md) | 项目总览、技术选型、总体架构、部署预算、里程碑与质量门禁 |
| [README.md](README.md) | 面向用户的安装与使用说明 |
