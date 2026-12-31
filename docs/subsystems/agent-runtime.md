# 推理与多平台模型子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：LLM `Provider` 抽象与工厂注册、`openai-compatible` / `anthropic-compatible` 客户端、按配置哈希缓存/重建的 `agent.Manager`、工具调用推理循环、上下文压缩、思考过程折叠、`qq_send` 工具模式与工具上限兜底、用量记录。
- **不负责**：消息接入与去重（pipeline/channel）；工具实现细节（`internal/tool`）；配置锁定判定（config 层管理 `llm.providers.*` 动态键）。
- **源码**：
  - `internal/agent/types.go`：`Provider`、`Request`、`Message`、`Chunk`、`Usage`、`ModelInfo`。
  - `internal/agent/factory.go`：`FactoryOptions`、`ProviderFactory`、`RegisterProviderFactory`、`NewProvider`、`Prober`、`Waiter`；内置 `openai-compatible`、`anthropic-compatible`。
  - `internal/agent/manager.go`：`NewManager`、`Current`、`Named`、`Probe`、`Wait`（按 `configKey` 哈希缓存，配置变更重建，旧实例退役后等待清理）。
  - `internal/agent/openai.go`：OpenAI 兼容客户端（SSE、`reasoning_content`、视觉、重试）；`anthropic.go`：Anthropic Messages 客户端。
  - `internal/agent/runtime.go`：`Runtime.Run`、`NewRuntime`、`Compact`、`ContextUsage`、`buildSystem`、`FriendlyError`、`ToolLimitNotice`、`RunResult.ToolLimitReached` / `Delivered`、`Preset`。
  - `internal/app/admin_providers.go`、`internal/server/admin_providers.go`：提供方 CRUD 与连通性探测 API 门面。
  - `internal/app/admin.go`、`internal/app/app.go`：`ProbeLLM`、视觉/TTS 动态解析 `dynamicVisionCaller`。

## 2. 运行时路径

1. 配置热解析：`agent.Manager` 从 `config.Manager.Current()` 读取 `LLM.Providers` / `DefaultProvider` / `DefaultModel`；`Current()` 返回默认提供方，`Named(name)` 按名取用，配置哈希变化时重建实例。
2. 一轮对话：`App.handleInbound` → `Runtime.Run(ctx, RunRequest, sink)`：
   - 组装 system（人格 + 规则 + 记忆 + 会话状态 + `[发言方式]`/`[主动搭话]`）、历史（当前 epoch，超阈值先 `compact`）、工具定义（按 `Tier` 与 `Preset` 过滤）。
   - 经 `providerFor()` 取当前 Provider 发起流式 `Chat`；文本增量经 `StreamSink` 节流输出；`reasoning_content` 仅收集到 `Reasoning`，不写转录。
   - 若返回 `tool_calls`，按序 `execTool` 执行并回填 `tool` 消息继续循环；`toolRounds >= MaxToolIterations` 时置 `ToolLimitReached=true`。
   - `RequireTool`（`tools.qq_send.mode=tool`）时忽略最终纯文本，以 `qq_send` 投递内容持久化为 assistant 消息；若触顶且 `Delivered` 为空，app 层补发 `agent.ToolLimitNotice`。
   - 每轮写入 `usage_logs`（provider/model/tokens/cached/耗时/错误）。
3. 上下文压缩：`estimateMessagesTokens` 超过 `window_tokens × compress_at_ratio` 时由同一 Provider 生成摘要，开启新 epoch 并以 `summary` 开场；`/compact` 手动触发。
4. 管理端：`GET/POST/PATCH/DELETE /api/v1/providers`、`POST /api/v1/providers/{name}/test`；`peanuts check` 走 `App.ProbeLLM`。

## 3. 状态与存储

- `agent.Manager` 使用按提供方名索引的缓存 `map[name]cachedProvider`（内部比对 `cachedProvider.key` 配置哈希）与退役列表；`Runtime` 维护运行中回合句柄（`Stop`/`Busy`）。
- SQLite：`sessions`（`model` 覆盖、`preset`、`epoch`）、`messages`（转录，`summary` 开场）、`usage_logs`（用量账本）、`settings`（提供方与默认模型动态键）。
- 推理内容（`Reasoning`）不落任何表。

## 4. 约束与失败行为

- 新增平台只通过 `RegisterProviderFactory` 注册，不改调用方；`llm.providers.*` 由 config 层校验类型与必填字段。
- Anthropic 协议：`tool_result` 内容块使用 `content` 字段而非 `text`；`base_url` 末尾 `/v1` 自动归一化；流式正常 EOF（`ctx.Err() == nil`）未收到终态时补发 `Done` 与累计用量；`cache_read_input_tokens` 映射到 `Usage.CachedTokens`；非流式 `thinking` 块转 `Chunk.Reasoning`。
- 失败策略：网络/5xx 重试 2 次指数退避；失败回复 `FriendlyError`（「模型服务暂时不可用，稍后再试」），不暴露堆栈；完整原因写日志。
- 工具模式不吞系统兜底提示；`MaxToolIterations` 触顶且零投递必须向用户反馈。
- 热切换提供方/模型无需重启；思考过程仅受 `agent.show_reasoning` 控制展示折叠，绝不进入历史。

## 5. 验证

- 测试：`internal/agent/runtime_test.go`、`openai_test.go`、`factory_test.go`、`openai_vision_test.go`、`attachment_test.go`、`internal/app/admin_providers_test.go`、`qqsend_test.go`、`describeimage_test.go`、`tts_test.go`、`admin_test.go`。
- 最小命令：`go test ./internal/agent ./internal/app`。
