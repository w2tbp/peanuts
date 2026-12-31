# 脚本工具

两个等价的任务入口，避免每次手敲一长串命令；都从仓库根目录解析路径，任意目录下调用都可以。

| 平台 | 入口 | 示例 |
| :--- | :--- | :--- |
| Windows / PowerShell | `scripts/peanuts.ps1` | `powershell -ExecutionPolicy Bypass -File ./scripts/peanuts.ps1 build` |
| Linux / macOS / Git Bash | `scripts/peanuts.sh` | `./scripts/peanuts.sh build` |

子任务（两个脚本一致）：

| 任务 | 作用 |
| :--- | :--- |
| `build` | 需要时 `npm install` → `npm run build` 生成 `web/dist` → `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=<version>"` 输出到 `build/peanuts.exe`（非 Windows 为 `build/peanuts`）。 |
| `check` | 确保二进制与 `data/config.yaml` 存在（缺失则自动构建/复制示例），然后 `peanuts check --data data` 探测 LLM 与 QQ 通道。 |
| `serve` | 同样的前置准备 + 前台启动 `peanuts serve --data data`，并打印管理台地址与 admin token 路径。 |
| `test` | `go vet ./...` → `go test ./... -count=1`（`-Race` 时改跑 `go test -race`）→ `npm run build`。 |
| `deploy` | 准备 `deploy/peanuts.env` 与 `deploy/data/config.yaml`，再执行 `docker compose up -d --build`；第二个参数可选 `up`（默认）/ `down` / `logs` / `ps`。 |

参数对照：

| 用途 | PowerShell | Bash 环境变量 |
| :--- | :--- | :--- |
| 只构建后端（跳过前端） | `-SkipWeb` | `SKIP_WEB=1` |
| `serve` 前先跑 `check` | `-Check` | `CHECK=1` |
| 测试启用 `-race` | `-Race` | `RACE=1` |
| 构建版本号 | `-Version 0.1.0` | `VERSION=0.1.0` |
| 自定义数据目录 | `-DataDir D:\peanuts-data` | `DATA_DIR=/opt/peanuts/data` |
| deploy 动作 | `./peanuts.ps1 deploy logs` | `./peanuts.sh deploy logs` |

常用流程：

```powershell
# Windows：首次构建 + 校验 + 前台运行
./scripts/peanuts.ps1 build
./scripts/peanuts.ps1 check
./scripts/peanuts.ps1 serve

# 只改了 Go 代码，快速重建并运行
./scripts/peanuts.ps1 build -SkipWeb
./scripts/peanuts.ps1 serve

# 提交前自检
./scripts/peanuts.ps1 test

# Docker 部署
./scripts/peanuts.ps1 deploy
./scripts/peanuts.ps1 deploy logs
```

```bash
# Linux / Git Bash
./scripts/peanuts.sh build
CHECK=1 ./scripts/peanuts.sh serve
./scripts/peanuts.sh deploy up
```

注意事项：

- `DEEPSEEK_API_KEY` 优先用当前 shell 的环境变量；PowerShell 脚本会回退读取 Windows 用户环境变量，Bash 脚本会回退读取 `deploy/peanuts.env`（或 Git Bash 下的用户环境变量）。脚本不会打印密钥。
- `deploy` 首次运行会复制 `peanuts.env.example` → `peanuts.env`、`configs/config.example.yaml` → `deploy/data/config.yaml`；容器内需把 `server.listen` 改为 `0.0.0.0:8787`，并按要求设置 `deploy/data` 归属（详见 [README.md](../README.md) 的部署章节）。
- `serve` 是前台运行，Ctrl+C 优雅退出；需要后台常驻请用 `deploy` 或自行配置 systemd / 任务计划。
- `test` 默认不跑 `-race`，因为本仓库使用纯 Go SQLite 且部分环境缺 C 编译器；需要时显式加 `-Race` / `RACE=1`。
