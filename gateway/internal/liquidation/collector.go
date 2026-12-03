package liquidation

// 清算瀑布实时强平流采集器（多源）。
//
// 背景：币安已下线可回溯的强平历史接口（/fapi/v1/allForceOrders 返回错误页），
// 真实强平只能靠 WS 逐笔采集。而本机到 fstream.binance.com 的 WS 握手成功却收不到
// 任何数据帧（实测 aggTrade / markPrice / !forceOrder@arr 全为 0 字节），所以做成多源：
// 币安为主，OKX 的 USDT 永续强平流为备（实测可通），进同一套桶聚合，快照里标明每个源状态。
//
// 只采集与统计，不产生交易信号。

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/xiaotian-quant/gateway/internal/store"
)

const (
	binanceURL = "wss://fstream.binance.com/ws/!forceOrder@arr"
	okxURL     = "wss://ws.okx.com/ws/v5/public"
	bybitURL   = "wss://stream.bybit.com/v5/public/linear"
)

type bucket struct {
	Minute int64   `json:"minute"`
	Buy    float64 `json:"buy"`
	Sell   float64 `json:"sell"`
	BuyN   int     `json:"buy_n"`
	SellN  int     `json:"sell_n"`
}

// SourceState 单个数据源的连接与计数状态。
type SourceState struct {
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Msgs      uint64 `json:"msgs"`
	Events    uint64 `json:"events"`
	LastMsg   int64  `json:"last_msg"`
	Err       string `json:"err,omitempty"`
}

type Collector struct {
	mu        sync.RWMutex
	symbols   map[string]bool
	buckets   map[string]map[int64]*bucket
	closedMax map[string]int64
	sources   map[string]*SourceState
	ctVal     map[string]float64 // OKX 合约面值：symbol -> ctVal
	lastMsg   int64
	events    uint64
}

var (
	inst *Collector
	once sync.Once
)

// Start 启动采集器（幂等）。symbols 为空时读 LIQ_SYMBOLS，再回退三主流。
func Start(symbols []string) *Collector {
	once.Do(func() {
		if strings.EqualFold(os.Getenv("LIQ_TAPE_ENABLED"), "false") {
			log.Printf("[liq-tape] disabled by LIQ_TAPE_ENABLED=false")
			return
		}
		if len(symbols) == 0 {
			for _, s := range strings.Split(os.Getenv("LIQ_SYMBOLS"), ",") {
				s = strings.ToUpper(strings.TrimSpace(s))
				if s != "" {
					symbols = append(symbols, s)
				}
			}
		}
		if len(symbols) == 0 {
			symbols = []string{"SOLUSDT", "ETHUSDT", "BTCUSDT"}
		}
		c := &Collector{
			symbols:   map[string]bool{},
			buckets:   map[string]map[int64]*bucket{},
			closedMax: map[string]int64{},
			sources:   map[string]*SourceState{},
			ctVal: map[string]float64{
				"BTCUSDT": 0.01,
				"ETHUSDT": 0.1,
				"SOLUSDT": 1,
			},
		}
		for _, s := range symbols {
			c.symbols[s] = true
			c.buckets[s] = map[int64]*bucket{}
			c.closedMax[s] = 0
		}
		inst = c
		log.Printf("[liq-tape] collecting %s", strings.Join(symbols, ","))

		c.ensureTable()
		c.restoreRecent()

		go c.flushLoop()
		go c.cleanupLoop()
		go c.fetchOKXContractValues()

		want := strings.ToLower(os.Getenv("LIQ_SOURCES"))
		if want == "" {
			want = "binance,okx"
		}
		for _, name := range strings.Split(want, ",") {
			switch strings.TrimSpace(name) {
			case "binance":
				go c.runSource("binance", c.readBinance)
			case "okx":
				go c.runSource("okx", c.readOKX)
			case "bybit":
				go c.runSource("bybit", c.readBybit)
			}
		}
	})
	return inst
}

// Get 返回已启动的采集器实例，未启动时为 nil。
func Get() *Collector { return inst }

func (c *Collector) ensureTable() {
	db := store.GetDB()
	if db == nil {
		return
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS liquidation_minutes (
		symbol TEXT NOT NULL,
		minute BIGINT NOT NULL,
		buy_notional DOUBLE PRECISION NOT NULL DEFAULT 0,
		sell_notional DOUBLE PRECISION NOT NULL DEFAULT 0,
		buy_count INTEGER NOT NULL DEFAULT 0,
		sell_count INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (symbol, minute)
	)`); err != nil {
		log.Printf("[liq-tape] WARN create table: %v", err)
	}
}

func (c *Collector) restoreRecent() {
	db := store.GetDB()
	if db == nil {
		return
	}
	cut := time.Now().Unix() - 86400
	rows, err := db.Query(`SELECT symbol, minute, buy_notional, sell_notional, buy_count, sell_count
		FROM liquidation_minutes WHERE minute >= $1`, cut)
	if err != nil {
		log.Printf("[liq-tape] WARN load recent: %v", err)
		return
	}
	defer rows.Close()
	n := 0
	c.mu.Lock()
	defer c.mu.Unlock()
	for rows.Next() {
		var sym string
		var b bucket
		if rows.Scan(&sym, &b.Minute, &b.Buy, &b.Sell, &b.BuyN, &b.SellN) != nil {
			continue
		}
		if !c.symbols[sym] {
			continue
		}
		cp := b
		c.buckets[sym][b.Minute] = &cp
		if b.Minute > c.closedMax[sym] {
			c.closedMax[sym] = b.Minute
		}
		n++
	}
	if n > 0 {
		log.Printf("[liq-tape] restored %d minute buckets from PG", n)
	}
}

// ── 源状态 ──

func (c *Collector) markConnected(name string, ok bool, errMsg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, exists := c.sources[name]
	if !exists {
		s = &SourceState{Name: name}
		c.sources[name] = s
	}
	s.Connected = ok
	s.Err = errMsg
}

func (c *Collector) markMsg(name string) {
	c.mu.Lock()
	if s := c.sources[name]; s != nil {
		s.Msgs++
	}
	c.mu.Unlock()
}

func (c *Collector) addEvent(src, sym, side string, notional float64, tsMs int64) {
	sym = strings.ToUpper(sym)
	if notional <= 0 {
		return
	}
	if tsMs <= 0 {
		tsMs = time.Now().UnixMilli()
	}
	minute := tsMs / 60000 * 60

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.symbols[sym] {
		return
	}
	m := c.buckets[sym]
	if m == nil {
		m = map[int64]*bucket{}
		c.buckets[sym] = m
	}
	b, ok := m[minute]
	if !ok {
		b = &bucket{Minute: minute}
		m[minute] = b
	}
	if strings.EqualFold(side, "buy") {
		b.Buy += notional
		b.BuyN++
	} else {
		b.Sell += notional
		b.SellN++
	}
	c.events++
	c.lastMsg = time.Now().UnixMilli()
	if st := c.sources[src]; st != nil {
		st.Events++
		st.LastMsg = c.lastMsg
	}
}

func (c *Collector) runSource(name string, fn func() error) {
	for {
		err := fn()
		msg := ""
		if err != nil {
			msg = err.Error()
			log.Printf("[liq-tape][%s] stream ended: %v (reconnect in 5s)", name, err)
		}
		c.markConnected(name, false, msg)
		time.Sleep(5 * time.Second)
	}
}

// ── 币安 ──

type wsMsg struct {
	Event string `json:"e"`
	Order struct {
		Symbol string `json:"s"`
		Side   string `json:"S"`
		Qty    string `json:"q"`
		Avg    string `json:"ap"`
		Filled string `json:"z"`
		Time   int64  `json:"T"`
	} `json:"o"`
}

func (c *Collector) readBinance() error {
	url := os.Getenv("LIQ_BINANCE_WS")
	if url == "" {
		url = binanceURL
	}
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(90 * time.Second)) })
	c.markConnected("binance", true, "")
	log.Printf("[liq-tape][binance] connected %s", url)

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		c.markMsg("binance")
		var msg wsMsg
		if json.Unmarshal(data, &msg) != nil || msg.Event != "forceOrder" {
			continue
		}
		qty := parseFloat(msg.Order.Filled)
		if qty <= 0 {
			qty = parseFloat(msg.Order.Qty)
		}
		px := parseFloat(msg.Order.Avg)
		c.addEvent("binance", msg.Order.Symbol, msg.Order.Side, qty*px, msg.Order.Time)
	}
}

// ── OKX ──

type okxMsg struct {
	Arg struct {
		Channel  string `json:"channel"`
		InstType string `json:"instType"`
	} `json:"arg"`
	Data []struct {
		InstID  string `json:"instId"`
		Details []struct {
			Side string `json:"side"`
			Sz   string `json:"sz"`
			BkPx string `json:"bkPx"`
			TS   string `json:"ts"`
		} `json:"details"`
	} `json:"data"`
}

func (c *Collector) readOKX() error {
	conn, _, err := websocket.DefaultDialer.Dial(okxURL, nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)
	if err := conn.WriteMessage(websocket.TextMessage,
		[]byte(`{"op":"subscribe","args":[{"channel":"liquidation-orders","instType":"SWAP"}]}`)); err != nil {
		return err
	}
	c.markConnected("okx", true, "")
	log.Printf("[liq-tape][okx] connected %s", okxURL)

	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for range t.C {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"op":"ping"}`)); err != nil {
				return
			}
		}
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		c.markMsg("okx")
		if string(data) == "ping" {
			_ = conn.WriteMessage(websocket.TextMessage, []byte("pong"))
			continue
		}
		var msg okxMsg
		if json.Unmarshal(data, &msg) != nil || msg.Arg.Channel != "liquidation-orders" {
			continue
		}
		for _, d := range msg.Data {
			sym, ok := okxSymbol(d.InstID)
			if !ok {
				continue
			}
			c.mu.RLock()
			ct := c.ctVal[sym]
			c.mu.RUnlock()
			if ct <= 0 {
				continue
			}
			for _, det := range d.Details {
				c.addEvent("okx", sym, det.Side, parseFloat(det.Sz)*ct*parseFloat(det.BkPx), int64(parseFloat(det.TS)))
			}
		}
	}
}

// okxSymbol 把 BTC-USDT-SWAP 映射成 BTCUSDT。
func okxSymbol(instID string) (string, bool) {
	if !strings.HasSuffix(instID, "-USDT-SWAP") {
		return "", false
	}
	return strings.ReplaceAll(strings.TrimSuffix(instID, "-USDT-SWAP"), "-", "") + "USDT", true
}

func (c *Collector) fetchOKXContractValues() {
	client := &http.Client{Timeout: 12 * time.Second}
	c.mu.RLock()
	var syms []string
	for s := range c.symbols {
		syms = append(syms, s)
	}
	c.mu.RUnlock()
	for _, sym := range syms {
		instID := strings.TrimSuffix(sym, "USDT") + "-USDT-SWAP"
		u := "https://www.okx.com/api/v5/public/instruments?instType=SWAP&instId=" + instID
		resp, err := client.Get(u)
		if err != nil {
			log.Printf("[liq-tape][okx] ctVal fetch %s: %v", sym, err)
			continue
		}
		var body struct {
			Data []struct {
				CtVal string `json:"ctVal"`
			} `json:"data"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err != nil || len(body.Data) == 0 {
			continue
		}
		if v := parseFloat(body.Data[0].CtVal); v > 0 {
			c.mu.Lock()
			c.ctVal[sym] = v
			c.mu.Unlock()
			log.Printf("[liq-tape][okx] ctVal %s = %v", sym, v)
		}
	}
}

// ── Bybit ──

type bybitMsg struct {
	Topic string `json:"topic"`
	Op    string `json:"op"`
	Data  []struct {
		T    int64  `json:"T"`
		S    string `json:"s"`
		Side string `json:"S"`
		V    string `json:"v"`
		P    string `json:"p"`
	} `json:"data"`
}

func (c *Collector) readBybit() error {
	conn, _, err := websocket.DefaultDialer.Dial(bybitURL, nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)
	var args []string
	c.mu.RLock()
	for sym := range c.symbols {
		args = append(args, `"allLiquidation.`+sym+`"`)
	}
	c.mu.RUnlock()
	if err := conn.WriteMessage(websocket.TextMessage,
		[]byte(`{"op":"subscribe","args":[`+strings.Join(args, ",")+`]}`)); err != nil {
		return err
	}
	c.markConnected("bybit", true, "")
	log.Printf("[liq-tape][bybit] connected %s", bybitURL)

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		c.markMsg("bybit")
		var msg bybitMsg
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Op == "ping" {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"op":"pong"}`))
			continue
		}
		if !strings.HasPrefix(msg.Topic, "allLiquidation.") {
			continue
		}
		for _, d := range msg.Data {
			c.addEvent("bybit", d.S, d.Side, parseFloat(d.V)*parseFloat(d.P), d.T)
		}
	}
}

// ── 落库 / 清理 ──

func (c *Collector) flushLoop() {
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	for range t.C {
		c.flush()
	}
}

func (c *Collector) flush() {
	db := store.GetDB()
	if db == nil {
		return
	}
	nowMin := time.Now().Unix() / 60 * 60
	type row struct {
		sym string
		b   bucket
	}
	var rows []row
	c.mu.Lock()
	for sym, m := range c.buckets {
		for minute, b := range m {
			if minute >= nowMin || minute <= c.closedMax[sym] {
				continue
			}
			rows = append(rows, row{sym, *b})
			c.closedMax[sym] = minute
		}
	}
	c.mu.Unlock()
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO liquidation_minutes
			(symbol, minute, buy_notional, sell_notional, buy_count, sell_count)
			VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (symbol, minute) DO UPDATE SET
			buy_notional = EXCLUDED.buy_notional,
			sell_notional = EXCLUDED.sell_notional,
			buy_count = EXCLUDED.buy_count,
			sell_count = EXCLUDED.sell_count`,
			r.sym, r.b.Minute, r.b.Buy, r.b.Sell, r.b.BuyN, r.b.SellN); err != nil {
			log.Printf("[liq-tape] WARN flush %s %d: %v", r.sym, r.b.Minute, err)
		}
	}
}

func (c *Collector) cleanupLoop() {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for range t.C {
		db := store.GetDB()
		if db == nil {
			continue
		}
		if _, err := db.Exec(`DELETE FROM liquidation_minutes WHERE minute < $1`,
			time.Now().Unix()-30*86400); err != nil {
			log.Printf("[liq-tape] WARN cleanup: %v", err)
		}
	}
}

// ── 快照 ──

type SymbolView struct {
	Symbol    string   `json:"symbol"`
	OneMin    float64  `json:"one_min"`
	FiveMin   float64  `json:"five_min"`
	Hour      float64  `json:"hour"`
	Baseline  float64  `json:"baseline"`
	Ratio     float64  `json:"ratio"`
	State     string   `json:"state"`
	Dominant  string   `json:"dominant"`
	BuyShare  float64  `json:"buy_share"`
	Buckets   []bucket `json:"buckets"`
	Events24h int      `json:"events_24h"`
}

type Snapshot struct {
	Enabled   bool          `json:"enabled"`
	Connected bool          `json:"connected"`
	LastMsg   int64         `json:"last_msg"`
	Events    uint64        `json:"events"`
	Items     []SymbolView  `json:"items"`
	Sources   []SourceState `json:"sources"`
	UpdatedAt int64         `json:"updated_at"`
}

func (c *Collector) Take(symbols []string) Snapshot {
	now := time.Now().Unix()
	nowMin := now / 60 * 60
	c.mu.RLock()
	defer c.mu.RUnlock()

	if len(symbols) == 0 {
		for s := range c.symbols {
			symbols = append(symbols, s)
		}
		sort.Strings(symbols)
	}
	snap := Snapshot{Enabled: true, LastMsg: c.lastMsg, Events: c.events, UpdatedAt: now * 1000}
	for _, s := range c.sources {
		if s.Connected {
			snap.Connected = true
		}
		snap.Sources = append(snap.Sources, *s)
	}
	sort.Slice(snap.Sources, func(i, j int) bool { return snap.Sources[i].Name < snap.Sources[j].Name })

	for _, sym := range symbols {
		sym = strings.ToUpper(sym)
		m := c.buckets[sym]
		v := SymbolView{Symbol: sym, State: "normal", Dominant: "buy", Buckets: []bucket{}}

		var one, five, hour, buy5, sell5 float64
		var dayTotals []float64
		var events int
		for minute, b := range m {
			events += b.BuyN + b.SellN
			if minute >= nowMin-86400 {
				dayTotals = append(dayTotals, b.Buy+b.Sell)
			}
			if minute >= nowMin-60 {
				one += b.Buy + b.Sell
			}
			if minute >= nowMin-300 {
				five += b.Buy + b.Sell
				buy5 += b.Buy
				sell5 += b.Sell
			}
			if minute >= nowMin-3600 {
				hour += b.Buy + b.Sell
			}
		}
		v.OneMin, v.FiveMin, v.Hour, v.Events24h = one, five, hour, events

		// 基准 = 近 24h 有数据的分钟的名义中位数；样本太少置 0，不硬算倍数。
		if len(dayTotals) >= 10 {
			sort.Float64s(dayTotals)
			mid := len(dayTotals) / 2
			if len(dayTotals)%2 == 0 {
				v.Baseline = (dayTotals[mid-1] + dayTotals[mid]) / 2
			} else {
				v.Baseline = dayTotals[mid]
			}
		}
		if v.Baseline > 0 {
			v.Ratio = five / (v.Baseline * 5)
		}
		switch {
		case v.Ratio >= 5:
			v.State = "cascade"
		case v.Ratio >= 2:
			v.State = "elevated"
		}
		if buy5+sell5 > 0 {
			v.BuyShare = buy5 / (buy5 + sell5)
		}
		if sell5 > buy5 {
			v.Dominant = "sell"
		}
		for i := int64(59); i >= 0; i-- {
			minute := nowMin - i*60
			if b, ok := m[minute]; ok {
				v.Buckets = append(v.Buckets, *b)
			} else {
				v.Buckets = append(v.Buckets, bucket{Minute: minute})
			}
		}
		snap.Items = append(snap.Items, v)
	}
	return snap
}

func parseFloat(s string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v
}
