# 脚本工具

单一跨平台任务入口：[`dev/main.go`](dev/main.go)（`package main`，仅用 Go 标准库、零额外依赖）。Windows / Linux / macOS 共用同一份实现，不需要分别维护 `.ps1` 与 `.sh`。

```bash
go run ./scripts/dev <task> [action] [flags]
```

`go run` 会先编译该入口；也可先 `go build -o build/dev.exe ./scripts/dev` 生成独立可执行文件后直接运行。入口从自身源码位置向上查找 `go.mod` 定位仓库根目录。

## 任务

| 任务 | 作用 |
| :--- | :--- |
| `build` | 需要时 `npm install` → `npm run build` 生成 `web/dist` → `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=<version>"`，按 `runtime.GOOS` 输出到 `build/peanuts.exe`（Windows）或 `build/peanuts`（其他平台）。 |
| `check` | 确保二进制与 `<data-dir>/config.yaml` 存在（缺失则自动构建/复制示例），再执行 `peanuts check --data <data-dir>` 探测 LLM 与 QQ 通道。 |
| `serve` | 同样的前置准备，前台启动 `peanuts serve --data <data-dir>`；`-check` 可先跑一遍检查。 |
| `test` | `go vet ./...` → `go test ./... -count=1`（`-race` 切换 race）→ 检查 `web/node_modules` 并在缺失时 `npm install` → `npm run build`。 |
| `deploy` | 按第二个位置参数的动作执行 `docker compose`：`up`（默认）/ `down` / `logs` / `ps`。仅 `up` 会在 `deploy/peanuts.env` 与 `deploy/data/config.yaml` 缺失时先补全示例文件后**直接中止**，提示填密钥与改监听地址；其余动作在未初始化时直接报错并提示先执行 `deploy up`，不会生成任何文件。 |

## flags 与环境变量

`-flag` 显式传入时覆盖同名环境变量；未传则回退到环境变量。

| 用途 | flag | 环境变量 |
| :--- | :--- | :--- |
| 只构建后端（跳过前端） | `-skip-web` | `SKIP_WEB=1` |
| `serve` 前先跑 `check` | `-check` | `CHECK=1` |
| `test` 启用 `-race` | `-race` | `RACE=1` |
| 构建版本号（默认 `dev`） | `-version 0.1.0` | `VERSION=0.1.0` |
| 数据目录（默认 `data`） | `-data-dir D:\peanuts-data` | `DATA_DIR=/opt/peanuts/data` |

布尔环境变量接受 `1` / `true` / `yes` / `on`（大小写不敏感），其他值视为 false。位置参数必须写在第一个 flag 之前：`go run ./scripts/dev deploy logs -race`。`-h` / `-help` 打印用法并以退出码 `0` 退出；参数错误时输出到 stderr 并以退出码 `2` 退出。

## 常用流程

```bash
# 首次构建、校验、前台运行
go run ./scripts/dev build
go run ./scripts/dev check
go run ./scripts/dev serve

# 只改了 Go 代码，快速重建并运行
go run ./scripts/dev build -skip-web
CHECK=1 go run ./scripts/dev serve

# 提交前自检
go run ./scripts/dev test

# Docker 部署（首次 deploy up 会先生成示例文件并中止，填好后再执行一次）
go run ./scripts/dev deploy up
go run ./scripts/dev deploy logs
```

## 实现要点与注意事项

- `CGO_ENABLED=0` 只通过 `cmd.Env = withEnv(os.Environ(), "CGO_ENABLED", "0")` 注入 `go build` 子进程，不修改父进程环境，因此 `build` 之后再跑 `test -race` 不会被污染。
- `DEEPSEEK_API_KEY` 依次回退：当前环境 → `deploy/peanuts.env`（解析 `KEY=VALUE`，忽略注释/空行与引号）→ Windows 用户级环境变量；仍为空只打印警告，密钥不打印、不写入日志。
- `deploy up` 首次只生成占位示例并退出，避免用空密钥拉起容器；提示填真实密钥并把容器内 `server.listen` 改为 `0.0.0.0:8787`，同时设置 `deploy/data` 归属（见 [README.md](../README.md) 部署章节）。`deploy down` / `logs` / `ps` 不会自动生成示例文件，目录未初始化时会直接报错并提示先执行 `go run ./scripts/dev deploy up`。
- `serve` 前台运行，Ctrl+C 优雅退出；需要后台常驻请用 `deploy` 或 systemd / 任务计划。
- **生产服务器若未安装 Go**，无需使用本入口：直接进入 `deploy/` 执行 `docker compose up -d --build`（或 `docker compose logs -f` / `down` / `ps`），Dockerfile 内部自行完成前后端构建。
- `test` 默认不启用 `-race`，因为仓库使用纯 Go SQLite 且部分环境缺 C 编译器；需要时显式加 `-race` / `RACE=1`。

入口的参数解析、环境变量回退与示例文件生成逻辑由 [`dev/main_test.go`](dev/main_test.go) 覆盖，`go test ./...` 会一并执行。
