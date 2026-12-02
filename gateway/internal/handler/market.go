package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xiaotian-quant/gateway/internal/backtest"
	"github.com/xiaotian-quant/gateway/internal/market"
	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/notify"
	"github.com/xiaotian-quant/gateway/internal/store"
)

var binanceClient = &http.Client{Timeout: 10 * time.Second}

var binanceSpotKlinesURL = "https://api.binance.com/api/v3/klines"
var binanceFuturesKlinesURL = "https://fapi.binance.com/fapi/v1/klines"

// fapiPremiumURL 资金费率/标记价上游端点（包级变量，测试可指向 httptest）。
var fapiPremiumURL = "https://fapi.binance.com/fapi/v1/premiumIndex"

// MarketFunding 资金费率/标记价薄代理（P1：前端不再直连 fapi.binance.com，
// 拿不到时返回 null 字段 + 502，绝不静默 0——0 是假数据）。
// GET /market/funding?symbol=BTCUSDT → {funding_rate, mark_price, next_funding_time}
func MarketFunding(c *gin.Context) {
	symbol := strings.ToUpper(strings.TrimSpace(c.Query("symbol")))
	if symbol == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "symbol required"})
		return
	}
	resp, err := binanceClient.Get(fapiPremiumURL + "?symbol=" + symbol)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"funding_rate": nil, "mark_price": nil, "next_funding_time": nil, "error": "upstream unreachable"})
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		c.JSON(http.StatusBadGateway, gin.H{"funding_rate": nil, "mark_price": nil, "next_funding_time": nil, "error": "upstream " + resp.Status})
		return
	}
	var data struct {
		LastFundingRate string `json:"lastFundingRate"`
		MarkPrice       string `json:"markPrice"`
		NextFundingTime int64  `json:"nextFundingTime"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"funding_rate": nil, "mark_price": nil, "next_funding_time": nil, "error": "parse"})
		return
	}
	fr, _ := strconv.ParseFloat(data.LastFundingRate, 64)
	mp, _ := strconv.ParseFloat(data.MarkPrice, 64)
	c.JSON(http.StatusOK, gin.H{
		"funding_rate":      fr,
		"mark_price":        mp,
		"next_funding_time": data.NextFundingTime,
	})
}

func parseFloatField(v any) float64 {
	switch val := v.(type) {
	case float64:
		return val
	case string:
		f, _ := strconv.ParseFloat(val, 64)
		return f
	default:
		f, _ := strconv.ParseFloat(fmt.Sprint(val), 64)
		return f
	}
}

func fetchJSON(url string) (map[string]any, error) {
	resp, err := binanceClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func fetchBinanceOrderBook(symbol string, limit int) (map[string]any, error) {
	url := fmt.Sprintf("https://api.binance.com/api/v3/depth?symbol=%s&limit=%d", symbol, limit)
	resp, err := binanceClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func fetchBinanceTradesAPI(symbol string, limit int) ([]map[string]any, error) {
	url := fmt.Sprintf("https://api.binance.com/api/v3/trades?symbol=%s&limit=%d", symbol, limit)
	resp, err := binanceClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var result []map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func fetchBinanceKlines(symbol, interval string, limit int, fromMs, toMs int64) ([]map[string]any, error) {
	return fetchBinanceKlinesForMarket(symbol, interval, limit, fromMs, toMs, "spot")
}

// fetchBinanceKlinesMarket 按市场类型取 K 线：swap/futures/contract 走 fapi，
// 其余走现货 REST。供回测等需要区分行情口径的链路使用。
func fetchBinanceKlinesMarket(symbol, interval string, limit int, fromMs, toMs int64, marketType string) ([]map[string]any, error) {
	return fetchBinanceKlinesForMarket(symbol, interval, limit, fromMs, toMs, marketType)
}

func isFuturesMarketType(marketType string) bool {
	switch strings.ToLower(strings.TrimSpace(marketType)) {
	case "swap", "futures", "contract":
		return true
	default:
		return false
	}
}

// contractBacktestStrategyTypes 是回测页归入合约（swap）口径的内置策略类型，
// 与前端 CONTRACT_CRA_STRATEGIES 集合保持一致；仅在请求未显式传 market_type 时兜底使用。
var contractBacktestStrategyTypes = map[string]bool{
	"trend_long":        true,
	"trend_short":       true,
	"counter_stable":    true,
	"head_tail_arb":     true,
	"dual_burn":         true,
	"global_burn":       true,
	"macd_death_short":  true,
	"ema_counter_trend": true,
}

// normalizeBacktestMarketType 归一化回测行情口径：显式 market_type 优先，
// 未传时按策略类型兜底；margin 属现货保证金，K 线归现货。
func normalizeBacktestMarketType(marketType, strategyType string) string {
	switch strings.ToLower(strings.TrimSpace(marketType)) {
	case "swap", "futures", "contract":
		return "swap"
	case "spot", "margin":
		return "spot"
	}
	if contractBacktestStrategyTypes[strings.ToLower(strings.TrimSpace(strategyType))] {
		return "swap"
	}
	return "spot"
}

func fetchBinanceKlinesForMarket(symbol, interval string, limit int, fromMs, toMs int64, marketType string) ([]map[string]any, error) {
	endpoint := binanceSpotKlinesURL
	if isFuturesMarketType(marketType) {
		endpoint = binanceFuturesKlinesURL
	}
	query := url.Values{}
	query.Set("symbol", symbol)
	query.Set("interval", interval)
	query.Set("limit", strconv.Itoa(limit))
	if fromMs > 0 && toMs > fromMs {
		query.Set("startTime", strconv.FormatInt(fromMs, 10))
		query.Set("endTime", strconv.FormatInt(toMs, 10))
	}
	req, err := http.NewRequest("GET", endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := binanceClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := string(body)
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("binance klines status %d: %s", resp.StatusCode, msg)
	}
	var raw [][]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	klines := make([]map[string]any, 0, len(raw))
	for _, k := range raw {
		klines = append(klines, map[string]any{
			"timestamp": int64(k[0].(float64)),
			"open":      parseFloat(k[1]),
			"high":      parseFloat(k[2]),
			"low":       parseFloat(k[3]),
			"close":     parseFloat(k[4]),
			"volume":    parseFloat(k[5]),
		})
	}
	return klines, nil
}

// fetchBinanceKlinesRange 按日期范围分页拉取 K 线（每页 1000 根，最多 50 页），
// 修复此前 from/to 区间被单次 limit=500 静默截断的问题。marketType 决定现货/fapi 口径。
func fetchBinanceKlinesRange(symbol, interval string, fromMs, toMs int64, marketType string) ([]map[string]any, error) {
	const pageLimit = 1000
	const maxPages = 50
	var out []map[string]any
	start := fromMs
	for page := 0; page < maxPages; page++ {
		batch, err := fetchBinanceKlinesMarket(symbol, interval, pageLimit, start, toMs, marketType)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		out = append(out, batch...)
		if len(batch) < pageLimit {
			break
		}
		lastTs, _ := batch[len(batch)-1]["timestamp"].(int64)
		if lastTs <= start {
			break
		}
		start = lastTs + 1
	}
	return out, nil
}

// normalizeCryptoSymbol 归一化币安交易对：大写去分隔符，无稳定币后缀时默认补
// USDT（回测/行情等 USDT 计价路径专用；美股等非加密切口勿用）。
func normalizeCryptoSymbol(symbol string) string {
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
	return s + "USDT"
}

// ExperimentBarsProvider 为调参实验提供 K 线数据（本地缓存优先，缺失时拉取最近
// 500 根），由 router 注入 experiment 包，修复实验请求不带 klines 时直接报
// "no bar data provided" 的问题。
func ExperimentBarsProvider(symbol, interval string) ([]map[string]any, error) {
	symbol = normalizeCryptoSymbol(symbol)
	if interval == "" {
		interval = "1h"
	}
	if DataDownloader != nil {
		if bars := DataDownloader.LoadBarsForBacktest(symbol, interval, 0, 0); len(bars) >= 50 {
			out := make([]map[string]any, 0, len(bars))
			for _, b := range bars {
				out = append(out, map[string]any{
					"timestamp": b.Time, "open": b.Open, "high": b.High,
					"low": b.Low, "close": b.Close, "volume": b.Volume,
				})
			}
			return out, nil
		}
	}
	return fetchBinanceKlines(symbol, interval, 500, 0, 0)
}

func parseFloat(v any) float64 {
	switch val := v.(type) {
	case float64:
		return val
	case int64:
		return float64(val)
	case int:
		return float64(val)
	case string:
		var f float64
		fmt.Sscanf(val, "%f", &f)
		return f
	}
	return 0
}

func GetKlines(c *gin.Context) {
	symbol := c.Param("symbol")
	interval := c.DefaultQuery("interval", "1h")
	limitStr := c.DefaultQuery("limit", "200")
	limit, _ := strconv.Atoi(limitStr)

	// Accept both from_val/from and to_val/to
	fromVal := c.Query("from_val")
	if fromVal == "" {
		fromVal = c.Query("from")
	}
	toVal := c.Query("to_val")
	if toVal == "" {
		toVal = c.Query("to")
	}

	var fromMs, toMs int64
	if v, err := strconv.ParseInt(fromVal, 10, 64); err == nil {
		fromMs = v
	}
	if v, err := strconv.ParseInt(toVal, 10, 64); err == nil {
		toMs = v
	}

	// Only cache simple (no date-range) requests
	useCache := fromMs == 0 && toMs == 0
	if useCache {
		cacheKey := market.KLinesKey(symbol, interval)
		if cached, ok := market.GetCache().Get(cacheKey); ok {
			if klines, ok := cached.([]map[string]any); ok {
				c.JSON(http.StatusOK, klines)
				return
			}
		}
	}

	// Fetch real Binance data only — no mock fallback
	klines, err := fetchBinanceKlines(symbol, interval, limit, fromMs, toMs)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "failed to fetch market data", "detail": err.Error()})
		return
	}
	if len(klines) == 0 {
		c.JSON(http.StatusOK, []map[string]any{})
		return
	}

	if useCache {
		market.GetCache().Set(market.KLinesKey(symbol, interval), klines, market.KLinesTTL)
	}
	c.JSON(http.StatusOK, klines)
}

// MarketKlines returns klines with symbol from query param (for klinecharts-pro).
func MarketKlines(c *gin.Context) {
	symbol := c.DefaultQuery("symbol", "BTCUSDT")
	interval := c.DefaultQuery("interval", "1h")
	limitStr := c.DefaultQuery("limit", "200")
	limit, _ := strconv.Atoi(limitStr)
	marketType := strings.ToLower(strings.TrimSpace(c.DefaultQuery("market_type", "spot")))
	switch marketType {
	case "spot", "margin":
		marketType = "spot"
	case "swap", "futures", "contract":
		marketType = "swap"
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported market_type"})
		return
	}

	var fromMs, toMs int64
	if v, err := strconv.ParseInt(c.Query("from"), 10, 64); err == nil {
		fromMs = v
	}
	if v, err := strconv.ParseInt(c.Query("to"), 10, 64); err == nil {
		toMs = v
	}

	// Cache simple requests without date range
	useCache := fromMs == 0 && toMs == 0
	cacheKey := market.KLinesKey(symbol, interval)
	if marketType == "swap" {
		cacheKey += "|swap"
	}
	if useCache {
		if cached, ok := market.GetCache().Get(cacheKey); ok {
			if klines, ok := cached.([]map[string]any); ok {
				c.JSON(http.StatusOK, gin.H{"klines": klines, "symbol": symbol})
				return
			}
		}
	}

	klines, err := fetchBinanceKlinesForMarket(symbol, interval, limit, fromMs, toMs, marketType)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "failed to fetch market data", "detail": err.Error()})
		return
	}
	if klines == nil {
		klines = []map[string]any{}
	}

	if useCache {
		market.GetCache().Set(cacheKey, klines, market.KLinesTTL)
	}
	c.JSON(http.StatusOK, gin.H{"klines": klines, "symbol": symbol})
}

// OrderBook returns real order book from Binance.
func OrderBook(c *gin.Context) {
	symbol := c.DefaultQuery("symbol", "BTCUSDT")
	depth := 20
	if d := c.Query("depth"); d != "" {
		if v, err := strconv.Atoi(d); err == nil && v > 0 && v <= 100 {
			depth = v
		}
	}

	// Check cache first
	cacheKey := market.OrderBookKey(symbol)
	if cached, ok := market.GetCache().Get(cacheKey); ok {
		if book, ok := cached.(gin.H); ok {
			c.JSON(http.StatusOK, book)
			return
		}
	}

	data, err := fetchBinanceOrderBook(symbol, depth)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"error": "orderbook fetch failed", "detail": err.Error()})
		return
	}

	// Parse bids/asks from Binance format [["price","qty"],...]
	parseLevels := func(raw any) [][]float64 {
		arr, _ := raw.([]any)
		out := make([][]float64, 0, len(arr))
		for _, v := range arr {
			if pair, ok := v.([]any); ok && len(pair) >= 2 {
				p, _ := strconv.ParseFloat(fmt.Sprint(pair[0]), 64)
				q, _ := strconv.ParseFloat(fmt.Sprint(pair[1]), 64)
				out = append(out, []float64{p, q})
			}
		}
		return out
	}

	result := gin.H{
		"bids":   parseLevels(data["bids"]),
		"asks":   parseLevels(data["asks"]),
		"symbol": symbol,
	}

	market.GetCache().Set(cacheKey, result, market.OrderBookTTL)
	c.JSON(http.StatusOK, result)
}

// MarketTrades returns real recent public trades from Binance.
func MarketTrades(c *gin.Context) {
	symbol := c.DefaultQuery("symbol", "BTCUSDT")
	limit := 50
	if l := c.Query("limit"); l != "" {
		if v, err := strconv.Atoi(l); err == nil && v > 0 && v <= 100 {
			limit = v
		}
	}

	data, err := fetchBinanceTradesAPI(symbol, limit)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"error": "trades fetch failed", "detail": err.Error()})
		return
	}

	// Transform to frontend-compatible format
	trades := make([]map[string]any, 0, len(data))
	for _, t := range data {
		price := parseFloatField(t["price"])
		qty := parseFloatField(t["qty"])
		var timeMs int64
		switch v := t["time"].(type) {
		case float64:
			timeMs = int64(v)
		case int64:
			timeMs = v
		case string:
			timeMs, _ = strconv.ParseInt(v, 10, 64)
		}
		isBuyerMaker, _ := t["isBuyerMaker"].(bool)
		side := "SELL"
		if isBuyerMaker {
			side = "BUY"
		}
		trades = append(trades, map[string]any{
			"price":          price,
			"qty":            qty,
			"quantity":       qty,
			"side":           side,
			"is_buyer_maker": isBuyerMaker,
			"time":           timeMs,
			"timestamp":      timeMs,
		})
	}

	c.JSON(http.StatusOK, trades)
}

func RunBacktest(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	symbol := normalizeCryptoSymbol(getString(body, "symbol", "BTCUSDT"))
	initialBalance := 100000.0
	if ib, ok := body["initial_balance"].(map[string]any); ok {
		if v, ok := ib["USDT"].(float64); ok {
			initialBalance = v
		}
	} else if v, ok := body["initial_balance"].(float64); ok {
		initialBalance = v
	}
	interval := getString(body, "interval", "1h")
	strategyType := getString(body, "strategy_type", "sma_cross")

	// 行情口径：显式 market_type 优先（兼容 market/category 别名），未传按策略类型兜底。
	marketType := normalizeBacktestMarketType(
		getString(body, "market_type", getString(body, "market", getString(body, "category", ""))),
		strategyType,
	)

	// Parse date range: "from" / "to" in ISO format (e.g. "2024-01-01")
	// If not provided, use num_bars to determine lookback
	var fromMs, toMs int64
	if fromStr := getString(body, "from", ""); fromStr != "" {
		if t, err := time.Parse("2006-01-02", fromStr); err == nil {
			fromMs = t.UnixMilli()
		}
	}
	if toStr := getString(body, "to", ""); toStr != "" {
		if t, err := time.Parse("2006-01-02", toStr); err == nil {
			toMs = t.UnixMilli()
		}
	}

	// Fallback: use num_bars if no date range specified
	numBars := int(getFloat(body, "num_bars", 500))
	if fromMs == 0 && toMs == 0 {
		numBars = min(max(numBars, 50), 1500)
	}

	// Try to load from local storage first（仅限未指定日期范围：
	// 本地缓存根数有限，无法保证覆盖 from/to 区间，指定范围时改为分页全量拉取）。
	// 本地缓存未按市场类型分键：swap 口径跳过现货缓存，避免混读现货 K 线。
	var bars []model.Bar
	useLocalData := false
	if fromMs == 0 && toMs == 0 && marketType == "spot" && DataDownloader != nil {
		bars = DataDownloader.LoadBarsForBacktest(symbol, interval, fromMs, toMs)
		if len(bars) >= 50 {
			useLocalData = true
		}
	}

	if !useLocalData {
		// Fetch real historical klines from Binance（swap 走 fapi，spot 走现货 REST）
		var klines []map[string]any
		var err error
		if fromMs > 0 && toMs > fromMs {
			klines, err = fetchBinanceKlinesRange(symbol, interval, fromMs, toMs, marketType)
		} else {
			klines, err = fetchBinanceKlinesMarket(symbol, interval, numBars, fromMs, toMs, marketType)
		}
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{
				"error":  "无法获取历史数据",
				"detail": fmt.Sprintf("从 Binance 获取 %s %s K线失败: %v", symbol, interval, err),
				"source": "Binance",
			})
			return
		}
		if len(klines) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":  "数据为空",
				"detail": fmt.Sprintf("Binance 未返回 %s %s 的K线数据，请检查交易对和时间范围是否正确", symbol, interval),
				"source": "Binance",
			})
			return
		}
		if len(klines) < 50 {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":  "数据不足",
				"detail": fmt.Sprintf("仅获取到 %d 根K线，至少需要 50 根才能回测。请扩大日期范围", len(klines)),
				"source": "Binance",
			})
			return
		}

		// Convert to model.Bar
		bars = make([]model.Bar, 0, len(klines))
		for _, k := range klines {
			// fetchBinanceKlines 返回的 map 使用 "timestamp" 键（Binance 数组首位），
			// 旧代码读 "time" 导致所有 K 线时间为 0，资金曲线横轴塌缩、end_date 显示 1970。
			ts := getFloat(k, "timestamp", 0)
			if ts == 0 {
				ts = getFloat(k, "time", 0)
			}
			bars = append(bars, model.Bar{
				Symbol:   symbol,
				Open:     getFloat(k, "open", 0),
				High:     getFloat(k, "high", 0),
				Low:      getFloat(k, "low", 0),
				Close:    getFloat(k, "close", 0),
				Volume:   getFloat(k, "volume", 0),
				Interval: interval,
				Time:     int64(ts),
			})
		}

		// Save to local storage for future use
		if DataDownloader != nil {
			go func() {
				_ = DataDownloader.SaveBars(bars)
			}()
		}
	}

	// Setup runner
	cfg := backtest.DefaultRunnerConfig()
	cfg.InitialBalance = initialBalance
	cfg.StartTime = fromMs
	cfg.EndTime = toMs
	// 高级参数（freqtrade 对齐）：手续费 / 滑点 / 滑点随机种子，请求体可覆盖
	if _, ok := body["commission"]; ok {
		cfg.Commission = getFloat(body, "commission", cfg.Commission)
	}
	if _, ok := body["slippage"]; ok {
		cfg.Slippage = getFloat(body, "slippage", cfg.Slippage)
	}
	if _, ok := body["slippage_seed"]; ok {
		cfg.SlippageSeed = int64(getFloat(body, "slippage_seed", float64(cfg.SlippageSeed)))
	}
	runner := backtest.NewRunner(cfg)
	runner.LoadBars(symbol, bars)

	// Select strategy
	strategy := newBacktestStrategy(strategyType, symbol)

	result, err := runner.Run(strategy)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "backtest execution failed", "detail": err.Error()})
		return
	}

	// Convert equity curve
	equityCurve := make([]map[string]any, 0, len(result.EquityCurve))
	for _, pt := range result.EquityCurve {
		equityCurve = append(equityCurve, map[string]any{
			"time":   pt.Timestamp,
			"equity": store.RoundFloat(pt.Equity, 2),
		})
	}

	// Convert trades
	trades := make([]map[string]any, 0, len(result.Trades))
	for i, t := range result.Trades {
		pnlPct := 0.0
		if t.EntryPrice != 0 {
			pnlPct = (t.ExitPrice - t.EntryPrice) / t.EntryPrice * 100
			if t.Side == "SELL" || t.Side == "sell" {
				pnlPct = -pnlPct
			}
		}
		trades = append(trades, map[string]any{
			"id":          fmt.Sprintf("trade-%d-%d", time.Now().UnixMilli(), i),
			"symbol":      symbol,
			"side":        t.Side,
			"entry_price": t.EntryPrice,
			"exit_price":  t.ExitPrice,
			"quantity":    t.Quantity,
			"pnl":         store.RoundFloat(t.RealizedPnL, 2),
			"pnl_pct":     store.RoundFloat(pnlPct, 2),
			"entry_time":  t.EntryTime,
			"exit_time":   t.ExitTime,
			"reason":      t.ExitReason,
		})
	}

	finalEquity := initialBalance
	if len(result.EquityCurve) > 0 {
		finalEquity = result.EquityCurve[len(result.EquityCurve)-1].Equity
	}

	// Send backtest completion notification
	if broadcaster := notify.NewBroadcaster(); broadcaster != nil {
		report := map[string]any{
			"total_return_pct": result.TotalReturnPct,
			"sharpe_ratio":     result.SharpeRatio,
			"max_drawdown_pct": result.MaxDrawdownPct,
			"win_rate_pct":     result.WinRate,
			"total_trades":     result.TotalTrades,
			"profit_factor":    result.ProfitFactor,
		}
		go broadcaster.Backtest(symbol, strategyType, report, 0)
	}

	// Generate full performance report
	perfReport := backtest.GenerateReport(result, strategyType, symbol)

	// Run diagnostic checks (lookahead, recursion, overfit)
	diagnostics := backtest.RunDiagnostics(result, perfReport, bars, 4) // 4 default params

	c.JSON(http.StatusOK, gin.H{
		"id":               fmt.Sprintf("bt-%d", time.Now().UnixMilli()),
		"strategy_id":      strategyType,
		"symbol":           symbol,
		"start_date":       time.UnixMilli(bars[0].Time).Format("2006-01-02"),
		"end_date":         time.UnixMilli(bars[len(bars)-1].Time).Format("2006-01-02"),
		"initial_balance":  initialBalance,
		"final_equity":     store.RoundFloat(finalEquity, 2),
		"total_return_pct": store.RoundFloat(result.TotalReturnPct, 2),
		"max_drawdown_pct": store.RoundFloat(result.MaxDrawdownPct, 2),
		"sharpe_ratio":     store.RoundFloat(result.SharpeRatio, 2),
		"sortino_ratio":    store.RoundFloat(result.SortinoRatio, 2),
		"calmar_ratio":     store.RoundFloat(result.CalmarRatio, 2),
		"win_rate":         store.RoundFloat(result.WinRate, 1),
		"profit_factor":    store.RoundFloat(result.ProfitFactor, 2),
		"total_trades":     result.TotalTrades,
		"equity_curve":     equityCurve,
		"trades":           trades,
		"source": func() string {
			if useLocalData {
				return "local_storage"
			}
			return "Binance"
		}(),
		"params": gin.H{
			"symbol":          symbol,
			"interval":        interval,
			"strategy_type":   strategyType,
			"initial_balance": initialBalance,
			"bars_used":       len(bars),
			"from":            time.UnixMilli(bars[0].Time).Format("2006-01-02"),
			"to":              time.UnixMilli(bars[len(bars)-1].Time).Format("2006-01-02"),
		},
		"report": gin.H{
			"initial_balance":  initialBalance,
			"final_equity":     store.RoundFloat(finalEquity, 2),
			"total_return_pct": store.RoundFloat(result.TotalReturnPct, 2),
			"max_drawdown_pct": store.RoundFloat(result.MaxDrawdownPct, 2),
			"sharpe_ratio":     store.RoundFloat(result.SharpeRatio, 2),
			"sortino_ratio":    store.RoundFloat(result.SortinoRatio, 2),
			"calmar_ratio":     store.RoundFloat(result.CalmarRatio, 2),
			"win_rate_pct":     store.RoundFloat(result.WinRate, 1),
			"total_trades":     result.TotalTrades,
			"profit_factor":    store.RoundFloat(result.ProfitFactor, 2),
			"recovery_factor":  store.RoundFloat(perfReport.RecoveryFactor, 2),
			"winning_trades":   perfReport.WinningTrades,
			"losing_trades":    perfReport.LosingTrades,
			"avg_win":          store.RoundFloat(perfReport.AvgWin, 2),
			"avg_loss":         store.RoundFloat(perfReport.AvgLoss, 2),
			"best_trade":       store.RoundFloat(perfReport.BestTrade, 2),
			"worst_trade":      store.RoundFloat(perfReport.WorstTrade, 2),
			"max_consec_wins":  perfReport.MaxConsecWins,
			"max_consec_loss":  perfReport.MaxConsecLoss,
			"var_95":           store.RoundFloat(perfReport.VaR95*100, 2),
			"cvar_95":          store.RoundFloat(perfReport.CVaR95*100, 2),
			"volatility":       store.RoundFloat(perfReport.Volatility*100, 2),
			"monthly_returns":  perfReport.MonthlyReturns,
			"yearly_returns":   perfReport.YearlyReturns,
			"diagnostics": gin.H{
				"lookahead": diagnostics.Lookahead,
				"recursive": diagnostics.Recursive,
				"overfit":   diagnostics.Overfit,
				"summary":   diagnostics.Summary,
			},
		},
	})
}

// newBacktestStrategy 按策略类型构造单策略回测实例（RunBacktest 与组合回测共用）。
func newBacktestStrategy(strategyType, symbol string) backtest.BacktestStrategy {
	switch strategyType {
	case "breakout":
		return &breakoutBTStrategy{symbol: symbol, lookback: 20, bufferPct: 0.002, stopLossPct: 0.02, takeProfitPct: 0.04}
	case "sma_cross":
		return &smaCrossStrategy{symbol: symbol, fastPeriod: 12, slowPeriod: 26}
	case "martin_trend":
		return &martinTrendStrategy{symbol: symbol}
	case "wallstreet":
		return &wallstreetStrategy{symbol: symbol}
	case "macd_golden_long":
		return &macdGoldenLongStrategy{symbol: symbol}
	case "macd_death_short":
		return &macdDeathShortStrategy{symbol: symbol}
	case "ema_follow_trend":
		return &emaFollowTrendStrategy{symbol: symbol}
	case "ema_counter_trend":
		return &emaCounterTrendStrategy{symbol: symbol}
	case "dual_burn":
		return &dualBurnStrategy{symbol: symbol}
	case "global_burn":
		return &globalBurnStrategy{symbol: symbol}
	case "trend_long":
		return &trendLongStrategy{symbol: symbol}
	case "trend_short":
		return &trendShortStrategy{symbol: symbol}
	case "counter_stable":
		return &counterStableStrategy{symbol: symbol}
	case "head_tail_arb":
		return &headTailArbStrategy{symbol: symbol}
	default:
		return &smaCrossStrategy{symbol: symbol, fastPeriod: 12, slowPeriod: 26}
	}
}

func NativeBacktest(c *gin.Context) {
	RunBacktest(c)
}

func SymbolSearch(c *gin.Context) {
	q := strings.ToUpper(c.Query("q"))
	var results []string
	for _, s := range store.SymbolList {
		if strings.Contains(s, q) {
			results = append(results, s)
			if len(results) >= 30 {
				break
			}
		}
	}
	if results == nil {
		results = []string{}
	}
	c.JSON(http.StatusOK, results)
}

func Status(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"runtime_seconds": int(time.Now().Unix()),
		"strategies":      gin.H{}, "exchanges": gin.H{},
	})
}

func Chart(c *gin.Context) {
	symbol := c.Query("symbol")
	if symbol == "" {
		symbol = "BTCUSDT"
	}
	c.JSON(http.StatusOK, gin.H{"symbol": symbol, "data": []any{}})
}

// ── Helpers ──

func getString(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return def
}

func getFloat(m map[string]any, key string, def float64) float64 {
	switch v := m[key].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	case string:
		var f float64
		fmt.Sscanf(v, "%f", &f)
		return f
	}
	return def
}

// getInt64 读整数字段（JSON 数字可能是 float64，也可能是字符串）。
func getInt64(m map[string]any, key string, def int64) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case string:
		var n int64
		fmt.Sscanf(v, "%d", &n)
		return n
	}
	return def
}

func safeLast(arr []map[string]any, n int) []map[string]any {
	if len(arr) <= n {
		return arr
	}
	return arr[len(arr)-n:]
}

// ── Backtest Strategies ──

type smaCrossStrategy struct {
	symbol     string
	fastPeriod int
	slowPeriod int
}

func (s *smaCrossStrategy) Name() string   { return "sma_cross" }
func (s *smaCrossStrategy) Symbol() string { return s.symbol }
func (s *smaCrossStrategy) OnBar(bar model.Bar, state *backtest.StrategyState) (*model.Signal, error) {
	bars := state.Bars
	if len(bars) < s.slowPeriod+1 {
		return nil, nil
	}
	fast := sma(bars, s.fastPeriod)
	slow := sma(bars, s.slowPeriod)
	prevFast := sma(bars[:len(bars)-1], s.fastPeriod)
	prevSlow := sma(bars[:len(bars)-1], s.slowPeriod)

	if prevFast <= prevSlow && fast > slow && state.Position == nil {
		return &model.Signal{Direction: "LONG", Symbol: s.symbol, Strategy: s.Name(), Reason: "sma golden cross"}, nil
	}
	if prevFast >= prevSlow && fast < slow && state.Position != nil {
		return &model.Signal{Direction: "CLOSE", Symbol: s.symbol, Strategy: s.Name(), Reason: "sma death cross"}, nil
	}
	return nil, nil
}
func (s *smaCrossStrategy) OnTick(tick model.Tick, state *backtest.StrategyState) (*model.Signal, error) {
	return nil, nil
}

type breakoutBTStrategy struct {
	symbol        string
	lookback      int
	bufferPct     float64
	stopLossPct   float64
	takeProfitPct float64
}

func (s *breakoutBTStrategy) Name() string   { return "breakout" }
func (s *breakoutBTStrategy) Symbol() string { return s.symbol }
func (s *breakoutBTStrategy) OnBar(bar model.Bar, state *backtest.StrategyState) (*model.Signal, error) {
	bars := state.Bars
	if len(bars) < s.lookback+2 {
		return nil, nil
	}
	if state.Position != nil {
		return s.checkExit(bar, state), nil
	}
	highest, lowest := rangeHighLow(bars[:len(bars)-1], s.lookback)
	if highest <= 0 || lowest <= 0 {
		return nil, nil
	}
	rangeSize := highest - lowest
	buffer := rangeSize * s.bufferPct
	if bar.Close > highest+buffer {
		return &model.Signal{Direction: "LONG", Symbol: s.symbol, Strategy: s.Name(), Reason: "breakout above resistance"}, nil
	}
	if bar.Close < lowest-buffer {
		return &model.Signal{Direction: "SHORT", Symbol: s.symbol, Strategy: s.Name(), Reason: "breakdown below support"}, nil
	}
	return nil, nil
}
func (s *breakoutBTStrategy) OnTick(tick model.Tick, state *backtest.StrategyState) (*model.Signal, error) {
	return nil, nil
}
func (s *breakoutBTStrategy) checkExit(bar model.Bar, state *backtest.StrategyState) *model.Signal {
	if state.Position == nil {
		return nil
	}
	entryPrice := state.Position.EntryPrice
	if state.Position.Side == model.SideBuy {
		if bar.Close <= entryPrice*(1-s.stopLossPct) {
			return &model.Signal{Direction: "CLOSE", Symbol: s.symbol, Strategy: s.Name(), Reason: "long stop loss"}
		}
		if bar.Close >= entryPrice*(1+s.takeProfitPct) {
			return &model.Signal{Direction: "CLOSE", Symbol: s.symbol, Strategy: s.Name(), Reason: "long take profit"}
		}
	} else {
		if bar.Close >= entryPrice*(1+s.stopLossPct) {
			return &model.Signal{Direction: "CLOSE", Symbol: s.symbol, Strategy: s.Name(), Reason: "short stop loss"}
		}
		if bar.Close <= entryPrice*(1-s.takeProfitPct) {
			return &model.Signal{Direction: "CLOSE", Symbol: s.symbol, Strategy: s.Name(), Reason: "short take profit"}
		}
	}
	return nil
}

// sma calculates simple moving average of closes.
func sma(bars []model.Bar, period int) float64 {
	if len(bars) < period {
		period = len(bars)
	}
	if period == 0 {
		return 0
	}
	sum := 0.0
	for i := len(bars) - period; i < len(bars); i++ {
		sum += bars[i].Close
	}
	return sum / float64(period)
}

// rangeHighLow calculates highest high and lowest low over the last N bars.
func rangeHighLow(bars []model.Bar, period int) (float64, float64) {
	if period > len(bars) {
		period = len(bars)
	}
	if period == 0 {
		return 0, 0
	}
	start := len(bars) - period
	if start < 0 {
		start = 0
	}
	highest := bars[start].High
	lowest := bars[start].Low
	for i := start + 1; i < len(bars); i++ {
		if bars[i].High > highest {
			highest = bars[i].High
		}
		if bars[i].Low < lowest {
			lowest = bars[i].Low
		}
	}
	return highest, lowest
}
