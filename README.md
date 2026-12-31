# peanuts

peanuts 是一个面向 QQ 的 AI 机器人平台：Go 单体服务 + 内嵌 Vue 3 管理台，单二进制部署、低内存占用。当前实现 QQ 官方机器人 API（AppID/AppSecret）接入与 OpenAI 兼容 LLM（DeepSeek 已实测），接入、管线、会话、Agent、存储、管理台按领域分层，便于后续扩展通道与记忆/人格/梗图等模块。

架构总览见 [docs/subsystems/overview.md](docs/subsystems/overview.md)，子系统工程契约见 [docs/subsystems/README.md](docs/subsystems/README.md)，开发规则与代码规范见 [AGENTS.md](AGENTS.md) 与 [docs/code-standards.md](docs/code-standards.md)，踩坑记录见 [LESSONS.md](LESSONS.md)。

## 特性

- **单二进制、低占用**：Go 1.26（纯 Go SQLite，`CGO_ENABLED=0`）+ 前端内嵌；发布版二进制约 12MB，实测空闲进程 WorkingSet 约 16.5MB、Go 堆约 2.2MB，无需 Node/Python 常驻。
- **QQ 官方 API 接入**：App access token 缓存刷新、WebSocket 网关鉴权/心跳/断线重连与 resume、事件归一化、文本与 Markdown 出站、被动回复锚点与 `msg_seq` 统一分配（含超时/超限降级主动消息）、长文本自动分段；**管理台扫码绑定机器人**，无需手动填写 AppID/AppSecret。
- **固定顺序消息管线**：`dedup → access → tier → command → history → wake → attachment → quietwindow → fragmentmerge → trigger`；黑名单/未授权消息零落盘、零下载、零回复。
- **会话与 Agent**：每会话串行队列 + epoch（`/new` 重置、`/stop` 中断在途生成）；会话映射与消息历史持久化在 SQLite，重启保留；OpenAI 兼容流式工具循环，兼容 DeepSeek `deepseek-chat` / `deepseek-reasoner`（`reasoning_content` 单独解析，不混入回复）。
- **人格文件**：`<data>/persona/direct.md`、`<data>/persona/group.md` 与 `persona/lessons/*.md` 自动热加载（保存即生效），缺失时仅使用内置基础规则。
- **内置命令**：`/new`（`/reset` `/clear`）、`/stop`、`/status`（`/bot-status`）、`/model [名称]`、`/ping`、`/help`。
- **Web 管理台**：admin token 登录、概览（运行状态/内存/通道健康/配置警告）、**机器人**（在线增删多个 QQ 机器人）、**接入绑定**（按机器人扫码绑定、刷新二维码、解绑）、实时日志（SSE）、调试对话（不经过 QQ，直接测 Agent）。
- **多机器人隔离**：每个机器人独立凭据、主人/黑白名单、人格与世界书、梗图档位/唤醒/静默窗口规则、会话与长期记忆；管理台按机器人切换编辑。
- **配置检查**：`peanuts check` 校验配置并探测 LLM 与 QQ 通道连通性。
- **部署**：systemd 单元、多阶段 Dockerfile 与 docker-compose。

> 当前 P0–P2 功能均已实现（多平台模型热接入、唤醒词/静默窗口、人格 lessons 与世界书、长期记忆、梗图库、主动搭话、MCP 扩展、TTS、备份恢复等），多 QQ 机器人实例与 per-bot 数据隔离亦已落地，P3（OneBot v11 适配器等）为后续规划，详见 [docs/subsystems/overview.md](docs/subsystems/overview.md) 与 [docs/subsystems/README.md](docs/subsystems/README.md)。

## 快速开始

### 1. 构建

需要 Go ≥ 1.26；重新构建前端还需要 Node ≥ 18 与 npm。不想手敲命令可直接用 [scripts/](scripts/README.md) 的任务入口：`./scripts/peanuts.ps1 build`（Windows）或 `./scripts/peanuts.sh build`（Linux / Git Bash），效果等价于下面的命令，且会自动在 `web/node_modules` 缺失时先 `npm install`。

```bash
# 构建管理台产物（仓库只跟踪 web/dist/.gitkeep，首次构建必须执行）
cd web
npm install
npm run build
cd ..

# 构建后端（内嵌 web/dist），产物统一输出到 build/ 目录
mkdir -p build
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=0.1.0" -o build/peanuts ./cmd/peanuts
```

Windows 下输出为 `build/peanuts.exe`，后文命令请按平台替换为 `./build/peanuts.exe`。脚本还可用 `./scripts/peanuts.ps1 check|serve|test|deploy`（Bash 版同任务名）完成配置检查、启动、验收与 Docker 部署，详见 [scripts/README.md](scripts/README.md)。`build/` 目录已加入 `.gitignore`，所有编译产物都放在这里，不要放在仓库根目录。该构建参数与 [deploy/Dockerfile](deploy/Dockerfile) 一致。

### 2. 准备配置与密钥

```bash
mkdir -p data
cp configs/config.example.yaml data/config.yaml
```

按需修改 `data/config.yaml`：
- `channels[0].access`：访问控制白名单（见[访问控制与身份](#访问控制与身份)）；
- `llm` 中的密钥使用 `${VAR}` 占位，由环境变量注入。

```bash
export DEEPSEEK_API_KEY=sk-...        # LLM API Key
```

PowerShell：

```powershell
$env:DEEPSEEK_API_KEY = "sk-..."
```

**QQ 机器人凭据不用手动填**：保持 `configs/config.example.yaml` 默认即可（不写 `app_id` / `app_secret`），启动后在管理台「机器人」页新增机器人，再到「接入绑定」页选中它用手机 QQ 扫码，程序会自动创建绑定任务、轮询结果并把 AppID/AppSecret 写入 SQLite settings（`channels.<id>.app_id/app_secret`），同时热启动对应通道，重启后自动恢复。二维码过期会自动换新，也可在页面手动刷新或解绑。每个机器人有独立的扫码任务，互不干扰。

如果确实想在配置文件或环境变量里显式锁定凭据，可在对应 `channels[]` 条目下填写 `app_id` / `app_secret`（或 `${QQ_BOT_APP_ID}` / `${QQ_BOT_APP_SECRET}`）；此时凭据来源为 file/env，管理台只读，无法扫码覆盖。

要点：
- 配置优先级：**默认值 < SQLite settings < `config.yaml` / 环境变量**；`config.yaml` 是只读启动基线，程序不会回写。
- `${VAR}` / `${VAR:-default}` 展开会扫描整个文件（包括注释），注释里不要写未定义变量的占位。
- 所有字段及默认值见 [configs/config.example.yaml](configs/config.example.yaml)，示例配置本身可被 `peanuts check` 直接加载校验。

### 3. 检查配置与连通性

```bash
./build/peanuts check --data data
```

输出示例：

```
peanuts 0.1.0 配置检查
  [警告] channels[0] (qq-main): 尚未绑定机器人凭据，请在管理台扫码绑定
  [警告] channels[0] (qq-main): owners is empty — no one will get owner tier or owner-only tools
  [通过] LLM: 2 个模型可用
  [跳过] 通道 qq-main: 尚未绑定机器人凭据（请在管理台扫码绑定）
检查通过
```

`check` 会真实请求 LLM 的 `/models` 接口，并探测每个启用通道的 token 与网关地址（15 秒超时）；任一失败打印 `检查未通过` 并以退出码 1 结束。尚未扫码绑定凭据的通道只给警告并跳过探测，不阻塞启动。

### 4. 启动

```bash
./build/peanuts serve --data data
```

- 默认读取 `<data>/config.yaml`（也可用 `--config path` 指定）；SQLite、人格文件、媒体等数据都在 `--data` 目录（默认 `data`）。
- 管理台默认监听 `http://127.0.0.1:8787`。
- 首次启动若未配置 `server.admin_token`，会生成随机 token 写入 `<data>/admin.token`（权限 0600），日志同时提示路径。

### 5. 登录管理台

浏览器打开 `http://127.0.0.1:8787`，输入 `<data>/admin.token` 的内容（或 `server.admin_token` 中显式配置的值）。token 保存在浏览器 localStorage；接口返回 401 时管理台会清除 token 并退回登录页。

登录后进入「机器人」页可在线新增/删除机器人；「接入绑定」页顶部可切换当前机器人，选中后会自动生成二维码，用手机 QQ 扫码完成绑定；绑定成功后概览页的通道状态从「未绑定」变为「已连接」，无需重启服务。「人格」页按机器人编辑独立人格文件，「群规则」页可设置该机器人专属规则覆盖。

### 多机器人与数据隔离

- 管理台创建的机器人以 `bots.<id>` 条目存于 SQLite settings，`config.yaml` 中的通道只读、不可在页面删除；机器人 ID 只允许字母、数字、`-`、`_`，且不能为纯数字（避免与旧 `channels.N.*` 下标别名冲突）。
- 动态配置键按 ID 索引为 `channels.<id>.*`（凭据、`owners`、`access.*`、`rules.*` 等）；启动时自动把旧 `channels.0.*` 下标键迁移成 ID 键，管理台写入的下标别名也会被规范化。
- 每个机器人的人格文件在 `<data>/bots/<id>/persona/`（`direct.md`、`group.md`、`sticker-levels.md`、`lessons/`、`worldbook/`），缺失的文件或目录回退到全局 `<data>/persona`；梗图档位、唤醒词与静默窗口可通过 `channels.<id>.rules.*` 单独覆盖全局规则。
- 会话、消息、记忆切片与事实、peer 状态等底层表均以 `channel_id` 为复合键，天然按机器人隔离；删除机器人会清掉它的动态配置与凭据并停止通道，但保留人格文件与记忆数据，重建同名 ID 可恢复。

### 6. 配置模型提供方

进入管理台「模型接入」页可新增、编辑、删除与测试任意 LLM 提供方，并设置默认提供方与默认模型；所有改动写入 SQLite settings 并即时生效。支持的类型：

| `type` | 说明 | 必填字段 |
|---|---|---|
| `openai-compatible` | DeepSeek / OpenAI / vLLM / Ollama 等 | `base_url`、`models`（`api_key` 可选） |
| `anthropic-compatible` | Claude 等 Anthropic Messages 兼容服务 | `base_url`、`api_key`、`models` |

新增自定义协议只需通过 `agent.RegisterProviderFactory` 注册一个工厂，无需改动调用方。

在 `config.yaml` 中显式写出的提供方字段（如示例中的 `deepseek.api_key: ${DEEPSEEK_API_KEY}`）为只读锁定；未写出 `llm.default_provider` / `llm.default_model` 时，默认自动选择唯一提供方及其首个模型，并允许在页面随时切换。

## 访问控制与身份

QQ 通道默认 `c2c_mode: allowlist`、`group_mode: allowlist`，**名单为空时会静默丢弃所有消息**（不落盘、不回复）。

| 模式 | 行为 |
|---|---|
| `allowlist`（默认） | 仅名单内的 `openid` / `group_openid` 可用，命中者身份为 member |
| `open` | 所有人可用；不在名单中的用户身份为 stranger（仅聊天，无工具，命令受限） |
| `disabled` | 拒绝该场景全部消息 |

- `c2c_allow` / `c2c_deny` 填用户 openid；`group_allow` / `group_deny` 填群 `group_openid`；`deny` 始终优先。
- `owners` 填主人 openid，身份为 owner（可切换会话模型等）；为空时启动给出强警告，任何工具都不会以 owner 档暴露。
- 获取 openid 的最快方式：把 `log.level` 设为 `debug` 启动，给机器人发一条消息，从日志的 `qq dispatch` 行查看 openid / group_openid；或调试期临时将对应模式设为 `open`。
- 身份层级：`stranger < member < admin < owner`。`/help` 按身份过滤显示；`/model` 查看所有 member 可用，切换仅 owner。

群聊触发：@机器人、引用机器人消息、强唤醒词独立成词或弱唤醒词 + 呼格信号可触发对话，其余群消息只写入历史上下文；静默窗口内同一发送者的连续分片会攒批合并。私聊始终触发。斜杠命令 `/...` 零延迟短路，不进入历史、不触发模型。

## 命令行

```
用法: peanuts <子命令> [参数]

子命令:
  serve [--config path] [--data dir]   启动机器人与管理台（默认）
  check [--config path] [--data dir]   校验配置并探测 LLM / QQ 连通性
  version                              打印版本
  help                                 显示本帮助
```

- 不带子命令、或首个参数以 `-` 开头时等价于 `serve`。
- `--config` 默认 `<data>/config.yaml`；文件不存在时使用默认值 + 环境变量并给出警告。
- 退出码：`0` 成功；`1` 配置无效或运行失败；`2` 用法错误。
- `serve` 响应 `SIGINT` / `SIGTERM`，优雅关闭：取消请求上下文 → 等待通道停止 → 关闭会话与数据库。
- `version` 可通过 `-ldflags "-X main.version=..."` 注入。

## 管理台与 API

管理台源码在 [web/](web)（Vue 3 + Vite + TypeScript + Naive UI + Pinia），构建后由 Go 通过 `//go:embed` 内嵌：
- **概览**：版本、运行时长、内存与 goroutine、通道健康（连接状态/未绑定提示/最后事件/最后错误）、配置警告，5 秒轮询。
- **机器人**：在线新增/删除机器人、查看各通道状态，并跳转到指定机器人的绑定、人格与规则配置。
- **接入绑定**：顶部切换当前机器人，展示其扫码绑定二维码与链接，2 秒轮询绑定状态，过期自动换码；支持重新绑定与解绑（文件/环境变量锁定时只读），通道配置按通道分别编辑。
- **人格 / 群规则**：按机器人选择人格文件与专属规则覆盖；未覆盖的规则继承全局值。
- **模型接入**：在页面新增/编辑/删除/测试 LLM 提供方并选择默认提供方与模型，支持 `openai-compatible`、`anthropic-compatible`；改动即时生效，无需重启。
- **实时日志**：历史日志 + SSE 实时追加，支持级别与关键字过滤、自动滚动、复制。
- **调试对话**：直接调用 Agent 运行时（会话隔离为 `debug/c2c/admin`），展示回复、模型、token 用量与轮次。
- 暗/亮主题（暖色低眩光配色），窄屏自适应。

REST API（请求头 `Authorization: Bearer <admin_token>`）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/status` | 运行状态、内存、通道健康、配置警告 |
| GET | `/api/v1/logs?level=&limit=` | 最近日志（可按级别过滤） |
| POST | `/api/v1/events/ticket` | 申请一次性 SSE ticket（30 秒有效，仅内存保存） |
| GET | `/api/v1/events?ticket=` | SSE 流：`ready` / `log` 帧 + 心跳 |
| POST | `/api/v1/debug/chat` | `{"message":"..."}` → 调试对话结果 |
| GET | `/api/v1/providers` | 列出所有 LLM 提供方（密钥脱敏、含来源/只读标记） |
| POST | `/api/v1/providers` | 新增提供方：`{"name","type","base_url","api_key","models"}` |
| PATCH | `/api/v1/providers/{name}` | 修改提供方字段（`api_key` 为 `****` 表示不变） |
| DELETE | `/api/v1/providers/{name}` | 删除由数据库定义的提供方（默认提供方或文件/环境锁定者不可删） |
| POST | `/api/v1/providers/{name}/test` | 测试提供方连通性，失败返回 502 |
| GET/POST | `/api/v1/channels` | 列出通道 / 新增机器人 `{"id":"qq-second"}` |
| DELETE | `/api/v1/channels/{id}` | 删除管理台创建的机器人（config.yaml 通道返回 409） |
| GET | `/api/v1/bind/qq[/{id}]` | 指定机器人的 QQ 绑定状态（不传 id 为兼容第一个通道） |
| POST | `/api/v1/bind/qq[/{id}]/start` | 为未绑定通道创建扫码任务（等待中幂等） |
| POST | `/api/v1/bind/qq[/{id}]/refresh` | 丢弃当前任务并生成新二维码（可覆盖已绑定） |
| POST | `/api/v1/bind/qq[/{id}]/unbind` | 取消任务、删除已保存凭据并停止通道 |
| GET/PUT/DELETE | `/api/v1/persona*?channel_id=<id>` | 按机器人读写人格文件（不带 `channel_id` 为全局人格） |

扫码绑定错误语义：凭据被 `config.yaml`/环境变量锁定或没有可用通道返回 409（锁定响应带 `locked_by: file|env`），上游 QQ 接口失败返回 502，解绑时存储失败返回 500。

SSE 使用一次性短时效 ticket，避免长期 admin token 出现在 URL 与反向代理日志中。

## 部署

### systemd

使用 [deploy/peanuts.service](deploy/peanuts.service) 与 [deploy/peanuts.env.example](deploy/peanuts.env.example)；单元文件头部注释含完整安装步骤。要点：

- 安装目录 `/opt/peanuts`，`WorkingDirectory=/opt/peanuts`，数据目录 `/opt/peanuts/data`；
- 密钥放在 `/opt/peanuts/peanuts.env`（`EnvironmentFile`，`chmod 600`）；
- `Restart=always`、`MemoryMax=256M`；只读根文件系统，仅 `/opt/peanuts/data` 可写。

### Docker

使用 [deploy/Dockerfile](deploy/Dockerfile)（node 构建前端 → golang 构建 → `gcr.io/distroless/static-debian12:nonroot`）与 [deploy/docker-compose.yml](deploy/docker-compose.yml)：

```bash
cd deploy
cp peanuts.env.example peanuts.env    # 填入真实密钥
mkdir -p data && cp ../configs/config.example.yaml data/config.yaml
# 容器内监听地址必须为 0.0.0.0:8787（默认 127.0.0.1 仅容器回环可达）
# 编辑 data/config.yaml 将 server.listen 改为 0.0.0.0:8787
sudo chown -R 65532:65532 data        # 运行用户为 distroless nonroot（uid 65532）
docker compose up -d --build
```

- 端口只发布到宿主机 `127.0.0.1:8787`，建议用 Caddy/Nginx 反向代理或 SSH 隧道访问管理台。
- `mem_limit: 256m`、`read_only: true`，仅 `/app/data` 持久化（只读根文件系统另挂载 `/tmp` tmpfs）。

## 目录结构

```
peanuts/
├── cmd/peanuts/            # CLI 入口（serve/check/version/help）
├── internal/
│   ├── app/                # 唯一装配层：把各子系统接在一起
│   ├── config/             # 配置结构、默认值、校验、env 展开、三层合并
│   ├── kernel/             # 日志环形缓冲与 tee 处理器
│   ├── channel/            # 通道接口与 Dispatcher（分段/锚点/msg_seq/降级）
│   │   └── qqofficial/     # QQ 官方 API 适配器（token/网关/REST/事件归一化）
│   ├── pipeline/           # 固定顺序消息管线及中间件
│   ├── session/            # 会话映射、每会话串行队列、epoch
│   ├── agent/              # LLM Provider 工厂、热加载 Manager、OpenAI/Anthropic 客户端 + 工具循环运行时
│   ├── tool/               # 工具注册表与内置工具（qq_send）
│   ├── persona/            # 人格文件加载与热更新
│   ├── command/            # 斜杠命令路由与内置命令
│   ├── auth/               # 身份层级（stranger/member/admin/owner）
│   ├── server/             # 管理 API、SSE、静态资源托管
│   ├── storage/            # 唯一 SQL 归属（SQLite 迁移与各领域持久化）
│   └── usage/              # 用量模型
├── web/                    # Vue 3 管理台（构建产物内嵌进二进制）
├── scripts/                # 构建/检查/运行/测试/部署任务入口（ps1 + sh）
├── build/                  # 编译产物目录（gitignore，如 build/peanuts.exe）
├── configs/config.example.yaml
├── deploy/                 # systemd / Dockerfile / docker-compose / env 模板
└── docs/
    ├── code-standards.md   # 代码与测试规范
    └── subsystems/         # 项目总览与各子系统工程契约（见 subsystems/README.md）
```

分层约束（详见设计文档）：
- `cmd/peanuts` 只负责参数解析与生命周期，装配只发生在 `internal/app`；
- 领域包不得直接导入 `database/sql`，SQL 统一收口在 `internal/storage`；
- 跨模块只用接口调用或总线，接口定义在消费方；
- 禁止裸 `go func()`，协程统一由 ctx + WaitGroup 管控。

## 开发与测试

```bash
go build ./...
go vet ./...
go test ./... -count=1
```

等价的一键自检：`./scripts/peanuts.ps1 test`（Windows）或 `./scripts/peanuts.sh test`；`scripts/` 下还提供 `build` / `check` / `serve` / `deploy` 任务，见 [scripts/README.md](scripts/README.md)。

- 使用纯 Go SQLite（`modernc.org/sqlite`，`CGO_ENABLED=0`），默认环境不支持 `go test -race`。
- 前端开发：先启动后端 `./build/peanuts serve --data data`，再执行 `cd web && npm run dev`（`http://localhost:5173`，`/api` 代理到 `http://127.0.0.1:8787`）；修改后执行 `npm run build`（`vue-tsc --noEmit && vite build`）更新内嵌产物。
- 实测资源占用与内存预算见 [docs/subsystems/overview.md](docs/subsystems/overview.md) 的「部署与资源预算」。

## 当前进度

- **P0（已完成）**：单二进制启动、QQ 官方 API 私聊/群 @ 多轮对话、会话重启保留、被动回复降级与 `msg_seq`、内置命令、Web 管理台（登录/概览/接入绑定/实时日志/调试对话）、黑名单/未授权零副作用、空闲内存实测约 16.5MB WorkingSet；DeepSeek `deepseek-chat` / `deepseek-reasoner` 已用真实 API 联调通过。
- **QQ 扫码绑定（已完成）**：管理台「接入绑定」页 + `/api/v1/bind/qq*` 接口 + q.qq.com 绑定协议客户端（create_bind_task / poll_bind_result / AES-GCM 解密），凭据写入 SQLite settings 并热启动通道，重启自动恢复；支持过期自动换码、刷新、解绑与文件/env 锁定只读。
- **多平台模型接入（已完成）**：`openai-compatible` / `anthropic-compatible` 提供方工厂、`agent.Manager` 热加载、`/api/v1/providers*` 接口与管理台「模型接入」页。
- **多 QQ 机器人（已完成）**：管理台在线增删、`bots.<id>` 目录式配置与 `channels.<id>.*` 动态键迁移、per-channel 扫码绑定状态机、per-bot 人格/规则/会话/记忆隔离，管理台「机器人」页与按机器人切换的绑定/人格/规则页。
- **P1 / P2（已完成）**：唤醒词引擎、静默窗口/分片合并、人格 lessons 与世界书、梗图库、记忆（FTS5 + 可选向量 + RRF）、媒体账本、管理台配置表单、主动搭话、MCP 扩展、TTS、备份恢复等，详见 [docs/subsystems/overview.md](docs/subsystems/overview.md) 与 [docs/subsystems/](docs/subsystems/README.md)。
- **P3（规划中）**：OneBot v11 适配器、定时任务增强、插件市场/导入导出等。
