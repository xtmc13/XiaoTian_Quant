# ═══════════════════════════════════════════════════════════════════
# XiaoTianQuant Web 前端镜像（前后端分离）
# 构建 Vite 生产产物 → nginx 静态托管；/api/、/ws 反代后端网关。
# Build context: ./web
# ═══════════════════════════════════════════════════════════════════

# ── Stage 1: 构建前端产物 ──────────────────────────────────────────
FROM node:22-alpine AS builder

# 构建期注入版本号（AppUpdateBanner 与 /api/health 版本比对）。
ARG VERSION=dev
ENV VITE_APP_VERSION=${VERSION}

WORKDIR /src/web

COPY package*.json ./
RUN npm ci --silent

COPY . .

# 给 @klinecharts/pro 打运行时补丁：ref API 追加 getSize/convertFromPixel 等
# 透传方法（官方 0.1.1 只暴露 12 个方法，缺图上点价下单必需的坐标换算）。
RUN node patches/patch-klinecharts-pro.cjs

# 容器部署用绝对基路径，深链接（如 /trading/spot）下资产不会解析到子路径。
RUN npx vite build --base=/ \
 && sed -i "s/const CACHE_VERSION = 'v4'/const CACHE_VERSION = 'v$(date +%s)'/" dist/sw.js

# ── Stage 2: nginx 静态托管 ────────────────────────────────────────
FROM nginx:alpine

COPY nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=builder /src/web/dist/ /usr/share/nginx/html/

EXPOSE 80

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://localhost/ >/dev/null 2>&1 || exit 1
