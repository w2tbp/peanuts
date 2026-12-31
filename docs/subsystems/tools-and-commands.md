# 工具、权限与命令子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：内置工具与 MCP 扩展工具的统一注册/授权/执行、`qq_send` 工具化发言、身份分层（Tier）、斜杠/文本命令解析与执行、交互态（按钮/提问/审批）。
- **不负责**：工具调用的推理循环与消息回填（agent）；MCP 连接与进程管理（extension）；通道发送细节（channel）。
- **源码**：
  - `internal/tool/tool.go`：`Tool`、`Call`、`Result`、`Registry`（按 `MinTier` 与 `Scopes` 过滤、执行时再校验）、内置工具注册。
  - `internal/tool/qqsend.go`、`sendfile.go`、`describeimage.go`、`recall.go`、`memorynote.go`、`memorysearch.go`、`kbsearch.go`、`askquestion.go`、`approval.go`、`group.go`、`groupadmin.go`、`stickersend.go`、`tts.go`、`extension.go`。
  - `internal/auth/tier.go`：`Tier`（`stranger < member < admin < owner`）与访问判定。
  - `internal/command/router.go`、`builtins.go`、`request.go`：命令路由与内置命令；`internal/app/group.go`、`app.go`：群节奏/预设目录。
  - `internal/interaction/`：`manager.go`、`button.go`、`types.go`（`ask_question` 与 `approval` 的交互态与按钮回调）。

## 2. 运行时路径

1. 推理循环在每轮按 `Message.SenderTier` 与 `Scope` 调用 `Registry.ForTier` 计算可见工具；模型返回 `tool_calls` 后由 `Runtime.execTool` 调 `Registry.Execute`（Registry 层二次校验授权），结果作为 `tool` 消息回填。
2. 工具可附带 `Result.Deliver`（如 `qq_send`、`send_file`、`sticker_send`、`tts_send`）直接经 `Dispatcher` 出站，`Mutations` 供上层记录。
3. `tools.qq_send.mode=auto|tool`：`auto` 下最终纯文本自动发送；`tool` 下 app 层禁用流式、忽略最终纯文本，仅发送并持久化 `qq_send` 实际投递内容；`MaxToolIterations` 触顶且零投递时补发 `ToolLimitNotice`。
4. 命令：管线 `command` 中间件在静默窗口之前解析 `/...`，命中内置命令经 `Dispatcher` 回复并短路，不进 LLM、不进群历史；未知 `/` 开头按普通消息处理。
5. 交互：`ask_question`（单选内联按钮，无按钮/失败回退编号文本；多选/开放题等待回复；超时 `tools.ask_question.timeout` 默认 5m）；`approval`（仅主人点击有效、一次性 nonce、`tools.approval.ttl` 默认 5m，不支持按钮或发送失败 fail-closed）。

## 3. 状态与存储

- `Registry` 内存工具表（内置工具 + `mcp_<扩展名>_<工具名>`，扩展工具默认 `MinTier=owner`，档位/作用域覆盖存 `extensions` 表 `spec_json`）。
- `interaction.Manager` 内存待决交互（提问/审批）与 nonce，超时清理；`/stop` 可中止。
- 工具副作用：`send_file` 受 `tools.send_file.allowed_roots`/`extra_roots` 白名单与 `max_files` 限制；`group_admin` 写操作经 approval 中继；`tts_send` 仅在 `tts.enabled=true` 且 `tts.provider` 有效时可用。

## 4. 约束与失败行为

- 权限不变量：每一轮按 `Message.SenderTier` 重新计算可见工具集；认不出身份一律 `stranger`（只聊天、无工具）；黑名单在管线层已零输出。
- 内置工具清单：

| 工具 | 最低档位 | 说明 |
|---|---|---|
| `qq_send` | member | 主动发言：一次调用一条独立消息，文本/引用/@/媒体/图文卡片（`msg_type=8`）；支持 `auto`/`tool` 模式 |
| `send_file` | member | 发送本地文件，路径白名单 + 单轮 `max_files` |
| `describe_image` | member | 视觉理解，使用 `media.vision.provider/model`（动态解析） |
| `recall` | member | 记忆召回，返回带时间与来源（关键词/语义/关键词+语义）的片段，总长限 3000 字 |
| `memory_note` / `memory_search` | owner | 主动记录/检索长期记忆 |
| `kb_search` | member | 按需检索知识库（小说/文档），支持 `kb_id` 与防剧透 `max_chapter`，返回带 `[书名 · 第X章 标题]` 来源的片段（`kb.enabled=true` 时生效） |
| `ask_question` | member | 向用户提问（按钮或编号/文本回复），超时可配 |
| `approval` | owner | 高危操作请求主人确认，fail-closed |
| `group_info` / `group_member` | member | 群信息、成员名单（只读） |
| `group_admin` | owner | 禁言/撤回/全员禁言/黑名单（写操作，经 approval） |
| `sticker_send` | member | 按序号/标签发送梗图 |
| `tts_send` | member | 语音合成并发送（`tts.enabled=true` 时注册） |
| `sleep` / `finish` | member | 表达类工具，未内置（按需再补） |

- 内置斜杠命令：

| 命令 | 说明 | 权限 |
|---|---|---|
| `/new`（`/reset` `/clear`） | 开始新会话上下文 | member |
| `/compact` | 压缩会话历史 | member |
| `/stop` | 中止当前生成 | member |
| `/model [name]` | 查看/切换模型（per-session） | 查看 member，切换 owner |
| `/preset [name]` | 查看/切换预设（工具白名单与提示词片段） | member |
| `/status`（`/bot-status`） | 会话状态（模型、用量、上下文占比） | member |
| `/forget [break\|archive\|delete [confirm]]` | 遗忘当前会话对象的记忆，delete 需二次确认 | member（群聊需 admin/owner） |
| `/ping` | 延迟检测（入站→出站耗时、WS 状态） | member |
| `/help` | 命令列表（按身份过滤） | member |
| `/silent [N]` | 群静音 N 分钟（上限 7 天，0/无参解除） | admin/owner |
| `/quiet` `/normal` `/chatty` | 群节奏档（静默窗口 ×2 / 基准 / ×0.5） | admin/owner |

- 命令在管线 `command` 中间件短路执行，不进入 LLM；命令不进群历史。
- 扩展工具统一以 `mcp_<扩展名>_<工具名>` 命名并入同一 `Registry`；扩展发起的主动消息走 `Dispatcher`（受群聊对外静默等策略约束）。

## 5. 验证

- 测试：`internal/tool/tool_test.go`、`sendfile_test.go`、`describeimage_test.go`、`recall_test.go`、`memorynote_test.go`、`memorysearch_test.go`、`kbsearch_test.go`、`askquestion_test.go`、`approval_test.go`、`group_test.go`、`stickersend_test.go`、`tts_test.go`、`extension_test.go`、`internal/command/router_test.go`、`internal/interaction/interaction_test.go`、`internal/app/qqsend_test.go`、`group_test.go`、`presets_test.go`。
- 最小命令：`go test ./internal/tool ./internal/command ./internal/interaction ./internal/auth ./internal/app`。
