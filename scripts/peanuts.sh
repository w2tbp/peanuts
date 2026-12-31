#!/usr/bin/env bash
# peanuts 常用任务入口（Linux / macOS / Git Bash）。
#
# 用法： ./scripts/peanuts.sh <task> [action]
#   build   构建管理台前端（可跳过）+ Go 单二进制到 build/peanuts[.exe]
#   check   校验配置并探测 LLM / QQ 通道连通性
#   serve   前台启动服务（可选先跑 check）
#   test    go vet + go test + 前端构建（可选 go test -race）
#   deploy  deploy/ 下的 docker compose 操作：up | down | logs | ps
#
# 环境变量：SKIP_WEB=1、CHECK=1、RACE=1、VERSION=x.y.z、DATA_DIR=data
#
# 示例：
#   ./scripts/peanuts.sh build
#   SKIP_WEB=1 VERSION=0.1.0 ./scripts/peanuts.sh build
#   CHECK=1 ./scripts/peanuts.sh serve
#   ./scripts/peanuts.sh deploy logs

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TASK="${1:-build}"
ACTION="${2:-up}"
VERSION="${VERSION:-dev}"
DATA_DIR="${DATA_DIR:-data}"

case "$(uname -s)" in
  MINGW* | MSYS* | CYGWIN*) BIN="$ROOT/build/peanuts.exe" ;;
  *) BIN="$ROOT/build/peanuts" ;;
esac

if [[ "$DATA_DIR" = /* || "$DATA_DIR" =~ ^[A-Za-z]: ]]; then
  DATA="$DATA_DIR"
else
  DATA="$ROOT/$DATA_DIR"
fi
CONFIG="$DATA/config.yaml"
EXAMPLE="$ROOT/configs/config.example.yaml"

step() { printf '\n==> %s\n' "$*"; }
need() {
  command -v "$1" >/dev/null 2>&1 || { echo "找不到命令 $1，请先安装并加入 PATH" >&2; exit 1; }
}

ensure_config() {
  mkdir -p "$DATA"
  if [[ ! -f "$CONFIG" ]]; then
    cp "$EXAMPLE" "$CONFIG"
    echo "已从示例生成 $CONFIG（首次启动请按需修改）" >&2
  fi
}

use_env_key() {
  if [[ -z "${DEEPSEEK_API_KEY:-}" && -f "$ROOT/deploy/peanuts.env" ]]; then
    # shellcheck disable=SC1091
    set -a; . "$ROOT/deploy/peanuts.env"; set +a
  fi
  if [[ -z "${DEEPSEEK_API_KEY:-}" ]] && [[ "$(uname -s)" == MINGW* ]]; then
    DEEPSEEK_API_KEY="$(powershell -NoProfile -Command "[Environment]::GetEnvironmentVariable('DEEPSEEK_API_KEY','User')" 2>/dev/null | tr -d '\r' || true)"
    export DEEPSEEK_API_KEY
  fi
  if [[ -z "${DEEPSEEK_API_KEY:-}" ]]; then
    echo '警告：DEEPSEEK_API_KEY 未设置' >&2
  fi
}

build() {
  need go
  if [[ "${SKIP_WEB:-0}" != "1" ]]; then
    need npm
    if [[ ! -d "$ROOT/web/node_modules" ]]; then
      step 'npm install（web）'
      (cd "$ROOT/web" && npm install)
    fi
    step 'npm run build（web/dist）'
    (cd "$ROOT/web" && npm run build)
  fi
  mkdir -p "$ROOT/build"
  step "go build -> $BIN"
  (cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$BIN" ./cmd/peanuts)
}

ensure_binary() {
  if [[ ! -x "$BIN" ]]; then
    echo "未找到 $BIN，先执行 build" >&2
    build
  fi
}

case "$TASK" in
  build)
    build
    ;;
  check)
    ensure_binary
    ensure_config
    use_env_key
    step 'peanuts check'
    "$BIN" check --data "$DATA"
    ;;
  serve)
    ensure_binary
    ensure_config
    use_env_key
    if [[ "${CHECK:-0}" == "1" ]]; then
      step 'peanuts check'
      "$BIN" check --data "$DATA"
    fi
    step "peanuts serve（管理台 http://127.0.0.1:8787，token 在 $DATA/admin.token）"
    "$BIN" serve --data "$DATA"
    ;;
  test)
    need go
    step 'go vet ./...'
    (cd "$ROOT" && go vet ./...)
    if [[ "${RACE:-0}" == "1" ]]; then
      step 'go test -race ./... -count=1'
      (cd "$ROOT" && go test -race ./... -count=1)
    else
      step 'go test ./... -count=1'
      (cd "$ROOT" && go test ./... -count=1)
    fi
    need npm
    step 'npm run build（vue-tsc --noEmit && vite build）'
    (cd "$ROOT/web" && npm run build)
    ;;
  deploy)
    need docker
    DEPLOY="$ROOT/deploy"
    if [[ ! -f "$DEPLOY/peanuts.env" ]]; then
      cp "$DEPLOY/peanuts.env.example" "$DEPLOY/peanuts.env"
      echo "已生成 $DEPLOY/peanuts.env，请填入真实密钥后再启动" >&2
    fi
    if [[ ! -f "$DEPLOY/data/config.yaml" ]]; then
      mkdir -p "$DEPLOY/data"
      cp "$EXAMPLE" "$DEPLOY/data/config.yaml"
      echo "已生成 $DEPLOY/data/config.yaml；容器内请把 server.listen 改为 0.0.0.0:8787" >&2
    fi
    cd "$DEPLOY"
    case "$ACTION" in
      up)   step 'docker compose up -d --build'; docker compose up -d --build ;;
      down) step 'docker compose down'; docker compose down ;;
      logs) step 'docker compose logs -f'; docker compose logs -f ;;
      ps)   step 'docker compose ps'; docker compose ps ;;
      *) echo "未知 deploy 动作 $ACTION（可用 up | down | logs | ps）" >&2; exit 1 ;;
    esac
    ;;
  *)
    echo "未知任务 $TASK（可用 build | check | serve | test | deploy）" >&2
    exit 1
    ;;
esac
