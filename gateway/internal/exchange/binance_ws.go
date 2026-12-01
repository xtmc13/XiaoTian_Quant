package exchange

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/xiaotian-quant/gateway/internal/event"
	"github.com/xiaotian-quant/gateway/internal/model"
)

// BinanceWSStream connects to Binance WebSocket for real-time market data.
// Publishes tick/bar data to the event bus for strategy consumption.
type BinanceWSStream struct {
	symbols        []string
	futuresSymbols []string
	bus            *event.EventBus
	conn           *websocket.Conn
	futuresConn    *websocket.Conn
	mu             sync.RWMutex
	writeMu        sync.Mutex // gorilla conn 单写者纪律（keepalive ping / 动态 SUBSCRIBE 共用）
	running        bool
	stopCh         chan struct{}
	reconnect      chan struct{}

	// Last prices for bar building
	prices   map[string]float64
	pricesMu sync.RWMutex
	// pricesTs 记录每个 symbol 价格缓存的本地写入时间（unix ms）。陈旧度判定
	// 用本地接收时刻而非交易所事件时间：它度量的是"我们多久没收到行情"
	// （断连/未订阅/流失效），与载荷时钟偏移无关。
	pricesTs map[string]int64

	// Kline subscriptions and per-stream dedupe state. Keys are
	// "market|symbol|interval"; klineLast stores the openTime (ms) of the
	// last closed bar already published.
	klineMu   sync.Mutex
	klineSubs map[string]bool
	klineLast map[string]int64

	// Callbacks
	onTick      func(tick model.Tick)
	onBar       func(bar model.Bar)
	onKline     func(bar model.Bar, market string)
	onRealPrice func(symbol string, price float64)
	// tickPublishEnabled=false 时不再把本地 WS 的 tick 发到事件总线（策略输入
	// 改由 Rust feed 供给，避免同一条行情被计两次）。
	tickPublishEnabled bool
	// onFreshTick 记录"真实 WS tick"到达（行情新鲜度巡检用）；
	// REST 兜底的合成 tick 不走这里，避免兜底把自己伪装成健康。
	onFreshTick func(symbol string, price float64)
}

// NewBinanceWSStream creates a new Binance WebSocket stream.
func NewBinanceWSStream(symbols []string, bus *event.EventBus) *BinanceWSStream {
	if len(symbols) == 0 {
		symbols = []string{"btcusdt", "ethusdt", "solusdt"}
	}
	return &BinanceWSStream{
		symbols:            symbols,
		bus:                bus,
		tickPublishEnabled: true,
		stopCh:    make(chan struct{}),
		reconnect: make(chan struct{}, 1),
		prices:    make(map[string]float64),
		pricesTs:  make(map[string]int64),
		klineSubs: make(map[string]bool),
		klineLast: make(map[string]int64),
	}
}

func wsMarketType(marketType []string) string {
	if len(marketType) > 0 {
		switch strings.ToLower(strings.TrimSpace(marketType[0])) {
		case "swap", "futures", "margin", "contract":
			return "swap"
		}
	}
	return "spot"
}

// Start connects to Binance and begins streaming.
func (s *BinanceWSStream) Start() error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = true
	// Default to FrontendPriceFeed if not set explicitly
	if s.onRealPrice == nil && FrontendPriceFeed != nil {
		s.onRealPrice = FrontendPriceFeed
	}
	s.mu.Unlock()

	go s.connect("spot")
	go s.connect("swap")
	go s.keepalive()

	log.Printf("[binance_ws] started: %v", s.symbols)
	return nil
}

// Stop disconnects and stops the stream.
func (s *BinanceWSStream) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return
	}
	s.running = false
	close(s.stopCh)
	if s.conn != nil {
		s.conn.Close()
	}
	if s.futuresConn != nil {
		s.futuresConn.Close()
	}
	log.Printf("[binance_ws] stopped")
}

func (s *BinanceWSStream) connect(marketType ...string) {
	market := wsMarketType(marketType)
	dialer := wsDialer()

	for {
		select {
		case <-s.stopCh:
			return
		default:
		}

		if market == "swap" {
			s.mu.RLock()
			empty := len(s.futuresSymbols) == 0
			s.mu.RUnlock()
			if empty {
				select {
				case <-s.stopCh:
					return
				case <-time.After(time.Second):
				}
				continue
			}
		}

		// 每次拨号按当前订阅表重建 URL：运行期经 EnsureSymbol 加入的
		// symbol 在断线重连后依然保持订阅（连接中的动态 SUBSCRIBE 只覆盖
		// 当前连接生命周期）。
		url := s.streamURL(market)
		log.Printf("[binance_ws] connecting to %s...", url)
		conn, _, err := dialer.Dial(url, nil)
		if err != nil {
			log.Printf("[binance_ws] connect failed: %v, retrying in 5s", err)
			select {
			case <-s.stopCh:
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}

		s.mu.Lock()
		if market == "swap" {
			s.futuresConn = conn
		} else {
			s.conn = conn
		}
		s.mu.Unlock()

		log.Printf("[binance_ws] connected: %s", market)
		s.readLoop(conn, market)

		// Connection lost — reconnect
		select {
		case <-s.stopCh:
			return
		case <-time.After(3 * time.Second):
			log.Printf("[binance_ws] reconnecting: %s", market)
		}
	}
}

// wsDialer creates a websocket dialer that uses the system proxy
// or auto-detected proxy (e.g., Clash/SS/V2Ray on common ports).
func wsDialer() *websocket.Dialer {
	// Check environment variables first
	proxyURL := os.Getenv("HTTP_PROXY")
	if proxyURL == "" {
		proxyURL = os.Getenv("http_proxy")
	}
	if proxyURL == "" {
		proxyURL = os.Getenv("HTTPS_PROXY")
	}
	if proxyURL == "" {
		proxyURL = os.Getenv("https_proxy")
	}
	// 环境变量给的代理不可达时回退直连：TUN 模式的系统代理在 IP 层
	// 接管流量，应用层无需（也不能）走一个死掉的代理端口。
	if proxyURL != "" && !testProxy(proxyURL) {
		log.Printf("[binance_ws] proxy %s unreachable, falling back to direct dial", proxyURL)
		proxyURL = ""
	}
	if proxyURL == "" {
		// Try common proxy ports
		for _, addr := range []string{"http://127.0.0.1:7897", "http://127.0.0.1:7890", "http://127.0.0.1:1080", "http://127.0.0.1:10808"} {
			if testProxy(addr) {
				proxyURL = addr
				log.Printf("[binance_ws] auto-detected proxy: %s", proxyURL)
				break
			}
		}
	}

	dialer := *websocket.DefaultDialer
	d := &dialer
	if proxyURL != "" {
		proxy, err := url.Parse(proxyURL)
		if err == nil {
			d = &websocket.Dialer{
				Proxy:            http.ProxyURL(proxy),
				HandshakeTimeout: 10 * time.Second,
			}
			log.Printf("[binance_ws] using proxy: %s", proxyURL)
		}
	}
	d.HandshakeTimeout = 10 * time.Second
	return d
}

// testProxy checks if a proxy is reachable.
func testProxy(proxyURL string) bool {
	proxy, err := url.Parse(proxyURL)
	if err != nil {
		return false
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxy)},
		Timeout:   2 * time.Second,
	}
	resp, err := client.Get("http://www.gstatic.com/generate_204")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

func (s *BinanceWSStream) readLoop(conn *websocket.Conn, market string) {
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}

		_, msg, err := conn.ReadMessage()
		if err != nil {
			log.Printf("[binance_ws] read error: %v", err)
			return
		}

		s.handleMessage(msg, market)
	}
}

func (s *BinanceWSStream) handleMessage(msg []byte, market string) {
	var envelope struct {
		Stream string          `json:"stream"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(msg, &envelope); err != nil {
		return
	}

	switch {
	case strings.Contains(envelope.Stream, "@kline_"):
		s.handleKline(envelope.Data, envelope.Stream, market)
	case strings.HasSuffix(envelope.Stream, "@trade"):
		s.handleTrade(envelope.Data, envelope.Stream)
	case strings.HasSuffix(envelope.Stream, "@ticker"):
		s.handleTicker(envelope.Data, envelope.Stream)
	case strings.HasSuffix(envelope.Stream, "@markPrice@1s"):
		s.handleMarkPrice(envelope.Data, envelope.Stream)
	}
}

func (s *BinanceWSStream) handleTrade(data json.RawMessage, stream string) {
	var trade struct {
		Symbol string `json:"s"`
		Price  string `json:"p"`
		Qty    string `json:"q"`
		Time   int64  `json:"T"`
		Buyer  bool   `json:"m"` // true = buyer is maker (sell trade)
	}
	if err := json.Unmarshal(data, &trade); err != nil {
		return
	}

	price := parseFloat(trade.Price)
	qty := parseFloat(trade.Qty)

	// 币安 futures @trade 周期性推送心跳事件（p="0", q="0", st=1）：
	// 零价 tick 进缓存会污染 GetPrice、进总线会把防瀑布检测器打成"100% 跌幅"
	// 狂闪并间歇性拦截开仓/补仓（2026-10-15 生产实证）。
	if price <= 0 {
		return
	}

	s.pricesMu.Lock()
	s.prices[trade.Symbol] = price
	s.pricesTs[trade.Symbol] = time.Now().UnixMilli()
	s.pricesMu.Unlock()
	s.recordFreshTick(trade.Symbol, price)

	tick := model.Tick{
		Symbol:    trade.Symbol,
		Last:      price,
		Bid:       price * 0.9999,
		Ask:       price * 1.0001,
		Volume:    qty,
		Timestamp: trade.Time,
	}

	// Publish to event bus for strategies（RUST_FEED=true 时由 Rust 流接管）
	if s.bus != nil && s.tickPublishEnabled {
		s.bus.PublishBlocking(event.Event{
			Type:   event.TypeTick,
			Symbol: trade.Symbol,
			Data:   tick,
		})
	}

	if s.onTick != nil {
		s.onTick(tick)
	}
	// Feed real price to frontend WS
	if s.onRealPrice != nil {
		s.onRealPrice(trade.Symbol, price)
	}
}

func (s *BinanceWSStream) handleKline(data json.RawMessage, stream string, market string) {
	var payload struct {
		Symbol string `json:"s"`
		Kline  struct {
			OpenTime  int64  `json:"t"`
			CloseTime int64  `json:"T"`
			Symbol    string `json:"s"`
			Interval  string `json:"i"`
			Open      string `json:"o"`
			Close     string `json:"c"`
			High      string `json:"h"`
			Low       string `json:"l"`
			Volume    string `json:"v"`
			Closed    bool   `json:"x"`
		} `json:"k"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	// Only closed bars reach strategies; forming bars would make OnBar fire
	// repeatedly for the same timestamp and corrupt indicators.
	if !payload.Kline.Closed {
		return
	}
	symbol := strings.ToUpper(payload.Symbol)
	if symbol == "" {
		symbol = strings.ToUpper(payload.Kline.Symbol)
	}
	interval := strings.ToLower(payload.Kline.Interval)
	closePrice := parseFloat(payload.Kline.Close)
	if symbol == "" || interval == "" || closePrice <= 0 {
		return
	}

	dedupeKey := symbol + "|" + interval
	s.klineMu.Lock()
	if payload.Kline.OpenTime <= s.klineLast[dedupeKey] {
		s.klineMu.Unlock()
		return
	}
	s.klineLast[dedupeKey] = payload.Kline.OpenTime
	s.klineMu.Unlock()

	bar := model.Bar{
		Symbol:   symbol,
		Open:     parseFloat(payload.Kline.Open),
		High:     parseFloat(payload.Kline.High),
		Low:      parseFloat(payload.Kline.Low),
		Close:    closePrice,
		Volume:   parseFloat(payload.Kline.Volume),
		Interval: interval,
		Time:     payload.Kline.OpenTime,
	}

	// A closed bar is also the freshest price we have for the symbol.
	s.pricesMu.Lock()
	s.prices[symbol] = closePrice
	s.pricesTs[symbol] = time.Now().UnixMilli()
	s.pricesMu.Unlock()

	if s.onKline != nil {
		s.onKline(bar, market)
	} else if s.bus != nil {
		// Standalone streams (tests or future non-feeder consumers) still
		// publish; production routes through onKline so the feeder owns
		// cross-source dedupe.
		s.bus.PublishBlocking(event.Event{Type: event.TypeBar, Symbol: symbol, Data: bar})
	}
	if s.onBar != nil {
		s.onBar(bar)
	}
}

func (s *BinanceWSStream) handleTicker(data json.RawMessage, stream string) {
	var ticker struct {
		Symbol         string `json:"s"`
		LastPrice      string `json:"c"`
		OpenPrice      string `json:"o"`
		HighPrice      string `json:"h"`
		LowPrice       string `json:"l"`
		Volume         string `json:"v"`
		BidPrice       string `json:"b"`
		AskPrice       string `json:"a"`
		PriceChange    string `json:"p"`
		PriceChangePct string `json:"P"`
	}
	if err := json.Unmarshal(data, &ticker); err != nil {
		return
	}

	last := parseFloat(ticker.LastPrice)
	high := parseFloat(ticker.HighPrice)
	low := parseFloat(ticker.LowPrice)
	vol := parseFloat(ticker.Volume)
	_ = parseFloat(ticker.BidPrice)
	_ = parseFloat(ticker.AskPrice)

	// 同上：零价/负价事件不得污染价格缓存（防御与 @trade 心跳同类的畸形帧）。
	if last <= 0 {
		return
	}

	s.pricesMu.Lock()
	s.prices[ticker.Symbol] = last
	s.pricesTs[ticker.Symbol] = time.Now().UnixMilli()
	s.pricesMu.Unlock()

	// Build bar-like data from the 24h ticker for the optional local onBar
	// callback only. It must NOT be published on the bus as TypeBar: it is not
	// a real kline, and mixing it with real closed klines (market.KlineFeeder)
	// would corrupt bar-consuming strategies. Real klines are published by
	// market.KlineFeeder polling Binance REST.
	bar := model.Bar{
		Symbol:   ticker.Symbol,
		Open:     parseFloat(ticker.OpenPrice),
		High:     high,
		Low:      low,
		Close:    last,
		Volume:   vol,
		Interval: "1m",
		Time:     time.Now().UnixMilli(),
	}

	if s.onBar != nil {
		s.onBar(bar)
	}
}

func (s *BinanceWSStream) handleMarkPrice(data json.RawMessage, stream string) {
	var mark struct {
		Symbol      string `json:"s"`
		MarkPrice   string `json:"p"`
		FundingRate string `json:"r"`
		NextFunding int64  `json:"T"`
	}
	if err := json.Unmarshal(data, &mark); err != nil {
		return
	}

	price := parseFloat(mark.MarkPrice)
	if price <= 0 {
		return
	}

	// Update price cache (mark price is more accurate for contract positions)
	s.pricesMu.Lock()
	s.prices[mark.Symbol] = price
	s.pricesTs[mark.Symbol] = time.Now().UnixMilli()
	s.pricesMu.Unlock()
	s.recordFreshTick(mark.Symbol, price)

	// Publish mark price event for contract position updates
	if s.bus != nil {
		s.bus.Publish(event.Event{
			Type:   event.TypeTick,
			Symbol: mark.Symbol,
			Data: model.Tick{
				Symbol:    mark.Symbol,
				Last:      price,
				Bid:       price * 0.9999,
				Ask:       price * 1.0001,
				Timestamp: time.Now().UnixMilli(),
			},
		})
	}

	// Feed mark price to conditional engine and frontend
	if s.onRealPrice != nil {
		s.onRealPrice(mark.Symbol, price)
	}
}

func (s *BinanceWSStream) keepalive() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.mu.RLock()
			conns := []*websocket.Conn{s.conn, s.futuresConn}
			s.mu.RUnlock()
			for _, conn := range conns {
				if conn != nil {
					s.writeMu.Lock()
					conn.WriteMessage(websocket.PingMessage, nil)
					s.writeMu.Unlock()
				}
			}
		}
	}
}

// symbolStreams 展开单个 symbol 的组合流名（成交/24h ticker/合约标记价）。
func symbolStreams(sym string) []string {
	sym = strings.ToLower(sym)
	return []string{
		fmt.Sprintf("%s@trade", sym),
		fmt.Sprintf("%s@ticker", sym),
		fmt.Sprintf("%s@markPrice@1s", sym), // Mark price for contract positions
	}
}

// streamURL 按当前订阅表构建 combined stream URL。
func (s *BinanceWSStream) streamURL(marketType ...string) string {
	market := wsMarketType(marketType)
	s.mu.RLock()
	syms := append([]string(nil), s.symbols...)
	if market == "swap" {
		syms = append([]string(nil), s.futuresSymbols...)
	}
	s.mu.RUnlock()
	var streams []string
	for _, sym := range syms {
		streams = append(streams, symbolStreams(sym)...)
	}
	s.klineMu.Lock()
	prefix := market + "|"
	for key := range s.klineSubs {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		parts := strings.SplitN(strings.TrimPrefix(key, prefix), "|", 2)
		if len(parts) != 2 {
			continue
		}
		streams = append(streams, fmt.Sprintf("%s@kline_%s", parts[0], parts[1]))
	}
	s.klineMu.Unlock()
	if market == "swap" {
		return fmt.Sprintf("wss://fstream.binance.com/stream?streams=%s", strings.Join(streams, "/"))
	}
	return fmt.Sprintf("wss://stream.binance.com:9443/stream?streams=%s", strings.Join(streams, "/"))
}

// EnsureSymbol 动态订阅新交易对（策略/网格启动时按需扩展行情覆盖——启动列表
// 之外的 symbol 的 tick 此前永不到达，CRA 防瀑布与运行面板现价对它们失效）。
// 已订阅去重；连接中立即发 SUBSCRIBE 帧，未连接/断线时只并入订阅表，下次
// （重）连拨号统一带上（connect 每次拨号重建 URL）。
func (s *BinanceWSStream) EnsureSymbol(symbol string, marketType ...string) {
	sym := strings.ToLower(strings.TrimSpace(symbol))
	if sym == "" {
		return
	}
	market := wsMarketType(marketType)
	s.mu.Lock()
	syms := &s.symbols
	conn := s.conn
	if market == "swap" {
		syms = &s.futuresSymbols
		conn = s.futuresConn
	}
	for _, existing := range *syms {
		if existing == sym {
			s.mu.Unlock()
			return
		}
	}
	*syms = append(*syms, sym)
	s.mu.Unlock()

	if conn == nil {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := conn.WriteJSON(map[string]any{
		"method": "SUBSCRIBE",
		"params": symbolStreams(sym),
		"id":     time.Now().UnixMilli(),
	}); err != nil {
		log.Printf("[binance_ws] dynamic subscribe %s failed: %v（已入订阅表，重连后生效）", sym, err)
	}
}

// EnsureKline subscribes to a closed-bar kline stream for symbol+interval.
// Strategies call this through KlineFeeder so OnBar receives a bar within
// milliseconds of the candle close instead of waiting for the 20s REST poll.
// Subscriptions persist across reconnects (streamURL rebuilds from them).
func (s *BinanceWSStream) EnsureKline(symbol, interval string, marketType ...string) {
	sym := strings.ToLower(strings.TrimSpace(symbol))
	iv := strings.ToLower(strings.TrimSpace(interval))
	if sym == "" || iv == "" {
		return
	}
	market := wsMarketType(marketType)
	key := market + "|" + sym + "|" + iv

	s.klineMu.Lock()
	if s.klineSubs[key] {
		s.klineMu.Unlock()
		return
	}
	s.klineSubs[key] = true
	s.klineMu.Unlock()

	s.mu.RLock()
	conn := s.conn
	if market == "swap" {
		conn = s.futuresConn
	}
	s.mu.RUnlock()
	if conn == nil {
		return
	}

	stream := fmt.Sprintf("%s@kline_%s", sym, iv)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := conn.WriteJSON(map[string]any{
		"method": "SUBSCRIBE",
		"params": []string{stream},
		"id":     time.Now().UnixMilli(),
	}); err != nil {
		log.Printf("[binance_ws] kline subscribe %s failed: %v（已入订阅表，重连后生效）", stream, err)
	}
}

// ReleaseKline 撤销 symbol+interval 的收盘 K 线订阅（策略/网格停止、最后一个
// 消费者释放时调用）。从订阅表删除，断线重连后不再带上；连接中发 UNSUBSCRIBE
// 帧。与 EnsureKline 成对，避免订阅集合只增不减导致流越积越多。
func (s *BinanceWSStream) ReleaseKline(symbol, interval string, marketType ...string) {
	sym := strings.ToLower(strings.TrimSpace(symbol))
	iv := strings.ToLower(strings.TrimSpace(interval))
	if sym == "" || iv == "" {
		return
	}
	market := wsMarketType(marketType)
	key := market + "|" + sym + "|" + iv

	s.klineMu.Lock()
	if !s.klineSubs[key] {
		s.klineMu.Unlock()
		return
	}
	delete(s.klineSubs, key)
	delete(s.klineLast, key)
	s.klineMu.Unlock()

	s.mu.RLock()
	conn := s.conn
	if market == "swap" {
		conn = s.futuresConn
	}
	s.mu.RUnlock()
	if conn == nil {
		return
	}

	stream := fmt.Sprintf("%s@kline_%s", sym, iv)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := conn.WriteJSON(map[string]any{
		"method": "UNSUBSCRIBE",
		"params": []string{stream},
		"id":     time.Now().UnixMilli(),
	}); err != nil {
		log.Printf("[binance_ws] kline unsubscribe %s failed: %v（订阅表已移除，重连后生效）", stream, err)
	}
}

// ReleaseSymbol 撤销某交易对的 tick/ticker/markPrice 订阅（与 EnsureSymbol 成对）。
// 从订阅表删除；连接中发 UNSUBSCRIBE 帧。若该 symbol 仍被其他消费者 Ensure 过，
// 由调用方按引用计数保证最后一个释放才调用本方法。
func (s *BinanceWSStream) ReleaseSymbol(symbol string, marketType ...string) {
	sym := strings.ToLower(strings.TrimSpace(symbol))
	if sym == "" {
		return
	}
	market := wsMarketType(marketType)

	s.mu.Lock()
	syms := &s.symbols
	if market == "swap" {
		syms = &s.futuresSymbols
	}
	kept := (*syms)[:0]
	found := false
	for _, existing := range *syms {
		if existing == sym {
			found = true
			continue
		}
		kept = append(kept, existing)
	}
	*syms = kept
	conn := s.conn
	if market == "swap" {
		conn = s.futuresConn
	}
	s.mu.Unlock()

	if !found || conn == nil {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := conn.WriteJSON(map[string]any{
		"method": "UNSUBSCRIBE",
		"params": symbolStreams(sym),
		"id":     time.Now().UnixMilli(),
	}); err != nil {
		log.Printf("[binance_ws] symbol unsubscribe %s failed: %v（订阅表已移除，重连后生效）", sym, err)
	}
}

// GetPrice returns the last known price for a symbol.
// 原始读取：可能是任意时刻的残留值（WS 断连后缓存永冻结，未订阅的 symbol
// 恒为 0）。对新鲜度敏感的消费方（运行面板现价等）应使用 GetPriceFresh。
func (s *BinanceWSStream) GetPrice(symbol string) float64 {
	s.pricesMu.RLock()
	defer s.pricesMu.RUnlock()
	return s.prices[strings.ToUpper(symbol)]
}

// GetPriceFresh 与 GetPrice 同源，但只在缓存新鲜（本地写入时间距今不超过
// maxStale）时返回价格；从未收到该 symbol 行情、缓存冻结超过阈值或价格
// 非正数时返回 0，调用方据此回落其它价格源（如工作周期 K 线最新收盘）。
func (s *BinanceWSStream) GetPriceFresh(symbol string, maxStale time.Duration) float64 {
	s.pricesMu.RLock()
	defer s.pricesMu.RUnlock()
	sym := strings.ToUpper(symbol)
	p := s.prices[sym]
	if p <= 0 {
		return 0
	}
	ts := s.pricesTs[sym]
	if ts <= 0 || time.Since(time.UnixMilli(ts)) > maxStale {
		return 0
	}
	return p
}


// SetFreshnessRecorder 注入行情新鲜度记录钩子：每个**真实** WS tick 调一次。
// 与 InjectTick（REST 兜底补价）严格区分，判活只看真实行情。
func (s *BinanceWSStream) SetFreshnessRecorder(fn func(symbol string, price float64)) {
	s.mu.Lock()
	s.onFreshTick = fn
	s.mu.Unlock()
}

// recordFreshTick 内部调用新鲜度钩子（nil 安全）。
func (s *BinanceWSStream) recordFreshTick(symbol string, price float64) {
	s.mu.RLock()
	fn := s.onFreshTick
	s.mu.RUnlock()
	if fn != nil && price > 0 {
		fn(symbol, price)
	}
}

// InjectTick 把外部价格（断流时的 REST 补价）注入行情管道：写价格缓存、
// 发事件总线、触发 onTick/onRealPrice——与真实 tick 等价，但**不**计入新鲜度。
// 这样 WS 挂掉时逐笔止盈止损仍按真实价格工作（精度降到 1s），而巡检照旧报警。
func (s *BinanceWSStream) InjectTick(tick model.Tick) {
	if tick.Last <= 0 {
		return
	}
	s.pricesMu.Lock()
	s.prices[tick.Symbol] = tick.Last
	s.pricesTs[tick.Symbol] = time.Now().UnixMilli()
	s.pricesMu.Unlock()

	if s.bus != nil {
		s.bus.Publish(event.Event{
			Type:   event.TypeTick,
			Symbol: tick.Symbol,
			Data:   tick,
		})
	}
	s.mu.RLock()
	onTick := s.onTick
	onRealPrice := s.onRealPrice
	s.mu.RUnlock()
	if onTick != nil {
		onTick(tick)
	}
	if onRealPrice != nil {
		onRealPrice(tick.Symbol, tick.Last)
	}
}

// SetTickPublishEnabled 控制是否把本地 WS tick 发布到事件总线。
// RUST_FEED=true 时置 false：策略输入改由 Rust 的 StreamTicks 供给，
// 本地 WS 仅保留 K 线、前端报价与兜底。
func (s *BinanceWSStream) SetTickPublishEnabled(enabled bool) {
	s.tickPublishEnabled = enabled
}

// SetOnTick sets the tick callback.
func (s *BinanceWSStream) SetOnTick(fn func(tick model.Tick)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onTick = fn
}

// SetOnBar sets the bar callback.
func (s *BinanceWSStream) SetOnBar(fn func(bar model.Bar)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onBar = fn
}

// FrontendPriceFeed is called by BinanceWSStream when real price data arrives.
// Set by handler.init() to feed prices to the frontend WebSocket.
var FrontendPriceFeed func(symbol string, price float64)

// SetOnRealPrice sets the real price callback for frontend WS feed.
func (s *BinanceWSStream) SetOnRealPrice(fn func(symbol string, price float64)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRealPrice = fn
}

// SetOnKline registers the closed-bar callback. Production points it at
// market.KlineFeeder.HandleWSKline so WS/REST bars share one dedupe ledger.
func (s *BinanceWSStream) SetOnKline(fn func(bar model.Bar, market string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onKline = fn
}

// SetOnPrice sets a generic price callback (used by conditional order engine).
func (s *BinanceWSStream) SetOnPrice(fn func(symbol string, price float64)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Chain with existing onRealPrice if any
	existing := s.onRealPrice
	if existing != nil {
		s.onRealPrice = func(symbol string, price float64) {
			existing(symbol, price)
			fn(symbol, price)
		}
	} else {
		s.onRealPrice = fn
	}
}

// IsRunning returns true if the stream is active.
func (s *BinanceWSStream) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// SymbolCount 返回订阅的行情流数量（供健康/仪表盘如实展示）。
func (s *BinanceWSStream) SymbolCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.symbols) + len(s.futuresSymbols)
}

func parseFloat(s string) float64 {
	var f float64
	fmt.Sscanf(s, "%f", &f)
	return f
}
