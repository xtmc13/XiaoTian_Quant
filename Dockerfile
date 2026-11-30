# ═══════════════════════════════════════════════════════════════════
# XiaoTianQuant Gateway — 后端纯 API/WS 镜像（前后端分离）
#
# 网关以纯 Go 静态二进制构建（CGO_ENABLED=0）。撮合内核由独立部署的
# Rust matching 服务提供（见 engine/Dockerfile），网关经 gRPC 调用；
# 当 MATCHING_ENDPOINT 未配置或远程不可用时，回退到内置纯 Go 引擎。
# 前端 SPA 由独立的 web/Dockerfile 构建为 nginx 静态镜像，不再嵌入后端二进制。
# 多架构：golang/alpine 均为多架构官方镜像；buildx 自动注入 TARGETARCH。
#   docker buildx build --platform linux/arm64 -t xiaotian-quant/gateway:latest .
# ═══════════════════════════════════════════════════════════════════

# ── Stage 1: Go backend builder (pure Go, static) ──────────────────
FROM golang:1.26.11-alpine AS go-builder

RUN apk add --no-cache git ca-certificates tzdata

WORKDIR /src

# Copy Go module files and download dependencies
COPY gateway/go.mod gateway/go.sum ./
RUN go mod download

# Copy Go source
COPY gateway/ ./

# Ensure go.sum is complete with all dependencies
RUN go mod tidy

# Build a static pure-Go binary; no CGO / no embedded Rust matching library.
ARG VERSION=dev
ARG BUILD_TIME
ARG TARGETARCH=amd64
RUN CGO_ENABLED=0 \
    GOOS=linux GOARCH=${TARGETARCH} \
    go build \
    -ldflags="-s -w -X main.version=${VERSION} -X main.buildTime=${BUILD_TIME}" \
    -trimpath \
    -o /gateway ./cmd/server

# ── Stage 2: Production runtime ────────────────────────────────────
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata curl \
    && addgroup -g 1000 xiaotian \
    && adduser -u 1000 -G xiaotian -s /bin/sh -D xiaotian

WORKDIR /app

# Copy binary
COPY --from=go-builder /gateway ./gateway

# Create data directory
RUN mkdir -p /app/data && chown -R xiaotian:xiaotian /app

USER xiaotian

ENV PORT=8080
ENV GIN_MODE=release
ENV TZ=Asia/Shanghai

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD curl -fsS http://localhost:8080/api/health || exit 1

ENTRYPOINT ["./gateway"]
