# ═══════════════════════════════════════════════════════════════════════
# XiaoTianQuant Matching Engine — 独立 gRPC 撮合服务镜像
#
# 编译 engine/ 的 matching-server 二进制（tonic gRPC，matching.v1.MatchingEngine），
# 运行时仅含二进制 + 证书/时区。构建上下文为仓库根目录（需要访问 proto/ 契约）：
#   docker build -f engine/Dockerfile -t xiaotian-quant/matching:latest .
# 多架构：rust:1-alpine / alpine:3.21 均为多架构官方镜像；TARGETARCH 自动推导
# musl target，也可用 --build-arg RUST_TARGET=<triple> 显式覆盖。
# ═══════════════════════════════════════════════════════════════════════

# ── Stage 0: Rust builder ────────────────────────────────────────────────
FROM rust:1-alpine AS builder

RUN apk add --no-cache git musl-dev protobuf protobuf-dev

# musl 默认静态链接(crt-static)，关闭以输出可在 alpine 运行时加载的二进制。
ENV RUSTFLAGS="-C target-feature=-crt-static"

WORKDIR /src/engine

COPY engine/Cargo.toml engine/Cargo.lock ./
COPY engine/build.rs ./build.rs
COPY engine/src/ ./src/
COPY engine/benches/ ./benches/
# build.rs 以 ../proto 引用契约，放到 /src/proto 对齐相对路径。
COPY proto/ /src/proto/

ARG TARGETARCH=amd64
ARG RUST_TARGET=""
RUN set -e; \
    if [ -z "${RUST_TARGET}" ]; then \
      case "${TARGETARCH}" in \
        amd64) RUST_TARGET=x86_64-unknown-linux-musl ;; \
        arm64) RUST_TARGET=aarch64-unknown-linux-musl ;; \
        *) echo "unsupported TARGETARCH=${TARGETARCH}" >&2; exit 1 ;; \
      esac; \
    fi; \
    cargo build --release --bin matching-server --target "${RUST_TARGET}"; \
    mkdir -p /dist; \
    cp "target/${RUST_TARGET}/release/matching-server" /dist/matching-server

# ── Stage 1: runtime ─────────────────────────────────────────────────────
FROM alpine:3.21

# busybox-extras 提供 nc，用于 gRPC 端口健康探测。
RUN apk add --no-cache ca-certificates tzdata busybox-extras libgcc \
    && addgroup -g 1000 xiaotian \
    && adduser -u 1000 -G xiaotian -s /bin/sh -D xiaotian

WORKDIR /app

COPY --from=builder /dist/matching-server ./matching-server
RUN chown xiaotian:xiaotian /app/matching-server

USER xiaotian

ENV MATCHING_BIND=0.0.0.0:50051
EXPOSE 50051

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD nc -z 127.0.0.1 50051 || exit 1

ENTRYPOINT ["./matching-server"]
