# 小天量化 XiaoTianQuant v3.0

> AI 驱动的多资产量化交易平台 — Go 网关/OMS/账户 + Rust 独立 gRPC 撮合服务 + TypeScript 前端。网关未配置撮合端点或撮合不可达时，回退内置纯 Go 撮合引擎。
>
> **v3.0 新增**: 三机器体系(策略/信号/AI) · ML 预测管线(Go 原生推理 + Python CLI 训练) · 配置API · 纯 Go 本地推理 · 社交交易 · 链上数据 · 高级订单(OCO/冰山/跟踪) · 套利监控 · Hyperopt 参数优化 · Protection 风控 · Pairlist 交易对筛选 · 策略社区 · Admin 面板 · Indicator IDE · Telegram/Discord Bot · 10 交易所适配器 · i18n 多语言 · OAuth 登录 · MFA 两步验证 · Billing 会员(USDT 链上核验 + Stripe) · 凭证加密 · TensorBoard 可视化

## 架构概览

```
┌─────────────────────────────────────────────────────────────┐
│                    Web 前端 (React 19 + TS)                   │
│     TailwindCSS · ECharts · Lightweight Charts · KLineCharts  │
└───────────────────────────┬─────────────────────────────────┘
                            │ HTTP REST + WebSocket
┌───────────────────────────▼─────────────────────────────────┐
│                  Go 网关 (Gin) — 526 API 路由                  │
│  ┌──────────┬──────────┬──────────┬──────────┬──────────┐  │
│  │ 策略引擎  │ AI 服务  │ 回测引擎  │ 风控系统  │ 配置API  │  │
│  ├──────────┼──────────┼──────────┼──────────┼──────────┤  │
│  │ 订单管理  │ 持仓管理  │ 通知服务  │ 监控告警  │ 机器人   │  │
│  └──────────┴──────────┴──────────┴──────────┴──────────┘  │
│          交易所适配器 (Binance 深度 + 9 家基础 REST)         │
│              PostgreSQL · Redis                               │
└───────────────────────────┬─────────────────────────────────┘
                            │ gRPC 调用独立 Rust 撮合服务
┌───────────────────────────▼─────────────────────────────────┐
│              Rust 撮合服务（独立 gRPC 进程）                   │
│         价格-时间优先 · 余额约束 · 限价/市价/部分成交          │
└─────────────────────────────────────────────────────────────┘
```

| 层 | 语言 | 职责 |
|---|------|------|
| **Web 前端** | React 19 + TypeScript + Vite | 仪表盘、K 线图表、AI 策略生成、回测面板、交易下单、资产管理、三机器管理 |
| **Go 网关** | Go 1.26 + Gin 框架 | REST API、OMS/账户、交易所适配、策略编排、回测、风控、持久化、WebSocket 推送与通知；经 gRPC 调用撮合服务 |
| **Rust 撮合** | Rust (独立 gRPC 服务) | 订单簿撮合；Go 负责余额查询与 OMS 成交回写。网关在无远程端点或远程不可用时回退内置纯 Go 引擎 |

**辅助工具 (Python CLI)**：模型训练 (`sandbox/train.py`) 和指标沙箱执行 (`sandbox/main.py`)，非常驻服务，手动触发。

## 技术栈

### 后端 (gateway/)
- **框架**: Gin v1.10 (Go)
- **数据库**: PostgreSQL 18 (pgx/v5 驱动)
- **缓存**: Redis 7 (可选)
- **认证**: JWT (golang-jwt/jwt/v5)
- **WebSocket**: gorilla/websocket
- **配置**: YAML + 环境变量覆盖

### 前端 (web/)
- **框架**: React 19 + TypeScript
- **构建**: Vite 6
- **样式**: TailwindCSS 3.4
- **图表**: ECharts 5 · Lightweight Charts 4 · KLineCharts Pro
- **状态管理**: Zustand 5 · TanStack React Query 5
- **路由**: React Router 7
- **图标**: Lucide React

### 撮合引擎 (engine/)
- **状态**: 独立 gRPC 服务（`matching-server`，tonic/prost）；网关经 `MATCHING_ENDPOINT` 远程接入，未配置时回退内置纯 Go 引擎
- **语言**: Rust (edition 2021)
- **序列化**: Serde + serde_json；gRPC 路径 prost + tonic
- **编译**: rlib 内核库 + `matching-server` 二进制，LTO 优化；网关镜像纯 Go 静态构建（CGO_ENABLED=0）
- **限制**: 订单簿仍为进程内状态，重启恢复尚未实现

## 项目结构

```
xiaotian_quant/
├── gateway/                        # Go 后端网关（纯 API / WebSocket，不再内嵌前端）
│   ├── cmd/server/main.go          # 入口 — 路由注册 + 启动
│   ├── internal/
│   │   ├── adapter/                # 交易所适配器
│   │   │   ├── binance.go          #   币安 (深度实现: REST + WebSocket)
│   │   │   ├── okx.go              #   OKX (基础 REST)
│   │   │   ├── bybit.go            #   Bybit (基础 REST)
│   │   │   ├── coinbase.go         #   Coinbase (基础 REST)
│   │   │   ├── kraken.go           #   Kraken (基础 REST)
│   │   │   ├── gateio.go           #   Gate.io (基础 REST)
│   │   │   ├── mexc.go             #   MEXC (基础 REST)
│   │   │   ├── bitget.go           #   Bitget (基础 REST)
│   │   │   ├── alpaca.go           #   Alpaca (基础 REST)
│   │   │   ├── ibkr.go             #   IBKR (基础 REST)
│   │   │   ├── matching.go         #   纯 Go 本地引擎（无远程端点时回退）
│   │   │   ├── remote_engine.go    #   远程 Rust 撮合服务 gRPC 客户端
│   │   │   └── helpers.go          #   通用辅助函数 (stubError 等)
│   │   ├── bot/                    # Telegram/Discord 通知机器人
│   │   ├── data/                   # 配置文件 (markets.json · indices.json)
│   │   ├── agent/                  # Agent 网关 (MCP 协议)
│   │   ├── ai/                     # AI 策略生成 · 多模型投票
│   │   ├── backtest/               # 事件驱动回测引擎
│   │   ├── cache/                  # Redis 缓存
│   │   ├── clock/                  # 市场时钟
│   │   ├── config/                 # 配置管理 (YAML + ENV)
│   │   ├── event/                  # 事件总线
│   │   ├── exchange/               # 交易所注册中心 · WebSocket 会话
│   │   ├── factor/                 # 多因子 (技术指标)
│   │   ├── handler/                # HTTP 处理器
│   │   │   ├── agent.go            #   Agent 令牌管理
│   │   │   ├── ai.go               #   AI 分析/生成/回测
│   │   │   ├── auth.go             #   认证 (登录/注册/JWT)
│   │   │   ├── dashboard.go        #   仪表盘摘要
│   │   │   ├── billing.go          #   会员计费 (USDT 链上核验 + Stripe)
│   │   │   ├── market.go           #   行情/K线/订单簿
│   │   │   ├── order.go            #   订单管理
│   │   │   ├── portfolio.go        #   持仓/资产
│   │   │   ├── settings.go         #   系统设置
│   │   │   ├── strategy.go         #   策略 CRUD
│   │   │   ├── strategy_ai.go      #   AI 策略生成
│   │   │   ├── config_dynamic.go   #   动态配置端点 (markets · exchanges · indices)
│   │   │   └── ws.go               #   WebSocket 推送
│   │   ├── logging/                # 结构化日志
│   │   ├── metrics/                # 监控指标
│   │   ├── middleware/             # CORS · JWT 鉴权 · 限流
│   │   ├── model/                  # 数据模型
│   │   ├── notify/                 # 多渠道通知 (邮件/飞书/钉钉/Telegram)
│   │   ├── order/                  # 订单管理系统 (OMS)
│   │   ├── paper/                  # 模拟交易
│   │   ├── portfolio/              # 组合管理
│   │   ├── risk/                   # 风控引擎 (15 维度)
│   │   ├── service/                # 业务服务层
│   │   ├── store/                  # PostgreSQL 存储层
│   │   ├── strategy/               # 策略运行时
│   │   │   ├── compiler.go         #   策略编译器
│   │   │   ├── engine.go           #   策略引擎
│   │   │   └── strategies/         #   内置策略
│   │   │       ├── trend_long.go / trend_short.go  # 趋势多/空
│   │   │       ├── breakout.go · grid.go           # 突破 · 网格
│   │   │       ├── martingale.go · wallstreet.go   # 马丁格尔 · 华尔街
│   │   │       ├── classic.go                      # EMA 交叉等经典策略
│   │   │       └── advanced.go                     # ATR 追踪止损 · Dual Thrust · Renko
│   │   └── watchdog/               # 健康检查
│   ├── go.mod
│   └── go.sum
├── web/                            # React 前端源码
│   ├── src/
│   │   ├── pages/
│   │   │   ├── Dashboard.tsx       #   仪表盘 — 总览KPI
│   │   │   ├── Trading.tsx         #   交易页 — K线+订单簿+下单
│   │   │   ├── AI/index.tsx        #   AI 策略生成与对话
│   │   │   ├── Strategy.tsx        #   策略管理
│   │   │   ├── Backtest.tsx        #   回测分析
│   │   │   ├── Portfolio.tsx       #   资产管理
│   │   │   ├── Bots.tsx            #   交易机器人
│   │   │   ├── Settings.tsx        #   系统设置
│   │   │   ├── ExchangeAccount.tsx #   交易所账户
│   │   │   ├── IndicatorCommunity.tsx # 指标社区
│   │   │   ├── IndicatorIDE.tsx    #   指标开发 IDE
│   │   │   └── Login.tsx           #   登录页
│   │   ├── components/             #   通用组件
│   │   ├── hooks/                  #   自定义 Hooks
│   │   └── lib/                    #   工具函数 · API 客户端
│   ├── package.json
│   └── vite.config.js
├── engine/                         # Rust 独立撮合服务 (gRPC)
│   ├── Cargo.toml
│   └── src/
│       ├── lib.rs                  #   内核库入口
│       ├── main.rs                 #   matching-server gRPC 服务入口
│       ├── orderbook.rs            #   订单簿实现
│       ├── matching.rs             #   撮合逻辑
│       └── executor/               #   信号执行 / TP-SL / 持仓记录
├── build.sh                        # 一键构建脚本
├── Dockerfile                      # 多阶段 Docker 构建
├── docker-compose.yml              # Docker Compose 部署
├── .env.example                    # 环境变量模板
├── strategy_configs.json           # 策略配置示例
├── TODO.md                         # 当前任务与状态（权威）
└── 对标QuantDinger补齐清单.md       # 改进计划（A/C 差距项清单）
```

## 快速开始

### 🚀 一键安装（推荐）

像 OpenClaw 一样，一行命令完成安装：

**Linux / macOS:**
```bash
curl -fsSL https://raw.githubusercontent.com/xtmc13/XiaoTian_Quant/main/install.sh | bash
```

**Windows (PowerShell):**
```powershell
irm https://raw.githubusercontent.com/xtmc13/XiaoTian_Quant/main/install.ps1 | iex
```

安装完成后启动：
```bash
# Linux/macOS
cd ~/.xiaotianquant && ./start.sh

# Windows
cd $env:USERPROFILE\.xiaotianquant
.\start-all.bat        # CMD
.\start.ps1            # PowerShell
```

**自定义安装：**
```bash
# 指定安装目录
curl -fsSL .../install.sh | bash -s -- --dir /opt/xiaotianquant

# 强制从源码构建（不下载预编译包）
curl -fsSL .../install.sh | bash -s -- --source

# 指定版本
curl -fsSL .../install.sh | bash -s -- --version v3.0.0
```

### 前置条件

- **Go** 1.25+ (仅源码构建时需要)
- **Node.js** 20+ (仅源码构建时需要)
- **Rust** toolchain (仅构建独立 `matching-server` 撮合进程时需要；Go 网关为纯静态 `CGO_ENABLED=0`，无需 C/C++ 工具链。Docker 已包含所需工具链)
- **Docker** (可选, 容器化部署)

### 方式一：本地构建

```bash
# 构建前端 + Go 网关（Rust 撮合服务见下方步骤 2 单独构建）
bash build.sh

# 后端只提供 API / WebSocket；前端产物在 web/dist，由 nginx 等静态服务器托管
# 运行后端 (需先配置环境变量)
GIN_MODE=release ./dist/gateway
```

默认生产构建流程：
1. `npm ci && npm run build` — 编译 React 前端到 `web/dist/`（独立静态产物，不再嵌入后端）
2. `cargo build --release --bin matching-server` — 编译独立 Rust 撮合服务
3. `CGO_ENABLED=0 go build` — 编译纯 Go 静态网关二进制（纯 API / WS 进程）

前端由静态服务器（nginx）托管 `web/dist`，并把 `/api`、`/ws` 反代到后端网关。网关经 `MATCHING_ENDPOINT` 接入独立撮合服务；未配置或远程不可用时回退内置纯 Go 引擎。

### 方式二：Docker 部署

```bash
# 1. 复制环境变量并填写 API 密钥
cp .env.example .env

# 2. 启动（compose 自动构建前端 web 容器与后端 gateway 容器）
docker compose up -d

# 访问: http://localhost:5173 （前端 nginx 容器，/api、/ws 反代到 gateway:8080）
```

### 方式三：开发模式

```bash
# 终端 1: 启动前端开发服务器
cd web
npm install
npm run dev          # → http://localhost:5173

# 终端 2: 启动 Go 网关
cd gateway
go run ./cmd/server  # → http://localhost:8080
```

## 配置

通过环境变量或 YAML 配置文件 (`gateway/config.yaml`) 配置：

### 交易所

```bash
# 币安
BINANCE_API_KEY=your_api_key
BINANCE_API_SECRET=your_api_secret

# OKX
OKX_API_KEY=your_api_key
OKX_API_SECRET=your_api_secret
```

### AI / LLM

```bash
# DeepSeek (默认)
DEEPSEEK_API_KEY=your_api_key

# OpenAI (可选)
OPENAI_API_KEY=your_api_key

# Anthropic Claude (可选)
ANTHROPIC_API_KEY=your_api_key
```

### 通知渠道

```bash
# 邮件
SMTP_HOST=smtp.gmail.com
SMTP_PORT=587
SMTP_USER=your_email@gmail.com
SMTP_PASS=your_app_password
SMTP_FROM="XiaoTianQuant <noreply@xtquant.com>"
SMTP_TO=admin@example.com

# 飞书/Lark
LARK_WEBHOOK=https://open.feishu.cn/open-apis/bot/v2/hook/xxx
LARK_SIGNING_KEY=your_signing_key

# 钉钉
DINGTALK_WEBHOOK=https://oapi.dingtalk.com/robot/send?access_token=xxx
DINGTALK_SECRET=your_secret

# Telegram
TELEGRAM_BOT_TOKEN=your_bot_token
TELEGRAM_CHAT_ID=your_chat_id
```

### 缓存 (可选)

```bash
CACHE_ENABLED=true
REDIS_URL=redis://localhost:6379
```

完整配置项见 [.env.example](.env.example) 和 [gateway/config.yaml](gateway/config.yaml)。

## 功能特性

### 交易执行
- **交易所支持**:
  - 深度实现: **币安** (REST + WebSocket, 现货/合约/资金/理财)
  - 基础 REST: OKX · Bybit · Coinbase · Kraken · Gate.io · MEXC · Bitget · Alpaca · IBKR
- **统一接口**: REST 下单 + WebSocket 实时数据推送
- **订单类型**: 市价单 · 限价单 · 止损单 · OCO · 冰山订单 · 跟踪止损 · 策略委托（Bracket）
- **高级订单管理**: 条件委托、冰山委托、OCO、Bracket 一体化管理
- **套利监控**: 多交易所价差检测与自动执行
- **模拟交易**: 内置 Paper Trading，零成本测试

### 策略引擎
- **17 种内置策略**: 网格交易 · 突破策略 · EMA 交叉 · MACD · RSI · 布林带 · ATR trailing stop · Dual Thrust · Renko · 市场中性套利 · 做市商 · 马丁格尔 · 华尔街(v1/v2) · 多标的轮动 · 趋势多/空（cmd/server/main.go 注册 55 个工厂名，含前端 bot_type 与 AI 机器人市场别名；另有 ML 策略经 ML 管线单独创建，不走内置工厂）
- **自定义策略**: Go 插件式策略运行时
- **AI 生成**: LLM 辅助策略代码生成与修复
- **策略组合 (Combo)**: 多策略信号聚合，组合管理
- **策略生命周期**: 创建 → 回测 → 模拟 → 实盘 → 监控

### 机器人中心
- **统一管理页**: 现货策略 / 合约策略 / 网格 / 马丁 / 华尔街 / AI 机器人统一卡片管理，详情弹层含运行时面板与资金视图
- **信号机器人**: 接收外部信号(Webhook/API/IDE)，阶梯止盈/止损自动执行
- **AI 机器人市场**: 目录订阅 + 实例生命周期（对标 CryptoRobotics 的机器人商店）
- **社交跟单**: 信号提供商广播，跟随者自动跟单
- **统一执行层**: Go OMS/账户/风控和交易所委托保持业务事实源；本地订单簿撮合由 Rust 引擎承担

### 回测系统
- **事件驱动**: 精准模拟交易所行为
- **费用建模**: 手续费 + 滑点
- **指标输出**: 夏普比率 · 最大回撤 · 胜率 · 盈亏比 · 收益率曲线 · VaR · CVaR

### 风控系统 (15 维度)

| 维度 | 说明 |
|------|------|
| 单笔限额 | 最大订单金额限制 |
| 日限额 | 日累计交易上限 |
| 并发限制 | 最大同时挂单数 |
| 持仓限制 | 最大持仓币种数 |
| 仓位暴露 | 单仓位/净暴露比例 |
| 最大回撤 | 日内最大回撤熔断 |
| 连续亏损 | 连续止损触发暂停 |
| 资金费率 | 合约费率上限 |
| 保证金率 | 维持保证金率 |
| 价格偏离 | 市价偏离熔断 |
| 波动率 | 异常波动限制 |
| 熔断器 | 短时间内大量错误触发熔断 |
| 交易对黑名单 | 黑名单交易对禁止下单 |
| 交易时间窗口 | 限定可交易时段 |
| 价格突变 | 买卖价差异常(插针)熔断 |

### AI 集成
- **多模型支持**: DeepSeek · OpenAI GPT-4o · Anthropic Claude
- **多模型投票**: 多 LLM 共识决策，提高信号质量
- **策略生成**: 自然语言描述 → Python 策略代码
- **策略分析**: 回测结果 AI 诊断与优化建议
- **快速扫描**: 多币种技术面快速筛选
- **Agent 网关**: MCP 协议支持，Cursor/Claude Code 可直接操控

### 前端页面

| 页面 | 功能 |
|------|------|
| **仪表盘** | KPI 卡片 · 收益日历 · 排行榜 · 实时摘要 · 风险卡片 · ML 状态 |
| **交易** | 实时 K 线 · 订单簿深度图 · 下单面板 · 持仓卡片 · 现货/合约切换 |
| **AI** | AI 对话 · 策略生成 · 代码编辑器 · 回测集成 · ML 模型管理 |
| **策略** | 策略 CRUD · 批量启停 · 模板管理 · 运行日志 · 策略组合(Combo) |
| **指标 IDE** | Python 指标在线编写 · 实时验证 · 沙箱执行 · AI 生成 |
| **回测** | 参数配置 · 结果图表 · 交易明细 · 指标分析 · Tick 级回测 |
| **资产** | 持仓列表 · 盈亏明细 · 历史收益 · 多账户聚合 · 收益日历 |
| **机器人** | 机器人中心：现货/合约策略 · 网格 · 马丁 · 华尔街 · AI 机器人统一卡片管理 + AI 机器人市场订阅 |
| **风控中心** | 15 维度风控配置 · 熔断状态 · 交易对保护 |
| **交易对筛选** | 多维度 Pairlist 过滤 · 成交量/波动率排序 |
| **高级订单** | OCO · 冰山 · Bracket · 跟踪止损 一体化管理 |
| **套利监控** | 多交易所价差实时检测 · 历史套利机会 |
| **参数优化** | Hyperopt 多目标优化 · 自定义搜索空间 |
| **社交交易** | 信号提供商 · 跟单配置 · 交易信号广播 |
| **链上数据** | 链上指标 · 大额转账监控 · 交易所资金流 |
| **指标市场** | 社区指标发布 · 购买 · 评分 · 评论 |
| **ML 模型** | 模型训练 · 特征重要性 · 策略部署 |
| **设置** | 交易所配置 · AI 模型 · 通知渠道 · 用户管理 · 系统默认值 |

### 通知渠道
- **邮件** (SMTP)
- **飞书/Lark** (Webhook + 签名)
- **钉钉** (Webhook + 签名)
- **Telegram** (Bot API / long-polling)
- **Discord** (Bot / Webhook)
- **本地日志** (结构化 JSON/Text)

## API 端点 (主要)

### 认证 `/api/auth`
| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/login` | 用户登录 |
| POST | `/register` | 用户注册 |
| GET | `/me` | 当前用户信息 (需 JWT) |

### 行情 `/api`
| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/klines/:symbol` | K 线数据 |
| GET | `/market/klines` | 市场 K 线 |
| GET | `/market/orderbook` | 订单簿深度 |
| GET | `/market/trades` | 最近成交 |
| GET | `/market/snapshot` | 市场快照 |
| GET | `/symbols/search` | 币种搜索 |

### 交易 `/api`
| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/orders` | 挂单列表 |
| POST | `/orders` | 下单 |
| DELETE | `/orders/:id` | 撤单 |
| POST | `/orders/cancel-all` | 全部撤单 |
| GET | `/trades` | 成交历史 |
| GET | `/account/balance` | 账户余额 |
| GET | `/portfolio/summary` | 资产摘要 |
| GET | `/portfolio/positions` | 持仓明细 |

### 策略 `/api/strategies`
| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/configs` | 策略列表 |
| POST | `/configs` | 创建策略 |
| PUT | `/configs/:id` | 更新策略 |
| DELETE | `/configs/:id` | 删除策略 |
| POST | `/configs/:id/start` | 启动策略 |
| POST | `/configs/:id/stop` | 停止策略 |
| POST | `/configs/batch-start` | 批量启动 |
| GET | `/templates` | 策略模板 |

### 回测 `/api`
| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/backtest/run` | 运行回测 |
| POST | `/native/backtest` | 原生回测 |

### AI `/api`
| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/ai/generate` | AI 策略生成 |
| POST | `/ai/backtest` | AI 回测分析 |
| POST | `/ai/chat` | AI 对话 |
| POST | `/ai/analyze` | AI 市场分析 |
| GET | `/ai/quickscan` | 快速扫描 |

### 配置 `/api/config`
| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/markets` | 交易对列表与精度配置 |
| GET | `/exchanges` | 支持的交易所及状态 |
| GET | `/indices` | 热力图标的与全球指数 |
| GET | `/ai-models` | 可用的 AI 模型列表 |
| GET | `/rate` | USD/CNY 汇率 |

### 计费 `/api/billing` (需登录)
| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/plans` | 会员套餐 |
| GET | `/chains` | USDT 充值链与收款地址 |
| POST | `/orders` | 创建订单 |
| GET | `/orders` | 我的订单列表 |
| GET | `/orders/:id` | 订单状态 |
| POST | `/orders/:id/tx` | 提交转账哈希，自动链上核验 |
| POST | `/stripe/checkout` | Stripe 收银台（配置密钥后可用） |

### WebSocket
| 路径 | 说明 |
|------|------|
| `/ws` | 实时行情与订单更新推送 |

## 风控说明

平台内置 15 维度风控引擎，每次下单前逐项检查：

1. 价格偏离校验 (防止插针/异常价格成交)
2. 波动率熔断 (极端行情暂停)
3. 资金费率保护 (合约负费率保护)
4. 保证金率校验 (防止强平)
5. 连续亏损熔断 (追涨杀跌保护)
6. 日内最大回撤熔断
7. 仓位暴露限制
8. 日限额/并发限制
9. 平台熔断器 (短时间大量错误触发全站暂停)

## 安全提示

1. **先用 Testnet 测试** — 币安/OKX 均提供测试网
2. **设置 API IP 白名单** — 交易所后台绑定固定 IP
3. **限制 API 权限** — 关闭提现权限，仅开交易+读取
4. **小资金起步** — 建议先 100-500 USDT 验证策略逻辑
5. **不要共享 .env** — `.env` 和 `gateway.yaml` 已加入 `.gitignore`
6. **定期更新** — 关注依赖安全公告

## 路线图

当前计划与进度见 [TODO.md](TODO.md) 与 [对标QuantDinger补齐清单.md](对标QuantDinger补齐清单.md)（A=QuantDinger 补齐项 / C=改进项，按批次执行）。

进行中的方向：凭证保险库按用户隔离 · DCA/分层马丁机器人 · 因子研究与组合回测 · Grafana 监控看板 · 多交易所 WebSocket 行情。

## License

MIT

---

<p align="center"><sub>XiaoTianQuant v3.0 — AI 驱动的量化交易平台</sub></p>
