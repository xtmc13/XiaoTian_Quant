# XiaoTianQuant v3.0 — 部署指南

> 本文档涵盖开发环境、单机生产环境以及基于 Docker 的部署流程。

---

## 目录

1. [系统要求](#系统要求)
2. [快速开始](#快速开始)
3. [开发环境](#开发环境)
4. [生产部署](#生产部署)
5. [Docker 构建优化](#docker-构建优化)
6. [环境变量清单](#环境变量清单)
7. [健康检查与监控](#健康检查与监控)
8. [备份与恢复](#备份与恢复)
9. [故障排查](#故障排查)

---

## 系统要求

| 组件 | 最低配置 | 推荐配置 |
|------|---------|---------|
| CPU | 2 核 | 4 核 |
| 架构 | x86_64 (amd64) 或 arm64 (aarch64) | amd64 |
| 内存 | 4 GB | 8 GB |
| 磁盘 | 20 GB SSD | 100 GB SSD |
| 网络 | 10 Mbps | 100 Mbps |
| OS | Ubuntu 22.04 LTS | Ubuntu 24.04 LTS |

依赖软件：
- Docker Engine >= 24.0
- Docker Compose >= 2.20
- (可选) Nginx / Caddy 用于反向代理

---

## 快速开始

```bash
# 1. 克隆代码
git clone <repo-url> xiaotian-quant
cd xiaotian-quant

# 2. 准备环境变量
cp .env.example .env
# 编辑 .env，填入交易所 API Key 和 AI 提供商密钥

# 3. 一键启动
docker compose up -d

# 4. 查看状态
docker compose ps
docker compose logs -f gateway
```

访问 `http://localhost:5173` 打开 Web UI（前端 nginx 容器；`/api`、`/ws` 反代到 gateway:8080）。后端仅提供 API / WebSocket，不再内嵌前端。

---

## 开发环境

### 前端开发 (Vite + React)

```bash
cd web
npm install
npm run dev          # 开发服务器 http://localhost:5173
npm run build        # 生产构建
cd ..
```

### 后端开发 (Go)

```bash
cd gateway
go mod download
go run ./cmd/server  # 默认端口 8080
```

### Python 沙箱开发

```bash
cd sandbox
python -m venv .venv
source .venv/bin/activate
pip install -r requirements.txt
uvicorn main:app --host 0.0.0.0 --port 9000 --reload
```

---

## 生产部署

### 方案 A：Docker Compose（推荐）

```bash
# 使用生产配置文件
docker compose -f docker-compose.prod.yml up -d

# 带 Nginx 反向代理 + SSL
docker compose -f docker-compose.prod.yml --profile nginx up -d
```

### 方案 D：CI/CD 自动部署（GitHub Actions → SSH Compose 重建）

`.github/workflows/ci.yml` 的 `deploy` job 在 `main` 分支推送、且配置了生产 Secrets 后，
通过 SSH 登录生产目录执行 `git reset --hard origin/main` 并以生产 compose 文件重建容器；
未配置 `DEPLOY_HOST` 时该 job 自动跳过，不影响 PR/分支 CI。

在 GitHub 仓库 **Settings → Secrets and variables → Actions**（或 `production` Environment）配置：

| Secret | 说明 | 默认值 |
|--------|------|--------|
| `DEPLOY_HOST` | 生产服务器 IP 或域名（不配置则跳过自动部署） | — |
| `DEPLOY_SSH_KEY` | 可登录生产的 SSH 私钥（PEM 全文） | — |
| `DEPLOY_USER` | SSH 登录用户 | `root` |
| `DEPLOY_PORT` | SSH 端口 | `22` |
| `DEPLOY_PATH` | 生产仓库目录（须含 `.env` 与 compose 文件） | — |
| `DEPLOY_COMPOSE_FILE` | compose 文件路径 | `docker-compose.prod.yml` |

部署口径（已固化在 workflow 步骤中）：

- 容器启动**必须**显式带 `--env-file .env`；不加载 `.env` 时 `SECRET_KEY` 等插值为空，数据库迁移不会正常执行、JWT 签名瘫痪。
- 部署前在生产侧校验：`.env` 存在且 `SECRET_KEY` 为非空字符串；不满足则中止，不会重建容器。
- `.env`（含交易所 API Key、Vault 主密钥等）只保留在生产侧，不随 git 下发、不进镜像。
- 重建后自动对 `http://127.0.0.1:8080/api/health` 做最多 60 秒健康检查；超时则 job 失败并保留远程日志可排查。

### 方案 B：手动二进制部署

```bash
# 从仓库根目录构建前端产物(web/dist)与纯静态 Go 网关
bash build.sh

# Rust 撮合是独立进程，单独构建（cargo 在对应架构机器上执行）：
cd engine && cargo build --release --bin matching-server

# 运行网关；通过 MATCHING_ENDPOINT 指向撮合服务（未配置或不可达时回退内置纯 Go 引擎）
export PORT=8080
export GIN_MODE=release
export MATCHING_ENDPOINT=127.0.0.1:50051
./dist/gateway
```

> **arm64 服务器**：Go 网关为纯静态构建（`CGO_ENABLED=0`），不依赖 C 工具链；Rust `matching-server` 需在目标架构（或对应交叉工具链）上构建。网关未配置 `MATCHING_ENDPOINT` 或撮合服务不可达时，自动回退内置纯 Go 撮合引擎。

### 方案 C：systemd 服务

创建 `/etc/systemd/system/xiaotian-gateway.service`：

```ini
[Unit]
Description=XiaoTianQuant Gateway
After=network.target

[Service]
Type=simple
User=xiaotian
WorkingDirectory=/opt/xiaotian-quant
EnvironmentFile=/opt/xiaotian-quant/.env
ExecStart=/opt/xiaotian-quant/xiaotian-gateway
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now xiaotian-gateway
sudo systemctl status xiaotian-gateway
```

---

## Docker 构建优化

### 多阶段构建

前后端分离为两个镜像：

**后端 `Dockerfile`（纯 API / WebSocket）**
1. go-builder: `CGO_ENABLED=0` 编译纯 Go 静态二进制（不内嵌 Rust 撮合库）
2. runtime: 最小化 Alpine 镜像运行

**前端 `web/Dockerfile`（nginx 静态托管）**
1. Node.js 编译 React 前端到 `web/dist`
2. nginx:alpine 托管静态文件，`/api`、`/ws` 反代到 gateway:8080

**撮合 `engine/Dockerfile`（独立 gRPC 服务）**
1. Rust 构建阶段编译 `matching-server`（tonic gRPC，`matching.v1.MatchingEngine`）
2. alpine 运行时仅含二进制、证书与时区；内网暴露 50051，健康探测 `nc -z`
3. 网关经 `MATCHING_ENDPOINT=matching:50051` 远程调用；未配置端点或远程不可用时回退本地纯 Go 引擎

优化效果：
- 后端镜像仅包含纯 Go 静态二进制和 CA 证书，无源码、无 Node/Go 运行时、无内嵌 Rust 库
- 前端镜像为纯 nginx + 静态产物
- 撮合内核独立成进程，与网关进程分离，可单独扩缩容与重启

### 构建缓存策略

```bash
# 利用 BuildKit 缓存挂载加速构建
DOCKER_BUILDKIT=1 docker build \
  --build-arg VERSION=$(git describe --tags) \
  --build-arg BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ) \
  -t xiaotian-quant/gateway:latest .
```

### 多架构镜像（amd64 / arm64）

各 Dockerfile 的 base 镜像（`rust`、`node`、`golang`、`alpine`）均为官方多架构镜像；
构建时 buildx 自动注入 `TARGETARCH`，Rust matching target 与 Go `GOARCH` 随之推导：

```bash
# 单架构 arm64（如 ARM 服务器 / Apple Silicon）
docker buildx build --platform linux/arm64 \
  -t xiaotian-quant/gateway:latest-arm64 --load .

# 多架构 manifest（需推送到 registry）
docker buildx build --platform linux/amd64,linux/arm64 \
  -t <registry>/xiaotian-quant/gateway:latest --push .

# matching 镜像可显式覆盖 Rust target（默认按 TARGETARCH 推导为 *-linux-musl，与 alpine 运行时匹配）
docker buildx build -f engine/Dockerfile --platform linux/arm64 \
  --build-arg RUST_TARGET=aarch64-unknown-linux-musl ...
```

### 本地开发构建脚本

```bash
chmod +x build.sh
./build.sh
```

---

## 环境变量清单

### 核心配置

| 变量 | 说明 | 默认值 |
|------|------|--------|
| `PORT` | Gateway 监听端口 | `8080` |
| `GIN_MODE` | Go-Gin 运行模式 | `release` |
| `LOG_LEVEL` | 日志级别 | `INFO` |
| `LOG_FORMAT` | 日志格式 (`text`/`json`) | `text` |
| `SECRET_KEY` | JWT 签名密钥 | 自动生成 |
| `VAULT_MASTER_KEY` | 凭证保险库主密钥（见下节） | 本机自动生成并持久化 |

### 凭证保险库（交易所 API 密钥加密存储）

交易所 API 凭证以 AES-256-GCM 加密落盘在 `gateway/runtime/credentials_vault.json`，主密钥解析优先级：

1. `VAULT_MASTER_KEY` 环境变量（多机部署/迁移**必须**设置；`APP_ENV=production` 未设置时启动 fatal）；
2. 本机持久化密钥文件 `gateway/runtime/.vault_key`（未设 env 时首次启动自动生成随机密钥，权限 0600，**重启不丢凭证**，但仅本机可用）。

运维要点：

- `runtime/` 目录已在 `.gitignore` 中忽略，密钥文件与密文都不会进版本库；请把 `.vault_key` 纳入本机备份。
- 密钥文件损坏（存在但为空）时启动 fatal 并报 `vault key file corrupted`——不会静默重生成新密钥（那会让全部已存凭证无法解密）。从备份恢复，或确认放弃旧凭证后删除该文件重启。
- **密钥轮换/多机迁移**：在新环境设置 `VAULT_MASTER_KEY` 并保留旧 `.vault_key` 文件启动即可，启动期自动用旧 key 解密、新 key 重加密全部条目（日志 `[vault] 密钥轮换：…重加密 N 条凭证`）；新旧 key 都解不开的条目会在启动 WARNING 中列出别名，需用户重新录入。
- 凭证"已配置但解密失败"（主密钥不匹配）时，`GET /api/exchanges` 对应交易所会返回 `credential_error` 字段，与"未配置"明确区分。

### 交易所 API

| 变量 | 说明 |
|------|------|
| `BINANCE_API_KEY` | Binance API Key |
| `BINANCE_API_SECRET` | Binance API Secret |
| `OKX_API_KEY` | OKX API Key |
| `OKX_API_SECRET` | OKX API Secret |

### AI 提供商

| 变量 | 说明 |
|------|------|
| `DEEPSEEK_API_KEY` | DeepSeek API Key |
| `OPENAI_API_KEY` | OpenAI API Key |
| `ANTHROPIC_API_KEY` | Anthropic API Key |

### 通知渠道

| 变量 | 说明 |
|------|------|
| `SMTP_HOST` | SMTP 服务器 |
| `SMTP_PORT` | SMTP 端口 |
| `SMTP_USER` | SMTP 用户名 |
| `SMTP_PASS` | SMTP 密码 |
| `LARK_WEBHOOK` | 飞书 Webhook |
| `DINGTALK_WEBHOOK` | 钉钉 Webhook |
| `TELEGRAM_BOT_TOKEN` | Telegram Bot Token |

### 缓存与依赖

| 变量 | 说明 | 默认值 |
|------|------|--------|
| `CACHE_ENABLED` | 是否启用 Redis 缓存 | `false` |
| `REDIS_URL` | Redis 连接 URL | 空 |
| `SANDBOX_URL` | Python 沙箱地址 | `http://sandbox:9000` |
| `MATCHING_ENDPOINT` | 独立部署的 Rust 撮合内核 gRPC 地址；空串则网关回退本地纯 Go 引擎 | compose 内 `matching:50051` |

---

## 健康检查与监控

### 内置端点

- `GET /api/health` — Gateway 健康检查
- `GET /api/health/components` — 各组件状态（DB、Redis、Sandbox 等）
- `GET /api/integrations/status` — 外部集成预检状态（Twilio/Stripe/IBKR/Turnstile/LLM/USDT 链上核验等；登录可见，密钥不回显）
- `POST /api/integrations/:name/check` — 单项主动探测（仅 admin；只做连通性 + 凭证格式校验，不触发真实短信/扣款/下单）

### Docker 健康检查

所有服务均已配置 Docker Healthcheck：

```bash
# 查看健康状态
docker compose ps

# 手动检查
docker compose exec gateway wget --spider http://localhost:8080/api/health
```

### 日志聚合

生产环境建议将日志输出为 JSON 格式，并通过以下方式收集：

```bash
# 查看最近 100 条 JSON 日志
docker compose logs --tail=100 gateway | jq -r '.msg'
```

---

## 备份与恢复

### 数据卷备份

```bash
# 备份 gateway 数据库
docker compose exec gateway tar czf - /app/data > backup-gateway-$(date +%F).tar.gz

# 备份 Redis (启用 AOF 后可直接复制数据文件)
docker compose exec redis redis-cli BGSAVE
```

### 恢复

```bash
# 停止服务
docker compose down

# 恢复数据
tar xzf backup-gateway-2024-01-01.tar.gz -C /var/lib/docker/volumes/xiaotian_gateway_data/_data/

# 重启
docker compose up -d
```

---

## 故障排查

### 常见问题

**Q: Gateway 启动后立即退出**
```bash
# 检查日志
docker compose logs gateway

# 常见原因：.env 中的必需变量缺失、端口被占用
```

**Q: 前端页面 404**
```bash
# 前端由独立 web（nginx）容器托管，确认其已启动
docker compose logs web

# 重新构建前端镜像
docker compose build --no-cache web
```

**Q: Sandbox 执行超时**
```bash
# 检查资源限制
docker stats xiaotian-sandbox

# 调大内存限制
docker compose -f docker-compose.prod.yml up -d --no-deps sandbox
```

**Q: 交易所 API 连接失败**
```bash
# 检查 API Key 是否正确设置
docker compose exec gateway env | grep BINANCE

# 测试网络连通性
docker compose exec gateway wget -qO- https://api.binance.com/api/v3/ping
```

### 调试模式

```bash
# 临时开启 debug 日志
docker compose exec gateway sh -c "export LOG_LEVEL=DEBUG; ./gateway"

# 进入容器排查
docker compose exec gateway sh
```

---

## 安全建议

1. **不要在 `.env` 中提交真实密钥** — 使用 Docker Secrets 或外部 Vault
2. **限制端口暴露** — 生产环境只暴露 80/443，Gateway 绑定到 `127.0.0.1:8080`
3. **启用 HTTPS** — 通过 Nginx/Caddy 配置 SSL 证书
4. **定期更新基础镜像** — `docker compose pull && docker compose up -d`
5. **非 root 运行** — 容器内已配置 `USER xiaotian` (UID 1000)
6. **实盘总闸只拦入场/加仓** — 平仓、止盈止损、减仓、现货卖出等降风险方向不经过实盘总闸与二次确认，总闸关闭时仍可退出/兑现仓位，防止故障锁死持仓；入场单才受 `LIVE_TRADING_ENABLED` 与解锁状态约束

---

## 升级指南

```bash
# 拉取最新代码
git pull origin main

# 重新构建并滚动更新
docker compose build --no-cache
docker compose up -d

# 验证新版本
curl -s http://localhost:8080/api/health | jq
```

---

*最后更新：2026-05-31*
