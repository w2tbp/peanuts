# syntax=docker/dockerfile:1
#
# 多阶段构建：node 构建前端 → golang 构建（内嵌前端产物）→ distroless 运行镜像。
# 构建上下文为仓库根目录：
#   docker build -f deploy/Dockerfile -t peanuts:dev --build-arg VERSION=0.1.0 .
# 或使用 deploy/docker-compose.yml。

# ---------- 1) 前端产物 ----------
FROM node:20-alpine AS web
WORKDIR /src/web
RUN npm install -g pnpm@9.11.0
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

# ---------- 2) Go 二进制（纯 Go SQLite，CGO_ENABLED=0） ----------
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/peanuts ./cmd/peanuts

# ---------- 3) 运行镜像 ----------
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/peanuts /app/peanuts
VOLUME ["/app/data"]
EXPOSE 8787
ENTRYPOINT ["/app/peanuts"]
CMD ["serve", "--data", "/app/data"]
