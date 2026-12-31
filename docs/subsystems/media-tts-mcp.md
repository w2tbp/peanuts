# 媒体、TTS 与扩展子系统契约

规则入口见 [AGENTS.md](../../AGENTS.md)，模板见 [README.md](README.md)。

## 1. 责任与源码真相

- **负责**：媒体下载账本（去重/单飞/配额/TTL）、视觉识图、语音合成服务、MCP 扩展（stdio 与 Streamable HTTP 传输、生命周期、工具暴露与配置 schema）。
- **不负责**：工具注册与权限档位（`internal/tool`）；提供方配置热加载（config/agent）；管理端路由（server）。
- **源码**：
  - `internal/media/`：`media.go`（`Manager`、`Fetch`、`Cleanup`、`CleanupLoop`、`Remove`）、`fetch.go`、`vision.go`（`Vision`）。
  - `internal/tts/`：`provider.go`、`openai.go`、`service.go`（`NewService`、`Synthesize`）。
  - `internal/extension/`：`manager.go`（`Manager`、`Install`/`Update`/`Uninstall`/`Enable`/`Disable`/`Reload`/`UpdateTool`/`CallTool`/`Start`/`Close`）、`protocol.go`、`stdio.go`、`http.go`、`types.go`。
  - `internal/tool/describeimage.go`、`tts.go`、`sendfile.go`、`extension.go`。
  - `internal/app/extensions.go`、`admin_media.go`、`tts.go`；`internal/storage/media.go`、`extensions.go`。

## 2. 运行时路径

1. 媒体入站：pipeline `attachment` 中间件 → `media.Manager.Fetch` → 按 `DedupKey` 查 `media_ledger`，单飞下载落 `data/media/<channel>/<yyyymmdd>/<hash>.<ext>`，配额/大小上限检查；失败降级为标签，不把死链给模型。`CleanupLoop` 每小时清理过期条目。
2. 视觉：`describe_image` 工具 → `media.NewVision` → `dynamicVisionCaller` 按当前配置解析 `media.vision.provider/model` 后调用 Provider。
3. TTS：`tts_send` 工具 → `tts.Service.Synthesize` → 按 `tts.provider` 从当前配置动态解析提供方，调用 OpenAI 兼容 `POST {base_url}/audio/speech`，生成音频文件作为媒体发送。`tts.enabled` 默认关闭。
4. 扩展：管理端 `POST /api/v1/extensions` → `extension.Manager.Install` → 落库并启动连接；`Start`/`Reload`/`Enable` 拨号（`stdio` 子进程或 `http` Streamable HTTP）→ `tools/list` → 以 `mcp_<扩展名>_<工具名>` 注册进 `tool.Registry`；`CallTool` 转发调用；停用/卸载/重载回收连接与子进程。

## 3. 状态与存储

- 文件：`data/media/...`、`data/media/tts/...`。
- SQLite：`media_ledger`（去重键、路径、大小、过期时间、配额计数）、`extensions`（定义 JSON、启用状态、工具档位/作用域覆盖）。
- 内存：`media.Manager` 单飞 map 与配额槽；`extension.Manager` 活动连接与工具缓存；`extension.Manager` 变更通知回调（`notifyChanged` → `tool.Registry` 同步）。

## 4. 约束与失败行为

- 媒体账本：去重、单飞、`max_mb=200` 上限、每日配额、TTL 默认 24h；下载失败不抛给模型，降级为标签。
- 视觉与 TTS 提供方按当前配置快照动态解析，新增/切换提供方无需重启；`tts.provider` 必须存在于 `llm.providers`，否则 `tts_send` 不注册/返回不可用。
- MCP 扩展名仅小写字母/数字/`-`/`_`，1–32 字符；配置 schema 支持 `string/integer/number/boolean` 及 `enum`/`minimum`/`maximum`/`secret`/`password`/`writeOnly`，可用 `${配置项名}` 引用；密钥不进日志、读取接口脱敏。
- 扩展工具默认 `MinTier=owner`，可在管理台逐工具调整；每轮按发送者档位重算可见工具集。
- 停用/卸载/重载/退出必须回收子进程与连接，`Manager.Close` 幂等。

## 5. 验证

- 测试：`internal/media/media_test.go`、`vision_test.go`、`internal/tts/service_test.go`、`openai_test.go`、`internal/extension/manager_test.go`、`protocol` 相关、`stdio_test.go`、`http_test.go`、`types_test.go`、`internal/tool/describeimage_test.go`、`tts_test.go`、`sendfile_test.go`、`extension_test.go`、`internal/app/extensions_test.go`、`tts_test.go`、`describeimage_test.go`、`admin_media_test.go`。
- 最小命令：`go test ./internal/media ./internal/tts ./internal/extension ./internal/app`。
