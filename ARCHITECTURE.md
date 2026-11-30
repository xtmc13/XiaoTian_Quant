# Architecture

XiaoTianQuant is an AI-powered quantitative trading platform with an event-driven architecture supporting unified backtesting and live trading.

## System Overview

```
┌─────────────────────────────────────────────────────────────────┐
│                         React 19 Frontend                       │
│  ┌─────────┐ ┌──────────┐ ┌────────┐ ┌────────┐ ┌───────────┐  │
│  │Trading │ │ Backtest │ │ AI     │ │ Strategy│ │ Portfolio │  │
│  │  Panel │ │  Engine  │ │Panel  │ │ Manager │ │  Monitor  │  │
│  └─────────┘ └──────────┘ └────────┘ └────────┘ └───────────┘  │
│         │              │             │            │              │
│         └──────────────┴─────────────┴────────────┘              │
│                              │ HTTP / WebSocket                   │
└──────────────────────────────┼───────────────────────────────────┘
                               │
┌──────────────────────────────┼───────────────────────────────────┐
│                    Go Gateway (Core)                              │
│  ┌──────────┐ ┌──────────┐ ┌──────────┐ ┌────────────────────┐  │
│  │  Auth    │ │  Orders  │ │ Strategies│ │  Risk Management   │  │
│  │  (JWT)   │ │  (OMS)   │ │  Engine  │ │  (15 checks)       │  │
│  └──────────┘ └──────────┘ └──────────┘ └────────────────────┘  │
│  ┌──────────┐ ┌──────────┐ ┌──────────┐ ┌────────────────────┐  │
│  │ Backtest │ │  Hyper-  │ │    ML    │ │  Notifications     │  │
│  │  Engine  │ │   opt    │ │  Pipeline │ │  (Email/Telegram)  │  │
│  └──────────┘ └──────────┘ └──────────┘ └────────────────────┘  │
│  ┌──────────┐ ┌──────────┐ ┌──────────┐ ┌────────────────────┐  │
│  │  Exchange│ │  Data    │ │ Community│ │   Agent Gateway    │  │
│  │Adapters  │ │  Manager │ │ /Market  │ │    (MCP)           │  │
│  └──────────┘ └──────────┘ └──────────┘ └────────────────────┘  │
│                              │                                    │
│              ┌───────────────┼───────────────┐                   │
│              │               │               │                   │
│         ┌────▼────┐   ┌─────▼──────┐   ┌────▼─────┐             │
│         │PostgreSQL│   │ Rust matching│  │   Redis   │            │
│         │  (PG)    │   │  (gRPC)      │  │  (cache)  │            │
│         └─────────┘   └───────────────┘  └───────────┘            │
└──────────────────────────────┼───────────────────────────────────┘
                               │
              ┌────────────────┼────────────────┐
              │                │                │
        ┌─────▼─────┐  ┌─────▼─────┐   ┌──────▼──────┐
        │  Binance   │  │   OKX     │   │  Python     │
        │  Bybit     │  │  Gate.io  │   │  Sandbox    │
        │  Coinbase  │  │  MEXC     │   │  (ML/Ind.)  │
        │  Kraken    │  │  Alpaca   │   └─────────────┘
        │  Bitget    │  │  IBKR     │
        └────────────┘  └───────────┘
```

## Layer Architecture

### 1. Frontend Layer (React 19)

Single-page application with 60 routes (68 page components under `web/src/pages/`) covering the entire trading workflow.

- **State**: Zustand for client state, TanStack React Query for server data
- **Charts**: ECharts + Lightweight Charts + KLineCharts Pro
- **Routing**: React Router 7 with lazy loading
- **PWA**: Service worker, manifest, offline support

### 2. Gateway Layer (Go 1.26)

The core business service — handles all API requests, business logic, and orchestration.

#### Module Organization

Each `internal/` package is a bounded context:

| Package | Responsibility |
|---------|---------------|
| `adapter/` | Exchange API abstraction, Rust gRPC matcher client, and explicit pure-Go development fallback |
| `ai/` | Multi-model AI strategy generation and voting |
| `arbitrage/` | Cross-exchange arbitrage detection and execution |
| `backtest/` | Event-driven backtesting engine |
| `cache/` | Redis caching layer |
| `community/` | Indicator marketplace and strategy forum |
| `config/` | Configuration (YAML + env var expansion) |
| `data/` | Historical data download and storage |
| `exchange/` | Exchange registry and WebSocket session management |
| `experiment/` | A/B testing, sensitivity analysis, walk-forward |
| `factor/` | Technical indicator calculations (multi-factor) |
| `handler/` | HTTP request handlers (REST API) |
| `hyperopt/` | CMA-ES parameter optimization |
| `indicator/` | Indicator IDE (parsing, validation, sandbox) |
| `middleware/` | Cross-cutting concerns (auth, CORS, rate limit) |
| `ml/` | Machine learning pipeline (LightGBM/XGBoost) |
| `notify/` | Multi-channel notification routing |
| `onchain/` | On-chain analytics data |
| `order/` | Order Management System (OMS) with advanced orders |
| `paper/` | Paper trading simulation |
| `pairlist/` | Trading pair filtering and whitelisting |
| `portfolio/` | Portfolio management and position sizing |
| `protection/` | Circuit breaker and loss protection |
| `risk/` | 15-dimension risk management engine |
| `service/` | Business service layer |
| `social/` | Social trading and signal copying |
| `store/` | SQLite persistence layer |
| `strategy/` | Strategy runtime engine + 17 built-in strategy types (55 registered factory names incl. aliases) |
| `watchdog/` | Health checks and system monitoring |
| `ws/` | WebSocket hub for real-time broadcasting |

### 3. Matching Engine (standalone Rust gRPC service)

The matching core ships as a standalone `matching-server` process (tonic/prost,
`matching.v1.MatchingEngine`). The Go gateway reaches it over gRPC via
`MATCHING_ENDPOINT`; the remote client lives in
`gateway/internal/adapter/remote_engine.go`. It provides price-time priority
order-book matching for limit/market orders and partial fills. Go retains the
OMS, account and balance ledger, risk controls, persistence, and exchange
adapters. When `MATCHING_ENDPOINT` is unset or the remote service is
unreachable, the gateway falls back to the built-in pure-Go engine
(`gateway/internal/adapter/matching.go`).

The matcher is stateless: it does not persist the order book. The OMS
(`xt_orders`) is the sole order-state authority. On gateway restart the OMS
restores active paper orders into memory, and the matching service rebuilds
the resting limit book from them (`MatchingService.RestoreActiveOrders`);
partially-filled orders are re-added for their remaining quantity, with the
pre-crash filled base tracked so later fills write back cumulatively. Live
exchange orders are not rebuilt locally and are left to reconciliation.

- **OrderBook**: BTreeMap for price-level sorting, HashMap for O(1) ID lookup
- **Matching**: Price-time priority, limit and market orders
- **Transport**: gRPC with a server-streaming `SubscribeFillEvents`; Go passes available balance limits and consumes cumulative fill updates
- **Build**: gateway image is a pure-Go static binary (`CGO_ENABLED=0`); the Rust service is built separately from `engine/` and packaged in its own image (`engine/Dockerfile`)
- **Known gap**: the order book is process-local and active orders are not restored after restart

### 4. Data Layer

- **SQLite** (WAL mode): 66 tables covering users, orders, trades, positions, strategies, backtests, indicators, community, agents
- **Redis** (optional): Caching layer for real-time data
- **File storage**: Historical K-line and tick data

### 5. External Integrations

- **10 exchange adapters**: Binance, OKX, Bybit, Gate.io, MEXC, Kraken, Coinbase, Bitget, Alpaca, IBKR
- **3 AI providers**: OpenAI, DeepSeek, Anthropic
- **4 notification channels**: Email, Feishu, DingTalk, Telegram
- **Python sandbox**: ML inference, CCXT bridge, custom indicators

## Data Flow

### Order Placement

```
Frontend → POST /api/orders → Gateway
  ├─> Validation (handler)
  ├─> Risk checks (risk.Manager)
  ├─> Balance lock (order.OrderManager)
  ├─> Record to SQLite (store)
  ├─> Submit to exchange (adapter) or paper trading
  └─> Notify (notify.Router)
```

### Strategy Execution

```
Clock → Strategy.OnTick/OnBar → Signal emitted
  ├─> Contract hooks (v1.2: CustomStakeAmount / ConfirmTradeEntry / ConfirmTradeExit)
  ├─> Risk check
  ├─> Order placement
  ├─> Local/paper matching (standalone Rust gRPC matcher; pure-Go in-process fallback)
  └─> Fill notification → Portfolio update
```

### Strategy Contract Hooks (v1.2, freqtrade IStrategy parity)

Optional, detected via type assertion on unwrapped strategy instances (existing
strategies unchanged). Live engine and backtest runner share the same semantics
("回测实盘同源"):

| Hook (Go / Python pystrat) | Trigger | Contract |
|---|---|---|
| `AdjustTradePosition` / `adjust_trade_position` | Every bar while a position is open | `>0` add (quote amount), `<0` reduce, `0` hold; adds pass the same risk checks; capped by `max_position_adjustments` (adds only) |
| `CustomStakeAmount` / `custom_stake_amount` | Before entry when qty unspecified | `>0` overrides stake (USDT), `0` keeps default |
| `ConfirmTradeEntry` / `confirm_entry` | Last step before entry order | `false` vetoes the entry |
| `ConfirmTradeExit` / `confirm_exit` | Last step before exit order | `false` vetoes the exit (position kept) |
| `CheckEntryTimeout` / `check_entry_timeout` | Unfilled entry limit order past timeout | `true` cancels (default logic), `false` keeps the order; Go side also has `CheckExitTimeout` |

Python contract (pystrat v1.2) details: `docs/PYTHON_STRATEGY_API.md` §1.6.
Backtest stats expose `total_adjustments` / `avg_adjustments_per_trade` for DCA
intensity. Order-timeout hooks attach to `order.TimeoutTracker`
(`Engine.TimeoutDecider()`); the backtest engine fills immediately, so timeout
hooks are live-only (freqtrade divergence, documented).

### Backtest Flow

```
User request → BacktestRunner
  ├─> Load historical data (SQLite or CSV)
  ├─> Replay events (bar-level or tick-level)
  ├─> Execute strategy logic
  ├─> Match orders (pure-Go engine / simulated)
  ├─> Calculate metrics (Sharpe, Sortino, MaxDD, etc.)
  └─> Return results + equity curve
```

## Deployment

### Development (Docker Compose)

```
web (Vite) → gateway:8080 → matching:50051 (Rust gRPC) → postgres:5432 / redis:6379
```

### Production

```
[Internet] → Nginx (SSL termination) → Gateway (Go) → [PostgreSQL + Redis]
                                         ↘ matching-server (Rust gRPC; pure-Go in-process fallback)
                                         ↘ Python Sandbox (ML)
```

## Technology Stack Summary

| Layer | Technology | Purpose |
|-------|-----------|---------|
| Frontend | React 19, TypeScript 5.7, Vite 6, TailwindCSS | User interface |
| Backend | Go 1.26, Gin, PostgreSQL, Redis | Core business logic |
| Engine | Rust `matching-server` (tonic/gRPC) standalone matcher; pure-Go in-process fallback | Order matching |
| ML | Python 3.12, LightGBM, XGBoost, Ray RLlib | Machine learning |
| Infra | Docker, Nginx, GitHub Actions | Deployment & CI/CD |
