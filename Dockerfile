# syntax=docker/dockerfile:1.7
# 运行时镜像（console 产物并入 api 镜像，由 API 以 /console 托管）。
#   api：Go 静态二进制 + console 产物 + runtime-media（含 ffmpeg / CJK 字体）
#   gateway：Go 静态二进制 + 极简 runtime-base（无 ffmpeg / CJK 字体）
#   tools：migrate / seed 一次性任务 + 极简 runtime-base
# console 仍由 Node 构建(前端仓库未变),后端构建与运行均为 Go。

FROM node:24-alpine@sha256:44fce696f38ba8c987c4db89954051000bbd05ffd8d8659ba15ed4a8602e937f AS base
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
# Node 的原生 fetch 默认不读取代理环境变量，Corepack 下载需显式启用。
ENV NODE_USE_ENV_PROXY=1
WORKDIR /app
RUN corepack enable && chown node:node /app
USER node
COPY --chown=node:node pnpm-workspace.yaml package.json pnpm-lock.yaml ./
COPY --chown=node:node apps/console/package.json apps/console/package.json
COPY --chown=node:node packages/contracts/package.json packages/contracts/package.json
RUN --mount=type=cache,id=pnpm-store,target=/home/node/.local/share/pnpm/store,uid=1000,gid=1000 \
    pnpm install --frozen-lockfile

# 单独构建控制台，产物（apps/console/dist）并入 api 镜像。
FROM base AS console-build
COPY --chown=node:node tsconfig.base.json ./
COPY --chown=node:node apps/console/ ./apps/console/
COPY --chown=node:node packages/contracts/ ./packages/contracts/
RUN pnpm --filter @shucode-platform/console build

# Go 后端：静态编译四个二进制（linux/amd64，生产镜像无 CGO 依赖）。
FROM golang:1.26.12-alpine@sha256:d34389256c71ba781b9caf896befc399bc5327885fe91de8d3edf449a6c04b2c AS go-builder
WORKDIR /src
ENV CGO_ENABLED=0
# 本地中转构建可能无法直连官方模块源；允许显式覆盖代理，依赖仍受 go.sum 校验。
ARG GOPROXY=https://proxy.golang.org,direct
COPY server/go.mod server/go.sum ./
RUN --mount=type=cache,id=go-mod,target=/go/pkg/mod \
    go mod download
COPY server/ ./
RUN --mount=type=cache,id=go-mod,target=/go/pkg/mod \
    --mount=type=cache,id=go-build,target=/root/.cache/go-build \
    go build -trimpath -ldflags "-s -w" -o /out/api ./cmd/api \
 && go build -trimpath -ldflags "-s -w" -o /out/gateway ./cmd/gateway \
 && go build -trimpath -ldflags "-s -w" -o /out/migrate ./cmd/migrate \
 && go build -trimpath -ldflags "-s -w" -o /out/seed ./cmd/seed

# 极简基础运行时：仅供 gateway / tools 使用，不携带 ffmpeg 与大体积 CJK 字体包。
FROM alpine:3.21@sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507 AS runtime-base
RUN apk add --no-cache ca-certificates curl \
 && addgroup -S app \
 && adduser -S -G app app \
 && mkdir -p /app/data/pending-settlements /app/data/audit-outbox /app/data/media /app/data/gateway-stats \
 && chown -R app:app /app/data
WORKDIR /app
# 运行时一律非 root；应用只读代码与迁移文件，临时文件由 compose 的 tmpfs 提供。
USER app

# 媒体处理运行时：仅 api 镜像继承，在 runtime-base 之上增量安装 ffmpeg 与 CJK 字体。
FROM runtime-base AS runtime-media
USER root
RUN apk add --no-cache ffmpeg font-noto-cjk
USER app

FROM runtime-media AS api
ARG APP_VERSION
ARG APP_SUBJECT
ENV APP_VERSION=${APP_VERSION} APP_SUBJECT=${APP_SUBJECT}
COPY --from=go-builder /out/api /app/api
COPY --from=console-build /app/apps/console/dist /app/apps/console/dist
COPY server/migrations /app/migrations
COPY server/seeds /app/seeds
ENV CONSOLE_DIST_DIR=/app/apps/console/dist
EXPOSE 8787
CMD ["/app/api"]

FROM runtime-base AS gateway
COPY --from=go-builder /out/gateway /app/gateway
EXPOSE 8788
CMD ["/app/gateway"]

FROM runtime-base AS tools
COPY --from=go-builder /out/migrate /app/migrate
COPY --from=go-builder /out/seed /app/seed
COPY server/migrations /app/migrations
COPY server/seeds /app/seeds
