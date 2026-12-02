package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/xiaotian-quant/gateway/internal/adapter"
	"github.com/xiaotian-quant/gateway/internal/ai"
	"github.com/xiaotian-quant/gateway/internal/aigate"
	"github.com/xiaotian-quant/gateway/internal/backtest"
	"github.com/xiaotian-quant/gateway/internal/cache"
	"github.com/xiaotian-quant/gateway/internal/config"
	"github.com/xiaotian-quant/gateway/internal/event"
	"github.com/xiaotian-quant/gateway/internal/exchange"
	"github.com/xiaotian-quant/gateway/internal/factor"
	"github.com/xiaotian-quant/gateway/internal/logging"
	"github.com/xiaotian-quant/gateway/internal/marketwatch"
	"github.com/xiaotian-quant/gateway/internal/metrics"
	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/notify"
	"github.com/xiaotian-quant/gateway/internal/order"
	"github.com/xiaotian-quant/gateway/internal/paper"
	"github.com/xiaotian-quant/gateway/internal/portfolio"
	"github.com/xiaotian-quant/gateway/internal/protection"
	"github.com/xiaotian-quant/gateway/internal/risk"
	"github.com/xiaotian-quant/gateway/internal/service"
	"github.com/xiaotian-quant/gateway/internal/store"
	"github.com/xiaotian-quant/gateway/internal/strategy"
	"github.com/xiaotian-quant/gateway/internal/strategy/cra"
	"github.com/xiaotian-quant/gateway/internal/watchdog"
	"github.com/xiaotian-quant/gateway/internal/ws"
)

// Context holds all application services and manages their lifecycle.
type Context struct {
	Config   *config.Config
	EventBus *event.EventBus
	Logger   *logging.Logger

	RiskManager      *risk.Manager
	PortfolioManager *portfolio.Manager
	StrategyEngine   *strategy.Engine
	DCAManager       *order.DCAManager
	FactorPipeline   *factor.Pipeline
	BacktestRunner   *backtest.Runner
	Notifier         *notify.Manager
	Watchdog         *watchdog.Watchdog
	Cache            cache.Cache
	BinanceWS        *exchange.BinanceWSStream
	// MarketWatch 行情新鲜度巡检：WS 断流 → 告警 + REST 补价，避免逐笔
	// 止盈止损静默失效（2026-12-01）。
	MarketWatch     *marketwatch.Monitor
	MatchingService *service.MatchingService
	FundingTracker  *risk.FundingFeeTracker
	// PortfolioGuard 组合级风控守卫（D3）：按账户聚合敞口/保证金/日盈亏，
	// 超阈全局刹车只拦新开仓；nil 视为未接线。
	PortfolioGuard *risk.PortfolioGuard

	// LiveGate 实盘总闸（handler 注入 canPlaceLiveOrder 同口径）：信号单
	// exchange 非 paper 时下单前必过；nil 视为未接线，真实交易所单拒放。
	LiveGate func(exchange string) error

	watchCancel context.CancelFunc

	mu      sync.Mutex
	started bool

	// H2：PortfolioManager 镜像的成交结算幂等键（orderID）。同一订单的
	// FILLED 回报可能经多条路径重复触达（PlaceOrder 即时成交 + reconcile /
	// 成交恢复回写），重复结算会重复释放锁定+实扣（双重扣减换一种形态
	// 复发）。与 paper filledApplied 同款"累计键去重"语义；空 ID（测试
	// 直调）不参与去重。
	mirrorFillMu      sync.Mutex
	mirrorFillApplied map[string]bool
}

var instance *Context
var once sync.Once

// Get returns the global application context.
func Get() *Context {
	once.Do(func() {
		instance = &Context{}
	})
	return instance
}

// applyPersistedRisk 把 store 层持久化的 risk 段（runtime/config.yaml，由
// PUT /api/risk/config 写入）覆盖到启动配置上，确保运行时调整的风控值跨
// 重启保留；store 段缺省的键保留 config/config.yaml 模板默认值。
func applyPersistedRisk(cfg *config.Config) {
	sec := store.LoadRiskSection()
	if len(sec) == 0 {
		return
	}
	b, err := yaml.Marshal(sec)
	if err != nil {
		return
	}
	_ = yaml.Unmarshal(b, &cfg.Risk)
}

// Init initializes all services in the proper order.
func (ctx *Context) Init(cfg *config.Config) error {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()

	if ctx.started {
		return nil
	}

	ctx.Config = cfg

	// 1. Logger
	ctx.Logger = logging.New("gateway")
	switch cfg.Server.LogLevel {
	case "DEBUG":
		ctx.Logger.SetLevel(logging.LevelDebug)
	case "WARN":
		ctx.Logger.SetLevel(logging.LevelWarn)
	case "ERROR":
		ctx.Logger.SetLevel(logging.LevelError)
	}
	ctx.Logger.Info("Initializing XiaoTianQuant Gateway", "version", "3.0")

	// 2. Database
	if err := store.InitDB(); err != nil {
		ctx.Logger.Warn("Database init skipped", "error", err.Error())
	} else {
		if err := store.RunMigrations(); err != nil {
			ctx.Logger.Warn("Migration skipped", "error", err.Error())
		}
		ctx.Logger.Info("Database initialized")
	}
	store.LoadConfig()
	applyPersistedRisk(cfg)
	store.LoadStrategyConfigs()

	// 3. Event Bus (10000 buffer, 4 workers)
	ctx.EventBus = event.NewEventBus(10000, 4)
	ctx.Logger.Info("Event bus started")

	// 4. Cache
	ctx.Cache = cache.GetCache()

	// 5. Risk Manager
	riskCfg := risk.DefaultManagerConfig()
	if cfg.Risk.MaxOrderSize > 0 {
		riskCfg.MaxOrderUSDT = cfg.Risk.MaxOrderSize
	}
	if cfg.Risk.PriceSanityPct > 0 {
		riskCfg.PriceDeviationPct = cfg.Risk.PriceSanityPct
	}
	// position_limit_pct 等风控配置此前从未接线（恒用默认 50%），paper 时期
	// 被 10 万假权益掩盖；权益改真实后暴露为 paper 单全被误杀。2026-09-16。
	// C2.1（2026-09-19）：该值曾被调到 2500% 使仓位风控失效。启动期对遗留的
	// 越界值（>100%）钳制回 100 并告警；运行时修改由 PUT /api/risk/config
	// 的边界校验（1-100）兜底。
	if cfg.Risk.PositionLimit > 0 {
		if cfg.Risk.PositionLimit > 100 {
			ctx.Logger.Warn("risk.position_limit_pct out of range, clamped to 100",
				"configured", cfg.Risk.PositionLimit)
			riskCfg.MaxPositionPct = 100
		} else {
			riskCfg.MaxPositionPct = cfg.Risk.PositionLimit
		}
	}
	if cfg.Risk.NetExposureLimit > 0 {
		riskCfg.MaxExposurePct = cfg.Risk.NetExposureLimit
	}
	if cfg.Risk.MaxDrawdown > 0 {
		riskCfg.MaxDrawdownPct = cfg.Risk.MaxDrawdown
	}
	// 组合止损风险上限：按「所有持仓同时打到止损」汇总，超过权益 X% 拒绝新开仓。
	// 默认关闭（0），因为单笔仓位风险要先用 R 计价压到同一量级再开，否则会
	// 把正常开仓全部拦掉。开启：PORTFOLIO_STOP_RISK_PCT=1。
	if v := os.Getenv("MAX_DAILY_LOSS_PCT"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 100 {
			riskCfg.MaxDailyLossPct = f
			ctx.Logger.Info("daily loss lock limit configured", "pct", f)
		}
	}
	if v := os.Getenv("PORTFOLIO_STOP_RISK_PCT"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 100 {
			riskCfg.PortfolioStopRiskPct = f
			ctx.Logger.Info("portfolio stop risk cap configured", "pct", f)
		}
	}
	ctx.RiskManager = risk.NewManager(riskCfg)
	ctx.PortfolioGuard = risk.NewPortfolioGuard(risk.DefaultGuardConfig())
	// 发布为全局单例：HTTP 风控接口（/api/risk/config）与执行链路
	// 必须读写到同一个实例，否则重启后配置值丢失（此前恒回默认 50%）。
	risk.SetManager(ctx.RiskManager)
	// 盈利保护开关：config.yaml risk.profit_protection_enabled 初始化，运行时由
	// PUT /api/risk/config 通过 risk.SetProfitProtectionEnabled 调整。
	risk.SetProfitProtectionEnabled(cfg.Risk.ProfitProtectionEnabled)
	// 自定义指标开仓失败放行开关：缺省（未配置）为放行。
	if cfg.Risk.IndicatorFailOpen != nil {
		risk.SetIndicatorFailOpen(*cfg.Risk.IndicatorFailOpen)
	}
	// 在线单量限制（CRA 合约跨实例总量闸）：config.yaml risk.online_order_limit
	// 初始化，运行时由 PUT /api/risk/config 通过 risk.SetOnlineOrderLimit 调整；
	// 未配置（0）时读取侧回退 risk.DefaultOnlineOrderLimit（10）。
	if cfg.Risk.OnlineOrderLimit > 0 {
		risk.SetOnlineOrderLimit(cfg.Risk.OnlineOrderLimit)
	}
	ctx.Logger.Info("Risk manager initialized", "profit_protection", cfg.Risk.ProfitProtectionEnabled)

	// 6. Portfolio Manager
	ctx.PortfolioManager = portfolio.GetManager()
	ctx.Logger.Info("Portfolio manager initialized")

	// 6a. Sync portfolio from Binance (async, non-blocking)
	go func() {
		time.Sleep(2 * time.Second) // Wait for other components to settle
		ctx.PortfolioManager.SyncAllExchanges()
	}()

	// 7. Strategy Engine
	ctx.StrategyEngine = strategy.GetEngine(ctx.EventBus)
	ctx.Logger.Info("Strategy engine initialized")

	// 7a. DCA Manager — integrated with strategy engine and order pipeline
	ctx.DCAManager = order.NewDCAManager()
	ctx.StrategyEngine.SetDCAManager(ctx.DCAManager)
	ctx.Logger.Info("DCA manager initialized")

	// 8. Factor Pipeline
	ctx.FactorPipeline = factor.NewPipeline(
		factor.NewPriceFactor(),
		factor.NewVolumeFactor(),
		factor.NewRSIFactor(14),
		factor.NewMACDFactor(12, 26, 9),
		factor.NewMomentumFactor(20),
		factor.NewVolatilityFactor(20),
	)

	// 9. Backtest Runner
	ctx.BacktestRunner = backtest.NewRunner(backtest.DefaultRunnerConfig())
	ctx.Logger.Info("Backtest runner initialized")

	// 10. Notifier
	ctx.Notifier = notify.GetManager()
	ctx.Logger.Info("Notifier initialized")

	// 11. AI Providers — register from config
	for _, p := range cfg.AI.Providers {
		if p.Enabled {
			ai.RegisterProvider(ai.Provider{
				Name:    p.Name,
				BaseURL: p.BaseURL,
				APIKey:  p.APIKey,
				Model:   p.Model,
			})
		}
	}
	ctx.Logger.Info("AI providers registered")

	// 12. Watchdog
	ctx.Watchdog = watchdog.New(3)
	ctx.Watchdog.Register("event_bus")
	ctx.Watchdog.Register("risk_manager")
	ctx.Watchdog.Register("portfolio")
	ctx.Logger.Info("Watchdog initialized")

	// 13. Binance WebSocket — real-time market data for strategies
	ctx.BinanceWS = exchange.NewBinanceWSStream(
		[]string{"btcusdt", "ethusdt", "solusdt", "bnbusdt", "dogeusdt"},
		ctx.EventBus,
	)
	// Feed real Binance prices to frontend WebSocket (avoids import cycle)
	ctx.BinanceWS.SetOnRealPrice(exchange.FrontendPriceFeed)
	if err := ctx.BinanceWS.Start(); err != nil {
		ctx.Logger.Warn("Binance WS start failed: " + err.Error())
	} else {
		ctx.Logger.Info("Binance WebSocket stream started")
	}

	// 13a. 行情新鲜度巡检（last_tick_ts 心跳 + 断线降级）
	//   3s 无 tick  → stale：告警 + 关掉判定输入前先切 REST 补价
	//  30s 无 tick  → dead ：告警升级（WARN→ERROR）
	// 补价走币安公开 REST（合约优先、现货兜底），合成 tick 回灌行情管道，
	// 使 CRA 的逐笔止盈止损在 WS 挂掉时仍按真实价格工作。
	ctx.MarketWatch = marketwatch.New(3*time.Second, 30*time.Second)
	displaySyms := []string{"btcusdt", "ethusdt", "solusdt", "bnbusdt", "dogeusdt"}
	// 有策略持仓的 symbol 用严格阈值（3s/30s），纯前端展示用宽松阈值（15s/90s），
	// 否则现货稀疏 symbol 会反复 stale→fresh 刷告警。
	strategySyms := map[string]bool{}
	for _, cfg := range store.GetStrategyConfigs() {
		if sym, _ := cfg["symbol"].(string); sym != "" {
			strategySyms[strings.ToUpper(strings.TrimSpace(sym))] = true
		}
	}
	var quietSyms []string
	for _, sym := range displaySyms {
		if strategySyms[strings.ToUpper(sym)] {
			continue
		}
		quietSyms = append(quietSyms, sym)
	}
	ctx.MarketWatch.Watch(displaySyms...)
	if len(quietSyms) > 0 {
		ctx.MarketWatch.WatchQuiet(quietSyms...)
	}
	// 第二路心跳：Rust feed 的 last_tick_ts（2s 刷新一次本地缓存，回调无阻塞）。
	// Rust 没有独立 WS 时这里静默不生效，巡检退回单路 Go WS。
	if strings.EqualFold(strings.TrimSpace(os.Getenv("EXIT_ENGINE_ENABLED")), "true") {
		ep := strings.TrimSpace(os.Getenv("MATCHING_ENDPOINT"))
		if ep == "" {
			ep = "matching:50051"
		}
		if cli, err := adapter.SharedExitEngine(ep); err == nil && cli != nil {
			if src := adapter.AsStreamSource(cli); src != nil {
				ctx.MarketWatch.SetAltFreshness(marketwatch.NewRustFreshness(src))
				ctx.Logger.Info("market freshness: cross-checking Rust feed heartbeat (" + ep + ")")
			}
		}
	}
	ctx.MarketWatch.SetPublish(ctx.BinanceWS.InjectTick)
	ctx.MarketWatch.SetFallback(marketwatch.DefaultBinancePriceFetcher(nil))
	ctx.MarketWatch.SetAlert(func(level, title, body string) {
		ctx.Notifier.Send(notify.Message{Title: title, Content: body, Level: level})
	})
	ctx.BinanceWS.SetFreshnessRecorder(ctx.MarketWatch.MarkTick)
	watchCtx, watchCancel := context.WithCancel(context.Background())
	ctx.watchCancel = watchCancel
	go ctx.MarketWatch.Run(watchCtx)
	ctx.Logger.Info("market freshness watch started (fresh=3s, dead=30s)")

	// 13b. 策略行情输入源切换：RUST_FEED=true 时 Rust 收行情、Go 只消费。
	// 关掉本地 WS 的 tick 发布（保留 K 线/前端报价/兜底），避免同一笔成交计两次。
	if strings.EqualFold(strings.TrimSpace(os.Getenv("RUST_FEED")), "true") {
		upper := make([]string, 0, len(displaySyms))
		for _, s := range displaySyms {
			upper = append(upper, strings.ToUpper(s))
		}
		ctx.BinanceWS.SetTickPublishEnabled(false)
		startRustFeed(ctx, upper)
		ctx.Logger.Info("RUST_FEED=true: strategy ticks sourced from Rust feed, local WS publish disabled")
	}

	// 14. Subscribe to risk alerts → notifier
	ctx.EventBus.Subscribe("risk_notify", event.PrioNormal, func(evt event.Event) {
		if alert, ok := evt.Data.(string); ok {
			ctx.Notifier.Send(notify.Message{
				Title:   "Risk Alert",
				Content: alert,
				Level:   "WARN",
				Tags:    map[string]string{"symbol": evt.Symbol},
			})
		}
	}, event.TypeRiskAlert)

	// 15. Wire OrderManager pipeline — risk → balance lock → exchange submit → portfolio update
	ctx.wireOrderManager()

	// 15a. Start Conditional Order Engine (TP/SL/Stop-Limit monitoring)
	ctx.wireConditionalEngine()

	// 15b. Start Advanced Order Engine (Iceberg/TWAP/VWAP)
	ctx.wireAdvancedOrderEngine()

	// 15c. 交易所侧兜底止损：真实持仓自动挂 closePosition STOP_MARKET，
	// 网关挂掉/行情断/风控误拦平仓单时仍有交易所这一道闸。
	ctx.startProtectiveStopWorker()

	// 15c-2. R 计价注入账户权益来源（取不到权益时 R 计价自动跳过）。
	if ctx.PortfolioManager != nil {
		cra.EquityProvider = func() float64 { return ctx.PortfolioManager.TotalEquity() }
	}

	// 15d. UTC 日亏锁存喂价：30s 采样账户累计已实现盈亏，触达 2% 后停开新仓。
	if ctx.PortfolioManager != nil {
		risk.GetManager().StartDailyLossFeeder(
			func() float64 { return ctx.PortfolioManager.TotalPnL() },
			func() float64 { return ctx.PortfolioManager.TotalEquity() },
			30*time.Second,
		)
	}

	// 16. Wire StrategyEngine — signal → order placement + protection + broadcast
	ctx.wireStrategyEngine()

	// 17. Matching Service (internal order book simulation)
	ctx.MatchingService = service.GetMatchingService()
	ctx.Logger.Info("Matching service initialized")

	// 18. Funding Fee Tracker — connects to position lifecycle
	ctx.FundingTracker = risk.NewFundingFeeTracker()
	ctx.PortfolioManager.OnPositionUpdate = func(pos model.PositionData) {
		if pos.Quantity > 0 {
			ctx.FundingTracker.TrackPosition(pos.Symbol, pos.Side, pos.Quantity, pos.AvgEntryPrice)
		} else {
			ctx.FundingTracker.UntrackPosition(pos.Symbol)
		}
	}
	// Background funding settlement (every 8 hours)
	go ctx.runFundingSettlement()
	ctx.Logger.Info("Funding fee tracker initialized")

	// 19. Metrics — register core gauges and start background updater
	ctx.initMetrics()

	ctx.started = true
	ctx.Logger.Info("All components initialized successfully")
	return nil
}

// Shutdown gracefully stops all services.
func (ctx *Context) Shutdown() {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	if !ctx.started {
		return
	}
	ctx.started = false

	ctx.Logger.Info("Shutting down...")

	// Stop market freshness watch
	if ctx.watchCancel != nil {
		ctx.watchCancel()
	}

	// Stop accepting new data first
	if ctx.BinanceWS != nil {
		ctx.BinanceWS.Stop()
		ctx.Logger.Info("BinanceWS stopped")
	}

	// Stop strategy engine (stops all running strategies)
	if ctx.StrategyEngine != nil {
		ctx.StrategyEngine.StopAll()
		ctx.Logger.Info("StrategyEngine stopped")
	}

	// Stop watchdog
	if ctx.Watchdog != nil {
		ctx.Watchdog.Shutdown()
		ctx.Logger.Info("Watchdog stopped")
	}

	// Close database last
	store.CloseDB()
	ctx.Logger.Info("Database closed")

	ctx.Logger.Info("Shutdown complete")
}

// wireOrderManager connects the order lifecycle hooks to real services.
func (ctx *Context) wireOrderManager() {
	om := order.GetOrderManager()
	if om == nil {
		ctx.Logger.Warn("OrderManager not available, skipping wiring")
		return
	}

	// ── Risk Check ──
	om.RiskCheck = func(req *order.Request) error {
		// 平仓/减仓只降风险：熔断打开、敞口超限一律不得拦平仓单（2026-12-01
		// 实盘事故：15m 策略敞口 687.8% 触发 100% 上限 + 熔断，止损与反向止盈
		// 的卖单被自家风控连拒，策略账本复位为空仓而交易所仍持 0.13 SOL，
		// 仓位裸奔无人接管）。入场单仍走全量风控，风险只加不减才拦。
		if req.ClosePosition || req.ReduceOnly {
			return nil
		}
		riskCtx, priceSynthetic := ctx.buildRiskContext(req)
		// P0-1 合成价保护：行情不可用时实盘单直接拒绝（paper 单维持现状）。
		if err := rejectIfSyntheticPrice(priceSynthetic, req.Exchange); err != nil {
			ctx.Logger.Warn("实盘单拦截（合成价保护）", "symbol", req.Symbol, "exchange", req.Exchange)
			return err
		}
		// D3 组合级风控：聚合全账户敞口/保证金/日盈亏，超阈全局刹车（只拦新开仓）。
		if ctx.PortfolioGuard != nil {
			snap := ctx.buildPortfolioSnapshot(req)
			isClose := req.ClosePosition || req.ReduceOnly
			if err := ctx.PortfolioGuard.Check(snap, risk.OrderIntent{
				Symbol:     req.Symbol,
				Side:       req.Side,
				IsClose:    isClose,
				OrderValue: req.Price * req.Quantity,
			}); err != nil {
				ctx.Logger.Warn("组合风控拦截", "symbol", req.Symbol, "exchange", req.Exchange, "reason", err.Error())
				return err
			}
		}
		return ctx.RiskManager.Check(riskCtx)
	}

	// ── AI 决策门（对标 QuantDinger JEV 决策门）──
	// 入场单在风控 15 维检查之后、实际下单之前强制 AI 审批；出场/止损单
	// 门内直接放行（AI 不能拦出场）；provider 故障 fail-open 并落 degrade
	// 事件；默认关闭（AI_GATE_ENABLED 或 PUT /api/ai/gate/config 开启）。
	// 闭包在调用时取 Global()，测试可整体替换全局门。
	om.AIGateCheck = func(req *order.Request) (string, error) {
		return aigate.Global().CheckOrder(req)
	}
	om.AIGateOutcome = func(decisionID, orderID string, executed bool) {
		aigate.Global().RecordOutcome(decisionID, orderID, executed)
	}

	// ── Balance Lock (paper trading default account) ──
	om.LockBalance = func(req *order.Request) error {
		// paper 单锁 paper 交易所账户（paper/paper.go）——唯一持久化、重启
		// 经 RestoreAccount 完整恢复（含历史 base 资产/持仓）的真实账本。
		// 此前锁下方 PortfolioManager 内存镜像：该镜像每次重启只按初始余额
		// 重建 USDT（portfolio.NewManager），base 资产归零——重启恢复持仓的
		// 平仓单全被"insufficient <base> balance: 0.00"误拒，策略卡死在
		// "有仓位但平不掉"（2026-10-08 生产实锤：SOL 12.52/BTC 0.001198）。
		if isPaperExchangeName(req.Exchange) {
			price := req.Price
			if req.OrderType == model.TypeMarket || price <= 0 {
				// paper 允许合成价兜底（与 simulatePaperFill 同一价格源）。
				price, _ = getLastPriceSource(req.Symbol)
			}
			return paper.GetPaperExchange().LockOrderFunds(req.Symbol, req.Side, req.MarketType, price, req.Quantity)
		}

		acct := ctx.PortfolioManager.GetAccount("default")
		if acct == nil {
			return fmt.Errorf("default account not found")
		}

		// ── CONTRACT (SWAP) ──
		if req.MarketType == model.MarketSwap {
			price := req.Price
			if req.OrderType == model.TypeMarket || price <= 0 {
				var synthetic bool
				price, synthetic = getLastPriceSource(req.Symbol)
				// P0-1 合成价保护：不能用假价格给实盘单锁保证金。
				if err := rejectIfSyntheticPrice(synthetic, req.Exchange); err != nil {
					return err
				}
			}
			notional := price * req.Quantity
			leverage := req.Leverage
			if leverage <= 0 {
				leverage = 1
			}
			margin := notional / leverage

			qb := acct.Balances["USDT"]
			if qb == nil {
				if acct.Exchange != "paper" {
					return fmt.Errorf("insufficient USDT margin")
				}
				// paper 账户兜底建余额条目，避免 nil deref（真实崩溃案例）
				qb = &model.Balance{Currency: "USDT"}
				acct.Balances["USDT"] = qb
			}
			if qb.Free < margin {
				return fmt.Errorf("insufficient margin: %.4f < %.4f USDT", qb.Free, margin)
			}
			qb.Free -= margin
			qb.Used += margin
			return nil
		}

		// ── SPOT ──
		base, quote := parseSymbolPair(req.Symbol)
		cost := req.Price * req.Quantity
		if req.OrderType == model.TypeMarket {
			var synthetic bool
			var p float64
			p, synthetic = getLastPriceSource(req.Symbol)
			if err := rejectIfSyntheticPrice(synthetic, req.Exchange); err != nil {
				return err
			}
			cost = p * req.Quantity
		}

		if req.Side == model.SideBuy {
			qb := acct.Balances[quote]
			if qb == nil {
				if acct.Exchange != "paper" {
					return fmt.Errorf("insufficient %s balance", quote)
				}
				qb = &model.Balance{Currency: quote}
				acct.Balances[quote] = qb
			}
			if qb.Free < cost {
				return fmt.Errorf("insufficient %s balance: %.2f < %.2f", quote, qb.Free, cost)
			}
			qb.Free -= cost
			qb.Used += cost
		} else {
			bb := acct.Balances[base]
			if bb == nil {
				if acct.Exchange != "paper" {
					return fmt.Errorf("insufficient %s balance", base)
				}
				bb = &model.Balance{Currency: base}
				acct.Balances[base] = bb
			}
			if bb.Free < req.Quantity {
				return fmt.Errorf("insufficient %s balance: %.2f < %.2f", base, bb.Free, req.Quantity)
			}
			bb.Free -= req.Quantity
			bb.Used += req.Quantity
		}
		return nil
	}

	// ── Balance Unlock ──
	om.UnlockBalance = func(ord *model.OrderData) {
		// paper 单：与 LockBalance 同一账本（paper 交易所账户）对称释放。
		if isPaperExchangeName(ord.Exchange) {
			price := ord.Price
			if ord.OrderType == model.TypeMarket || price <= 0 {
				price = getLastPrice(ord.Symbol)
			}
			paper.GetPaperExchange().UnlockOrderFunds(ord.Symbol, ord.Side, price, ord.Quantity)
			return
		}

		acct := ctx.PortfolioManager.GetAccount("default")
		if acct == nil {
			return
		}

		// ── CONTRACT (SWAP) ──
		if ord.MarketType == model.MarketSwap {
			price := ord.Price
			if ord.OrderType == model.TypeMarket || price <= 0 {
				price = getLastPrice(ord.Symbol)
			}
			notional := price * ord.Quantity
			leverage := ord.Leverage
			if leverage <= 0 {
				leverage = 1
			}
			margin := notional / leverage

			quote := "USDT"
			qb := acct.Balances[quote]
			if qb != nil {
				qb.Free += margin
				qb.Used -= margin
				if qb.Used < 0 {
					qb.Used = 0
				}
			}
			return
		}

		// ── SPOT ──
		base, quote := parseSymbolPair(ord.Symbol)
		cost := ord.Price * ord.Quantity
		if ord.OrderType == model.TypeMarket {
			cost = getLastPrice(ord.Symbol) * ord.Quantity
		}

		if ord.Side == model.SideBuy {
			qb := acct.Balances[quote]
			if qb != nil {
				qb.Free += cost
				qb.Used -= cost
				if qb.Used < 0 {
					qb.Used = 0
				}
			}
		} else {
			bb := acct.Balances[base]
			if bb != nil {
				bb.Free += ord.Quantity
				bb.Used -= ord.Quantity
				if bb.Used < 0 {
					bb.Used = 0
				}
			}
		}
	}

	// ── Submit to Exchange (real or paper) ──
	om.SubmitToExchange = func(ord *model.OrderData) (map[string]any, error) {
		if ord.Exchange != "paper" {
			var result map[string]any
			var err error
			// Same order id → same venue-side id, so a retry after a timeout
			// cannot create a second position.
			clientOID := adapter.ExchangeClientOID(ord.ID)

			switch ord.Exchange {
			case "binance":
				apiKey, secret, _ := adapter.GetCredential("binance")
				if apiKey != "" && secret != "" {
					binance := adapter.NewBinanceAdapter(apiKey, secret, false)
					if ord.MarketType == model.MarketSwap {
						// 开仓单先把交易所侧的杠杆/保证金模式对齐策略配置；平仓/减仓单
						// 沿用持仓既有设置（币安在有持仓时不允许改保证金模式）。
						if !ord.ClosePosition {
							lev := int(ord.Leverage)
							if lev < 1 {
								lev = 1
							}
							// 目标杠杆不被交易所接受时逐档降档（-4028），
							// 保证这一单能发出去，并把实际生效值写回订单。
							applied, lerr := applyLeverageWithFallback(binance, ord.Symbol, lev)
							if lerr != nil {
								return nil, fmt.Errorf("设置合约杠杆失败 %s@%dx: %w", ord.Symbol, lev, lerr)
							}
							ord.Leverage = float64(applied)
							mm := "CROSSED"
							if ord.MarginMode == model.MarginIsolated {
								mm = "ISOLATED"
							}
							// -4046（已是该保证金模式）是幂等成功，不是失败。
							if err := binance.SetMarginMode(ord.Symbol, mm); err != nil && !isMarginModeNoop(err) {
								return nil, fmt.Errorf("设置保证金模式失败 %s@%s: %w", ord.Symbol, mm, err)
							}
						}
						result, err = binance.PlaceFuturesOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, ord.Leverage, string(ord.PositionSide), clientOID)
					} else {
						result, err = binance.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, clientOID)
					}
				}
			case "okx":
				apiKey, secret, passphrase := adapter.GetCredential("okx")
				if apiKey != "" && secret != "" {
					okx := adapter.NewOKXAdapter(apiKey, secret, passphrase, false)
					if ord.MarketType == model.MarketSwap {
						result, err = okx.PlaceFuturesOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, ord.Leverage, string(ord.PositionSide), clientOID)
					} else {
						result, err = okx.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, clientOID)
					}
				}
			case "bybit":
				apiKey, secret, _ := adapter.GetCredential("bybit")
				if apiKey != "" && secret != "" {
					bybit := adapter.NewBybitAdapter(apiKey, secret, false)
					if ord.MarketType == model.MarketSwap {
						result, err = bybit.PlaceFuturesOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, ord.Leverage, string(ord.PositionSide), clientOID)
					} else {
						result, err = bybit.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, clientOID)
					}
				}
			case "gate", "gateio":
				apiKey, secret, _ := adapter.GetCredential("gate")
				if apiKey != "" && secret != "" {
					gateio := adapter.NewGateIOAdapter(apiKey, secret)
					result, err = gateio.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity)
				}
			case "mexc":
				apiKey, secret, _ := adapter.GetCredential("mexc")
				if apiKey != "" && secret != "" {
					mexc := adapter.NewMEXCAdapter(apiKey, secret)
					result, err = mexc.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, clientOID)
				}
			case "bitget":
				apiKey, secret, passphrase := adapter.GetCredential("bitget")
				if apiKey != "" && secret != "" {
					bitget := adapter.NewBitgetAdapter(apiKey, secret, passphrase)
					result, err = bitget.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity, clientOID)
				}
			case "coinbase":
				apiKey, secret, _ := adapter.GetCredential("coinbase")
				if apiKey != "" && secret != "" {
					coinbase := adapter.NewCoinbaseAdapter(apiKey, secret)
					result, err = coinbase.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity)
				}
			case "kraken":
				apiKey, secret, _ := adapter.GetCredential("kraken")
				if apiKey != "" && secret != "" {
					kraken := adapter.NewKrakenAdapter(apiKey, secret)
					result, err = kraken.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity)
				}
			case "alpaca":
				apiKey, secret, _ := adapter.GetCredential("alpaca")
				if apiKey != "" && secret != "" {
					alpaca := adapter.NewAlpacaAdapter(apiKey, secret, false)
					result, err = alpaca.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity)
				}
			case "ibkr":
				if adapter.IBKRConfigured() {
					ibkr := adapter.NewIBKRAdapter(adapter.LoadIBKRConfig())
					result, err = ibkr.PlaceOrder(ord.Symbol, string(ord.Side), string(ord.OrderType), ord.Price, ord.Quantity)
				}
			}

			// 下单结果不确定（超时/连接中断/5xx/429）时，先按恒定 clientOID 反查交易所：
			// 订单若已挂上则回填单号/状态，按成功提交处理；查不到再走既有失败路径。
			if err != nil && adapter.IsUncertainSubmitError(err) {
				if recovered, ok := ctx.recoverLiveOrderByClientOID(ord, clientOID); ok {
					return recovered, nil
				}
			}
			return finalizeLiveSubmitResult(ctx.Logger, ord, result, err)
		}

		// Paper trading: simulate immediate fill
		return ctx.simulatePaperFill(ord)
	}

	// ── Cancel on Exchange ──
	om.CancelOnExchange = func(ord *model.OrderData) error {
		if ord.Exchange == "paper" {
			// For paper limit orders routed through the matching engine, cancel there too.
			if ord.OrderType == model.TypeLimit {
				return ctx.MatchingService.CancelOrder(ord.Symbol, ord.ID)
			}
			return nil
		}
		var err error
		switch ord.Exchange {
		case "binance":
			apiKey, secret, _ := adapter.GetCredential("binance")
			if apiKey != "" && secret != "" {
				binance := adapter.NewBinanceAdapter(apiKey, secret, false)
				_, err = binance.CancelOrder(ord.Symbol, ord.ID)
			}
		case "okx":
			apiKey, secret, passphrase := adapter.GetCredential("okx")
			if apiKey != "" && secret != "" {
				okx := adapter.NewOKXAdapter(apiKey, secret, passphrase, false)
				_, err = okx.CancelOrder(ord.Symbol, ord.ID)
			}
		case "bybit":
			apiKey, secret, _ := adapter.GetCredential("bybit")
			if apiKey != "" && secret != "" {
				bybit := adapter.NewBybitAdapter(apiKey, secret, false)
				_, err = bybit.CancelOrder(ord.Symbol, ord.ID)
			}
		case "gate", "gateio":
			apiKey, secret, _ := adapter.GetCredential("gate")
			if apiKey != "" && secret != "" {
				gateio := adapter.NewGateIOAdapter(apiKey, secret)
				_, err = gateio.CancelOrder(ord.Symbol, ord.ID)
			}
		case "mexc":
			apiKey, secret, _ := adapter.GetCredential("mexc")
			if apiKey != "" && secret != "" {
				mexc := adapter.NewMEXCAdapter(apiKey, secret)
				_, err = mexc.CancelOrder(ord.Symbol, ord.ID)
			}
		case "bitget":
			apiKey, secret, passphrase := adapter.GetCredential("bitget")
			if apiKey != "" && secret != "" {
				bitget := adapter.NewBitgetAdapter(apiKey, secret, passphrase)
				_, err = bitget.CancelOrder(ord.Symbol, ord.ID)
			}
		case "coinbase":
			apiKey, secret, _ := adapter.GetCredential("coinbase")
			if apiKey != "" && secret != "" {
				coinbase := adapter.NewCoinbaseAdapter(apiKey, secret)
				_, err = coinbase.CancelOrder(ord.Symbol, ord.ID)
			}
		case "kraken":
			apiKey, secret, _ := adapter.GetCredential("kraken")
			if apiKey != "" && secret != "" {
				kraken := adapter.NewKrakenAdapter(apiKey, secret)
				_, err = kraken.CancelOrder(ord.Symbol, ord.ID)
			}
		case "alpaca":
			apiKey, secret, _ := adapter.GetCredential("alpaca")
			if apiKey != "" && secret != "" {
				alpaca := adapter.NewAlpacaAdapter(apiKey, secret, false)
				_, err = alpaca.CancelOrder(ord.Symbol, ord.ID)
			}
		case "ibkr":
			if adapter.IBKRConfigured() {
				ibkr := adapter.NewIBKRAdapter(adapter.LoadIBKRConfig())
				_, err = ibkr.CancelOrder(ord.Symbol, ord.ID)
			}
		}
		if err != nil {
			ctx.Logger.Warn("Exchange cancel failed", "exchange", ord.Exchange, "order_id", ord.ID, "error", err.Error())
		}
		return err
	}

	// ── On Order Update ──
	om.OnOrderUpdate = func(ord *model.OrderData) {
		if ord.Filled > 0 && ord.AvgFillPrice > 0 && ord.Exchange == "paper" {
			// paper 账户入账（持仓+资金）：策略/手动 paper 单不经 PlaceOrder
			// 撮合（simulatePaperFill/撮合引擎两条路径），从这里统一入账，
			// 账户/快照/资产页才反映真实成交（2026-10-03）。累计回报取增量，幂等。
			paper.GetPaperExchange().ApplySimulatedFill(ord.ID, model.TradeData{
				Symbol:    ord.Symbol,
				ID:        ord.ID,
				Price:     ord.AvgFillPrice,
				Quantity:  ord.Filled,
				Side:      strings.ToUpper(string(ord.Side)),
				Timestamp: ord.UpdatedAt,
			})
			recordPaperTrade(ord)
			syncPaperPositions(ord)
			recordPaperLedger(ord)
		}
		if ord.Status == model.StatusFilled {
			ctx.updatePortfolioFromFill(ord)
			// Record DCA entry if applicable
			if ctx.DCAManager != nil && ord.Side == model.SideBuy {
				ctx.DCAManager.RecordEntry(ord.Symbol, ord.AvgFillPrice, 0)
			}
		}
		// Publish to event bus for strategies
		ctx.EventBus.Publish(event.Event{
			Type:     event.TypeOrderUpdate,
			Symbol:   ord.Symbol,
			Data:     *ord,
			Priority: event.PrioNormal,
		})
	}

	ctx.Logger.Info("OrderManager pipeline wired")
}

// wireConditionalEngine connects the conditional order engine to price feeds and order execution.
func (ctx *Context) wireConditionalEngine() {
	ce := order.GetConditionalEngine()

	// Price feed: Binance WS → conditional engine
	ctx.BinanceWS.SetOnPrice(func(symbol string, price float64) {
		ce.UpdatePrice(symbol, price)
	})

	// Trigger callback: log and notify
	ce.OnTrigger = func(co *order.ConditionalOrder) {
		ctx.Logger.Info("Conditional order triggered",
			"type", co.TriggerType,
			"symbol", co.Symbol,
			"trigger_price", co.TriggerPrice,
			"order_id", co.OrderData.ID)
		ctx.EventBus.Publish(event.Event{
			Type:     event.TypeRiskAlert,
			Symbol:   co.Symbol,
			Data:     fmt.Sprintf("%s triggered for %s @ %.2f", co.TriggerType, co.Symbol, co.TriggerPrice),
			Priority: event.PrioHigh,
		})
	}

	// Order placement callback: use OrderManager
	ce.OnPlaceOrder = func(ord *model.OrderData) (*model.OrderData, error) {
		req := &order.Request{
			Symbol:        ord.Symbol,
			Side:          ord.Side,
			OrderType:     ord.OrderType,
			Price:         ord.Price,
			Quantity:      ord.Quantity,
			Exchange:      ord.Exchange,
			MarketType:    ord.MarketType,
			PositionSide:  ord.PositionSide,
			Leverage:      ord.Leverage,
			MarginMode:    ord.MarginMode,
			ClosePosition: ord.ClosePosition,
			// 条件单（TP/SL/Stop）触发是父单入场时已批准的风控保护动作，
			// 不再过 AI 决策门（AI 不能拦止损）。
			AIGateBypass: true,
		}
		return order.GetOrderManager().PlaceOrder(req)
	}

	ce.Start()
	ctx.Logger.Info("Conditional order engine started")
}

// wireAdvancedOrderEngine connects the advanced order engine to order execution.
func (ctx *Context) wireAdvancedOrderEngine() {
	ae := order.GetAdvancedOrderEngine()

	// Child order placement: use OrderManager
	ae.OnPlaceChild = func(ord *model.OrderData) (*model.OrderData, error) {
		req := &order.Request{
			Symbol:        ord.Symbol,
			Side:          ord.Side,
			OrderType:     ord.OrderType,
			Price:         ord.Price,
			Quantity:      ord.Quantity,
			Exchange:      ord.Exchange,
			MarketType:    ord.MarketType,
			PositionSide:  ord.PositionSide,
			Leverage:      ord.Leverage,
			MarginMode:    ord.MarginMode,
			ClosePosition: ord.ClosePosition,
			// 冰山/TWAP/VWAP 子单是父单（已过决策门）的执行切片，逐片过
			// LLM 既昂贵又非确定，直接绕过。
			AIGateBypass: true,
		}
		return order.GetOrderManager().PlaceOrder(req)
	}

	// Child order cancellation
	ae.OnCancelChild = func(orderID string) error {
		_, err := order.GetOrderManager().CancelOrder(orderID, "")
		return err
	}

	ae.Start()
	ctx.Logger.Info("Advanced order engine started")
}

// simulatePaperFill simulates execution for paper trading.
// Limit orders are routed through the internal matching engine so they rest on
// the book and can match with other paper orders; market orders fall back to
// immediate fill at the last known price to preserve expected paper UX.
func (ctx *Context) simulatePaperFill(ord *model.OrderData) (map[string]any, error) {
	price := ord.Price
	if ord.OrderType == model.TypeMarket || price <= 0 {
		price = getLastPrice(ord.Symbol)
	}
	qty := ord.Quantity
	if price <= 0 || qty <= 0 {
		return nil, fmt.Errorf("invalid price/qty for paper fill")
	}

	// Route limit orders through the matching engine for realistic order-book behavior.
	if ord.OrderType == model.TypeLimit {
		result, err := ctx.MatchingService.PlaceOrder(
			ord.Symbol,
			strings.ToLower(string(ord.Side)),
			"limit",
			ord.Price,
			ord.Quantity,
			uint64(ord.UserID),
			// OMS 订单号即事实源 ID：镜像不再另造 ID 落库（C2.2），
			// 否则原 ID 会留下 PENDING 孤儿单、订单列表出现两条。
			ord.ID,
		)
		if err != nil {
			return nil, fmt.Errorf("matching engine: %w", err)
		}

		engineOrderID, _ := result["order_id"].(uint64)
		storeOrderID, _ := result["store_order_id"].(string)
		trades, _ := result["trades"].([]interface{})
		filled, _ := result["filled"].(float64)

		status := "NEW"
		if filled > 0 {
			if filled >= ord.Quantity {
				status = "FILLED"
			} else {
				status = "PARTIALLY_FILLED"
			}
		}

		return map[string]any{
			"order_id":        storeOrderID,
			"engine_order_id": engineOrderID,
			"status":          status,
			"filled":          filled,
			"price":           ord.Price,
			"trades":          trades,
			"exchange":        "paper",
		}, nil
	}

	// Market orders: immediate fill at last price (preserves legacy paper behavior).
	ord.Status = model.StatusFilled
	ord.Filled = qty
	ord.AvgFillPrice = price
	ord.UpdatedAt = time.Now().UnixMilli()

	return map[string]any{
		"order_id": ord.ID,
		"status":   "FILLED",
		"filled":   qty,
		"price":    price,
		"exchange": "paper",
	}, nil
}

// updatePortfolioFromFill updates balances and positions after a fill.
// Supports both spot and contract (swap) trading.
// profitTransferFn 包级函数变量：盈利保护的实际划转实现，测试可替换为 mock。
var profitTransferFn = transferProfitToFunding

// transferProfitToFunding 用币安凭证构造 adapter 并执行 合约→资金 划转。
func transferProfitToFunding(amount float64) error {
	creds := config.Get().Exchange.Binance
	if creds.APIKey == "" || creds.APISecret == "" {
		return fmt.Errorf("binance credentials not configured")
	}
	ad := adapter.NewBinanceAdapter(creds.APIKey, creds.APISecret, false)
	return ad.TransferFromFuturesToFunding(amount)
}

// maybeProtectProfit 盈利保护：开关开启 + 实盘（非 paper）U 本位合约 + 单笔
// 已实现利润 ≥1 USDT 时，异步把该笔利润划转到资金账户。失败仅记日志，绝不
// 影响交易流程。频率策略：逐笔划转（止盈平仓为低频事件，实现简洁）。
func (ctx *Context) maybeProtectProfit(ord *model.OrderData) {
	if !risk.ProfitProtectionEnabled() {
		return
	}
	if ord.MarketType != model.MarketSwap {
		return
	}
	// paper 单（空/paper 交易所）绝不划转。
	if ord.Exchange == "" || ord.Exchange == "paper" {
		return
	}
	if ord.RealizedPnL < 1 {
		return // 最小额保护：<1U 不划转，省手续费
	}
	amount := ord.RealizedPnL
	go func() {
		if err := profitTransferFn(amount); err != nil {
			ctx.Logger.Warn("[ProfitProtection] 划转失败", "amount", amount, "err", err.Error())
			return
		}
		ctx.Logger.Info("[ProfitProtection] 划转 USDT 合约→资金 ✓", "amount", amount)
		if ctx.Notifier != nil {
			ctx.Notifier.Send(notify.Message{
				Title:   "盈利保护",
				Content: fmt.Sprintf("已划转 %.2f USDT 合约账户→资金账户", amount),
				Level:   "INFO",
				Tags:    map[string]string{"symbol": ord.Symbol},
			})
		}
	}()
}

// finalizeLiveSubmitResult 实盘下单结果处置（P0-2）：成功→NEW；失败或空结果
// （凭证缺失/未下单）→ REJECTED + 返回错误，绝不转 paper（消除"假成交"）。
// 成功时把交易所 orderId 同时放入 exchange_order_id（规整为字符串）——
// JSON 解析后的 float64 直接被 .(string) 断言丢弃，导致 reconcile 拿着
// 本地 ord-* ID 永远查不到交易所订单（2026-10-01 生产实测 OMS 永停 NEW）。
func finalizeLiveSubmitResult(log *logging.Logger, ord *model.OrderData, result map[string]any, err error) (map[string]any, error) {
	if err == nil && result != nil {
		log.Info("Order submitted to exchange", "symbol", ord.Symbol, "side", ord.Side, "exchange", ord.Exchange, "id", result["orderId"])
		return map[string]any{
			"order_id":          result["orderId"],
			"exchange_order_id": stringifyOrderID(result["orderId"]),
			"status":            "NEW",
			"filled":            0.0,
			"exchange":          ord.Exchange,
		}, nil
	}
	ord.Status = model.StatusRejected
	if err != nil {
		log.Warn("Live exchange order failed, rejecting (no paper fallback)", "exchange", ord.Exchange, "error", err.Error())
		return nil, fmt.Errorf("exchange order failed: %w", err)
	}
	log.Warn("Live exchange order rejected: empty result (credentials missing?)", "exchange", ord.Exchange)
	return nil, fmt.Errorf("live order rejected: exchange %s returned no result (credentials missing)", ord.Exchange)
}

// recoverLiveOrderByClientOID 下单结果不确定（超时/连接中断/5xx/429）时，按恒定
// clientOID 反查交易所：订单已存在则回填交易所单号/状态/成交量，按提交成功处理；
// 查不到、适配器不支持按客户端号查询、或查询本身失败时返回 ok=false，交由上层
// 走既有失败路径（REJECTED + 解锁余额）。
func (ctx *Context) recoverLiveOrderByClientOID(ord *model.OrderData, clientOID string) (map[string]any, bool) {
	if clientOID == "" || ord.Exchange == "" || ord.Exchange == "paper" {
		return nil, false
	}
	querier, ok := buildClientOrderQuerier(ord.Exchange)
	if !ok {
		return nil, false
	}
	query, err := querier.QueryOrderByClientOID(ord.Symbol, clientOID)
	if err != nil {
		ctx.Logger.Warn("recover live order by client oid: query failed",
			"exchange", ord.Exchange, "symbol", ord.Symbol, "clientOid", clientOID, "error", err.Error())
		return nil, false
	}
	if !query.Found {
		return nil, false
	}
	ctx.Logger.Info("recovered live order already on exchange",
		"exchange", ord.Exchange, "symbol", ord.Symbol, "clientOid", clientOID,
		"exchangeOrderId", query.ExchangeOrderID, "status", query.Info.Status)
	return map[string]any{
		"order_id":          query.ExchangeOrderID,
		"exchange_order_id": query.ExchangeOrderID,
		"status":            query.Info.Status,
		"filled":            query.Info.FilledQty,
		"exchange":          ord.Exchange,
	}, true
}

// buildClientOrderQuerier 按交易所构造支持按客户端号反查的适配器。
// 仅接入已实现该查询端点的交易所；OKX/Bybit 待补查询端点后在此登记。
func buildClientOrderQuerier(exchangeName string) (adapter.ClientOrderQuerier, bool) {
	switch exchangeName {
	case "binance":
		apiKey, secret, _ := adapter.GetCredential("binance")
		if apiKey == "" || secret == "" {
			return nil, false
		}
		return adapter.NewBinanceAdapter(apiKey, secret, false), true
	default:
		return nil, false
	}
}

// stringifyOrderID 把交易所 ACK 里的 orderId 转成干净十进制字符串。
// Binance 等所的 orderId 是 uint64：JSON 解析后为 float64（日志里会打
// 成科学计数法 6.7e+10），.(string) 断言直接丢弃；2^53 以内整数 float64
// 可精确表示，FormatFloat(-1) 输出完整数字。
func stringifyOrderID(v any) string {
	switch n := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(n)
	case json.Number:
		return n.String()
	case float64:
		return strconv.FormatFloat(n, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(n, 10)
	case int:
		return strconv.Itoa(n)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func (ctx *Context) updatePortfolioFromFill(ord *model.OrderData) {
	price := ord.AvgFillPrice
	if price <= 0 {
		price = ord.Price
	}
	if price <= 0 {
		price = getLastPrice(ord.Symbol)
	}
	qty := ord.Filled
	if qty <= 0 {
		qty = ord.Quantity
	}

	acct := ctx.PortfolioManager.GetAccount("default")
	if acct == nil {
		return
	}

	// 镜像结算幂等：FILLED 终态回报重复触达时只结算一次（见 Context 字段注）。
	if ord.ID != "" {
		ctx.mirrorFillMu.Lock()
		if ctx.mirrorFillApplied == nil {
			ctx.mirrorFillApplied = make(map[string]bool)
		}
		if ctx.mirrorFillApplied[ord.ID] {
			ctx.mirrorFillMu.Unlock()
			return
		}
		ctx.mirrorFillApplied[ord.ID] = true
		ctx.mirrorFillMu.Unlock()
	}

	// H2 双重扣减修复：非 paper 单在 PlaceOrder 时已对镜像锁仓（上方
	// LockBalance 非 paper 分支 Free→Used），成交结算必须先释放该锁再实扣
	// （与 paper settleSimulatedFill "先释放锁定再按实扣"同款语义）——否则
	// 同一笔资金被扣两次：Free 二次扣减（钳 0 后继续漂移）、Used 永久残留
	// 推高 MarginUsed，Portfolio 页/风险口径随之失真。paper 单的锁在 paper
	// 账户（ApplySimulatedFill 已对称释放），镜像本无锁可释，跳过。
	if !isPaperExchangeName(ord.Exchange) {
		releaseMirrorLock(acct, ord, price, qty)
	}

	if ord.MarketType == model.MarketSwap {
		// ── CONTRACT (SWAP) ──
		ctx.updatePortfolioFromContractFill(ord, acct, price, qty)
		// 盈利保护：实盘合约止盈利润自动划转资金账户（异步，绝不阻塞/回滚交易）。
		ctx.maybeProtectProfit(ord)
	} else {
		// ── SPOT ──
		ctx.updatePortfolioFromSpotFill(ord, acct, price, qty)
	}

	// Record snapshot
	ctx.PortfolioManager.Snapshot()

	// Notify
	if ord.RealizedPnL != 0 {
		ctx.EventBus.Publish(event.Event{
			Type:     event.TypeRiskAlert,
			Symbol:   ord.Symbol,
			Data:     fmt.Sprintf("Fill: %s %s %.4f @ %.2f PnL=%.2f", ord.Symbol, ord.Side, qty, price, ord.RealizedPnL),
			Priority: event.PrioNormal,
		})
	}
}

// updatePortfolioFromSpotFill handles spot trading fill updates.
func (ctx *Context) updatePortfolioFromSpotFill(ord *model.OrderData, acct *model.AccountData, price, qty float64) {
	base, quote := parseSymbolPair(ord.Symbol)
	cost := price * qty

	// Calculate realized PnL if closing an opposite position
	var realizedPnL float64
	oppositeSide := "SELL"
	if ord.Side == model.SideSell {
		oppositeSide = "BUY"
	}
	oppositeKey := portfolio.PositionKey(ord.Exchange, ord.Symbol+"-"+oppositeSide)
	oppositePos := acct.Positions[oppositeKey]
	if oppositePos != nil && oppositePos.Quantity > 0 {
		closeQty := qty
		if closeQty > oppositePos.Quantity {
			closeQty = oppositePos.Quantity
		}
		if ord.Side == model.SideSell {
			realizedPnL = (price - oppositePos.AvgEntryPrice) * closeQty
		} else {
			realizedPnL = (oppositePos.AvgEntryPrice - price) * closeQty
		}
		oppositePos.Quantity -= closeQty
		if oppositePos.Quantity <= 0 {
			delete(acct.Positions, oppositeKey)
			ctx.PortfolioManager.RemovePosition(oppositeKey)
		} else {
			ctx.PortfolioManager.UpdatePosition(*oppositePos)
		}
	}

	// Update balances
	if ord.Side == model.SideBuy {
		ctx.adjustBalance("default", quote, -cost)
		ctx.adjustBalance("default", base, qty)
	} else {
		ctx.adjustBalance("default", base, -qty)
		ctx.adjustBalance("default", quote, cost)
	}

	// Update or create position
	posID := ord.Symbol + "-" + string(ord.Side)
	existing := acct.Positions[portfolio.PositionKey(ord.Exchange, posID)]
	if existing != nil {
		totalQty := existing.Quantity + qty
		totalCost := existing.AvgEntryPrice*existing.Quantity + price*qty
		avgPrice := totalCost / totalQty
		existing.Quantity = totalQty
		existing.AvgEntryPrice = avgPrice
		existing.CurrentPrice = price
		existing.UnrealizedPnL = (existing.CurrentPrice - existing.AvgEntryPrice) * existing.Quantity
		if ord.Side == model.SideSell {
			existing.UnrealizedPnL = (existing.AvgEntryPrice - existing.CurrentPrice) * existing.Quantity
		}
		ctx.PortfolioManager.UpdatePosition(*existing)
	} else {
		newPos := model.PositionData{
			ID:            posID,
			Symbol:        ord.Symbol,
			Side:          string(ord.Side),
			Quantity:      qty,
			AvgEntryPrice: price,
			CurrentPrice:  price,
			UnrealizedPnL: 0,
			RealizedPnL:   realizedPnL,
			OpenedAt:      time.Now().UnixMilli(),
			Exchange:      ord.Exchange,
		}
		ctx.PortfolioManager.UpdatePosition(newPos)
	}
}

// updatePortfolioFromContractFill handles contract (swap) trading fill updates.
func (ctx *Context) updatePortfolioFromContractFill(ord *model.OrderData, acct *model.AccountData, price, qty float64) {
	notional := price * qty
	leverage := ord.Leverage
	if leverage <= 0 {
		leverage = 1
	}
	margin := notional / leverage

	positionSide := ord.PositionSide
	if positionSide == "" {
		if ord.Side == model.SideBuy {
			positionSide = model.PositionLong
		} else {
			positionSide = model.PositionShort
		}
	}

	posID := ord.Symbol + "-" + string(positionSide)
	posKey := portfolio.PositionKey(ord.Exchange, posID)
	existing := acct.Positions[posKey]

	if ord.ClosePosition || (existing != nil && existing.Quantity > 0) {
		// ── CLOSE / REDUCE position ──
		if existing == nil || existing.Quantity <= 0 {
			return
		}
		closeQty := qty
		if closeQty > existing.Quantity {
			closeQty = existing.Quantity
		}

		// Realized PnL
		var realizedPnL float64
		if positionSide == model.PositionLong {
			realizedPnL = (price - existing.AvgEntryPrice) * closeQty
		} else {
			realizedPnL = (existing.AvgEntryPrice - price) * closeQty
		}
		ord.RealizedPnL = realizedPnL

		// Release margin proportionally
		releasedMargin := margin
		if closeQty < existing.Quantity {
			releasedMargin = (existing.Margin * closeQty) / existing.Quantity
		}

		// Update balance (release margin + realized PnL)
		ctx.adjustBalance("default", "USDT", releasedMargin+realizedPnL)

		// Update position
		existing.Quantity -= closeQty
		existing.RealizedPnL += realizedPnL
		existing.Margin -= releasedMargin
		if existing.Quantity <= 0 {
			existing.Quantity = 0
			existing.Margin = 0
			existing.UnrealizedPnL = 0
			delete(acct.Positions, posKey)
			ctx.PortfolioManager.RemovePosition(posKey)
		} else {
			existing.CurrentPrice = price
			if positionSide == model.PositionLong {
				existing.UnrealizedPnL = (existing.CurrentPrice - existing.AvgEntryPrice) * existing.Quantity
			} else {
				existing.UnrealizedPnL = (existing.AvgEntryPrice - existing.CurrentPrice) * existing.Quantity
			}
			ctx.PortfolioManager.UpdatePosition(*existing)
		}
	} else {
		// ── OPEN / INCREASE position ──
		// 方向与持仓键一致才是开仓/加仓（BUY+LONG 开多、SELL+SHORT 开空）；
		// 反向组合（BUY+SHORT / SELL+LONG）是平仓语义——上方减仓分支要求
		// 存在该侧持仓，无持仓时落到这里若照开仓记账会造出幻影镜像仓
		// （实锤路径：重启后账本兜底平仓单成交，镜像本无持仓，SELL+LONG
		// 被记成新开 LONG 仓，下一次 CLOSE 会把幻影再"平"一次变成真超卖/
		// 翻空）。无持仓的反向成交如实忽略（账本/交易所侧才是真值，镜像不
		// 无中生有）。
		matchedOpen := (positionSide == model.PositionLong && ord.Side == model.SideBuy) ||
			(positionSide == model.PositionShort && ord.Side == model.SideSell)
		if !matchedOpen {
			return
		}
		// Deduct margin
		ctx.adjustBalance("default", "USDT", -margin)

		if existing != nil && existing.Quantity > 0 {
			// Average down/up
			totalQty := existing.Quantity + qty
			totalCost := existing.AvgEntryPrice*existing.Quantity + price*qty
			avgPrice := totalCost / totalQty
			existing.Quantity = totalQty
			existing.AvgEntryPrice = avgPrice
			existing.CurrentPrice = price
			existing.Margin += margin
			existing.Leverage = leverage
			existing.MarginMode = ord.MarginMode
			if r := ctx.resolveStopLossRatio(ord, price); r > 0 {
				existing.StopLossRatio = r
			}
			if positionSide == model.PositionLong {
				existing.UnrealizedPnL = (existing.CurrentPrice - existing.AvgEntryPrice) * existing.Quantity
			} else {
				existing.UnrealizedPnL = (existing.AvgEntryPrice - existing.CurrentPrice) * existing.Quantity
			}
			ctx.PortfolioManager.UpdatePosition(*existing)
		} else {
			// New position
			newPos := model.PositionData{
				ID:               posID,
				Symbol:           ord.Symbol,
				Side:             string(ord.Side),
				Quantity:         qty,
				AvgEntryPrice:    price,
				CurrentPrice:     price,
				UnrealizedPnL:    0,
				RealizedPnL:      0,
				OpenedAt:         time.Now().UnixMilli(),
				Exchange:         ord.Exchange,
				PositionSide:     positionSide,
				Leverage:         leverage,
				MarginMode:       ord.MarginMode,
				Margin:           margin,
				MarketType:       ord.MarketType,
				LiquidationPrice: calcLiquidationPrice(price, leverage, positionSide),
				StopLossRatio:    ctx.resolveStopLossRatio(ord, price),
			}
			ctx.PortfolioManager.UpdatePosition(newPos)
		}
	}
}

// releaseMirrorLock 释放 OMS 下单时对 PortfolioManager 镜像的资金锁
// （锁定见 LockBalance 非 paper 分支：Free→Used）。成交结算专用：先按成交
// 价/量释放锁定回 Free，调用方随后再按实际成交实扣——与 paper
// settleSimulatedFill 的"先释放锁定再实扣"严格同款。释放量钳到当前 Used
// （多订单并发锁同一币种时不得吃掉他单的锁），任何路径不得把 Used 记成负。
// 撤单/拒单的释放走 UnlockBalance 闭包（按订单价/最近价，历史行为不变）。
func releaseMirrorLock(acct *model.AccountData, ord *model.OrderData, price, qty float64) {
	if acct == nil || price <= 0 || qty <= 0 {
		return
	}

	// ── CONTRACT (SWAP)：下单时锁的是 USDT 保证金 ──
	if ord.MarketType == model.MarketSwap {
		leverage := ord.Leverage
		if leverage <= 0 {
			leverage = 1
		}
		release := price * qty / leverage
		if qb := acct.Balances["USDT"]; qb != nil && qb.Used > 0 {
			if release > qb.Used {
				release = qb.Used
			}
			qb.Used -= release
			qb.Free += release
		}
		return
	}

	// ── SPOT：买入锁 quote 成本，卖出锁 base 数量 ──
	base, quote := parseSymbolPair(ord.Symbol)
	if ord.Side == model.SideBuy {
		release := price * qty
		if qb := acct.Balances[quote]; qb != nil && qb.Used > 0 {
			if release > qb.Used {
				release = qb.Used
			}
			qb.Used -= release
			qb.Free += release
		}
		return
	}
	if bb := acct.Balances[base]; bb != nil && bb.Used > 0 {
		release := qty
		if release > bb.Used {
			release = bb.Used
		}
		bb.Used -= release
		bb.Free += release
	}
}

// adjustBalance adjusts a currency balance in the default account.
func (ctx *Context) adjustBalance(accountID, currency string, delta float64) {
	acct := ctx.PortfolioManager.GetAccount(accountID)
	if acct == nil {
		return
	}
	bal := acct.Balances[currency]
	if bal == nil {
		bal = &model.Balance{Currency: currency, Total: 0, Free: 0, Used: 0}
		acct.Balances[currency] = bal
	}
	bal.Total += delta
	bal.Free += delta
	if bal.Free < 0 {
		bal.Free = 0
	}
	if bal.Total < 0 {
		bal.Total = 0
	}
}

// parseSymbolPair extracts base and quote from a symbol like "BTCUSDT".
func parseSymbolPair(symbol string) (base, quote string) {
	symbol = strings.ToUpper(symbol)
	for _, q := range []string{"USDT", "USDC", "USD", "BTC", "ETH", "BNB", "SOL"} {
		if strings.HasSuffix(symbol, q) && len(symbol) > len(q) {
			return strings.TrimSuffix(symbol, q), q
		}
	}
	return symbol, "USDT"
}

// ── Market-data liveness & offline fallbacks ──
//
// The order pipeline must stay responsive even when every external market
// data source is unreachable (dead proxy, blocked direct connection). These
// helpers resolve prices in three tiers — in-memory WS cache, short-timeout
// REST probe, synthetic anchor — and track liveness so that expensive market
// enrichment (bid/ask, volatility, funding) is skipped entirely while offline
// instead of blocking the pipeline with multi-second TCP timeouts.

var marketDataGate struct {
	okUntil   int64 // unix nano until which market data is considered fresh
	failUntil int64 // unix nano until which market data is considered unreachable
}

const (
	marketDataOKWindow   = 60 * time.Second
	marketDataFailWindow = 30 * time.Second
)

// shortTimeoutHTTPClient is used for market probes on the order path; a dead
// network must fail in ~2s, not hang on TCP retransmits for minutes.
var shortTimeoutHTTPClient = &http.Client{Timeout: 2 * time.Second}

func markMarketDataOK() {
	atomic.StoreInt64(&marketDataGate.okUntil, time.Now().Add(marketDataOKWindow).UnixNano())
}

func markMarketDataFailed() {
	now := time.Now()
	atomic.StoreInt64(&marketDataGate.failUntil, now.Add(marketDataFailWindow).UnixNano())
	atomic.StoreInt64(&marketDataGate.okUntil, now.UnixNano())
}

// marketDataOnline reports whether live market data is flowing. While offline,
// order-path enrichment skips network calls completely.
func marketDataOnline() bool {
	now := time.Now().UnixNano()
	if now < atomic.LoadInt64(&marketDataGate.failUntil) {
		return false
	}
	return now < atomic.LoadInt64(&marketDataGate.okUntil)
}

// syntheticAnchorPrices are deterministic last-resort prices per symbol, used
// only when no live market data is reachable. They keep the paper pipeline
// functional offline — same idea as the paper exchange's synthetic klines and
// the AI bot simulator's seeded random walk.
var syntheticAnchorPrices = map[string]float64{
	"BTCUSDT":  50000,
	"ETHUSDT":  3000,
	"SOLUSDT":  150,
	"BNBUSDT":  500,
	"DOGEUSDT": 0.12,
	"XRPUSDT":  0.5,
	"ADAUSDT":  0.4,
}

// normalizeMarketSymbol converts "BTC/USDT" → "BTCUSDT" for cache/HTTP lookups.
func normalizeMarketSymbol(symbol string) string {
	return strings.ToUpper(strings.ReplaceAll(symbol, "/", ""))
}

// syntheticPriceFor returns a stable fallback price for a symbol with no live
// data: a well-known anchor when available, otherwise a deterministic
// hash-derived value (stable across restarts).
func syntheticPriceFor(symbol string) float64 {
	norm := normalizeMarketSymbol(symbol)
	if p, ok := syntheticAnchorPrices[norm]; ok {
		return p
	}
	var h int64 = 5381
	for _, c := range norm {
		h = ((h << 5) + h) + int64(c)
	}
	if h < 0 {
		h = -h
	}
	return 10000.0 + float64(h%90000)
}

// priceRestProbe 是二级价格探针（短超时 REST），抽成包级变量以便测试替换。
var priceRestProbe = func(norm string) (float64, bool) {
	return binancePriceRestProbe("https://api.binance.com/api/v3/ticker/price", norm)
}

var futuresPriceRestProbe = func(norm string) (float64, bool) {
	return binancePriceRestProbe("https://fapi.binance.com/fapi/v1/ticker/price", norm)
}

func binancePriceRestProbe(endpoint, norm string) (float64, bool) {
	query := url.Values{}
	query.Set("symbol", norm)
	resp, err := shortTimeoutHTTPClient.Get(endpoint + "?" + query.Encode())
	if err != nil {
		return 0, false
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil {
		return 0, false
	}
	priceStr, ok := result["price"].(string)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(priceStr, 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	return f, true
}

// getLastPriceSource 与 getLastPrice 相同的三级兜底，但返回价格来源标记：
// true = 合成价（锚点表/哈希价）。合成价是 paper 的离线兜底，但绝不服务实盘。
func getLastPriceSource(symbol string) (float64, bool) {
	norm := normalizeMarketSymbol(symbol)

	// Tier 1: in-memory WS price cache（带新鲜度窗：缓存冻结时不命中，
	// 落到 Tier2 REST 探测，避免读到超窗陈旧价）。
	if appCtx := Get(); appCtx != nil && appCtx.BinanceWS != nil {
		if p := appCtx.BinanceWS.GetPriceFresh(norm, 2*time.Minute); p > 0 {
			markMarketDataOK()
			return p, false
		}
	}

	// Tier 2: short-timeout REST probe.
	if p, ok := priceRestProbe(norm); ok {
		markMarketDataOK()
		return p, false
	}
	markMarketDataFailed()

	// Tier 3: synthetic anchor.
	return syntheticPriceFor(symbol), true
}

func getLastPrice(symbol string) float64 {
	p, _ := getLastPriceSource(symbol)
	return p
}

// LastPriceForDisplay 运行面板展示价：getLastPriceSource 的 WS 缓存 + REST
// 探针两档（WS 订阅表之外的 symbol 面板现价此前恒 0）。第三档合成价是
// paper 的离线兜底，绝不用于面板展示——宁可显示 0（无数据）也不显示假价。
func LastPriceForDisplay(symbol string) float64 {
	if p, synthetic := getLastPriceSource(symbol); !synthetic {
		return p
	}
	return 0
}

// LastPriceViaREST 仅经 REST 短超时探针取价（不读 WS 缓存、不合成），
// 供运行面板在 WS 新鲜缓存与 K 线供给都不可用时的最后兜底——WS 原始缓存
// 档位在上游已被新鲜度判定否决，此处直接探交易所，避免把冻结残留值
// 当新价重新透出。
func LastPriceViaREST(symbol string) float64 {
	if p, ok := priceRestProbe(normalizeMarketSymbol(symbol)); ok {
		return p
	}
	return 0
}

// LastPriceViaRESTForMarket probes the matching Binance market endpoint without
// using cached or synthetic prices.
func LastPriceViaRESTForMarket(symbol, marketType string) float64 {
	probe := priceRestProbe
	switch strings.ToLower(strings.TrimSpace(marketType)) {
	case "swap", "futures", "contract":
		probe = futuresPriceRestProbe
	}
	if p, ok := probe(normalizeMarketSymbol(symbol)); ok {
		return p
	}
	return 0
}

// isPaperExchangeName：空/paper 视为模拟盘。
func isPaperExchangeName(exchange string) bool {
	return exchange == "" || exchange == "paper"
}

// rejectIfSyntheticPrice 合成价保护（P0-1）：行情不可用时三级兜底返回合成价，
// 实盘单（非 paper）必须被拒绝——绝不能用假价格给真实订单定价/锁仓/算量；
// paper 单维持现状（合成价正是 paper 的离线兜底）。
func rejectIfSyntheticPrice(isSynthetic bool, exchange string) error {
	if isSynthetic && !isPaperExchangeName(exchange) {
		return fmt.Errorf("行情不可用，实盘单已拦截（合成价保护）")
	}
	return nil
}

// buildRiskContext assembles a complete risk context for an order request.
// It enriches the request with live market data (bid/ask, volatility, funding
// rate) so that all risk checks can be evaluated.
// buildPortfolioSnapshot 汇总组合级快照供 D3 守卫校验；paper 单按 paper 权益/
// 敞口口径，实盘单按真实持仓口径（与 buildRiskContext 同一分流）。
func (ctx *Context) buildPortfolioSnapshot(req *order.Request) risk.PortfolioSnapshot {
	pm := ctx.PortfolioManager
	if pm == nil {
		return risk.PortfolioSnapshot{UserID: int64(req.UserID)}
	}
	equity := pm.TotalEquity()
	exposure := pm.NetExposure()
	posCount := pm.LivePositionCount()
	dailyPnL := pm.TotalPnL()
	if isPaperExchangeName(req.Exchange) {
		if pe := pm.PaperEquity(); pe > 0 {
			equity = pe
			exposure = pm.PaperNetExposureAgainst(pe)
			posCount = pm.PaperPositionCount()
		}
		dailyPnL = pm.PaperPnL()
	}
	return risk.PortfolioSnapshot{
		UserID:        int64(req.UserID),
		Equity:        equity,
		Available:     pm.AvailableBalance(),
		MarginUsed:    pm.MarginUsed(),
		ExposurePct:   exposure,
		DailyPnL:      dailyPnL,
		PositionCount: posCount,
	}
}

func (ctx *Context) buildRiskContext(req *order.Request) (*risk.Context, bool) {
	price := req.Price
	priceSynthetic := false
	if req.OrderType == model.TypeMarket || price <= 0 {
		price, priceSynthetic = getLastPriceSource(req.Symbol)
	}

	// Enrich with live market data only while market data is actually
	// flowing. Offline, each of these calls burns a TCP timeout (previously
	// 30s each, run sequentially — the root cause of multi-minute paper order
	// hangs); the paper path then falls back to synthetic quotes derived from
	// the resolved price (same 0.9999/1.0001 spread as the paper exchange).
	bid, ask := 0.0, 0.0
	volatility := 0.0
	fundingRate := 0.0
	if marketDataOnline() {
		bid, ask = getBidAsk(req.Symbol)
		volatility = getVolatility(req.Symbol)
		if req.MarketType == model.MarketSwap {
			fundingRate = getFundingRate(req.Symbol)
		}
	} else if price > 0 {
		bid, ask = price*0.9999, price*1.0001
	}

	// 权益/曝险/持仓数按订单执行目标分口径：实盘单只合计真实持仓、以真实
	// 权益为分母；paper 单只合计 paper 持仓、以 paper 权益为分母（否则 0.2U
	// 真实权益会让 paper 持仓曝险虚高几万倍被风控误杀，2026-09-16；反向
	// 泄漏——paper 持仓推高实盘暴露误拒实盘单，2026-10-11）。
	equity := ctx.PortfolioManager.TotalEquity()
	netExposure := ctx.PortfolioManager.NetExposure()
	positionCount := ctx.PortfolioManager.LivePositionCount()
	if isPaperExchangeName(req.Exchange) {
		if pe := ctx.PortfolioManager.PaperEquity(); pe > 0 {
			equity = pe
			netExposure = ctx.PortfolioManager.PaperNetExposureAgainst(pe)
			positionCount = ctx.PortfolioManager.PaperPositionCount()
		}
	}

	// 组合止损风险：按「所有持仓同时打到止损」汇总，候选新开仓按其止损距离计入。
	openStopRisk := 0.0
	if !isPaperExchangeName(req.Exchange) {
		for _, pos := range ctx.PortfolioManager.GetLivePositions() {
			ratio := pos.StopLossRatio
			if ratio <= 0 {
				ratio = defaultStopLossRatio
			}
			refPrice := pos.CurrentPrice
			if refPrice <= 0 {
				refPrice = pos.AvgEntryPrice
			}
			openStopRisk += pos.Quantity * refPrice * ratio
		}
	}
	if !req.ClosePosition && !req.ReduceOnly && req.Quantity > 0 && price > 0 {
		candRatio := defaultStopLossRatio
		if req.SLPrice > 0 && math.Abs(price-req.SLPrice)/price < 1 {
			candRatio = math.Abs(price-req.SLPrice) / price
		}
		openStopRisk += req.Quantity * price * candRatio
	}

	return &risk.Context{
		Symbol:           req.Symbol,
		CurrentPrice:     price,
		OrderPrice:       price,
		OrderQuantity:    req.Quantity,
		OrderSide:        req.Side,
		OrderSource:      req.Source,
		TotalEquity:      equity,
		AvailableBalance: ctx.PortfolioManager.AvailableBalance(),
		PositionCount:    positionCount,
		NetExposure:      netExposure,
		OpenStopRisk:     openStopRisk,
		MaxDrawdownPct:   ctx.PortfolioManager.Drawdown(),
		BidPrice:         bid,
		AskPrice:         ask,
		Volatility:       volatility,
		FundingRate:      fundingRate,
		Blacklist:        make(map[string]bool),

		// ── Contract fields ──
		MarketType:    req.MarketType,
		PositionSide:  req.PositionSide,
		Leverage:      req.Leverage,
		MarginMode:    req.MarginMode,
		ClosePosition: req.ClosePosition,
	}, priceSynthetic
}

// getBidAsk fetches the best bid/ask prices for a symbol from Binance public API.
func getBidAsk(symbol string) (bid, ask float64) {
	ticker, err := service.GetMarketService().GetTicker(symbol)
	if err != nil {
		markMarketDataFailed()
		return 0, 0
	}
	markMarketDataOK()
	bid = parseAnyFloat(ticker["bidPrice"])
	ask = parseAnyFloat(ticker["askPrice"])
	return
}

// getVolatility estimates recent volatility from 1-minute klines.
func getVolatility(symbol string) float64 {
	klines, err := service.GetMarketService().FetchKlines(symbol, "1m", 20)
	if err != nil || len(klines) < 2 {
		if err != nil {
			markMarketDataFailed()
		}
		return 0
	}
	markMarketDataOK()

	returns := make([]float64, len(klines)-1)
	for i := 1; i < len(klines); i++ {
		prev := parseAnyFloat(klines[i-1]["close"])
		cur := parseAnyFloat(klines[i]["close"])
		if prev > 0 {
			returns[i-1] = (cur - prev) / prev
		}
	}

	mean := 0.0
	for _, r := range returns {
		mean += r
	}
	mean /= float64(len(returns))

	var sumSq float64
	for _, r := range returns {
		diff := r - mean
		sumSq += diff * diff
	}
	stddev := math.Sqrt(sumSq / float64(len(returns)))
	return stddev * 100 // percent
}

// getFundingRate fetches the current funding rate for a swap symbol.
func getFundingRate(symbol string) float64 {
	binance := adapter.NewBinanceAdapter("", "", false)
	rate, err := binance.GetFundingRate(symbol)
	if err != nil {
		markMarketDataFailed()
		return 0
	}
	markMarketDataOK()
	return rate
}

// parseAnyFloat converts string/float64 values safely.
func parseAnyFloat(v any) float64 {
	switch val := v.(type) {
	case float64:
		return val
	case string:
		f, _ := strconv.ParseFloat(val, 64)
		return f
	}
	return 0
}

// wireStrategyEngine connects strategy signals to order execution and notifications.
func (ctx *Context) wireStrategyEngine() {
	eng := ctx.StrategyEngine
	if eng == nil {
		ctx.Logger.Warn("StrategyEngine not available, skipping wiring")
		return
	}

	// ── Protection Manager ──
	eng.SetProtectionManager(protection.NewProtectionManager())

	// ── Broadcaster ──
	eng.SetBroadcaster(notify.NewBroadcaster())

	// ── WebSocket Hub ──
	eng.SetWSHub(ws.GetHub())

	// ── v1.2 契约钩子：持仓/余额视图注入 ──
	// ConfirmTradeExit 与 AdjustTradePosition 的持仓快照、CustomStakeAmount
	// 的可用余额都取自 paper 组合账本（与 closePositionFromSignal 同一视图）。
	eng.SetPositionLookup(func(strategyName, symbol string) *strategy.Position {
		acct := ctx.PortfolioManager.GetAccount("default")
		if acct == nil {
			return nil
		}
		sym := strings.ToUpper(strings.TrimSpace(symbol))
		for _, side := range []model.PositionSide{model.PositionLong, model.PositionShort} {
			pos := acct.Positions[portfolio.PositionKey("paper", sym+"-"+string(side))]
			if pos == nil || pos.Quantity <= 0 {
				continue
			}
			return &strategy.Position{
				Symbol:        sym,
				Side:          string(side),
				EntryPrice:    pos.AvgEntryPrice,
				Quantity:      pos.Quantity,
				UnrealizedPnL: pos.UnrealizedPnL,
				OpenTime:      pos.OpenedAt,
			}
		}
		return nil
	})
	eng.SetBalanceLookup(func() float64 {
		acct := ctx.PortfolioManager.GetAccount("default")
		if acct == nil {
			return 0
		}
		if b := acct.Balances["USDT"]; b != nil {
			return b.Free
		}
		return 0
	})

	// ── Signal → Order Pipeline ──
	eng.OnSignal = func(signal model.Signal) {
		// Map signal direction to order side
		var side model.OrderSide
		switch signal.Direction {
		case "LONG", "BUY", "long", "buy":
			side = model.SideBuy
		case "SHORT", "SELL", "short", "sell":
			side = model.SideSell
		case "CLOSE", "close", "EXIT", "exit":
			// Close opposite position
			ctx.closePositionFromSignal(signal)
			return
		default:
			ctx.Logger.Warn("Unknown signal direction", "direction", signal.Direction)
			return
		}

		// Determine quantity: try strategy config, then default to 10% of available USDT
		qty := ctx.resolveSignalQuantity(signal)
		if qty <= 0 {
			ctx.Logger.Warn("Signal quantity resolved to zero, skipping order", "symbol", signal.Symbol)
			return
		}

		// Use market order for signal-driven execution
		req := &order.Request{
			Symbol:    signal.Symbol,
			Side:      side,
			OrderType: model.TypeMarket,
			Price:     0,
			Quantity:  qty,
			Exchange:  ctx.resolveExchange(signal.Symbol),
			// 归属打标：引擎 wrapper 按 "sig:<配置id>:" 前缀把订单更新精确
			// 路由回本策略（拒单回滚/成交确认的前提），重启仓位重建也靠它归因；
			// G1 手动操控信号带 ":manual:" 中缀（见 clientOIDForSignal）。
			ClientOID: clientOIDForSignal(signal),
			// AI 决策门来源标记（不动 ClientOID，避免干扰 A8.2 成交恢复路由）。
			Source: "signal:" + signal.Strategy,
		}

		// ── Contract support: load strategy config for leverage/TP/SL ──
		// 注意必须用 findStrategyConfigForSignal：signal.Strategy 是策略内部名
		// （如 "macd"）而非配置 id，GetStrategyConfig 按 id 查永远落空——这曾导致
		// execution_mode=paper 与杠杆/TP/SL 配置被静默跳过，信号单直连真实交易所。
		if cfg := findStrategyConfigForSignal(signal); cfg != nil {
			applyStrategyExecConfig(req, cfg, signal)
			if err := ctx.requireLiveReady(cfg, signal.Symbol); err != nil {
				ctx.Logger.Error("实盘前置校验失败，已拒绝下单", "strategy", signal.Strategy, "symbol", signal.Symbol, "error", err.Error())
				ctx.fireSignalOrderRejected(req)
				return
			}
			if cj, ok := cfg["config_json"].(string); ok && cj != "" {
				if craParams, err := cra.ParseCRAParams(cj); err == nil && craParams.IsContract() {
					// Static TP/SL: pass to order manager for conditional order tracking.
					// 信号单是市价单（上方 req.Price=0）：比例口径 TP/SL 的锚定价取
					// 当前市价估算（此前按 req.Price 计算恒得 0，订单级 TP/SL 从未
					// 生效）；行情只剩合成价（离线兜底）时不锚——假价挂出的 TP/SL
					// 比不挂更危险。
					refPrice := req.Price
					if refPrice <= 0 {
						if p, synthetic := getLastPriceSource(req.Symbol); !synthetic && p > 0 {
							refPrice = p
						}
					}
					if craParams.TPMode == "static" {
						if craParams.TakeProfitRatio > 0 && refPrice > 0 {
							if req.PositionSide == model.PositionShort {
								req.TPPrice = refPrice * (1 - craParams.TakeProfitRatio)
							} else {
								req.TPPrice = refPrice * (1 + craParams.TakeProfitRatio)
							}
						}
						if craParams.StopLossEnabled {
							switch craParams.StopLossType {
							case "ratio":
								if craParams.StopLossRatio > 0 && refPrice > 0 {
									if req.PositionSide == model.PositionShort {
										req.SLPrice = refPrice * (1 + craParams.StopLossRatio)
									} else {
										req.SLPrice = refPrice * (1 - craParams.StopLossRatio)
									}
								}
							case "price":
								req.SLPrice = craParams.StopLossPrice
							}
						}
					}
				}
			}
		}

		if err := ctx.signalLiveGate(req.Exchange); err != nil {
			ctx.Logger.Warn("Signal order blocked by live gate",
				"strategy", signal.Strategy,
				"symbol", signal.Symbol,
				"exchange", req.Exchange,
				"error", err.Error())
			ctx.fireSignalOrderRejected(req)
			return
		}

		var ord *model.OrderData
		var err error
		if req.LimitTimeoutMs > 0 {
			ord, _, err = order.GetLimitMarketTracker().PlaceLimitThenMarket(req, time.Duration(req.LimitTimeoutMs)*time.Millisecond)
		} else {
			ord, err = order.GetOrderManager().PlaceOrder(req)
		}
		if err != nil {
			ctx.Logger.Warn("Signal order failed",
				"strategy", signal.Strategy,
				"symbol", signal.Symbol,
				"side", side,
				"error", err.Error())
			// ord==nil 的失败发生在订单创建之前（请求校验/限流/paper 停用），
			// OMS 四条拒绝路径不覆盖、无任何事件回传——策略信号时已乐观记账，
			// 补发拒绝态订单更新让策略回滚（2026-10-10 幽灵持仓事故同型缺口）。
			// ord!=nil 的失败（风控/AI门/锁仓/交易所提交）OMS 已广播，不重复发。
			if ord == nil {
				ctx.fireSignalOrderRejected(req)
			}
			return
		}

		ctx.Logger.Info("Signal order placed",
			"strategy", signal.Strategy,
			"symbol", signal.Symbol,
			"side", side,
			"qty", qty,
			"order_id", ord.ID,
			"status", ord.Status)

		// Track capital allocated by this strategy for display.
		ctx.updateStrategyCapitalFromOrder(signal.Strategy, req)

		// Publish signal to event bus for other subscribers
		ctx.EventBus.Publish(event.Event{
			Type:     event.TypeSignal,
			Symbol:   signal.Symbol,
			Data:     signal,
			Priority: event.PrioHigh,
		})
	}

	ctx.Logger.Info("StrategyEngine wired")
}

// fireSignalOrderRejected 信号单在 OMS 订单创建之前失败的补偿回传：按
// oms.fireOrderUpdate 同款事件形态与通道（OnOrderUpdate 钩子 → 事件总线
// TypeOrderUpdate）广播一张拒绝态订单，带信号单原样 client_oid——引擎
// wrapper 按 "sig:<配置id>:" 前缀路由回本策略执行拒单回滚。订单未创建，
// 不落库（与 OMS 创建前拒绝零记录口径一致）。
func (ctx *Context) fireSignalOrderRejected(req *order.Request) {
	om := order.GetOrderManager()
	if om == nil || om.OnOrderUpdate == nil {
		return
	}
	now := time.Now().UnixMilli()
	om.OnOrderUpdate(&model.OrderData{
		ID:            fmt.Sprintf("sig-rej-%d", time.Now().UnixNano()),
		Symbol:        req.Symbol,
		Side:          req.Side,
		OrderType:     req.OrderType,
		Price:         req.Price,
		StopPrice:     req.StopPrice,
		Quantity:      req.Quantity,
		Status:        model.StatusRejected,
		Exchange:      req.Exchange,
		UserID:        req.UserID,
		ClientOID:     req.ClientOID,
		CreatedAt:     now,
		UpdatedAt:     now,
		MarketType:    req.MarketType,
		PositionSide:  req.PositionSide,
		Leverage:      req.Leverage,
		MarginMode:    req.MarginMode,
		TPPrice:       req.TPPrice,
		SLPrice:       req.SLPrice,
		ClosePosition: req.ClosePosition,
	})
}

// signalLiveGate 信号单实盘闸：paper 放行；真实交易所单过 handler 注入的
// 总闸（canPlaceLiveOrder 同口径），未接线时拒放——与"任何一环未显式开启
// 即视为未开启"同语义。
func (ctx *Context) signalLiveGate(exchange string) error {
	if exchange == "" || strings.EqualFold(exchange, "paper") {
		return nil
	}
	if ctx.LiveGate == nil {
		return fmt.Errorf("实盘下单闸未接线，拒绝真实交易所信号单")
	}
	return ctx.LiveGate(exchange)
}

// clientOIDForSignal 信号下单的归属打标：自动信号 "sig:<配置id>:<nonce>"；
// G1 手动操控信号（Tag=manual）打 "sig:<配置id>:manual:<nonce>"——保持
// "sig:<id>:" 前缀（wrapper 路由/成交账本归属口径不变），":manual:" 中缀
// 让策略 OnOrderUpdate 精确区分手动补仓成交（入档不推自动阶梯），重启
// 分档重建也凭它恢复 Manual 档标记。
func clientOIDForSignal(signal model.Signal) string {
	if signal.Tag == model.SignalTagManual {
		return fmt.Sprintf("sig:%s:manual:%d", signal.Strategy, time.Now().UnixNano())
	}
	return fmt.Sprintf("sig:%s:%d", signal.Strategy, time.Now().UnixNano())
}

// findStrategyConfigForSignal resolves the strategy config for a signal.
// signal.Strategy carries the strategy's internal name (e.g. "macd"), not the
// config id, so the direct GetStrategyConfig lookup misses; fall back to
// matching by strategy_type (first match wins when several share a type).
func findStrategyConfigForSignal(signal model.Signal) map[string]any {
	if cfg := store.GetStrategyConfig(signal.Strategy); cfg != nil {
		return cfg
	}
	for _, cfg := range store.GetStrategyConfigs() {
		if st, _ := cfg["strategy_type"].(string); st == signal.Strategy {
			return cfg
		}
	}
	return nil
}

// applyStrategyExecConfig 把策略配置的执行语义套用到下单请求：execution_mode
// 强制 paper 防线 + 合约 market_type/杠杆/保证金模式/持仓方向。信号入场单与
// 账本兜底平仓单共用——兜底路径此前不读配置：paper 策略在配置了币安凭证的
// 机器上会把平仓单发往真实交易所，swap 策略的平仓单按现货锁 base 钱包
// （查错钱包，2026-10-08 实锤被拒"insufficient SOL balance"）。
//
// 安全红线：任何非显式 live 的 execution_mode（空/signal 等）一律 paper——
// resolveExchange 有凭证即直连真实交易所，空值/历史残值绝不放行。
// live 在保存/加载侧如实保留，其真实交易所单由订单时实盘闸（signalLiveGate）
// 拦截；这里是 paper 防线的最后一道。
// direction 为信号方向（"LONG"/"SHORT"/"CLOSE"…），仅用于 BOTH 双向时的方向判定。
func applyStrategyExecConfig(req *order.Request, cfg map[string]any, sig model.Signal) {
	direction := string(sig.Direction)
	// 策略配置 execution_mode=paper 时强制 paper 撮合：dry_run 下
	// 真实交易所路径不会自动成交，信号单会永远停在 NEW。
	if em, _ := cfg["execution_mode"].(string); em != "live" {
		req.Exchange = "paper"
	}
	cj, ok := cfg["config_json"].(string)
	if !ok || cj == "" {
		return
	}
	craParams, err := cra.ParseCRAParams(cj)
	if err != nil || !craParams.IsContract() {
		return
	}
	req.MarketType = model.MarketSwap
	if craParams.Leverage > 0 {
		req.Leverage = craParams.Leverage
	} else {
		req.Leverage = 10
	}
	if craParams.MarginMode == "isolated" {
		req.MarginMode = model.MarginIsolated
	} else {
		req.MarginMode = model.MarginCross
	}
	switch craParams.PositionSide {
	case "SHORT":
		req.PositionSide = model.PositionShort
	case "BOTH":
		if direction == "SHORT" || direction == "short" || direction == "SELL" {
			req.PositionSide = model.PositionShort
		} else {
			req.PositionSide = model.PositionLong
		}
	default:
		req.PositionSide = model.PositionLong
	}
	// 回踩挂 maker：收盘确认后不追价，按交叉根区间内的限价排队；超时撤单，
	// 不做市价补（NoMarketFallback），宁可错过也不把 maker 打成 taker。
	if craParams.EntryPullbackEnabled && sig.Price > 0 {
		req.Price = sig.Price
		req.OrderType = model.TypeLimit
		tmo := craParams.EntryPullbackTimeoutSec
		if tmo <= 0 {
			tmo = 900
		}
		req.LimitTimeoutMs = int64(tmo) * 1000
		req.NoMarketFallback = true
		return
	}
	// post_only: 限价挂在信号价内侧 offset，成交按 maker 计费；超时由 LimitMarketTracker 撤单并市价补
	if craParams.EntryOrderMode == "post_only" {
		if px, ok := getLastPriceSource(req.Symbol); ok && px > 0 {
			off := craParams.EntryPostOnlyOffsetBps / 10000.0
			if off <= 0 {
				off = 0.0002
			}
			if req.PositionSide == model.PositionShort {
				req.Price = px * (1 + off)
			} else {
				req.Price = px * (1 - off)
			}
			req.OrderType = model.TypeLimit
			tmo := craParams.EntryPostOnlyTimeoutSec
			if tmo <= 0 {
				tmo = 300
			}
			req.LimitTimeoutMs = int64(tmo) * 1000
		}
	}
}

// requireLiveReady 实盘前置校验：策略声明 execution_mode=live，但拿不到交易所
// 凭证时直接报错并拒绝下单——绝不静默落到 paper 撮合（2026-12-01 口径：
// 实盘出问题就报错，不做自动回退）。
func (ctx *Context) requireLiveReady(cfg map[string]any, symbol string) error {
	em, _ := cfg["execution_mode"].(string)
	if em != "live" {
		return nil
	}
	if ex := ctx.resolveExchange(symbol); ex == "paper" {
		return fmt.Errorf("实盘下单失败：未配置交易所 API Key（symbol=%s），已阻止下单", symbol)
	}
	return nil
}

// resolveSignalQuantity determines the order quantity from strategy config or defaults.
func (ctx *Context) resolveSignalQuantity(signal model.Signal) float64 {
	if signal.Qty > 0 {
		return signal.Qty
	}
	// Try to find strategy config by id (signal.Strategy is the wrapped strategy id)
	configs := store.GetStrategyConfigs()
	for _, cfg := range configs {
		id, _ := cfg["id"].(string)
		if id != signal.Strategy {
			// signal.Strategy 通常是策略内部名（如 "macd"）而非配置 id，
			// 退而按 strategy_type 匹配，否则配置里的 quantity 永远不生效。
			if st, _ := cfg["strategy_type"].(string); st != signal.Strategy {
				continue
			}
		}
		// Check config_json for quantity/stake_amount
		if cj, ok := cfg["config_json"].(string); ok && cj != "" {
			var parsed map[string]any
			if json.Unmarshal([]byte(cj), &parsed) == nil {
				if v, ok := parsed["stake_amount"].(float64); ok && v > 0 {
					return v
				}
				if v, ok := parsed["quantity"].(float64); ok && v > 0 {
					return v
				}
				if v, ok := parsed["first_order_amount"].(float64); ok && v > 0 {
					return v
				}
				// 经典 CTA 策略的 USDT 本金键（MACD/EMA/RSI 等的 position_size）：
				// 此前不在识别列 → 兜底"余额 10%"，SOL 实例一单开出 $1 万
				// 名义（2026-10-04 实证），按现价折成基础币数量。
				if v, ok := parsed["position_size"].(float64); ok && v > 0 {
					if px := getLastPrice(signal.Symbol); px > 0 {
						return v / px
					}
					return v
				}
			}
		}
	}

	// Default: 10% of available USDT balance at market price
	acct := ctx.PortfolioManager.GetAccount("default")
	if acct == nil {
		return 0.01 // absolute fallback
	}
	usdtBal := acct.Balances["USDT"]
	if usdtBal == nil || usdtBal.Free <= 0 {
		return 0.01
	}
	price, synthetic := getLastPriceSource(signal.Symbol)
	if price <= 0 {
		return 0.01
	}
	// P0-1 合成价保护：行情不可用时实盘信号单不按假价格算量，返回 0 由上层跳过。
	if rejectIfSyntheticPrice(synthetic, ctx.resolveExchange(signal.Symbol)) != nil {
		ctx.Logger.Warn("实盘信号拦截（合成价保护）", "symbol", signal.Symbol)
		return 0
	}
	stake := usdtBal.Free * 0.1 // 10% of free USDT
	return stake / price
}

// resolveExchange determines which exchange to use for a symbol.
func (ctx *Context) resolveExchange(symbol string) string {
	// Check if Binance credentials exist
	apiKey, secret, _ := adapter.GetCredential("binance")
	if apiKey != "" && secret != "" {
		return "binance"
	}
	return "paper"
}

// placeCloseOrder 下平仓单。平仓属于收尾动作：若被 per-symbol 风控限频拦截，
// 冷却未过直接放弃会留下无主仓位（违背删除策略联动平仓口径），因此等待一个
// 最小间隔后重试一次；非限频错误原样上抛，交由既有 closeEmitted 重试/兜底链路。
func (ctx *Context) placeCloseOrder(req *order.Request) (*model.OrderData, error) {
	om := order.GetOrderManager()
	ord, err := om.PlaceOrder(req)
	if err == nil || !isOrderRateLimitErr(err) {
		return ord, err
	}
	interval := 500
	if ctx.RiskManager != nil {
		if cfg := ctx.RiskManager.Config(); cfg.MinOrderIntervalMs > 0 {
			interval = cfg.MinOrderIntervalMs
		}
	}
	if ctx.Logger != nil {
		ctx.Logger.Warn("平仓单撞限频，等待后重试", "symbol", req.Symbol, "wait_ms", interval)
	}
	time.Sleep(time.Duration(interval) * time.Millisecond)
	return om.PlaceOrder(req)
}

// isOrderRateLimitErr 识别风控 per-symbol 最小间隔（限频）拦截错误。
func isOrderRateLimitErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "rate limit") || strings.Contains(msg, "between orders")
}

// signalRunsOnPaper 判定信号所属策略是否跑在 paper 账户上：execution_mode 非
// live 一律强制 paper（与 applyStrategyExecConfig / closeMirroredPositions 同口径），
// 否则看解析出的交易所是否 paper。paper 场景下平仓以策略账本为准，live 仍以
// 交易所净仓为准。
func (ctx *Context) signalRunsOnPaper(signal model.Signal) bool {
	if cfg := findStrategyConfigForSignal(signal); cfg != nil {
		if em, _ := cfg["execution_mode"].(string); em != "live" {
			return true
		}
	}
	return isPaperExchangeName(ctx.resolveExchange(signal.Symbol))
}

// closePositionFromSignal closes the opposite position when a CLOSE signal is received.
// 平仓属降风险动作：整条路径不经 signalLiveGate 实盘总闸（与入场单分开），
// 总闸关闭/未解锁时也必须能退出仓位，防止故障锁死持仓。
func (ctx *Context) closePositionFromSignal(signal model.Signal) {
	var acct *model.AccountData
	if ctx.PortfolioManager != nil {
		acct = ctx.PortfolioManager.GetAccount("default")
	}
	// paper 是"账户级单本净持仓账"（一个 symbol 只有一个净头寸），本地组合镜像
	// 记的是这个账户的净仓，不是某个策略自己的仓：同一 paper 账户上若同时有
	// 两个策略持有同 symbol 的反向仓位，镜像只会留下轧差后的那一侧。
	// 所以 paper 场景下策略账本有净持仓时必须以账本为准（镜像只在账本为 0 时
	// 兜底），否则会拿 A 策略的减仓/清仓信号去平 B 策略的腿——2026-11-28 实测：
	// 临时验证策略持多 0.042427、账户净头寸是另一策略的 7.082 空单，"减仓 50%"
	// 被下成了 BUY+SHORT 买回空单（方向与数量全错）。live 保持原行为：
	// 交易所侧净仓才是真值，不能只按账本平。
	ledgerNet, _, ledgerErr := store.NetFilledByStrategy(signal.Strategy, signal.Symbol)
	useLedgerFirst := ledgerErr == nil && ledgerNet != 0 && ctx.signalRunsOnPaper(signal)

	closedAny := false
	if !useLedgerFirst && acct != nil {
		closedAny = ctx.closeMirroredPositions(signal, acct)
	}
	if closedAny {
		return
	}
	// 兜底：本地组合镜像没有该持仓（现货仓位不镜像/被交易所同步覆盖，
	// closePositionFromSignal 按 LONG/SHORT 键而现货成交按 BUY/SELL 键——
	// 两条键空间永不相遇），但策略成交账本有净持仓 → 按账本净额市价出场。
	// 没有这一步 CLOSE 信号会空转：引擎发出即复位为空仓，下一次入场形态
	// 又真买——无限买入直到余额耗尽（2026-10-01 用户质疑的正是这条路径）。
	// 部分平仓（CRA 尾单/首尾止盈、position_reduce 减仓）：0 < signal.Qty <
	// 净持仓时只平 signal.Qty，剩余仓位续存；否则全平（历史行为）。
	// H1 片（2026-10-09）：净额带符号——净空（<0，重启恢复的 swap 空单）按
	// BUY 买回平仓，与净多 SELL 对称（此前 qty>0 才处理，空单 CLOSE 空转）。
	if ledgerErr == nil && ledgerNet != 0 {
		net := ledgerNet
		closeSide := model.SideSell
		absNet := net
		if net < 0 {
			closeSide = model.SideBuy
			absNet = -net
		}
		closeQty := absNet
		partial := signal.Qty > 0 && signal.Qty < absNet
		if partial {
			closeQty = signal.Qty
		}
		ctx.Logger.Info("Close from strategy ledger",
			"strategy", signal.Strategy, "symbol", signal.Symbol, "qty", closeQty, "side", closeSide, "partial", partial)
		req := &order.Request{
			Symbol:    signal.Symbol,
			Side:      closeSide,
			OrderType: model.TypeMarket,
			Price:     0,
			Quantity:  closeQty,
			Exchange:  ctx.resolveExchange(signal.Symbol),
			ClientOID: clientOIDForSignal(signal),
			Source:    "signal:" + signal.Strategy,
		}
		// 与入场单同一配置语义：execution_mode 非 live 强制 paper；swap 策略
		// 补 MarketType/杠杆/方向（此前按现货锁 base 钱包——查错钱包）。
		if cfg := findStrategyConfigForSignal(signal); cfg != nil {
			applyStrategyExecConfig(req, cfg, signal)
			if err := ctx.requireLiveReady(cfg, signal.Symbol); err != nil {
				ctx.Logger.Error("实盘前置校验失败，已拒绝下单", "strategy", signal.Strategy, "symbol", signal.Symbol, "error", err.Error())
				ctx.fireSignalOrderRejected(req)
				return
			}
		}
		// 平仓单的持仓方向键按被平仓位方向钉死（BOTH 配置下 CLOSE 信号方向
		// 不含持仓信息，applyStrategyExecConfig 会默认 LONG——平空 BUY 必须
		// 带 SHORT 键，否则对冲模式下成交回报会把镜像账记错侧）。
		if req.MarketType == model.MarketSwap {
			if closeSide == model.SideBuy {
				req.PositionSide = model.PositionShort
			} else {
				req.PositionSide = model.PositionLong
			}
		}
		// paper 平仓按账户实际背书钳制：账本净额可能大于 paper 账户实际持仓
		// （恢复注入被钳/账户被重置/手工划转），超出部分永远平不掉——与其拒单
		// 空转，不如如实平掉可平部分；背书为零说明账户已无该仓位，直接跳过
		// （策略引擎已随信号复位为空仓，不会卡死）。多单背书=可卖 base/镜像
		// 多头；空单背书=镜像空头量，且买回需 quote 足额（按现价估，含手续费
		// 余量），不足时钳到买得起部分（如实减仓强过硬拒单）。
		if isPaperExchangeName(req.Exchange) {
			pe := paper.GetPaperExchange()
			var backing float64
			// 账户级净头寸与策略账本反向 → 该 symbol 上的仓属于别的策略
			// （paper 单本净账轧差），反向下单等于替别人开仓，直接跳过并留痕。
			if acctNet := pe.NetPositionQuantity(req.Symbol); (closeSide == model.SideSell && acctNet < 0) || (closeSide == model.SideBuy && acctNet > 0) {
				ctx.Logger.Warn("Ledger close skipped: paper account net position is opposite side",
					"strategy", signal.Strategy, "symbol", signal.Symbol,
					"ledger_qty", net, "account_net", acctNet, "side", closeSide)
				return
			}
			if closeSide == model.SideSell {
				base, _ := parseSymbolPair(req.Symbol)
				backing = pe.FreeBalance(base)
				if posQty := pe.NetPositionQuantity(req.Symbol); posQty > 0 && posQty < backing {
					backing = posQty
				}
			} else {
				if shortQty := -pe.NetPositionQuantity(req.Symbol); shortQty > 0 {
					backing = shortQty
				}
				if px := getLastPrice(req.Symbol); px > 0 && backing > 0 {
					if affordable := pe.FreeBalance("USDT") / (px * (1 + pe.FeeRate())); affordable < backing {
						backing = affordable
					}
				}
			}
			if backing <= 0 {
				ctx.Logger.Warn("Ledger close skipped: paper account holds no closable backing",
					"strategy", signal.Strategy, "symbol", signal.Symbol, "ledger_qty", net, "side", closeSide)
				return
			}
			if backing < closeQty {
				ctx.Logger.Warn("Ledger close clamped to paper account backing",
					"strategy", signal.Strategy, "symbol", signal.Symbol,
					"ledger_qty", net, "backing", backing, "side", closeSide)
				closeQty = backing
				req.Quantity = closeQty
			}
		}
		if ord, err := ctx.placeCloseOrder(req); err != nil {
			ctx.Logger.Warn("Ledger close order failed",
				"strategy", signal.Strategy, "symbol", signal.Symbol, "error", err.Error())
		} else {
			ctx.Logger.Info("Ledger close order placed", "order_id", ord.ID, "qty", closeQty, "side", closeSide, "partial", partial)
		}
	}
}

// closeMirroredPositions 按本地组合镜像平仓（原 closePositionFromSignal 主路径；paper 场景已降级为兜底，见上）。
func (ctx *Context) closeMirroredPositions(signal model.Signal, acct *model.AccountData) bool {
	closed := false
	exchange := ctx.resolveExchange(signal.Symbol)
	if cfg := findStrategyConfigForSignal(signal); cfg != nil {
		if em, _ := cfg["execution_mode"].(string); em != "live" {
			exchange = "paper"
		}
	}
	// Try both LONG and SHORT positions for this symbol
	for _, side := range []model.PositionSide{model.PositionLong, model.PositionShort} {
		posKey := portfolio.PositionKey(exchange, signal.Symbol+"-"+string(side))
		pos := acct.Positions[posKey]
		if pos == nil || pos.Quantity <= 0 {
			continue
		}
		// v1.2 减仓信号（AdjustTradePosition 负值经引擎 emit 的 CLOSE+Qty）：
		// 0 < signal.Qty < 持仓量 时部分平仓，否则全平。
		closeQty := pos.Quantity
		fullClose := true
		if signal.Qty > 0 && signal.Qty < pos.Quantity {
			closeQty = signal.Qty
			fullClose = false
		}
		// Place opposite order to close
		closeSide := model.SideSell
		if side == model.PositionShort {
			closeSide = model.SideBuy
		}
		req := &order.Request{
			Symbol:        signal.Symbol,
			Side:          closeSide,
			OrderType:     model.TypeMarket,
			Price:         0,
			Quantity:      closeQty,
			Exchange:      exchange,
			MarketType:    pos.MarketType,
			PositionSide:  side,
			Leverage:      pos.Leverage,
			MarginMode:    pos.MarginMode,
			ClosePosition: true,
			// 归属打标（同 handleStrategySignal）：出场单被拒/成交要路由回本策略
			//（closeEmitted 重试、重启仓位重建的净卖出轧差都靠它）；G1 手动
			// 操控信号带 ":manual:" 中缀（见 clientOIDForSignal）。
			ClientOID: clientOIDForSignal(signal),
		}
		ord, err := ctx.placeCloseOrder(req)
		if err != nil {
			ctx.Logger.Warn("Close position order failed", "symbol", signal.Symbol, "side", side, "error", err.Error())
			continue
		}
		ctx.Logger.Info("Position closed from signal", "symbol", signal.Symbol, "side", side, "qty", closeQty, "full", fullClose, "order_id", ord.ID)
		closed = true

		if fullClose {
			// Release displayed capital for this strategy since position is closed.
			ctx.releaseStrategyCapital(signal.Strategy)
		}
	}
	return closed
}

// updateStrategyCapitalFromOrder adds the estimated margin/cost of an opening order
// to the strategy's displayed initial_capital. This reflects real capital exposure
// once a position is opened.
func (ctx *Context) updateStrategyCapitalFromOrder(strategyID string, req *order.Request) {
	if strategyID == "" {
		return
	}
	cfg := store.GetStrategyConfig(strategyID)
	if cfg == nil {
		ctx.Logger.Warn("updateStrategyCapital: config not found", "strategy", strategyID)
		return
	}

	price := req.Price
	if price <= 0 {
		price = getLastPrice(req.Symbol)
	}
	if price <= 0 {
		ctx.Logger.Warn("updateStrategyCapital: no price", "strategy", strategyID,
			"symbol", req.Symbol, "reqPrice", req.Price)
		return
	}

	// 投入资金按名义价值口径、SET 语义维护（用户口径：1U 保证金×150 杠杆
	// =150U 投入，2026-09-16 用户明确）。不能用累加：CRA 重启后状态清零会
	// 重放首单，累加会让每次重启都虚增 +150；且持仓不归属策略，无法精确
	// 累计。平仓时 releaseStrategyCapital 归零。
	invested := price * req.Quantity

	cfg["initial_capital"] = invested
	cfg["current_equity"] = invested
	cfg["updated_at"] = float64(time.Now().UnixMilli())
	store.SetStrategyConfig(strategyID, cfg)
	store.PersistStrategyConfigs()
}

// releaseStrategyCapital resets displayed capital to zero when a strategy closes its position.
func (ctx *Context) releaseStrategyCapital(strategyID string) {
	if strategyID == "" {
		return
	}
	cfg := store.GetStrategyConfig(strategyID)
	if cfg == nil {
		return
	}
	cfg["initial_capital"] = 0.0
	cfg["current_equity"] = 0.0
	cfg["updated_at"] = float64(time.Now().UnixMilli())
	store.SetStrategyConfig(strategyID, cfg)
	store.PersistStrategyConfigs()
}

// runFundingSettlement periodically settles funding fees for tracked positions.
// Uses real funding rates from Binance futures API.
func (ctx *Context) runFundingSettlement() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for range ticker.C {
		if !risk.IsSettlementTime() {
			continue
		}

		positions := ctx.PortfolioManager.GetPositions()
		if len(positions) == 0 {
			continue
		}

		// Try to get real funding rates from Binance
		apiKey, secret, _ := adapter.GetCredential("binance")
		var fundingRates map[string]float64
		if apiKey != "" && secret != "" {
			binance := adapter.NewBinanceAdapter(apiKey, secret, false)
			if rates, err := binance.GetAllFundingRates(); err == nil {
				fundingRates = rates
			}
		}

		for _, pos := range positions {
			if pos.Quantity <= 0 {
				continue
			}
			currentPrice := getLastPrice(pos.Symbol)
			if currentPrice <= 0 {
				continue
			}

			// Use real funding rate if available, else fallback
			fundingRate := 0.0001 // fallback: 0.01% per 8h
			if fundingRates != nil {
				if rate, ok := fundingRates[pos.Symbol]; ok {
					fundingRate = rate
				}
			}

			ctx.FundingTracker.SettleFunding(pos.Symbol, currentPrice, fundingRate)
		}
	}
}

// initMetrics registers core application gauges and starts a background updater.
func (ctx *Context) initMetrics() {
	equityGauge := metrics.NewGauge("portfolio_equity_usdt", "Current portfolio equity in USDT")
	posGauge := metrics.NewGauge("portfolio_positions", "Number of open positions")
	stratGauge := metrics.NewGauge("strategies_active", "Number of active strategies")
	orderGauge := metrics.NewGauge("orders_pending", "Number of pending orders")

	reg := metrics.GetRegistry()
	reg.RegisterGauge(equityGauge)
	reg.RegisterGauge(posGauge)
	reg.RegisterGauge(stratGauge)
	reg.RegisterGauge(orderGauge)

	// Background updater (every 30s)
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			equityGauge.Set(ctx.PortfolioManager.TotalEquity())
			posGauge.Set(float64(len(ctx.PortfolioManager.GetPositions())))
			if ctx.StrategyEngine != nil {
				stratGauge.Set(float64(len(ctx.StrategyEngine.List())))
			}
			orderGauge.Set(float64(order.GetOrderManager().ActiveOrderCount()))
		}
	}()

	ctx.Logger.Info("Metrics initialized")
}

// calcLiquidationPrice estimates the liquidation price for a contract position.
// Uses Binance-style formula: LiqPrice = EntryPrice * (1 ± 1/Leverage ± MMRate)
// where MMRate is the maintenance margin rate (varies by position size).
func calcLiquidationPrice(entryPrice, leverage float64, side model.PositionSide) float64 {
	// Binance maintenance margin rate tiers (simplified)
	// Tier 1 (0-50K): 0.4%
	// Tier 2 (50K-250K): 0.5%
	// Tier 3 (250K+): 0.65%
	mmr := 0.004 // Tier 1 default

	if side == model.PositionLong {
		return entryPrice * (1 - 1/leverage + mmr)
	}
	return entryPrice * (1 + 1/leverage - mmr)
}

// WaitForShutdown blocks until SIGINT or SIGTERM is received.
func (ctx *Context) WaitForShutdown() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	ctx.Shutdown()
}
