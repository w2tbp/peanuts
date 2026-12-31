# 子系统工程契约

本目录存放 `peanuts` 各核心子系统的**工程契约**与项目总览：责任边界、源码真相、运行时路径、状态与存储、约束与失败行为、验证方式。规则入口见 [AGENTS.md](../../AGENTS.md)，全局架构、部署与质量门禁见 [overview.md](overview.md)。

## 统一五节模板

每篇子系统文档固定包含以下五节（事实只写一处，跨文档用相对链接，不复制粘贴）：

1. **责任与源码真相**：负责什么、不负责什么；核心源码文件路径与关键符号。
2. **运行时路径**：典型请求或后台任务的端到端链路。
3. **状态与存储**：涉及的 SQLite 表、内存缓存/队列、关键状态转换。
4. **约束与失败行为**：不可违反的不变量；超时、401/409/锁定、降级与兜底表现。
5. **验证**：覆盖该子系统的测试文件与最小验证命令。

## 子系统索引

| 子系统 | 覆盖范围 | 契约文档 | 状态 |
| :--- | :--- | :--- | :--- |
| 项目总览与运维 | 定位/非目标、技术选型、总体架构、数据目录、部署预算、里程碑、质量门禁、风险决策 | [overview.md](overview.md) | 已建立 |
| 配置与热更新 | `internal/config`、SQLite `settings`、`bots.<id>` 目录与 ID 键迁移、文件/env 锁定 | [config-and-settings.md](config-and-settings.md) | 已建立 |
| QQ 通道与投递 | `internal/channel`、`qqofficial`、锚点/流式/退避、按通道扫码绑定 | [channel-qq.md](channel-qq.md) | 已建立 |
| 推理与多平台模型 | `internal/agent`、Provider 工厂、`Manager`、思考折叠、上下文压缩 | [agent-runtime.md](agent-runtime.md) | 已建立 |
| 工具、权限与命令 | `internal/tool`、`internal/auth`、`internal/command`、`internal/interaction`、`qq_send` | [tools-and-commands.md](tools-and-commands.md) | 已建立 |
| 管线与会话调度 | `internal/pipeline`、`session`、`schedule`、空闲回收、优雅退出 | [session-and-pipeline.md](session-and-pipeline.md) | 已建立 |
| 人格、世界书与记忆 | `internal/persona`、`memory`、`sticker`、per-bot 人格路由 | [persona-and-memory.md](persona-and-memory.md) | 已建立 |
| 媒体、TTS 与扩展 | `internal/media`、`tts`、`extension`（MCP） | [media-tts-mcp.md](media-tts-mcp.md) | 已建立 |
| 管理台与事件总线 | `internal/server`、`kernel`、`app/admin*`、`web/` | [admin-and-bus.md](admin-and-bus.md) | 已建立 |
| 存储与备份 | `internal/storage`、SQLite 迁移与表结构、`internal/backup` | [storage.md](storage.md) | 已建立 |

## 维护与评审规则

- **渐进补齐**：新增子系统或发现契约文档未覆盖的工程事实时，在对应 `*.md` 补齐（必要时新增文档并更新上表）。
- **改行为必同步**：修改已建档子系统的接口、配置键、状态转换或失败行为时，必须在同一提交更新对应契约并核对源码链接仍有效。
- **评审四步**：定位受影响子系统 → 对照 diff 验证改前/改后实际运行路径 → 检查契约文档与源码链接同步 → 核验测试是否真正覆盖声明的行为。
