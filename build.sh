#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
VERSION="${VERSION:-$(git describe --tags 2>/dev/null || echo 'dev')}"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

# Parse arguments: --docker for Docker build, default to native build
BUILD_MODE="${1:-native}"

echo "=== Building XiaoTianQuant v3.0 ($VERSION) ==="

if [ "$BUILD_MODE" == "--docker" ]; then
    # Option 1: Docker multi-stage build
    echo "--- Building with Docker ---"
    docker build \
      --build-arg VERSION="$VERSION" \
      --build-arg BUILD_TIME="$BUILD_TIME" \
      -t "xiaotian-quant/gateway:$VERSION" \
      -t "xiaotian-quant/gateway:latest" \
      "$ROOT"

    echo "=== Build complete: xiaotian-quant/gateway:$VERSION ==="
    echo "Run with: docker compose up -d"
else
    # Option 2: Native build (default)
    echo "--- Building web frontend ---"
    cd "$ROOT/web"
    npm ci --silent
    npm run build
    # 前后端分离：前端产物保留在 web/dist，由静态服务器/nginx 托管，不再嵌入后端。

    echo "--- Building Go gateway ---"
    cd "$ROOT/gateway"
    mkdir -p "$ROOT/dist"
    # 纯 Go 静态构建：撮合由独立 Rust matching 服务（gRPC）提供，本地无端点时
    # 回退内置纯 Go 引擎。不内嵌 Rust cdylib，无需 CGO / C 编译器。
    CGO_ENABLED=0 go build \
        -ldflags="-s -w -X main.version=$VERSION -X main.buildTime=$BUILD_TIME" \
        -o "$ROOT/dist/gateway" ./cmd/server

    echo "=== Build complete: $ROOT/dist/gateway ==="
    echo "Run with: $ROOT/dist/gateway"
    echo ""
    echo "For Docker build, use: ./build.sh --docker"
fi
