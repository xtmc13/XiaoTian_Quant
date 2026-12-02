package handler

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xiaotian-quant/gateway/internal/app"
	"github.com/xiaotian-quant/gateway/internal/market"
	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/paper"
	"github.com/xiaotian-quant/gateway/internal/store"
	"github.com/xiaotian-quant/gateway/internal/strategy"
	"github.com/xiaotian-quant/gateway/internal/strategy/cra"
	"github.com/xiaotian-quant/gateway/internal/strategy/strategies"
)

// ── K线供给管 ──
// 币安 WS 不向事件总线推真实 K 线，吃 K 线（OnBar）的策略靠 KlineFeeder
// 轮询 REST 补齐：策略配置启动时为 symbol+timeframe 建轮询，停止时释放。
var (
	klineFeeder  *market.KlineFeeder
	klineFeedsMu sync.Mutex
	klineFeeds   = map[string][3]string{} // configID -> {symbol, interval, marketType}
)

// SetKlineFeeder 注入 K 线供给管（参考 SetGridService，main 启动时接线）。
func SetKlineFeeder(f *market.KlineFeeder) { klineFeeder = f }

// KlineFeederForEngine 返回已注入的 K 线供给管，供策略引擎接线
// （多周期 A7.1 / 动态 universe A7.3 的动态订阅与 handler 侧共用同一实例；
// feeder 内部引用计数，两侧独立记账互不干扰）。未注入时返回 nil。
func KlineFeederForEngine() *market.KlineFeeder { return klineFeeder }

// ensureKlineFeed 为配置 id 启动对应 symbol+timeframe 的 K 线轮询。
// symbol 用引擎实际订阅的 wrapped.Symbol()，保证事件 topic 与策略订阅一致。
// 返回供给管是否新起轮询（true=bus 侧即将回补历史 K 线；false=供给管已在跑，
// 需要调用方直接暖机策略，否则新策略要等下一根新闭合 K 线，最长一个周期）。
func ensureKlineFeed(id, symbol, timeframe, marketType string) bool {
	if klineFeeder == nil || symbol == "" {
		return false
	}
	interval := strings.TrimSpace(strings.ToLower(timeframe))
	if interval == "" {
		interval = "15m"
	}
	klineFeedsMu.Lock()
	klineFeeds[id] = [3]string{symbol, interval, marketType}
	klineFeedsMu.Unlock()
	return klineFeeder.EnsureSymbol(symbol, interval, marketType)
}

// releaseKlineFeed 停掉配置 id 的 K 线轮询（幂等）。
func releaseKlineFeed(id string) {
	klineFeedsMu.Lock()
	key, ok := klineFeeds[id]
	if ok {
		delete(klineFeeds, id)
	}
	klineFeedsMu.Unlock()
	if ok && klineFeeder != nil {
		klineFeeder.ReleaseSymbol(key[0], key[1], key[2])
	}
}

// persistStrategyConfigToDB 把策略配置写穿透到 SQLite，保证 DB 优先的
// 读取路径（GetStrategyConfigs 每次从 DB 重建）能立即看到 API 的变更。
// 失败仅记日志——JSON 文件仍是兜底。
func persistStrategyConfigToDB(item map[string]any) {
	rec := store.StrategyConfigRecordFromMap(item)
	if rec == nil || rec.ID == "" {
		return
	}
	if err := store.NewStrategyConfigRepo().UpsertAll([]*store.StrategyConfigRecord{rec}); err != nil {
		log.Printf("[strategy] persist to DB failed (id=%s): %v", rec.ID, err)
	}
}

func GetStrategyConfigs(c *gin.Context) {
	category := c.Query("category")
	status := c.Query("status")
	coin := c.Query("coin")
	stype := c.Query("type")
	kind := strings.ToLower(strings.TrimSpace(c.Query("kind")))
	if kind != "" && kind != "strategy" && kind != "bot" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "kind must be strategy or bot"})
		return
	}
	limit := 200
	offset := 0
	fmtScan(c.Query("limit"), &limit)
	fmtScan(c.Query("offset"), &offset)

	// GetStrategyConfigs returns a defensive copy, so no extra lock is needed here.
	configs := store.GetStrategyConfigs()
	items := make([]map[string]any, 0, len(configs))
	for _, v := range configs {
		items = append(items, v)
	}

	// 多用户越权防护：非 admin 只能看到本人 + 历史无属主(user_id=0)的配置。
	if uid, injected := ctxUserID(c); injected && !ctxIsAdmin(c) {
		kept := items[:0]
		for _, it := range items {
			if getInt64Of(it, "user_id") == 0 || getInt64Of(it, "user_id") == int64(uid) {
				kept = append(kept, it)
			}
		}
		items = kept
	}

	// bot 身份字段（bot_type/trading_config）不是 DB 列，DB 重建（ToMap）会
	// 丢弃；这里从 config_json 兜底恢复到顶层，保证 isBotItem 判别与机器人页
	// 数据在重启/重建后依然稳定。
	for _, it := range items {
		hydrateBotFields(it)
	}

	// 策略机器人（马丁/华尔街）与策略实验室共用存储。未指定 category 且未
	// 指定 kind 时默认排除机器人品类，避免两个页面数据互窜（向后兼容）。
	// 指定 kind 时由后端判别函数 isBotItem 精确分流，不再依赖 category 猜谜。
	if kind == "" {
		if category == "" {
			kept := items[:0]
			for _, it := range items {
				cat, _ := it["category"].(string)
				if cat == "martin" || cat == "wallstreet" {
					continue
				}
				kept = append(kept, it)
			}
			items = kept
		}
	}

	if category != "" {
		items = filterMap(items, "category", category)
	}
	if status != "" {
		items = filterMap(items, "status", status)
	}
	if coin != "" {
		items = filterMapContains(items, "coin", coin)
	}
	if stype != "" {
		items = filterMap(items, "strategy_type", stype)
	}

	// kind 分流：strategy=仅策略实验室（!isBotItem），bot=仅策略机器人。
	// market_type='futures' 的无 bot 标记合约策略归 strategy 侧——这是
	// 2026-09-17 用户反馈的回归点（前端 swap 启发式过滤漏 futures）。
	switch kind {
	case "strategy":
		kept := items[:0]
		for _, it := range items {
			if isBotItem(it) {
				continue
			}
			kept = append(kept, it)
		}
		items = kept
	case "bot":
		kept := items[:0]
		for _, it := range items {
			if !isBotItem(it) {
				continue
			}
			kept = append(kept, it)
		}
		items = kept
	}

	sort.Slice(items, func(i, j int) bool {
		a := getFloat(items[i], "updated_at", 0)
		b := getFloat(items[j], "updated_at", 0)
		return a > b
	})

	if offset > len(items) {
		offset = len(items)
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	items = items[offset:end]

	for _, it := range items {
		if configJSON, ok := it["config_json"].(string); ok {
			var config map[string]any
			if json.Unmarshal([]byte(configJSON), &config) == nil {
				it["config"] = config
			}
		}
	}
	if items == nil {
		items = []map[string]any{}
	}
	// Normalize field names to match frontend StrategyItem interface
	normalized := make([]map[string]any, 0, len(items))
	for _, it := range items {
		normalized = append(normalized, normalizeStrategyConfig(it))
	}
	c.JSON(http.StatusOK, normalized)
}

func GetStrategyConfig(c *gin.Context) {
	id := c.Param("id")
	item := store.GetStrategyConfig(id)
	if item == nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "not found"})
		return
	}
	if !requireOwner(c, getInt64Of(item, "user_id")) {
		return
	}
	hydrateBotFields(item)
	result := copyMap(item)
	if configJSON, ok := item["config_json"].(string); ok {
		var config map[string]any
		if json.Unmarshal([]byte(configJSON), &config) == nil {
			result["config"] = config
		}
	}
	c.JSON(http.StatusOK, normalizeStrategyConfig(result))
}

// runtimePriceSource 运行面板现价的第三级来源（生产 = app.LastPriceViaRESTForMarket：
// REST 短超时探针，不读 WS 缓存、不用合成假价）；抽成包级变量以便测试替换
// （与 gridPriceSource 同模式）。WS 新鲜缓存与 K 线收盘两档由
// resolveRuntimePrice 先行裁决，本档只在两者皆无时触发（典型=订阅表外
// symbol 的未运行策略）。
var runtimePriceSource = func(symbol, marketType string) float64 {
	return app.LastPriceViaRESTForMarket(symbol, marketType)
}

// GetStrategyRuntime 返回运行中策略的实时状态（运行面板数据源）：
// status=引擎内策略实例的 RuntimeStatus（未运行/不支持时为 null）、
// price=最新可得现价（WS ticker 缓存新鲜时取 WS；否则回落该策略工作周期
// K 线供给的最新收盘——WS 对未订阅/断连 symbol 会返回冻结残留值，2026-10-10
// 生产实证 SOLUSDT 面板价停在数小时前的旧值；两者皆无时 REST 短超时探针
// 兜底）、price_source=价格来源
// （ws/kline/rest，取不到价时不返回该键）、config=该策略 config_json 解析结果，
// 另附 next_add_distance_pct（下一档补仓距离）与 take_profit_distance_pct
// （静态止盈距离，可计算时才返回）。
func GetStrategyRuntime(c *gin.Context) {
	id := c.Param("id")
	item := store.GetStrategyConfig(id)
	if item == nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "not found"})
		return
	}
	if !requireOwner(c, getInt64Of(item, "user_id")) {
		return
	}

	var status map[string]any
	if eng := strategy.GetEngine(nil); eng != nil {
		if st, ok := eng.RuntimeStatus(id); ok {
			status = st
		}
	}

	sym := strings.ToUpper(strings.TrimSpace(getString(item, "symbol", "")))
	if sym == "" {
		if coin := strings.TrimSpace(getString(item, "coin", "")); coin != "" {
			sym = strings.ToUpper(coin) + "USDT"
		}
	}
	sym = canonicalEngineSymbol(sym, item)
	var ws freshPricer
	if appCtx := app.Get(); appCtx != nil && appCtx.BinanceWS != nil {
		ws = appCtx.BinanceWS
	}
	var md runtimeMarketData
	primaryTF := ""
	if eng := strategy.GetEngine(nil); eng != nil {
		md = eng.MarketData()
		primaryTF = strategyPrimaryTFOf(eng.Get(id))
	}
	price, priceSrc := resolveRuntimePrice(ws, md, primaryTF, sym)
	if price <= 0 && sym != "" {
		// 第三级兜底（M6 REST 探针）：WS 无新鲜缓存且引擎无该 symbol K 线时
		// （典型=订阅表外 symbol 的未运行策略），REST 短超时探针取交易所现价，
		// 取不到维持 0（合成假价绝不上面板）。
		if p := runtimePriceSource(sym, getString(item, "market_type", "spot")); p > 0 {
			price, priceSrc = p, "rest"
		}
	}

	// 持仓数量补真值：经典策略（MACD 等）的 RuntimeStatus 不发 position_qty
	// （曾把 500U 本金当数量展示——2026-10-04 实证），paper 实例按成交账本
	// 净持仓补，面板不再误显示本金。净额带符号（H1 片）：净空取绝对值，
	// 方向由策略 RuntimeStatus 的 direction 键展示。
	if status != nil {
		if _, ok := status["position_qty"]; !ok {
			if mode := strings.ToLower(getString(item, "execution_mode", getString(item, "mode", ""))); mode == "paper" {
				if sym != "" {
					if net, _, err := store.NetFilledByStrategy(id, sym); err == nil && (net > 1e-12 || net < -1e-12) {
						if net < 0 {
							net = -net
						}
						status["position_qty"] = net
					}
				}
			}
		}
	}

	config := map[string]any{}
	if cj, ok := item["config_json"].(string); ok && cj != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(cj), &parsed) == nil && parsed != nil {
			config = parsed
		}
	}

	resp := gin.H{
		"status": status,
		"price":  price,
		"config": config,
	}
	if priceSrc != "" {
		resp["price_source"] = priceSrc
	}
	if d, ok := computeNextAddDistance(status, config, price); ok {
		resp["next_add_distance_pct"] = d
	}
	if d, ok := computeTakeProfitDistance(status, config, price); ok {
		resp["take_profit_distance_pct"] = d
	}
	c.JSON(http.StatusOK, resp)
}

// ── 现价解析（2026-10-10 陈旧价根修）──

// wsPriceMaxStale 是 WS 价缓存的新鲜度上限：已订阅 symbol 在连接健康时
// ticker/trade 秒级推送，超过该窗口未更新即视为缓存冻结（断连/从未订阅），
// 现价回落到策略工作周期 K 线供给的最新收盘。
const wsPriceMaxStale = 2 * time.Minute

// freshPricer 抽象 WS 价缓存的新鲜读取（*exchange.BinanceWSStream 满足），
// 便于测试替身。
type freshPricer interface {
	GetPriceFresh(symbol string, maxStale time.Duration) float64
}

// resolveRuntimePrice 取运行面板"现价"的最新鲜来源：WS ticker 缓存新鲜优先；
// 否则回落该策略工作周期 K 线供给的最新收盘（kline_feeder 发布、引擎
// MarketData 累积的运行中策略 bar 序列）。md 为引擎 MarketData（ nil 表示
// 无 K 线源），primaryTF 为策略声明的工作周期（空=不过滤，取任意周期最新）。
// source 为 "ws"/"kline"/""。
func resolveRuntimePrice(ws freshPricer, md runtimeMarketData, primaryTF, sym string) (price float64, source string) {
	if sym == "" {
		return 0, ""
	}
	if ws != nil {
		if p := ws.GetPriceFresh(sym, wsPriceMaxStale); p > 0 {
			return p, "ws"
		}
	}
	if p, ok := latestKlineClose(md, primaryTF, sym); ok {
		return p, "kline"
	}
	return 0, ""
}

// runtimeMarketData 是引擎 MarketData 的最小读取面（*strategy.MarketData
// 满足），接口化便于测试替身/独立实例。
type runtimeMarketData interface {
	GetBar(symbol, tf string) (model.Bar, bool)
	LastBar(symbol string) (model.Bar, bool)
}

// latestKlineClose 取该 symbol 的最新闭合 K 线收盘：优先工作周期（primaryTF），
// 取不到回退任意周期最新一根。
func latestKlineClose(md runtimeMarketData, primaryTF, sym string) (float64, bool) {
	if md == nil {
		return 0, false
	}
	if primaryTF != "" {
		if bar, ok := md.GetBar(sym, primaryTF); ok && bar.Close > 0 {
			return bar.Close, true
		}
	}
	if bar, ok := md.LastBar(sym); ok && bar.Close > 0 {
		return bar.Close, true
	}
	return 0, false
}

// strategyPrimaryTFOf 取策略声明的工作周期（PrimaryTimeframer 可选接口；
// 未声明/未在引擎中运行返回空串，回落任意周期最新 K 线）。
func strategyPrimaryTFOf(s strategy.Strategy) string {
	if s == nil {
		return ""
	}
	if pt, ok := strategy.UnwrapStrategy(s).(strategy.PrimaryTimeframer); ok {
		return strings.ToLower(strings.TrimSpace(pt.PrimaryTimeframe()))
	}
	return ""
}

// computeNextAddDistance 计算现价到下一档未触发补仓档位的距离百分比。
// 在仓、有阶梯、有参考价（均价/入场价）且现价>0 才有意义，否则不返回。
func computeNextAddDistance(status, config map[string]any, price float64) (float64, bool) {
	if price <= 0 || status == nil {
		return 0, false
	}
	inPos, _ := status["in_position"].(bool)
	if !inPos {
		return 0, false
	}
	ladder, ok := config["add_positions"].([]any)
	if !ok || len(ladder) == 0 {
		return 0, false
	}
	ref := getFloat(status, "avg_entry_price", 0)
	if ref <= 0 {
		ref = getFloat(status, "entry_price", 0)
	}
	if ref <= 0 {
		return 0, false
	}
	side, _ := status["direction"].(string)
	filled := int(getFloat(status, "filled_orders", 0))
	// 当前价下方（做多）/上方（做空）最近的未触发档位。档位口径与 CRA 引擎
	// 同源（2026-10-10 H3）：order=N 对应第 N 次补仓——filled_orders=
	// PositionCount 含首单，已消费的补仓档是 order<filled，下一档=
	// order==filled（在途补仓仍显示为"下一档"，与旧口径展示行为一致）。
	best := 0.0
	found := false
	for _, it := range ladder {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		order := int(getFloat(m, "order", 0))
		if order < filled {
			continue // 已触发
		}
		spread := getFloat(m, "spread", 0)
		if spread <= 0 {
			continue
		}
		var tierPrice float64
		var dist float64
		if side == "short" {
			tierPrice = ref * (1 + spread)
			if tierPrice <= price {
				continue
			}
			dist = (tierPrice - price) / price * 100
		} else {
			tierPrice = ref * (1 - spread)
			if tierPrice >= price {
				continue
			}
			dist = (price - tierPrice) / price * 100
		}
		if !found || dist < best {
			best, found = dist, true
		}
	}
	return best, found
}

// computeTakeProfitDistance 静态止盈（tp_mode=static）下，现价到止盈目标价的
// 距离百分比；移动止盈（moving）没有固定目标价，不返回。
func computeTakeProfitDistance(status, config map[string]any, price float64) (float64, bool) {
	if price <= 0 || status == nil {
		return 0, false
	}
	if strings.ToLower(getString(config, "tp_mode", "")) != "static" {
		return 0, false
	}
	tpRatio := getFloat(config, "take_profit_ratio", 0)
	if tpRatio <= 0 {
		return 0, false
	}
	inPos, _ := status["in_position"].(bool)
	if !inPos {
		return 0, false
	}
	ref := getFloat(status, "avg_entry_price", 0)
	if ref <= 0 {
		ref = getFloat(status, "entry_price", 0)
	}
	if ref <= 0 {
		return 0, false
	}
	side, _ := status["direction"].(string)
	if side == "short" {
		target := ref * (1 - tpRatio)
		if target >= price {
			return 0, false
		}
		return (price - target) / price * 100, true
	}
	target := ref * (1 + tpRatio)
	if target <= price {
		return 0, false
	}
	return (target - price) / price * 100, true
}

func CreateStrategyConfig(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "invalid json"})
		return
	}

	// ── Validation ──
	name := getString(body, "name", "")
	if strings.TrimSpace(name) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "策略名称不能为空"})
		return
	}
	symbol := getString(body, "symbol", "")
	if symbol == "" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "交易对不能为空"})
		return
	}

	// ── 实盘安全闸（2026-09-17 用户要求加回实盘选项，但保留服务端总闸）──
	// execution_mode=live 仅在实盘开关开启时被接受；未开启一律 400。
	if strings.EqualFold(strings.TrimSpace(getString(body, "execution_mode", "")), "live") && !isLiveTradingEnabled() {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "实盘未开启：请先在服务端配置 trading.live_enabled: true（或 LIVE_TRADING_ENABLED=true / 管理员运行时解锁）后重启网关"})
		return
	}

	sid := shortUUID()
	nowTS := time.Now().UnixMilli()

	configJSON := "{}"
	if config, ok := body["config"].(map[string]any); ok && len(config) > 0 {
		mergeEngineSchedulingKeys(config, body)
		data, _ := json.Marshal(config)
		configJSON = string(data)
	} else if cj, ok := body["config_json"].(string); ok && cj != "" {
		configJSON = cj
	} else if flat := flattenCRAParams(body); len(flat) > 0 {
		// 部分入口（如指标 IDE）把 CRA 参数平铺在请求顶层且不带
		// config/config_json：收进 config_json，避免用户参数丢失。
		data, _ := json.Marshal(flat)
		configJSON = string(data)
	} else if flat := engineSchedulingKeys(body); len(flat) > 0 {
		// 只有 timeframes/schedule 等引擎级键的场景
		data, _ := json.Marshal(flat)
		configJSON = string(data)
	}

	item := map[string]any{
		"id":                sid,
		"user_id":           getUserID(c),
		"name":              strings.TrimSpace(name),
		"category":          getString(body, "category", ""),
		"strategy_type":     getString(body, "strategy_type", ""),
		"type":              getString(body, "strategy_type", ""),
		"strategy_name":     getString(body, "strategy_type", ""),
		"coin":              getString(body, "coin", ""),
		"config_json":       configJSON,
		"direction":         getString(body, "direction", ""),
		"trade_direction":   getString(body, "direction", ""),
		"leverage":          getFloat(body, "leverage", 1.0),
		"status":            "stopped",
		"pnl":               0.0,
		"total_pnl":         0.0,
		"total_pnl_percent": 0.0,
		"current_equity":    getFloat(body, "initial_capital", 0),
		"created_at":        float64(nowTS),
		"updated_at":        float64(nowTS),
		// ── Contract fields ──
		"market_type":     getString(body, "market_type", "spot"),
		"margin_mode":     getString(body, "margin_mode", "cross"),
		"symbol":          symbol,
		"timeframe":       getString(body, "timeframe", "15m"),
		"initial_capital": getFloat(body, "initial_capital", 0),
		"execution_mode":  getString(body, "execution_mode", ""),
		"mode":            getString(body, "execution_mode", ""),
		"strategy_mode":   getString(body, "execution_mode", ""),
		"group_id":        getString(body, "group_id", ""),
		"group_name":      getString(body, "group_name", ""),
		"indicator_name":  getString(body, "indicator_name", ""),
	}

	// "222 式"残废 payload 兜底：CRA 表单场景（及任何缺省入口）补全
	// strategy_type/category/execution_mode/direction，保证落库记录字段齐备。
	var payloadConfig map[string]any
	if cfg, ok := body["config"].(map[string]any); ok {
		payloadConfig = cfg
	}
	fillStrategyFieldDefaults(item, payloadConfig)

	// strategy_type 兜底后仍为空说明不是 CRA payload，维持原有拒绝行为。
	if getString(item, "strategy_type", "") == "" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "策略类型不能为空"})
		return
	}

	// ── 类型-参数防呆（P0-4）：显式类型与 CRA 特征键必须匹配 ──
	explicitType := strings.TrimSpace(getString(body, "strategy_type", "")) != ""
	if err := checkStrategyTypeConfigMatch(getString(item, "strategy_type", ""), mergedStrategyConfig(item, payloadConfig), explicitType); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}
	// ── 开仓指标选择器：indicator_params 合法化（宽松校验，非法 400）──
	if err := validateIndicatorParams(mergedStrategyConfig(item, payloadConfig)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}
	// ── 现货策略自定义键合法化 ──
	if err := validateSpotParams(mergedStrategyConfig(item, payloadConfig)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}
	// ── 策略级 protections 合法化（config_json["protections"]，非法拒绝写库）──
	if err := validateStrategyProtections(mergedStrategyConfig(item, payloadConfig)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}

	// ── 机器人身份持久化：strategy_mode/bot_type 不是 DB 列，必须写入
	// config_json 才能在 DB 重建后继续被 isBotItem 判别（根治互窜）。 ──
	if botType, isBot := botIdentityFromBody(body); isBot {
		if tc, ok := body["trading_config"]; ok && tc != nil {
			item["trading_config"] = tc
		}
		persistBotIdentity(item, botType)
	}

	store.SetStrategyConfig(sid, item)
	store.PersistStrategyConfigs()
	persistStrategyConfigToDB(item)
	resp := gin.H{"status": "ok", "id": sid}
	// forced_paper 仅在后端真实压回时返回（请求非 paper 且落库为 paper）；
	// 实盘总闸开启时 live 原样落库，不得误报。
	if req := strings.ToLower(strings.TrimSpace(getString(body, "execution_mode", ""))); req != "paper" && getString(item, "execution_mode", "") == "paper" {
		resp["forced_paper"] = true
	}
	c.JSON(http.StatusOK, resp)
}

// preservedConfigKeys 是「老前端不认识、重存会丢」的新增键。
// 背景（2026-12-01 实证）：手机浏览器缓存旧增加包，用户在编辑页点保存时整包
// config 不带这些键，服务端整体替换 config_json 后 open_macd_trigger /
// open_trend_ema_enabled 等被静默清空，策略悄悄退回「等收盘金叉」的旧口径。
// 规则：入参缺失 ⇒ 沿用库里的值；入参显式给了值（含 false / 0）⇒ 以入参为准，
// 保持 PUT 的整体替换语义。
var preservedConfigKeys = []string{
	"open_macd_trigger",
	"open_breakout_lookback",
	"open_trend_ema_enabled",
	"open_trend_ema_period",
	"open_trend_gate_mode",
	"reverse_tp_min_profit",
	"entry_pullback_enabled",
	"entry_pullback_ratio",
	"entry_pullback_timeout_sec",
}

func preserveRecentConfigKeys(incoming map[string]any, existingJSON string) {
	if incoming == nil || strings.TrimSpace(existingJSON) == "" {
		return
	}
	var existing map[string]any
	if err := json.Unmarshal([]byte(existingJSON), &existing); err != nil {
		return
	}
	for _, k := range preservedConfigKeys {
		if _, has := incoming[k]; has {
			continue
		}
		if v, ok := existing[k]; ok {
			incoming[k] = v
		}
	}
	// indicator_params.trend_ema 同理：老前端只回传它认识的那部分指标参数。
	if _, has := incoming["indicator_params"]; has {
		return
	}
	if v, ok := existing["indicator_params"]; ok {
		incoming["indicator_params"] = v
	}
}

func UpdateStrategyConfig(c *gin.Context) {
	id := c.Param("id")
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "invalid json"})
		return
	}
	item := store.GetStrategyConfig(id)
	if item == nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "not found"})
		return
	}
	if !requireOwner(c, getInt64Of(item, "user_id")) {
		return
	}
	// ── 实盘安全闸：Update 显式改 live 同样受总闸约束 ──
	if strings.EqualFold(strings.TrimSpace(getString(body, "execution_mode", "")), "live") && !isLiveTradingEnabled() {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "实盘未开启：请先在服务端配置 trading.live_enabled: true（或 LIVE_TRADING_ENABLED=true / 管理员运行时解锁）后重启网关"})
		return
	}
	// 先在别名同步前捕获机器人身份（execution_mode 同步会把 strategy_mode
	// 覆写成 'paper'）；config_json 是 DB 重建后的唯一持久载体，需先水合。
	hydrateBotFields(item)
	wasBot := isBotItem(item)
	for _, f := range []string{"name", "coin", "strategy_type", "direction", "leverage", "category", "market_type", "margin_mode", "symbol", "timeframe", "execution_mode", "initial_capital", "group_id", "group_name", "indicator_name"} {
		if v, ok := body[f]; ok {
			item[f] = v
		}
	}
	// Keep alias fields in sync
	if v, ok := body["strategy_type"]; ok {
		item["type"] = v
		item["strategy_name"] = v
	}
	if v, ok := body["direction"]; ok {
		item["trade_direction"] = v
	}
	if v, ok := body["execution_mode"]; ok {
		item["mode"] = v
		item["strategy_mode"] = v
	}
	if config, ok := body["config"].(map[string]any); ok {
		preserveRecentConfigKeys(config, getString(item, "config_json", ""))
		mergeEngineSchedulingKeys(config, body)
		data, _ := json.Marshal(config)
		item["config_json"] = string(data)
	} else if cj, ok := body["config_json"].(string); ok {
		item["config_json"] = cj
	} else if flat := engineSchedulingKeys(body); len(flat) > 0 {
		// 仅带引擎级键（timeframes/schedule）的更新：合并进既有 config_json
		merged := map[string]any{}
		if cj := getString(item, "config_json", ""); cj != "" {
			_ = json.Unmarshal([]byte(cj), &merged)
		}
		mergeEngineSchedulingKeys(merged, body)
		data, _ := json.Marshal(merged)
		item["config_json"] = string(data)
	}
	// 编辑是修复历史残废记录（如 "222"）的入口：合并后同样做缺省补全。
	var payloadConfig map[string]any
	if cfg, ok := body["config"].(map[string]any); ok {
		payloadConfig = cfg
	}
	fillStrategyFieldDefaults(item, payloadConfig)

	// ── 类型-参数防呆（P0-4）：以合并后的类型/config 为准 ──
	explicitType := strings.TrimSpace(getString(body, "strategy_type", "")) != ""
	if err := checkStrategyTypeConfigMatch(getString(item, "strategy_type", ""), mergedStrategyConfig(item, payloadConfig), explicitType); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}
	// ── 开仓指标选择器：indicator_params 合法化 ──
	if err := validateIndicatorParams(mergedStrategyConfig(item, payloadConfig)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}
	// ── 现货策略自定义键合法化 ──
	if err := validateSpotParams(mergedStrategyConfig(item, payloadConfig)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}
	// ── 策略级 protections 合法化（config_json["protections"]，非法拒绝写库）──
	if err := validateStrategyProtections(mergedStrategyConfig(item, payloadConfig)); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}

	// ── 机器人身份保留/刷新：执行别名字段同步会把 strategy_mode 覆写成
	// execution_mode('paper')，这里对机器人记录恢复 'bot' 标记。 ──
	botType, isBotInBody := botIdentityFromBody(body)
	if isBotInBody || wasBot {
		if tc, ok := body["trading_config"]; ok && tc != nil {
			item["trading_config"] = tc
		}
		if botType == "" {
			botType = getString(item, "bot_type", "")
		}
		persistBotIdentity(item, botType)
	}

	item["updated_at"] = float64(time.Now().UnixMilli())
	// 版本快照钩子：写库前自动打"更新前"快照（失败仅记日志，不影响更新）。
	// 必须放在 SetStrategyConfig 之前——SetStrategyConfig 在 db 可用时本身
	// 就直写 strategy_configs，晚于它快照拍到的就是新状态。
	autoSnapshotStrategyVersion(id, "自动快照（更新前）")
	store.SetStrategyConfig(id, item)
	store.PersistStrategyConfigs()
	persistStrategyConfigToDB(item)
	// 策略级 protections 热重载：运行中的策略按新 config_json 重建/清除
	refreshStrategyProtection(id, item)
	// 参数热重载（保存即生效）：杠杆/首单金额/止盈止损等只在 Start 时快照进
	// 内存，只写库会让运行中的实例继续按旧参数下单（实证：改杠杆后首单名义
	// 仍按旧值算，被本地 MIN_NOTIONAL 拦掉）。空仓立即重建，持仓则挂起等平仓。
	go ReloadStrategyAfterUpdate(id)
	resp := gin.H{"status": "ok"}
	if em, ok := body["execution_mode"].(string); ok && strings.ToLower(strings.TrimSpace(em)) != "paper" && getString(item, "execution_mode", "") == "paper" {
		resp["forced_paper"] = true
	}
	c.JSON(http.StatusOK, resp)
}

// mergeEngineSchedulingKeys 把请求顶层的引擎级键（A7.1 多周期 timeframes、
// A7.2 调度 schedule、轮动候选池 symbols/universe 相关键）并入 config map，
// 让 buildStrategyParams 透传给策略。已存在的键不覆盖。
func mergeEngineSchedulingKeys(config, body map[string]any) {
	for k, v := range engineSchedulingKeys(body) {
		if _, exists := config[k]; !exists {
			config[k] = v
		}
	}
}

// engineSchedulingKeys 提取请求体里的引擎级调度/universe 键。
func engineSchedulingKeys(body map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"timeframes", "schedule", "watchlist", "universe_refresh_bars"} {
		if v, ok := body[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

// flattenCRAParams collects CRA parameter keys that some entry points flatten
// into the request body top level (instead of nesting them under config).
func flattenCRAParams(body map[string]any) map[string]any {
	flat := map[string]any{}
	for _, k := range craFormMarkers {
		if v, ok := body[k]; ok {
			flat[k] = v
		}
	}
	return flat
}

// craFormMarkers are config keys that identify a CRA parameter payload
// (web CRAParamForm). A config carrying any of these keys is treated as a CRA
// config even when strategy_type is missing ("222 式"残废 payload).
var craFormMarkers = []string{
	"first_order_amount", "first_order_multiplier", "add_positions",
	"tp_mode", "take_profit_method", "moving_take_profit_tiers", "enable_add_position",
}

// craParamKeys 是 cra.ParseCRAParams 消费的完整键集（params.go 每个 numFloat/
// strVal/boolVal/numInt/parse* 读取点）。startStrategyInEngine 的参数注册表
// 过滤对"携带 CRA 特征键的参数包"按本集合放行——support_rebound/liquidity_heat
// 等 hasCRAKeys 策略的 registry 不含这些键，只放行 craFormMarkers 会让
// take_profit_ratio/profit_callback/stop_loss_*/trade_count_mode/loop_count/
// first_order_price/waterfall_* 等在 Start 前被静默丢弃（止盈比/止损比退回
// 默认值，stop_loss_ratio>0 自动启用止损的语义失效）。新增 CRA 键时必须同步
// 本集合（与 params.go ParseCRAParams 的读取清单一一对应）。
var craParamKeys = []string{
	// 开仓/循环
	"first_order_price", "first_order_amount", "first_order_multiplier",
	"trade_count_mode", "loop_count",
	// 补仓
	"enable_add_position", "order_count", "add_positions",
	// 止盈
	"take_profit_method", "tp_mode", "take_profit_ratio", "profit_callback",
	"moving_take_profit_tiers",
	// 开仓指标（含选择器新键）
	"open_macd_enabled", "open_macd_period",
	"open_counter_ema_enabled", "open_counter_ema_period",
	"open_trend_ema_enabled", "open_trend_ema_period",
	"open_indicator", "indicator_params",
	// 补仓指标
	"add_macd_enabled", "add_macd_period", "add_ema_enabled", "add_ema_period",
	// 风控/止损
	"waterfall_enabled", "waterfall_protection",
	"stop_loss_enabled", "stop_loss_type", "stop_loss_ratio",
	"stop_loss_amount", "stop_loss_price",
	// 反向止盈/止损
	"reverse_take_profit_period", "reverse_stop_loss",
	// 燃烧
	"burn_global_enabled", "burn_global_threshold", "burn_global_close_ratio",
	"burn_dual_enabled", "burn_dual_threshold",
	// 合约杂项
	"open_double", "follow_trend", "online_order_limit", "leverage",
	"direction", "market_type", "position_side", "margin_mode", "selected_exchanges",
}

// craCompatibleTypes 是接受 CRA 参数包的策略类型：cra_contract/cra_spot 及
// 后端启动时映射到 CRA 引擎的全部前端别名（见 mapCRAFactory）。参数防呆以
// 这个集合为准——集合外类型（macd/rsi/trend/ScriptStrategy 等纯指标或脚本
// 策略）携带 CRA 特征键即视为错配，防止保存"残废配置"（运行时按参数注册表
// 过滤，CRA 参数被静默丢弃）。
var craCompatibleTypes = map[string]bool{
	"cra_contract": true,
	"cra_spot":     true,
	// mapCRAFactory spotTypes
	"martin_trend":   true,
	"wallstreet":     true,
	"aggressive":     true,
	"conservative":   true,
	"high_frequency": true,
	// mapCRAFactory contractTypes
	"trend_long":          true,
	"trend_short":         true,
	"counter_stable":      true,
	"counter_safe":        true,
	"head_tail_arbitrage": true,
	// 支撑回踩反弹：信号态自制，仓位管理复用 CRA 补仓/移动止盈（见
	// strategies.SupportReboundStrategy 的 hasCRAKeys 模式判定）。
	"support_rebound": true,
	// 流动性热力扫反：信号态自制（流动性池/扫反包），仓位管理复用 CRA
	// （池触发补仓/CRA 止盈，现货无止损——strategies.LiquidityHeatStrategy）。
	"liquidity_heat": true,
}

// checkStrategyTypeConfigMatch 类型-参数防呆：
//   - CRA 特征键 + 非 CRA 类型 → 400（残废配置拦截）；
//   - 显式 CRA 类型缺少 first_order_amount(≥1) 或 add_positions → 400。
//
// explicitType 表示请求体显式携带 strategy_type。反向（CRA 类型缺参）校验
// 只在显式声明类型时做：推断路径（"222 式"缺 strategy_type、按 CRA 特征键
// 兜底 cra_*）要保留默认补全行为，不能被 400 卡死。
func checkStrategyTypeConfigMatch(stype string, cfg map[string]any, explicitType bool) error {
	stype = strings.ToLower(strings.TrimSpace(stype))
	if stype == "" {
		return nil
	}
	if craCompatibleTypes[stype] {
		if !explicitType {
			return nil
		}
		if getFloat(cfg, "first_order_amount", 0) <= 0 {
			return fmt.Errorf("参数与策略类型不匹配：%s 策略需要 first_order_amount（首单金额>0）", stype)
		}
		addDisabled := false
		if v, ok := cfg["enable_add_position"].(bool); ok && !v {
			addDisabled = true
		}
		if s, ok := cfg["enable_add_position"].(string); ok && (s == "false" || s == "0") {
			addDisabled = true
		}
		if !addDisabled {
			if add, ok := cfg["add_positions"].([]any); !ok || len(add) == 0 {
				return fmt.Errorf("参数与策略类型不匹配：%s 策略需要 add_positions 补仓梯子（或显式关闭补仓）", stype)
			}
		}
		return nil
	}
	for _, k := range craFormMarkers {
		if _, ok := cfg[k]; ok {
			return fmt.Errorf("参数与策略类型不匹配：补仓/移动止盈参数仅适用于 cra_contract/cra_spot 及其模板类型，不适用于 %s", stype)
		}
	}
	return nil
}

// validateIndicatorParams 对 config 里的 indicator_params（开仓指标选择器）
// 做宽松合法化：不是 JSON 对象、已知数值字段非正数、custom 缺 code_id/name
// 一律 400。合法则透传落库（与 cra.ParseCRAParams 的校验口径一致）。
func validateIndicatorParams(cfg map[string]any) error {
	v, exists := cfg["indicator_params"]
	if !exists || v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("indicator_params 必须是 JSON 对象")
	}
	if err := cra.ValidateIndicatorParams(m); err != nil {
		return err
	}
	return nil
}

// validateSpotParams 现货策略自定义参数键宽松校验（price_lower 存在即视为
// 现货参数包）：区间/格数/每格金额/手续费率正数与边界，区间 lower<upper。
// 现货表单同时写引擎认识的 CRA 键（first_order_amount=每格金额、
// order_count=格数、add_positions 等差 ladder），本校验只拦明显非法值。
func validateSpotParams(cfg map[string]any) error {
	if _, exists := cfg["price_lower"]; !exists {
		return nil
	}
	num := func(key string) (float64, bool) {
		v, ok := cfg[key]
		if !ok || v == nil {
			return 0, false
		}
		f, ok := v.(float64)
		return f, ok
	}
	if lower, ok := num("price_lower"); ok && lower <= 0 {
		return fmt.Errorf("现货价格区间下限必须为正数")
	}
	if lower, ok1 := num("price_lower"); ok1 {
		if upper, ok2 := num("price_upper"); ok2 && upper <= lower {
			return fmt.Errorf("现货价格区间上限必须大于下限")
		}
	}
	if n, ok := num("grid_count"); ok && (n < 2 || n > 200) {
		return fmt.Errorf("现货格数必须在 2-200 之间")
	}
	if n, ok := num("per_grid_amount"); ok && n < 1 {
		return fmt.Errorf("现货每格金额必须≥1")
	}
	if n, ok := num("fee_rate"); ok && n < 0 {
		return fmt.Errorf("现货手续费率不能为负数")
	}
	if lm, ok := cfg["loop_mode"].(string); ok && lm != "" && lm != "single" && lm != "cycle" {
		return fmt.Errorf("现货循环模式必须是 single 或 cycle")
	}
	return nil
}

// mergedStrategyConfig 解析 item.config_json 并用 payloadConfig（请求体携带的
// config）覆盖，得到"保存后将生效"的参数视图。
func mergedStrategyConfig(item, payloadConfig map[string]any) map[string]any {
	cfg := map[string]any{}
	if cj, ok := item["config_json"].(string); ok && cj != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(cj), &parsed) == nil {
			for k, v := range parsed {
				cfg[k] = v
			}
		}
	}
	for k, v := range payloadConfig {
		cfg[k] = v
	}
	return cfg
}

// craContractMarketTypes are market_type values denoting a contract strategy.
var craContractMarketTypes = map[string]bool{"swap": true, "futures": true, "margin": true}

// fillStrategyFieldDefaults backfills the identity fields every persisted
// strategy record must carry. Only empty fields are filled; explicit values
// pass through untouched.
//
// Defaults for the CRA form scenario: strategy_type cra_contract/cra_spot,
// category futures/spot, direction long. execution_mode always defaults to
// paper — 安全红线：空 execution_mode 会让信号单直连真实交易所
// （见 app/context.go 的 signal → order 管线）。
func fillStrategyFieldDefaults(item map[string]any, payloadConfig map[string]any) {
	cfg := map[string]any{}
	for k, v := range payloadConfig {
		cfg[k] = v
	}
	if cj, ok := item["config_json"].(string); ok && cj != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(cj), &parsed) == nil {
			for k, v := range parsed {
				if _, exists := cfg[k]; !exists {
					cfg[k] = v
				}
			}
		}
	}

	isContract := craContractMarketTypes[strings.ToLower(getString(item, "market_type", ""))] ||
		craContractMarketTypes[strings.ToLower(getString(cfg, "market_type", ""))]
	if cat := strings.ToLower(getString(item, "category", "")); cat == "contract" || cat == "futures" {
		isContract = true
	}
	if getFloat(item, "leverage", 0) > 1 || getFloat(cfg, "leverage", 0) > 1 {
		isContract = true
	}

	isCRA := false
	for _, k := range craFormMarkers {
		if _, ok := cfg[k]; ok {
			isCRA = true
			break
		}
	}

	if getString(item, "strategy_type", "") == "" && isCRA {
		if isContract {
			item["strategy_type"] = "cra_contract"
		} else {
			item["strategy_type"] = "cra_spot"
		}
	}
	if getString(item, "category", "") == "" {
		if isContract {
			item["category"] = "futures"
		} else {
			item["category"] = "spot"
		}
	}
	// 安全红线：一切下单默认 paper。execution_mode=live 如实保留——保存侧
	// 有 400 闸（Create/Update），加载侧不再静默压回（2026-10-11 事故：重启
	// 丢失运行时解锁后 live 被压回 paper，用户以为实盘在跑而币安无仓）；
	// live 策略的信号单在下单时由实盘总闸拦截并回传拒绝事件。signal 等
	// 非法直连值仍压回 paper 并留痕。将来收紧/放宽实盘时应只改总闸。
	em := strings.ToLower(getString(item, "execution_mode", ""))
	switch {
	case em == "":
		item["execution_mode"] = "paper"
	case em != "paper" && em != "live":
		log.Printf("[strategy] execution_mode=%s 已压回 paper（安全红线，非法取值）: id=%v name=%v type=%v",
			em, item["id"], item["name"], item["strategy_type"])
		item["execution_mode"] = "paper"
	}
	if getString(item, "direction", "") == "" {
		switch d := strings.ToLower(getString(cfg, "direction", "")); d {
		case "long", "short", "dual":
			item["direction"] = d
		default:
			item["direction"] = "long"
		}
	}
	// Keep alias fields in sync with the resolved values.
	if v := getString(item, "strategy_type", ""); v != "" {
		item["type"] = v
		item["strategy_name"] = v
	}
	if v := getString(item, "execution_mode", ""); v != "" {
		item["mode"] = v
		item["strategy_mode"] = v
	}
	if v := getString(item, "direction", ""); v != "" {
		item["trade_direction"] = v
	}
}

func DeleteStrategyConfig(c *gin.Context) {
	id := c.Param("id")
	item := store.GetStrategyConfig(id)
	if item == nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "not found"})
		return
	}
	if !requireOwner(c, getInt64Of(item, "user_id")) {
		return
	}
	// 与批量删除对齐：先停引擎实例、释放多周期 feed 与订阅，再删配置，避免
	// 运行期残留已删策略的 goroutine / feed 订阅。
	stopStrategyInEngine(id)
	// 撤销该策略名下未成交 paper 挂单、平掉模拟盘净持仓（不留无主仓位）。
	releaseStrategyPaperPositions(id, item)
	if !store.DeleteStrategyConfig(id) {
		c.JSON(http.StatusNotFound, gin.H{"detail": "not found"})
		return
	}
	store.PersistStrategyConfigs()
	if err := store.NewStrategyConfigRepo().Delete(id); err != nil {
		log.Printf("[strategy] delete from DB failed (id=%s): %v", id, err)
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// batchItemResult 是批量操作的单条结果（P1-8 汇总 toast 数据源）。
type batchItemResult struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func BatchStartConfigs(c *gin.Context) {
	var body map[string]any
	c.ShouldBindJSON(&body)
	ids := getStringSlice(body, "ids")
	nowTS := float64(time.Now().UnixMilli())
	results := make([]batchItemResult, 0, len(ids))
	started, failed := 0, 0
	for _, sid := range ids {
		item := store.GetStrategyConfig(sid)
		if item == nil {
			failed++
			results = append(results, batchItemResult{ID: sid, OK: false, Error: "策略不存在"})
			continue
		}
		if !ownsResource(c, getInt64Of(item, "user_id")) {
			failed++
			results = append(results, batchItemResult{ID: sid, OK: false, Error: "无权操作该策略"})
			continue
		}
		// D2 在线单量限制：与单条 Start 同口径，超限记失败不阻断其他条目。
		if err := enforceOnlineOrderLimit(sid, item); err != nil {
			failed++
			results = append(results, batchItemResult{ID: sid, Name: getString(item, "name", ""), OK: false, Error: err.Error()})
			continue
		}
		if err := startStrategyInEngine(sid, item); err != nil {
			failed++
			results = append(results, batchItemResult{ID: sid, Name: getString(item, "name", ""), OK: false, Error: err.Error()})
			continue
		}
		started++
		item["status"] = "running"
		item["updated_at"] = nowTS
		store.SetStrategyConfig(sid, item)
		results = append(results, batchItemResult{ID: sid, Name: getString(item, "name", ""), OK: true})
	}
	store.PersistStrategyConfigs()
	c.JSON(http.StatusOK, gin.H{"status": "ok", "results": results, "started": started, "failed": failed})
}

func BatchStopConfigs(c *gin.Context) {
	var body map[string]any
	c.ShouldBindJSON(&body)
	ids := getStringSlice(body, "ids")
	nowTS := float64(time.Now().UnixMilli())
	results := make([]batchItemResult, 0, len(ids))
	stopped, failed := 0, 0
	for _, sid := range ids {
		item := store.GetStrategyConfig(sid)
		if item == nil {
			failed++
			results = append(results, batchItemResult{ID: sid, OK: false, Error: "策略不存在"})
			continue
		}
		if !ownsResource(c, getInt64Of(item, "user_id")) {
			failed++
			results = append(results, batchItemResult{ID: sid, OK: false, Error: "无权操作该策略"})
			continue
		}
		stopStrategyInEngine(sid)
		item["status"] = "stopped"
		item["updated_at"] = nowTS
		store.SetStrategyConfig(sid, item)
		stopped++
		results = append(results, batchItemResult{ID: sid, Name: getString(item, "name", ""), OK: true})
	}
	store.PersistStrategyConfigs()
	c.JSON(http.StatusOK, gin.H{"status": "ok", "results": results, "stopped": stopped, "failed": failed})
}

func BatchCloseConfigs(c *gin.Context) {
	var body map[string]any
	c.ShouldBindJSON(&body)
	ids := getStringSlice(body, "ids")
	nowTS := float64(time.Now().UnixMilli())
	closed := 0
	for _, sid := range ids {
		item := store.GetStrategyConfig(sid)
		if item == nil {
			continue
		}
		if !ownsResource(c, getInt64Of(item, "user_id")) {
			continue
		}
		stopStrategyInEngine(sid)
		item["status"] = "stopped"
		item["closed_at"] = nowTS
		item["updated_at"] = nowTS
		store.SetStrategyConfig(sid, item)
		closed++
	}
	store.PersistStrategyConfigs()
	c.JSON(http.StatusOK, gin.H{"status": "ok", "closed": closed})
}

func BatchDeleteConfigs(c *gin.Context) {
	var body map[string]any
	c.ShouldBindJSON(&body)
	ids := getStringSlice(body, "ids")
	deleted := 0
	for _, sid := range ids {
		item := store.GetStrategyConfig(sid)
		if item == nil {
			continue
		}
		if !ownsResource(c, getInt64Of(item, "user_id")) {
			continue
		}
		stopStrategyInEngine(sid)
		releaseStrategyPaperPositions(sid, item)
		store.DeleteStrategyConfig(sid)
		deleted++
	}
	store.PersistStrategyConfigs()
	c.JSON(http.StatusOK, gin.H{"status": "ok", "deleted": deleted})
}

// ResumeRunningStrategiesLoop 进程启动后恢复所有 status=running 的策略（断点续跑），
// 之后每 60s 复查一次（防御启动时行情/组件未就绪导致的恢复失败）。
// 此前服务器每次重启后策略都处于"DB 说 running、引擎是空"的假死状态。
func ResumeRunningStrategiesLoop() {
	startPendingReloadLoop()
	resume := func() {
		for _, item := range store.GetStrategyConfigs() {
			if getString(item, "status", "") != "running" {
				continue
			}
			id := getString(item, "id", "")
			if id == "" {
				continue
			}
			// 已在引擎中运行的策略不是"假死"，直接跳过。
			// startStrategyInEngine 会先停再启（供用户手动重启用），
			// 若对它每 60s 调用一次，等于每分钟重启全部策略——每次重启
			// 都触发即时开单信号，把风控每日单量限额打爆并跳熔断。
			if eng := strategy.GetEngine(nil); eng != nil && eng.Get(id) != nil {
				continue
			}
			if err := startStrategyInEngine(id, item); err != nil {
				if !strings.Contains(err.Error(), "already registered") {
					log.Printf("[strategy] resume %s (%s) failed: %v", id, getString(item, "name", ""), err)
				}
				continue
			}
			log.Printf("[strategy] resumed %s (%s)", id, getString(item, "name", ""))
		}
	}
	resume()
	ticker := time.NewTicker(60 * time.Second)
	for range ticker.C {
		resume()
	}
}

func StartStrategyConfig(c *gin.Context) {
	id := c.Param("id")
	item := store.GetStrategyConfig(id)
	if item == nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "not found"})
		return
	}
	if !requireOwner(c, getInt64Of(item, "user_id")) {
		return
	}
	// D2 在线单量限制（币富 #32）：CRA 合约实例的跨交易对总量闸，按同一用户
	// 名下 running 的 CRA 合约实例数多/空分列校验；上限值来自风控中心风控
	// 参数（全局，2026-10-10 自策略级 config_json 迁入）。
	if err := enforceOnlineOrderLimit(id, item); err != nil {
		c.JSON(http.StatusConflict, gin.H{"detail": err.Error()})
		return
	}
	if err := startStrategyInEngine(id, item); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": err.Error()})
		return
	}
	item["status"] = "running"
	item["updated_at"] = float64(time.Now().UnixMilli())
	store.SetStrategyConfig(id, item)
	store.PersistStrategyConfigs()
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func StopStrategyConfig(c *gin.Context) {
	id := c.Param("id")
	item := store.GetStrategyConfig(id)
	if item == nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "not found"})
		return
	}
	if !requireOwner(c, getInt64Of(item, "user_id")) {
		return
	}
	stopStrategyInEngine(id)
	item["status"] = "stopped"
	item["updated_at"] = float64(time.Now().UnixMilli())
	store.SetStrategyConfig(id, item)
	store.PersistStrategyConfigs()
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// filterParamsForStrategy 按策略参数注册表过滤启动参数：只保留 registry
// 声明的键 + 引擎级键（symbol/timeframe/timeframes/schedule——策略要靠它们
// 识别交易对、声明多周期供给（A7.1）与计划调度（A7.2）；market_type/category
// 是执行语义键——经典指标策略靠它判定现货只做多钳制（M9），缺失会把现货
// 策略当合约双向跑）。registry 为 nil（CRA 引擎等无注册表策略）不过滤。
// CRA 仓位管理键（support_rebound/liquidity_heat 等声明 hasCRAKeys 的策略）：
// 不在各策略 registry 里，但 Start 靠键存在性激活 CRA 模式——被过滤会让
// CRA 静默不生效（222 实证：配置全套 CRA 键，运行时 cra_enabled=False，
// 补仓/移动止盈从未真正跑过）。参数包带任一 CRA 特征键即按 craParamKeys
// 全集放行（M7：此前只放行 7 个特征键 + order_count，take_profit_ratio/
// profit_callback/stop_loss_*/trade_count_mode/loop_count/first_order_price/
// waterfall_* 被静默丢弃，引擎拿到的全是默认值——support_rebound 配
// stop_loss_ratio=5% 启动后止损从未生效）。
func filterParamsForStrategy(s strategy.Strategy, params map[string]any) map[string]any {
	registry := s.GetParameters()
	if registry == nil {
		return params
	}
	engineKeys := map[string]bool{"symbol": true, "timeframe": true, "timeframes": true, "schedule": true, "market_type": true, "category": true}
	filtered := make(map[string]any)
	for _, p := range registry.All() {
		if v, ok := params[p.Name]; ok {
			filtered[p.Name] = v
		}
	}
	for k, v := range params {
		if engineKeys[strings.ToLower(k)] {
			filtered[k] = v
		}
	}
	craPack := false
	for _, k := range craFormMarkers {
		if _, ok := params[k]; ok {
			craPack = true
			break
		}
	}
	if craPack {
		for _, k := range craParamKeys {
			if v, ok := params[k]; ok {
				filtered[k] = v
			}
		}
	}
	if v, ok := params["order_count"]; ok {
		filtered["order_count"] = v
	}
	return filtered
}

// startStrategyInEngine registers and starts a strategy instance in the engine.
func startStrategyInEngine(id string, item map[string]any) error {
	strategyType, _ := item["strategy_type"].(string)
	if strategyType == "" {
		// Fallback: try bot_type for frontend-created bot strategies
		strategyType, _ = item["bot_type"].(string)
	}
	if strategyType == "" {
		return fmt.Errorf("strategy_type not set")
	}

	eng := strategy.GetEngine(nil)
	if eng == nil {
		return fmt.Errorf("strategy engine not initialized")
	}

	// If already registered with this id, stop and unregister first
	releaseKlineFeed(id)
	if existing := eng.Get(id); existing != nil {
		_ = eng.Stop(id)
		_ = eng.Unregister(id)
	}

	// Map CRA frontend strategy types to unified backend factories.
	factoryName := strategyType
	if mapped, ok := mapCRAFactory(strategyType, item); ok {
		factoryName = mapped
	}

	// Create strategy instance from factory
	s := strategy.StrategyFactory(factoryName)
	if s == nil {
		return fmt.Errorf("unknown strategy type: %s", strategyType)
	}

	// Wrap with config id as unique name
	wrapped := strategy.WrapStrategy(id, s)

	// Build params from config
	params := buildStrategyParams(item)

	// Normalize the Binance symbol to its canonical uppercase form so the
	// engine subscription topic, the strategy symbol, and the K线供给管
	// publish topic all agree.
	if sym, ok := params["symbol"].(string); ok {
		params["symbol"] = canonicalEngineSymbol(sym, params)
	}

	// Filter params to only those accepted by the strategy's parameter registry.
	// CRA-style configs carry many frontend fields that indicator strategies do not declare.
	params = filterParamsForStrategy(s, params)

	// 策略级 protections（config_json["protections"]，hyperopt epoch 回写）：
	// 配置非法拒绝启动——静默裸奔比明确报错更危险。
	protMgr, err := strategyProtectionManagerFromConfig(item)
	if err != nil {
		return err
	}

	// Register and start
	// 重启仓位重建：把本地账本净持仓注入 Start 参数，由策略在 Start 清态
	// 之后、暖机重放之前自行恢复（恢复若发生在 Start 之前会被清态抹掉，
	// 若晚于重放开始则已重复入场——2026-10-01 实证两败）。见 liquidity_heat
	// Start 收尾的 restored_position_qty 处理。
	// H1 片（2026-10-09）：闸门从"仅净多"扩展为带符号净额——净多 net>0 恢复
	// 多单，净空 net<0（swap 空单：先 SELL 开仓）恢复空单，方向随账本符号经
	// restored_position_side 注入；现货策略无空单语义，负净额拒绝注入并 WARN。
	if _, isRestorer := strategy.UnwrapStrategy(wrapped).(strategy.PositionRestorer); isRestorer {
		if sym, _ := params["symbol"].(string); sym != "" {
			if net, vwap, err := store.NetFilledByStrategy(id, sym); err != nil {
				log.Printf("[strategy] %s 仓位重建查询失败: %v", id, err)
			} else if net != 0 {
				side := "long"
				absNet := net
				if net < 0 {
					side = "short"
					absNet = -net
				}
				// 现货/无合约语义策略拒绝空单注入（账本出现负净额本身即异常：
				// 超卖/污染），WARN 留痕、空仓起步——绝不把空单当多单恢复。
				if net < 0 && !strategyContractCapable(factoryName, item) {
					log.Printf("[strategy] %s 仓位重建拒绝: %s 账本净额 %.6f 为净空，但策略非合约语义（现货无空单），空仓起步", id, sym, net)
				} else {
					injectQty := absNet
					inject := true
					// paper 模式：恢复注入必须有 paper 账户真实背书（平仓单
					// 的 OMS 资金锁查 paper 账户账本，与引擎状态无关）——按方向
					// 取背书（多单=free base/镜像多头，空单=镜像空头）钳制注入量；
					// 背书为零则不注入、策略空仓起步，引擎状态与账户严格一致
					// （2026-10-08 实锤：无背书注入让策略卡死在"有仓位但平不掉"）。
					// live 模式维持账本净额口径不动。
					if em, _ := item["execution_mode"].(string); em != "live" {
						if q, ok := clampRestoredQtyByPaperBacking(sym, net); ok {
							if q < absNet {
								log.Printf("[strategy] %s 仓位重建钳制: %s 账本净额 %.6f → paper 账户背书 %.6f", id, sym, net, q)
							}
							injectQty = q
							// 空单买平需 quote 支付（开空回款已在账户）：回款被
							// 抽干到不足以按成本价买回时如实 WARN（不钳量——钳小
							// 注入只会让账户空头残留失控；价格上行超成本的补仓
							// 缺口同理只在日志如实可见）。
							if side == "short" && vwap > 0 {
								if freeQuote := paper.GetPaperExchange().FreeBalance("USDT"); freeQuote < q*vwap {
									log.Printf("[strategy] %s 仓位重建风险: %s 空单 %.6f 的买平约需 %.2f USDT（按成本价 %.2f 估），paper 账户可用仅 %.2f——价格上行时平仓单可能被余额锁拒", id, sym, q, q*vwap, vwap, freeQuote)
								}
							}
						} else {
							backingDesc := "可卖"
							if side == "short" {
								backingDesc = "空头镜像"
							}
							log.Printf("[strategy] %s 仓位重建跳过: %s 账本净额 %.6f 但 paper 账户无%s背书，策略空仓起步", id, sym, net, backingDesc)
							inject = false
						}
					}
					if inject {
						params["restored_position_qty"] = injectQty
						params["restored_position_vwap"] = vwap
						params["restored_position_side"] = side
						// 分档重建（CRA 尾单/首尾止盈的各档成本）：逐笔成交明细一并
						// 注入，策略支持分档时按成交时间重放（cra RebuildLotsFromFills）；
						// 不消费该键的策略走聚合 qty/vwap 兜底，行为不变。
						// 注入量被钳时逐笔明细之和大于注入量，分档重放会超出背书——
						// 降级为聚合（合成单档），量与背书严格一致。
						if fills, ferr := store.FilledOrdersByStrategy(id, sym); ferr != nil {
							log.Printf("[strategy] %s 逐笔成交查询失败（分档重建降级为聚合）: %v", id, ferr)
						} else if len(fills) > 0 {
							// 本轮持仓起始成交时刻：逐笔升序按账本净量找「由 0 转非 0」
							// 的那一笔，注入 restored_position_open_time 供 CRA 的「在仓
							// 时长」重启后按真实成交时刻续算（不拿配置更新时间冒充）。
							// 该时刻与是否降级为聚合重建无关（账本时刻是真值），故先算先注。
							netFill := 0.0
							openTs := 0.0
							for _, f := range fills {
								prevNet := netFill
								if strings.EqualFold(f.Side, "BUY") {
									netFill += f.Filled
								} else {
									netFill -= f.Filled
								}
								if math.Abs(prevNet) < 1e-9 && math.Abs(netFill) >= 1e-9 {
									openTs = f.UpdatedAt
								}
							}
							if openTs > 0 {
								params["restored_position_open_time"] = openTs
							}
							// 注入量被钳时逐笔之和大于背书，分档重放会超出背书，只注入时刻。
							if injectQty >= absNet {
								list := make([]any, 0, len(fills))
								for _, f := range fills {
									// G1：client_oid ":manual:" 中缀透传手动补仓标记，
									// 重放恢复 Manual 档（重启后手动单依然不推自动阶梯）。
									list = append(list, map[string]any{
										"side": f.Side, "qty": f.Filled, "price": f.AvgFillPrice,
										"manual": strings.Contains(f.ClientOID, ":manual:"),
										"time":   f.UpdatedAt,
									})
								}
								params["restored_fills"] = list
							}
						}
					}
				}
			}
		}
	}
	if err := eng.Register(wrapped); err != nil {
		return fmt.Errorf("register strategy: %w", err)
	}
	if protMgr != nil {
		eng.SetStrategyProtectionManager(id, protMgr)
	}
	if err := eng.Start(id, params); err != nil {
		_ = eng.Unregister(id) // Unregister 一并释放策略级 protection manager
		return fmt.Errorf("start strategy: %w", err)
	}
	marketType := "spot"
	if strategyContractCapable(factoryName, item) {
		marketType = "swap"
	}
	// 实时行情订阅随策略扩展：WS 启动列表只覆盖少数硬编码币种，其余 symbol
	// 的 tick 永不到达——CRA 防瀑布（OnTick）与运行面板现价对它们失效。
	// 启动时确保策略 symbol 已订阅（连接中动态 SUBSCRIBE，断线并入重连订阅表）。
	if a := app.Get(); a != nil && a.BinanceWS != nil {
		a.BinanceWS.EnsureSymbol(wrapped.Symbol(), marketType)
	}
	// 引擎订阅的 topic 是 wrapped.Symbol()（Start 应用参数后的值），
	// K 线供给管必须按同一 symbol 发布，策略的 OnBar 才收得到。
	timeframe, _ := item["timeframe"].(string)
	if fresh := ensureKlineFeed(id, wrapped.Symbol(), timeframe, marketType); !fresh {
		// 供给管已在运行（其他策略共用），不会有历史回补推给本策略。
		// 直接喂最近 100 根已闭合 K 线暖机（H4 统一口径）：实现 Warmupper
		// 的策略只养指标序列、不动持仓状态（虚持仓/PendingAddCount 虚挂
		// 修复——此前直调 OnBar 丢弃信号但状态已迁移）；未实现的策略维持
		// 原样直调 OnBar，信号丢弃，实盘信号等下一根真实 K 线。
		if klineFeeder != nil {
			if bars, err := klineFeeder.RecentClosedBars(wrapped.Symbol(), timeframe, 100, marketType); err == nil && len(bars) > 0 {
				w, isWarmupper := strategy.UnwrapStrategy(wrapped).(strategy.Warmupper)
				for _, b := range bars {
					if isWarmupper {
						w.OnWarmupBar(b)
					} else {
						_, _ = wrapped.OnBar(b, nil)
					}
				}
				log.Printf("[KlineFeed] direct warmup %d bars for strategy %s (%s %s)",
					len(bars), id, wrapped.Symbol(), timeframe)
			}
		}
	}
	return nil
}

// mapCRAFactory maps frontend CRA strategy types to the unified backend factories.
func mapCRAFactory(strategyType string, item map[string]any) (string, bool) {
	spotTypes := map[string]bool{
		"martin_trend":   true,
		"wallstreet":     true,
		"aggressive":     true,
		"conservative":   true,
		"high_frequency": true,
	}
	contractTypes := map[string]bool{
		"trend_long":          true,
		"trend_short":         true,
		"counter_stable":      true,
		"counter_safe":        true,
		"high_frequency":      true,
		"head_tail_arbitrage": true,
	}
	if spotTypes[strategyType] {
		// high_frequency is ambiguous: use category/market_type if available.
		if strategyType == "high_frequency" {
			if isContractCategory(item) {
				return "cra_contract", true
			}
		}
		return "cra_spot", true
	}
	if contractTypes[strategyType] {
		return "cra_contract", true
	}
	return "", false
}

func isContractCategory(item map[string]any) bool {
	if v, ok := item["category"].(string); ok {
		return v == "contract"
	}
	if v, ok := item["market_type"].(string); ok {
		return v == "swap" || v == "futures" || v == "margin"
	}
	return false
}

// isBotItem 判定一条配置是否属于"策略机器人"（vs 策略实验室）。这是后端
// 唯一的归属判别口径，前端不再用 market_type 启发式猜谜：
//   - strategy_mode/mode == 'bot'（含 DB 往返后的别名）；
//   - 存在 bot_type（顶层，或 trading_config.bot_type —— map 或 JSON 串均可，
//     或 config_json 解析结果里的 bot_type）。
//   - category ∈ {martin, wallstreet}（历史机器人品类）。
func isBotItem(it map[string]any) bool {
	// CRA 壳策略（现货/合约策略管理创建）永远归策略侧——即使带 bot 标记
	// （历史暗道保存的 顺势多444/333 等）。用户明确：机器人页只留真机器人，
	// 策略实例全部在策略管理页。须放在 bot 标记判定之前。
	switch strings.ToLower(getString(it, "strategy_type", getString(it, "type", ""))) {
	case "cra_contract", "cra_spot":
		return false
	}
	if strings.EqualFold(getString(it, "strategy_mode", ""), "bot") {
		return true
	}
	if strings.EqualFold(getString(it, "mode", ""), "bot") {
		return true
	}
	if getString(it, "bot_type", "") != "" {
		return true
	}
	if cfg, ok := it["config"].(map[string]any); ok && getString(cfg, "bot_type", "") != "" {
		return true
	}
	if tc := getString(it, "trading_config", ""); tc != "" {
		var m map[string]any
		if json.Unmarshal([]byte(tc), &m) == nil && getString(m, "bot_type", "") != "" {
			return true
		}
	}
	if tc, ok := it["trading_config"].(map[string]any); ok && getString(tc, "bot_type", "") != "" {
		return true
	}
	switch strings.ToLower(getString(it, "category", "")) {
	case "martin", "wallstreet":
		return true
	}
	return false
}

// hydrateBotFields 从 config_json 解析结果把 bot_type/trading_config 兜底恢
// 复到顶层。bot 身份字段不是 DB 列：SetStrategyConfig 落库走
// StrategyConfigRecordFromMap（白名单列），DB 重建（ToMap）后顶层丢失，
// 但 config_json 是持久载体，创建时已把 bot 标记写入其中。
func hydrateBotFields(it map[string]any) {
	if getString(it, "bot_type", "") != "" && it["trading_config"] != nil {
		return
	}
	cj, ok := it["config_json"].(string)
	if !ok || cj == "" {
		return
	}
	var cfg map[string]any
	if json.Unmarshal([]byte(cj), &cfg) != nil || cfg == nil {
		return
	}
	if getString(it, "bot_type", "") == "" {
		if bt, ok := cfg["bot_type"].(string); ok && bt != "" {
			it["bot_type"] = bt
		}
	}
	if it["trading_config"] == nil {
		if tc, ok := cfg["trading_config"]; ok && tc != nil {
			it["trading_config"] = tc
		}
	}
}

// botIdentityFromBody 从创建/更新请求体提取 bot 身份：
// strategy_mode=='bot'、顶层 bot_type、或 trading_config.bot_type 任一命中
// 即视为机器人配置，返回 (botType, true)。
func botIdentityFromBody(body map[string]any) (string, bool) {
	botType := getString(body, "bot_type", "")
	if botType == "" {
		if tc, ok := body["trading_config"].(map[string]any); ok {
			botType = getString(tc, "bot_type", "")
		}
	}
	isBot := strings.EqualFold(getString(body, "strategy_mode", ""), "bot") || botType != ""
	return botType, isBot
}

// persistBotIdentity 把 bot 身份写进 item：顶层 bot_type + strategy_mode/mode
// 置 'bot'（execution_mode 仍按安全红线保存为 paper），并合入 config_json —
// config_json 是 DB 重建后唯一可靠的身份载体。
func persistBotIdentity(item map[string]any, botType string) {
	if botType != "" {
		item["bot_type"] = botType
	}
	item["strategy_mode"] = "bot"
	item["mode"] = "bot"
	cj := getString(item, "config_json", "")
	cfg := map[string]any{}
	if cj != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(cj), &parsed) == nil && parsed != nil {
			cfg = parsed
		}
	}
	if botType != "" {
		if _, exists := cfg["bot_type"]; !exists {
			cfg["bot_type"] = botType
		}
	}
	if _, exists := cfg["trading_config"]; !exists {
		if tc, ok := item["trading_config"]; ok && tc != nil {
			cfg["trading_config"] = tc
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return
	}
	item["config_json"] = string(data)
}

// stopStrategyInEngine stops and unregisters a strategy from the engine.
func stopStrategyInEngine(id string) {
	releaseKlineFeed(id)
	eng := strategy.GetEngine(nil)
	if eng == nil {
		return
	}
	_ = eng.Stop(id)
	_ = eng.Unregister(id)
}

// releaseStrategyPaperPositions 停引擎后、删配置前，撤销该策略名下未成交的 paper
// 挂单并平掉模拟盘净持仓。模拟盘是实盘前准备工作，删除策略不留无主仓位/挂单；
// 平仓/撤单回报经 OnOrderUpdate 闭包自动回写台账与账本。live 凭证订单不在此联动。
func releaseStrategyPaperPositions(id string, item map[string]any) {
	sym := strings.ToUpper(strings.TrimSpace(getString(item, "symbol", "")))
	if sym == "" {
		if coin := strings.TrimSpace(getString(item, "coin", "")); coin != "" {
			sym = strings.ToUpper(coin) + "USDT"
		}
	}
	sym = canonicalEngineSymbol(sym, item)
	if appCtx := app.Get(); appCtx != nil {
		appCtx.CloseAndCancelStrategyPositions(id, sym)
	}
}

// canonicalEngineSymbol 归一化引擎订阅用的交易对：大写、去分隔符；
// 配置只给裸币名（如 "SOL" 且与 coin 字段一致）时补 USDT 成对——否则
// 币安 K 线/行情订阅会以 Invalid symbol 失败，策略收不到任何 bar。
// 非加密切口（无 coin 字段，如美股代码）保持原样，不擅自补后缀。
func canonicalEngineSymbol(symbol string, params map[string]any) string {
	s := strings.ToUpper(strings.TrimSpace(symbol))
	s = strings.NewReplacer("/", "", "-", "", "_", "").Replace(s)
	if s == "" {
		return s
	}
	for _, q := range []string{"USDT", "USDC", "BUSD", "FDUSD", "TUSD", "DAI", "USDP"} {
		if strings.HasSuffix(s, q) {
			return s
		}
	}
	coin, _ := params["coin"].(string)
	coin = strings.ToUpper(strings.TrimSpace(coin))
	if coin != "" && s == coin {
		return s + "USDT"
	}
	return s
}

// buildStrategyParams extracts strategy parameters from a config item.
func buildStrategyParams(item map[string]any) map[string]any {
	params := make(map[string]any)

	// Copy basic fields
	for _, key := range []string{"symbol", "coin", "direction", "leverage", "category", "market_type", "margin_mode", "timeframe", "execution_mode", "initial_capital"} {
		if v, ok := item[key]; ok {
			params[key] = v
		}
	}

	// Parse config_json
	if cj, ok := item["config_json"].(string); ok && cj != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(cj), &parsed) == nil {
			for k, v := range parsed {
				params[k] = v
			}
		}
	}

	// Ensure symbol is set
	if params["symbol"] == nil || params["symbol"] == "" {
		if coin, ok := params["coin"].(string); ok && coin != "" {
			params["symbol"] = coin + "USDT"
		} else {
			params["symbol"] = "BTCUSDT"
		}
	}

	// ── Contract fields from config_json ──
	if params["market_type"] == nil || params["market_type"] == "" {
		params["market_type"] = "spot"
	}
	if params["margin_mode"] == nil || params["margin_mode"] == "" {
		params["margin_mode"] = "cross"
	}
	// Extract position_side from direction
	if direction, ok := params["direction"].(string); ok {
		switch direction {
		case "long":
			params["position_side"] = "LONG"
		case "short":
			params["position_side"] = "SHORT"
		case "dual", "both":
			params["position_side"] = "BOTH"
		}
	}

	return params
}

func GetStrategyLogs(c *gin.Context) {
	sid := c.Query("strategy_id")
	limit := 200
	fmtScan(c.Query("limit"), &limit)
	logs := *store.GetLogsStore()
	if sid != "" {
		// 越权防护：已登录用户只能读本人(或无属主)策略的日志
		if _, injected := ctxUserID(c); injected {
			if item := store.GetStrategyConfig(sid); item != nil {
				if !requireOwner(c, getInt64Of(item, "user_id")) {
					return
				}
			}
		}
		logs = filterMap(logs, "strategy_id", sid)
	} else if _, injected := ctxUserID(c); injected && !ctxIsAdmin(c) {
		// 全量日志：过滤掉属他人策略的日志（策略已删除的宽松放行）
		filtered := make([]map[string]any, 0, len(logs))
		for _, l := range logs {
			item := store.GetStrategyConfig(getString(l, "strategy_id", ""))
			if item != nil && !ownsResource(c, getInt64Of(item, "user_id")) {
				continue
			}
			filtered = append(filtered, l)
		}
		logs = filtered
	}
	if len(logs) > limit {
		logs = logs[len(logs)-limit:]
	}
	if logs == nil {
		logs = []map[string]any{}
	}
	c.JSON(http.StatusOK, logs)
}

func ClearStrategyLogs(c *gin.Context) {
	sid := c.Query("strategy_id")
	if _, injected := ctxUserID(c); injected && sid != "" {
		// 越权防护：不能清他人策略的日志
		if item := store.GetStrategyConfig(sid); item != nil {
			if !requireOwner(c, getInt64Of(item, "user_id")) {
				return
			}
		}
	}
	logs := store.GetLogsStore()
	if sid != "" {
		var filtered []map[string]any
		for _, l := range *logs {
			if getString(l, "strategy_id", "") != sid {
				filtered = append(filtered, l)
			}
		}
		*logs = filtered
	} else if _, injected := ctxUserID(c); injected && !ctxIsAdmin(c) {
		// 全量清空：只清本人(或无属主)策略的日志，保留他人日志
		var filtered []map[string]any
		for _, l := range *logs {
			item := store.GetStrategyConfig(getString(l, "strategy_id", ""))
			if item != nil && !ownsResource(c, getInt64Of(item, "user_id")) {
				filtered = append(filtered, l)
			}
		}
		*logs = filtered
	} else {
		*logs = nil
	}
	store.PersistStrategyLogs()
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func GetTemplates(c *gin.Context) {
	category := c.DefaultQuery("category", "spot")
	limit := 200
	fmtScan(c.Query("limit"), &limit)

	userID := getUserID(c)
	items, err := store.GetStrategyTemplateRepo().List(userID, category, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "failed to list templates"})
		return
	}
	result := make([]map[string]any, 0, len(items))
	for _, rec := range items {
		result = append(result, rec.ToMap())
	}
	if result == nil {
		result = []map[string]any{}
	}
	c.JSON(http.StatusOK, result)
}

func CreateTemplate(c *gin.Context) {
	var data map[string]any
	if err := c.ShouldBindJSON(&data); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "invalid json"})
		return
	}
	userID := getUserID(c)
	name := getString(data, "strategy_name", getString(data, "name", ""))
	if strings.TrimSpace(name) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "template name required"})
		return
	}
	defaultConfig := "{}"
	if dc, ok := data["default_config"]; ok {
		switch v := dc.(type) {
		case string:
			defaultConfig = v
		default:
			b, _ := json.Marshal(v)
			defaultConfig = string(b)
		}
	}
	rec := &store.StrategyTemplateRecord{
		UserID:            userID,
		Name:              strings.TrimSpace(name),
		Category:          getString(data, "category", "spot"),
		StrategyType:      getString(data, "strategy_type", ""),
		Description:       getString(data, "description", ""),
		DefaultConfigJSON: defaultConfig,
	}
	if err := store.GetStrategyTemplateRepo().Create(rec); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "failed to create template"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "id": rec.ID})
}

func DeleteTemplate(c *gin.Context) {
	id := c.Param("id")
	userID := getUserID(c)
	deleted, err := store.GetStrategyTemplateRepo().Delete(id, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "failed to delete template"})
		return
	}
	if !deleted {
		c.JSON(http.StatusNotFound, gin.H{"detail": "Template not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// getUserID extracts the authenticated user ID from the Gin context.
func getUserID(c *gin.Context) int64 {
	if v, ok := c.Get("user_id"); ok {
		switch val := v.(type) {
		case int:
			return int64(val)
		case int64:
			return val
		case float64:
			return int64(val)
		}
	}
	return 0
}

// ── Helpers ──

func filterMap(items []map[string]any, key, val string) []map[string]any {
	var result []map[string]any
	for _, item := range items {
		if v, ok := item[key].(string); ok && v == val {
			result = append(result, item)
		}
	}
	return result
}

func filterMapContains(items []map[string]any, key, val string) []map[string]any {
	var result []map[string]any
	for _, item := range items {
		if v, ok := item[key].(string); ok && strings.Contains(strings.ToLower(v), strings.ToLower(val)) {
			result = append(result, item)
		}
	}
	return result
}

func copyMap(src map[string]any) map[string]any {
	dst := make(map[string]any)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func getStringSlice(m map[string]any, key string) []string {
	if arr, ok := m[key].([]any); ok {
		var result []string
		for _, v := range arr {
			if s, ok := v.(string); ok {
				result = append(result, s)
			}
		}
		return result
	}
	return nil
}

func shortUUID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// GetStrategyParamDefs returns parameter definitions for a strategy type.
// Used by the frontend to render dynamic configuration forms.
func GetStrategyParamDefs(c *gin.Context) {
	strategyType := c.Query("type")
	if strategyType == "" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "type query param required"})
		return
	}

	// CRA 策略的前端表单由 CRAParamForm 统一渲染，不需要动态参数定义。
	craTypes := map[string]bool{
		"cra_contract":        true,
		"cra_spot":            true,
		"martin_trend":        true,
		"wallstreet":          true,
		"aggressive":          true,
		"conservative":        true,
		"high_frequency":      true,
		"high_flat":           true,
		"counter_stable":      true,
		"counter_safe":        true,
		"head_tail_arbitrage": true,
		"dual_burn":           true,
		"global_burn":         true,
		"trend_long":          true,
		"trend_short":         true,
	}
	if craTypes[strategyType] {
		c.JSON(http.StatusOK, gin.H{"type": strategyType, "params": []map[string]any{}})
		return
	}

	var defs []map[string]any

	switch strategyType {
	case "breakout", "trend", "custom":
		s := strategies.NewBreakoutStrategy()
		defs = s.ParamDefs()
	case "ema_cross", "ema_follow", "ema_counter", "ema_follow_trend", "ema_counter_trend", "ema_spot":
		s := strategies.NewEMACrossStrategy()
		defs = s.ParamDefs()
	case "macd", "macd_golden", "macd_death", "macd_spot_long":
		s := strategies.NewMACDStrategy()
		defs = s.ParamDefs()
	case "rsi":
		s := strategies.NewRSIStrategy()
		defs = s.ParamDefs()
	case "bollinger_bands":
		s := strategies.NewBollingerBandsStrategy()
		defs = s.ParamDefs()
	case "atr_trailing_stop":
		s := strategies.NewATRTrailingStopStrategy()
		defs = s.ParamDefs()
	case "dual_thrust":
		s := strategies.NewDualThrustStrategy()
		defs = s.ParamDefs()
	case "smart_money":
		defs = SmartMoneyParamDefs()
	case "renko":
		s := strategies.NewRenkoStrategy()
		defs = s.ParamDefs()
	case "grid_trading", "grid":
		s := strategies.NewGridTradingStrategy()
		defs = s.ParamDefs()
	case "arbitrage", "head_tail_arb":
		s := strategies.NewArbitrageStrategy()
		defs = s.ParamDefs()
	case "market_making":
		s := strategies.NewMarketMakingStrategy()
		defs = s.ParamDefs()
	case "martingale", "dca":
		s := strategies.NewMartingaleStrategy()
		defs = s.ParamDefs()
	case "universe_rotation":
		defs = strategies.NewUniverseRotationStrategy().ParamDefs()
	case "support_rebound":
		defs = strategies.NewSupportReboundStrategy().ParamDefs()
	case "liquidity_heat":
		defs = strategies.NewLiquidityHeatStrategy().ParamDefs()
	case "trend_long_mt":
		defs = strategies.NewTrendLongStrategy().ParamDefs()
	case "trend_short_mt":
		defs = strategies.NewTrendShortStrategy().ParamDefs()
	// AI Bot marketplace aliases (registered in cmd/server/main.go)
	case "optimus", "mono_optimus", "noah":
		s := strategies.NewGridTradingStrategy()
		defs = s.ParamDefs()
	case "cyberbot", "mono_cyberbot":
		s := strategies.NewRSIStrategy()
		defs = s.ParamDefs()
	case "crypto_future", "ai_alpha_futures", "alt_volatility":
		s := strategies.NewDualThrustStrategy()
		defs = s.ParamDefs()
	case "ai_alpha":
		s := strategies.NewEMACrossStrategy()
		defs = s.ParamDefs()
	case "terminator_volatility":
		s := strategies.NewATRTrailingStopStrategy()
		defs = s.ParamDefs()
	case "trade_holder":
		s := strategies.NewMartingaleStrategy()
		defs = s.ParamDefs()
	case "ml":
		defs = []map[string]any{
			{"name": "model_id", "type": "string", "required": true, "description": "已训练的ML模型ID"},
			{"name": "symbol", "type": "symbol", "required": true, "description": "交易对"},
			{"name": "interval", "type": "interval", "required": true, "description": "K线周期"},
			{"name": "predict_threshold", "type": "float", "default": 0.001, "description": "预测阈值，预测值超过此绝对值时开仓"},
			{"name": "position_size_pct", "type": "float", "default": 0.02, "min": 0.005, "max": 0.5, "description": "单次仓位比例"},
			{"name": "max_holding_bars", "type": "int", "default": 48, "min": 1, "max": 500, "description": "最大持仓K线数"},
			{"name": "stop_loss_pct", "type": "float", "default": 0.05, "min": 0.005, "max": 0.5, "description": "止损百分比"},
			{"name": "take_profit_pct", "type": "float", "default": 0.10, "min": 0.005, "max": 1.0, "description": "止盈百分比"},
			{"name": "direction", "type": "choice", "choices": []string{"long", "short", "both"}, "default": "both", "description": "交易方向"},
			{"name": "use_ensemble", "type": "boolean", "default": false, "description": "是否使用多模型集成预测"},
		}
	default:
		c.JSON(http.StatusBadRequest, gin.H{"detail": "unknown strategy type: " + strategyType})
		return
	}

	if defs == nil {
		defs = []map[string]any{}
	}
	c.JSON(http.StatusOK, gin.H{"type": strategyType, "params": defs})
}

// normalizeStrategyConfig converts a raw store strategy config map into the
// frontend-expected StrategyItem format. It maps backend field names to frontend
// field names and converts Unix timestamps to ISO-8601 strings.
func normalizeStrategyConfig(it map[string]any) map[string]any {
	result := make(map[string]any)

	// Copy basic fields（strategy_type 直通：历史前端读这个键，归一化曾把它
	// 改名成 type/strategy_name 导致编辑页回退默认类型、显示错表单——2026-09-30
	// 用户反馈"点击策略编辑不是对应的策略信息和配置"的根因）
	for _, k := range []string{"id", "name", "symbol", "status", "leverage", "timeframe", "initial_capital", "current_equity", "total_pnl", "realized_pnl", "unrealized_pnl", "total_pnl_percent", "group_id", "group_name", "indicator_name", "market_type", "margin_mode", "config", "config_json", "bot_type", "trading_config", "strategy_type"} {
		if v, ok := it[k]; ok {
			result[k] = v
		}
	}

	// config_json 内的止盈参数提升到顶层，供前端运行面板按均价/模式计算止盈目标价。
	if cfg, ok := it["config"].(map[string]any); ok {
		for _, k := range []string{"tp_mode", "take_profit_method", "take_profit_ratio", "profit_callback", "moving_take_profit_tiers"} {
			if _, exists := result[k]; !exists {
				if v, ok := cfg[k]; ok {
					result[k] = v
				}
			}
		}
	}

	// Field name mappings（三个键互相兜底，前端按任一读取都能拿到类型）
	if v, ok := it["strategy_type"].(string); ok && v != "" {
		result["type"] = v
		result["strategy_name"] = v
		result["strategy_type"] = v
	} else if v, ok := it["type"].(string); ok {
		result["type"] = v
		result["strategy_name"] = v
		result["strategy_type"] = v
	}

	if v, ok := it["execution_mode"].(string); ok && v != "" {
		result["mode"] = v
		result["strategy_mode"] = v
	} else if v, ok := it["mode"].(string); ok {
		result["mode"] = v
		result["strategy_mode"] = v
	}

	if v, ok := it["direction"].(string); ok && v != "" {
		result["trade_direction"] = v
	} else if v, ok := it["trade_direction"].(string); ok {
		result["trade_direction"] = v
	}

	if v, ok := it["category"].(string); ok && v != "" {
		result["market_category"] = v
	}

	if v, ok := it["pnl"].(float64); ok {
		if _, hasTotalPnl := result["total_pnl"]; !hasTotalPnl {
			result["total_pnl"] = v
		}
	}

	// 模拟盘实例：资金三件套按成交账本实时计算绩效，与前端单一持仓快照模型
	// （web/src/lib/positionMetrics.ts）同口径（2026-11-28 对齐）：
	//   realized_pnl      = 已平仓扣费后净额（平仓手续费归此）
	//   unrealized_pnl    = 在仓扣费后净额（开仓手续费摊入此）
	//   total_pnl         = realized_pnl + unrealized_pnl
	//   current_equity    = margin + total_pnl
	//   total_pnl_percent = (current_equity − margin) / margin × 100
	//   notional          = |净持仓| × 账本均价（不是 × 现价）
	// 投入基数口径（2026-11-28 用户反馈"5U 保证金 ×100 倍杠杆"）：初始资金/
	// 当前权益/收益率按本策略占用保证金计，不再用全局模拟账户本金（10 万）做分母。
	// 合约：保证金 = 持仓名义 / 杠杆；现货：投入即名义本金。margin/notional 一并透出。
	// 实盘保持 9-16 定的名义投入口径不动。
	// 另透出 total_fees / funding_fee 与按配置 mmr 推算的强平价、维持保证金率，
	// 并在 risk_data_source 写明来源；绝不把交易所账户级实时值编造成估算值。
	// 实盘同样走账本口径（2026-12-01 修复）：成交由 reconcile 从交易所回填到
	// trades 后，实盘策略的保证金/权益/已实现/费用与模拟盘同源可算；此前只有
	// paper 分支装配，实盘面板因此全部显示「未上报」，并用 initial_capital
	// 冒充保证金（0.1U 首单 × 100x 显示成 10U、占用率 100%）。
	if mode := strings.ToLower(getString(it, "execution_mode", getString(it, "mode", ""))); mode == "paper" || mode == "live" {
		if sym := getString(it, "symbol", ""); sym != "" {
			mark := 0.0
			if appCtx := app.Get(); appCtx != nil && appCtx.BinanceWS != nil {
				mark = appCtx.BinanceWS.GetPriceFresh(sym, wsPriceMaxStale)
			}
			// 合约（swap/futures）策略允许双向：空单盈亏按 (开空价−现价) 计。
			_mt := strings.ToLower(getString(it, "market_type", ""))
			_cat := strings.ToLower(getString(it, "category", ""))
			allowShort := _mt == "swap" || _mt == "futures" || _mt == "margin" || _cat == "contract" || _cat == "futures"
			feeRate := paper.GetPaperExchange().FeeRate()
			// 明细与绩效测试走同一计算核心，避免列表接口另起一套口径。
			d := store.StrategyPaperPnLBreakdown(getString(it, "id", ""), sym, mark, feeRate, allowShort)
			lev := getFloat(it, "leverage", 1)
			if lev <= 0 {
				lev = 1
			}
			absQty := d.NetQty
			if absQty < 0 {
				absQty = -absQty
			}
			// 持仓名义价值 = |净持仓| × 账本均价（前端 PositionSnapshot 同口径）。
			notional := absQty * d.AvgCost
			cfg := map[string]any{}
			if c, ok := it["config"].(map[string]any); ok {
				cfg = c
			}
			firstOrder := getFloat(cfg, "first_order_amount", 0)
			if firstOrder <= 0 {
				firstOrder = getFloat(it, "first_order_amount", 0)
			}
			margin := notional
			if allowShort {
				margin = notional / lev
			}
			if margin <= 0 {
				margin = firstOrder // 空仓：回退首单额度作为下一轮投入基数
			}
			if margin <= 0 {
				margin = getFloat(it, "initial_capital", 0)
			}
			// 无真实投入基数时不写任何绩效字段（前端按「未上报」显示 —），
			// 不再像旧逻辑那样硬编码 margin=1 造出一个假的权益/收益率。
			// 无成交时账本各项为 0 也是有效值，一并返回，已实现盈亏不再缺失。
			if margin > 0 {
				equity := margin + d.TotalPnl
				result["initial_capital"] = margin
				result["current_equity"] = equity
				result["total_pnl"] = d.TotalPnl
				result["realized_pnl"] = d.Realized
				result["unrealized_pnl"] = d.Unrealized
				result["total_pnl_percent"] = (equity - margin) / margin * 100
				result["margin"] = margin
				result["notional"] = notional
				// 费用：成交账本逐笔双边计提的真实值；资金费 paper 未结算按 0。
				result["total_fees"] = d.TotalFees
				result["funding_fee"] = d.FundingFee
				// 强平价/维持保证金率仅对有持仓的合约策略按配置 mmr 推算；
				// 现货无强平概念，账户级实时值也无数据源，一律不返回该键。
				if allowShort && d.NetQty != 0 && d.AvgCost > 0 {
					cm := strategy.NewContractManager()
					side := "long"
					if d.NetQty < 0 {
						side = "short"
					}
					result["maintenance_margin_rate"] = cm.MaintenanceMarginRate
					result["liquidation_price"] = cm.CalculateLiquidationPriceWithFees(d.AvgCost, side, lev, feeRate)
					src := "强平价/维持保证金率按 contract_defaults 配置 mmr + 成交账本均价与杠杆推算，非交易所账户实时值；费用优先取交易所实收佣金（userTrades.commission），未回填时按费率计提"
					if mode == "live" {
						src = "实盘：保证金=名义/杠杆，盈亏按成交账本计算；手续费取交易所实收佣金（userTrades.commission 逐笔回填，taker 0.05%），不再按 0.1% 计提；强平价/维持保证金率为按配置 mmr 的推算值，非交易所 positionRisk 实时值"
					}
					result["risk_data_source"] = src
				} else {
					result["risk_data_source"] = "费用为成交账本逐笔双边计提；资金费 paper 未结算按 0；现货或空仓策略无强平价"
				}
			}
			// 实盘全仓口径（2026-12-01）：账户级权益/保证金占用率/强平价只能取交易所
			// /fapi/v2/account + /fapi/v2/positionRisk。上面按配置 mmr 与单策略保证金
			// 推算的强平价，在全仓共用一份权益时没有意义，有真实值时覆盖它。
			if mode == "live" {
				attachLiveRiskToStrategyView(result, strings.ToUpper(strings.TrimSpace(getString(it, "symbol", ""))), allowShort)
			}
		}
	}

	// 策略级 protections（config_json["protections"]，hyperopt 回写）提升为顶层
	// 字段，前端策略列表/详情直接展示，不必各自再解析 config。
	if prot := strategyProtectionsView(it); prot != nil {
		result["protections"] = prot
	}

	// Time conversion: backend stores float64 Unix milliseconds, frontend expects ISO string
	if v, ok := it["created_at"].(float64); ok && v > 0 {
		result["created_at"] = time.UnixMilli(int64(v)).Format(time.RFC3339)
	} else if v, ok := it["created_at"].(string); ok {
		result["created_at"] = v
	}
	if v, ok := it["updated_at"].(float64); ok && v > 0 {
		result["updated_at"] = time.UnixMilli(int64(v)).Format(time.RFC3339)
	} else if v, ok := it["updated_at"].(string); ok {
		result["updated_at"] = v
	}

	return result
}
