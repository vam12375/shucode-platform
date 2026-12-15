# 运行时镜像（console 产物并入 api 镜像，由 API 以 /console 托管）。
#   api / gateway：Go 静态二进制（server/cmd/*）
#   tools：migrate / seed 一次性任务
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
RUN pnpm install --frozen-lockfile

# 单独构建控制台，产物（apps/console/dist）并入 api 镜像。
FROM base AS console-build
COPY --chown=node:node tsconfig.base.json ./
COPY --chown=node:node apps/console/ ./apps/console/
COPY --chown=node:node packages/contracts/ ./packages/contracts/
RUN pnpm --filter @shucode-platform/console build

# Go 后端：静态编译四个二进制（linux/amd64，生产镜像无 CGO 依赖）。
FROM golang:1.26.11-alpine@sha256:ae52b5bc6ed045a9ed26ab03dc19327a802a9cc9aa8b27ed57f5c6b60579b0bb AS go-builder
WORKDIR /src
ENV CGO_ENABLED=0
# 本地中转构建可能无法直连官方模块源；允许显式覆盖代理，依赖仍受 go.sum 校验。
ARG GOPROXY=https://proxy.golang.org,direct
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
RUN go build -trimpath -ldflags "-s -w" -o /out/api ./cmd/api \
 && go build -trimpath -ldflags "-s -w" -o /out/gateway ./cmd/gateway \
 && go build -trimpath -ldflags "-s -w" -o /out/migrate ./cmd/migrate \
 && go build -trimpath -ldflags "-s -w" -o /out/seed ./cmd/seed

FROM alpine:3.21@sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507 AS runtime
RUN apk add --no-cache ca-certificates curl ffmpeg font-noto-cjk \
 && addgroup -S app \
 && adduser -S -G app app \
 && mkdir -p /app/data/pending-settlements /app/data/audit-outbox /app/data/media \
 && chown -R app:app /app/data
WORKDIR /app
# 运行时一律非 root；应用只读代码与迁移文件，临时文件由 compose 的 tmpfs 提供。
USER app

FROM runtime AS api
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

FROM runtime AS gateway
COPY --from=go-builder /out/gateway /app/gateway
EXPOSE 8788
CMD ["/app/gateway"]

FROM runtime AS tools
COPY --from=go-builder /out/migrate /app/migrate
COPY --from=go-builder /out/seed /app/seed
COPY server/migrations /app/migrations
COPY server/seeds /app/seeds
