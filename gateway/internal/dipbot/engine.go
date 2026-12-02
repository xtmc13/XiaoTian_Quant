package dipbot

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/xiaotian-quant/gateway/internal/adapter"
	"github.com/xiaotian-quant/gateway/internal/service"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// ── 后台循环 ─────────────────────────────────────────────
// 每 30s 扫一次到期用户：先对账挂单、再管理持仓、最后按 scan_interval 找新机会。
// 同一用户重入保护；任何用户级错误只记事件，不影响其他用户。

var (
	engMu       sync.Mutex
	engRunning  = map[int64]bool{}
	engLastScan = map[int64]time.Time{}
	engStop     = false
)

func Start() {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			if engStop {
				return
			}
			tickAll()
		}
	}()
}

// Stop 仅测试用。
func Stop() { engStop = true }

func tickAll() {
	if err := ensureTables(); err != nil {
		log.Printf("[dipbot] ensure tables: %v", err)
		return
	}
	for _, uid := range listUsers() {
		cfg, err := LoadConfig(uid)
		if err != nil || !cfg.Enabled {
			continue
		}
		engMu.Lock()
		if engRunning[uid] {
			engMu.Unlock()
			continue
		}
		engRunning[uid] = true
		engMu.Unlock()
		go func(uid int64, cfg Config) {
			defer func() { engMu.Lock(); delete(engRunning, uid); engMu.Unlock() }()
			runTick(uid, cfg)
		}(uid, cfg)
	}
}

// ForceScan 供 API 手动触发一轮（不受 scan_interval 限制）。
func ForceScan(userID int64) error {
	cfg, err := LoadConfig(userID)
	if err != nil {
		return err
	}
	engMu.Lock()
	if engRunning[userID] {
		engMu.Unlock()
		return fmt.Errorf("engine busy, retry later")
	}
	engRunning[userID] = true
	engMu.Unlock()
	defer func() { engMu.Lock(); delete(engRunning, userID); engMu.Unlock() }()
	engLastScan[userID] = time.Time{}
	runTick(userID, cfg)
	return nil
}

func runTick(userID int64, cfg Config) {
	if !cfg.Enabled {
		return // 暂停态一律不动：不挂单、不平仓
	}
	var ad *adapter.BinanceAdapter
	if !cfg.DryRun {
		a, err := liveAdapter()
		if err != nil {
			addEvent(userID, "error", "", "实盘凭证不可用: "+err.Error())
			return
		}
		ad = a
	}
	syncEntries(userID, cfg, ad)
	managePositions(userID, cfg, ad)

	engMu.Lock()
	last := engLastScan[userID]
	due := time.Since(last) >= time.Duration(cfg.ScanIntervalSec)*time.Second
	if due {
		engLastScan[userID] = time.Now()
	}
	engMu.Unlock()
	if due {
		scan(userID, cfg, ad)
	}
}

func liveAdapter() (*adapter.BinanceAdapter, error) {
	k, s, _, err := store.GetVault().GetOrReload("binance")
	if err != nil {
		return nil, err
	}
	if k == "" || s == "" {
		return nil, fmt.Errorf("binance credentials empty")
	}
	return adapter.NewBinanceAdapter(k, s, false), nil
}

func market() *service.MarketDataService { return service.GetMarketService() }

func toF(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func lastPrice(symbol string) float64 {
	tk, err := market().GetTicker(symbol)
	if err != nil {
		return 0
	}
	for _, k := range []string{"lastPrice", "price", "last"} {
		if v, ok := tk[k]; ok {
			if p := toF(v); p > 0 {
				return p
			}
		}
	}
	return 0
}

// ── 挂单层 ───────────────────────────────────────────────

func syncEntries(userID int64, cfg Config, ad *adapter.BinanceAdapter) {
	for _, e := range pendingEntries(userID) {
		// 过期撤单
		if time.Now().After(e.ExpiresAt) {
			if ad != nil && e.OrderID != "" {
				_, _ = ad.CancelOrder(e.Symbol, e.OrderID)
			}
			updateEntryStatus(e.ID, "expired", "")
			addEvent(userID, "info", e.Symbol, fmt.Sprintf("挂单超时撤单 @%.6g", e.Price))
			continue
		}
		if e.DryRun || ad == nil {
			// 模拟：1m 最低价触及挂单价即按 maker 成交
			kl, err := market().FetchKlines(e.Symbol, "1m", 5)
			if err != nil {
				continue
			}
			low := math.MaxFloat64
			for _, b := range kl {
				if l := toF(b["low"]); l > 0 && l < low {
					low = l
				}
			}
			if low <= e.Price {
				updateEntryStatus(e.ID, "filled", "")
				applyFill(userID, cfg, e.Symbol, e.Price, e.Qty, e.Price*e.Qty*cfg.FeePct)
				addEvent(userID, "trade", e.Symbol, fmt.Sprintf("[模拟] 阶梯买入成交 @%.6g 数量 %.6g", e.Price, e.Qty))
			}
			continue
		}
		// 实盘：不在挂单列表里 → 查成交明细
		open, err := ad.GetOpenOrders(e.Symbol)
		if err != nil {
			continue
		}
		still := false
		for _, o := range open {
			if fmt.Sprint(o["orderId"]) == e.OrderID {
				still = true
				break
			}
		}
		if still {
			continue
		}
		trades, _ := ad.GetOrderTrades(e.Symbol, e.OrderID)
		var qty, quote float64
		for _, t := range trades {
			qty += t.Quantity
			quote += t.Quantity * t.Price
		}
		if qty > 0 {
			px := quote / qty
			updateEntryStatus(e.ID, "filled", "")
			applyFill(userID, cfg, e.Symbol, px, qty, quote*cfg.FeePct)
			addEvent(userID, "trade", e.Symbol, fmt.Sprintf("阶梯买入成交 @%.6g 数量 %.6g", px, qty))
		} else {
			updateEntryStatus(e.ID, "cancelled", "")
			addEvent(userID, "info", e.Symbol, "挂单已被交易所取消/未成交")
		}
	}
}

func applyFill(userID int64, cfg Config, symbol string, price, qty, fee float64) {
	db := store.GetDB()
	if db == nil {
		return
	}
	pos := findOpenPosition(userID, symbol)
	if pos == nil {
		id := uuid.NewString()[:8]
		_, err := db.Exec(`INSERT INTO xt_dip_bot_positions(id,user_id,symbol,qty,avg_price,cost,high_water,status)
			VALUES($1,$2,$3,$4,$5,$6,$7,'open')`, id, userID, symbol, qty, price, price*qty+fee, price)
		if err != nil {
			log.Printf("[dipbot] insert position: %v", err)
		}
		return
	}
	totalQty := pos.Qty + qty
	avg := (pos.Cost + price*qty + fee) / totalQty
	_, err := db.Exec(`UPDATE xt_dip_bot_positions SET qty=$2, avg_price=$3, cost=$4,
		high_water=GREATEST(high_water,$3) WHERE id=$1`, pos.ID, totalQty, avg, pos.Cost+price*qty+fee)
	if err != nil {
		log.Printf("[dipbot] update position: %v", err)
	}
}

func findOpenPosition(userID int64, symbol string) *Position {
	for _, p := range openPositions(userID) {
		if p.Symbol == symbol {
			pp := p
			return &pp
		}
	}
	return nil
}

// ── 持仓管理 ─────────────────────────────────────────────

func managePositions(userID int64, cfg Config, ad *adapter.BinanceAdapter) {
	for _, p := range openPositions(userID) {
		price := lastPrice(p.Symbol)
		if price <= 0 {
			continue
		}
		if price > p.HighWater {
			_, _ = store.GetDB().Exec(`UPDATE xt_dip_bot_positions SET high_water=$2 WHERE id=$1`, p.ID, price)
			p.HighWater = price
		}
		reason := ""
		switch {
		case price <= p.AvgPrice*(1-cfg.StopPct/100):
			reason = "stop_loss"
		case !p.TP1Done && price >= p.AvgPrice*(1+cfg.TP1Pct/100):
			sellQty := p.Qty * cfg.TP1Ratio
			if doSell(userID, cfg, ad, p, price, sellQty, "tp1") {
				remain := p.Qty - sellQty
				_, _ = store.GetDB().Exec(`UPDATE xt_dip_bot_positions SET qty=$2, tp1_done=TRUE WHERE id=$1`, p.ID, remain)
				addEvent(userID, "trade", p.Symbol, fmt.Sprintf("第一批止盈 +%.2f%% 卖出 %.6g", cfg.TP1Pct, sellQty))
				if remain <= 0 {
					continue
				}
			}
			continue
		case price >= p.AvgPrice*(1+cfg.TP2Pct/100):
			reason = "take_profit_2"
		case p.HighWater >= p.AvgPrice*(1+cfg.TrailStartPct/100) && price <= p.HighWater*(1-cfg.TrailCallbackPct/100):
			reason = "trail_stop"
		case time.Since(p.OpenedAt) >= time.Duration(cfg.MaxHoldHours)*time.Hour:
			reason = "max_hold"
		}
		if reason == "" {
			continue
		}
		if doSell(userID, cfg, ad, p, price, p.Qty, reason) {
			closePosition(store.GetDB(), userID, p, price, p.Qty)
			addEvent(userID, "trade", p.Symbol, fmt.Sprintf("清仓 %s @%.6g", reason, price))
		}
	}
}

func doSell(userID int64, cfg Config, ad *adapter.BinanceAdapter, p Position, price, qty float64, reason string) bool {
	if qty <= 0 {
		return false
	}
	if ad == nil {
		// 模拟成交：按现价，扣双边手续费中的卖出侧
		fee := price * qty * cfg.FeePct
		realize(userID, p, price, qty, fee)
		return true
	}
	resp, err := ad.PlaceOrder(p.Symbol, "SELL", "MARKET", 0, qty)
	if err != nil {
		addEvent(userID, "error", p.Symbol, fmt.Sprintf("卖出失败(%s): %v", reason, err))
		return false
	}
	px := price
	if fills, ok := resp["fills"].([]any); ok && len(fills) > 0 {
		var q, quote float64
		for _, f := range fills {
			if fm, ok := f.(map[string]any); ok {
				fq := toF(fm["qty"])
				fp := toF(fm["price"])
				q += fq
				quote += fq * fp
			}
		}
		if q > 0 && quote > 0 {
			px = quote / q
		}
	}
	fee := px * qty * cfg.FeePct
	realize(userID, p, px, qty, fee)
	return true
}

func realize(userID int64, p Position, price, qty, fee float64) {
	proceeds := price * qty
	costPart := p.AvgPrice * qty // 成本按均价摊到卖出的份额
	pnl := proceeds - costPart - fee
	_, _ = store.GetDB().Exec(`UPDATE xt_dip_bot_positions SET realized=realized+$2 WHERE id=$1`, p.ID, pnl)
}

func closePosition(db *sql.DB, userID int64, p Position, price, qty float64) {
	_, _ = db.Exec(`UPDATE xt_dip_bot_positions SET status='closed', qty=0, closed_at=NOW() WHERE id=$1`, p.ID)
}

// ── 信号扫描 ─────────────────────────────────────────────

type signal struct {
	Symbol   string
	Price    float64
	RSI      float64
	DD       float64
	VolMult  float64
	Score    int
	Reasons  []string
	Eligible bool
	Skip     string
}

// ScanOnce 对 watchlist 跑一遍指标，用于页面「现在扫到什么」展示（只读，不下单）。
func ScanOnce(userID int64) []signal {
	cfg, _ := LoadConfig(userID)
	out := []signal{}
	for _, sym := range cfg.Symbols {
		out = append(out, evaluate(sym, cfg))
	}
	return out
}

func evaluate(symbol string, cfg Config) signal {
	s := signal{Symbol: symbol}
	kl, err := market().FetchKlines(symbol, cfg.Interval, 300)
	if err != nil || len(kl) < 60 {
		s.Skip = "行情不可用"
		return s
	}
	closes := make([]float64, 0, len(kl))
	vols := make([]float64, 0, len(kl))
	high24 := 0.0
	for _, b := range kl {
		closes = append(closes, toF(b["close"]))
		vols = append(vols, toF(b["volume"]))
		if h := toF(b["high"]); h > high24 {
			high24 = h
		}
	}
	last := closes[len(closes)-1]
	s.Price = last
	s.RSI = rsi(closes, 14)
	if high24 > 0 {
		s.DD = (high24 - last) / high24 * 100
	}
	_, lower := bollinger(closes, 20, 2)
	var vsum float64
	n := 24
	if len(vols) < n {
		n = len(vols)
	}
	for _, v := range vols[len(vols)-n:] {
		vsum += v
	}
	avgVol := vsum / float64(n)
	if avgVol > 0 {
		s.VolMult = vols[len(vols)-1] / avgVol
	}
	e200 := ema(closes, 200)

	score := 0
	if s.DD >= cfg.DDPct {
		score++
		s.Reasons = append(s.Reasons, fmt.Sprintf("回撤%.1f%%", s.DD))
	}
	if lower > 0 && last <= lower {
		score++
		s.Reasons = append(s.Reasons, "破布林下轨")
	}
	if s.RSI <= cfg.RSIMax {
		score++
		s.Reasons = append(s.Reasons, fmt.Sprintf("RSI%.0f", s.RSI))
	}
	if s.VolMult >= cfg.VolMult {
		score++
		s.Reasons = append(s.Reasons, fmt.Sprintf("放量%.1fx", s.VolMult))
	}
	s.Score = score
	s.Eligible = score >= cfg.MinScore
	if cfg.RequireAboveEma && e200 > 0 && last < e200 {
		s.Eligible = false
		s.Skip = "价格在 EMA200 下方"
	}
	if !s.Eligible && s.Skip == "" {
		s.Skip = "评分不足"
	}
	return s
}

func scan(userID int64, cfg Config, ad *adapter.BinanceAdapter) {
	positions := openPositions(userID)
	pend := pendingEntries(userID)
	if len(positions) >= cfg.MaxPositions {
		return
	}
	if entryCountToday(userID) >= cfg.MaxEntriesPerDay {
		return
	}
	held := map[string]bool{}
	for _, p := range positions {
		held[p.Symbol] = true
	}
	for _, e := range pend {
		held[e.Symbol] = true
	}
	if len(held) > 0 {
		holdings := len(positions) + len(pend)
		if holdings >= cfg.MaxPositions {
			return
		}
	}
	for _, sym := range cfg.Symbols {
		if held[sym] {
			continue
		}
		if cfg.CooldownMin > 0 {
			if t := lastEntryAt(userID, sym); !t.IsZero() && time.Since(t) < time.Duration(cfg.CooldownMin)*time.Minute {
				continue
			}
		}
		sig := evaluate(sym, cfg)
		if !sig.Eligible {
			continue
		}
		if placeLadder(userID, cfg, ad, sig) {
			addEvent(userID, "signal", sym, fmt.Sprintf("触发抄底 评分%d %s @%.6g", sig.Score, strings.Join(sig.Reasons, "/"), sig.Price))
		}
		if len(openPositions(userID))+len(pendingEntries(userID)) >= cfg.MaxPositions {
			return
		}
	}
}

func placeLadder(userID int64, cfg Config, ad *adapter.BinanceAdapter, sig signal) bool {
	tranche := cfg.BudgetPerSymbol / float64(len(cfg.LadderPcts))
	placed := false
	for _, pct := range cfg.LadderPcts {
		price := sig.Price * (1 - pct/100)
		qty := tranche / price
		notional := price * qty
		if notional < 6 { // 币安现货最小名义额 5U，留一点余量
			continue
		}
		e := Entry{
			ID:        uuid.NewString()[:8],
			UserID:    userID,
			Symbol:    sig.Symbol,
			Price:     price,
			Qty:       qty,
			DryRun:    cfg.DryRun || ad == nil,
			ExpiresAt: time.Now().Add(time.Duration(cfg.OrderTTLMin) * time.Minute),
		}
		if ad != nil {
			resp, err := ad.PlaceOrder(sig.Symbol, "BUY", "LIMIT", price, qty)
			if err != nil {
				addEvent(userID, "error", sig.Symbol, fmt.Sprintf("挂单失败 @%.6g: %v", price, err))
				continue
			}
			e.OrderID = fmt.Sprint(resp["orderId"])
		}
		insertEntry(e)
		placed = true
	}
	return placed
}
