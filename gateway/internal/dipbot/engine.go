package dipbot

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sort"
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
	if ad != nil || cfg.DryRun {
		syms, src := EffectiveSymbols(cfg)
		if src == "auto" || src == "auto-fallback" {
			cancelOutOfPoolEntries(userID, cfg, ad, syms)
		}
	}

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
			// 模拟成交：只看「挂单之后」产生的 1m K 线，避免把下单前的低点
			// 当成成交（否则刚挂上就显示成交，成交价还是历史价）。
			kl, err := market().FetchKlines(e.Symbol, "1m", 120)
			if err != nil {
				continue
			}
			cut := e.CreatedAt.UnixMilli() - 60_000 // 容忍 1 根
			low := math.MaxFloat64
			seen := false
			for _, b := range kl {
				if int64(toF(b["time"])) < cut {
					continue
				}
				seen = true
				if l := toF(b["low"]); l > 0 && l < low {
					low = l
				}
			}
			cur := lastPrice(e.Symbol)
			// 兜底：价格已经穿过挂单价但某轮 tick 被重启/限流漏掉，按挂单价补成交，
			// 而不是干等 TTL 到期变成「超时撤单」。
			if (seen && low <= e.Price) || (cur > 0 && cur <= e.Price) {
				updateEntryStatus(e.ID, "filled", "")
				applyFill(userID, cfg, e.Symbol, e.Price, e.Qty, e.Price*e.Qty*cfg.FeePct)
				addEvent(userID, "trade", e.Symbol, fmt.Sprintf("[模拟] 阶梯买入成交 @%.6g 数量 %.6g", e.Price, e.Qty))
				cancelSiblingEntries(userID, cfg, ad, e.Symbol, e.ID)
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
			cancelSiblingEntries(userID, cfg, ad, e.Symbol, e.ID)
		} else {
			updateEntryStatus(e.ID, "cancelled", "")
			addEvent(userID, "info", e.Symbol, "挂单已被交易所取消/未成交")
		}
	}
}

// cancelSiblingEntries 成交一档后撤掉同币其余挂单：三档同时挂着会占满
// max_positions 名额，等它们自然过期既浪费时间又制造「超时」噪音。
func cancelSiblingEntries(userID int64, cfg Config, ad *adapter.BinanceAdapter, symbol, keepID string) {
	for _, e := range pendingEntries(userID) {
		if e.Symbol != symbol || e.ID == keepID {
			continue
		}
		if ad != nil && e.OrderID != "" {
			if _, err := ad.CancelOrder(e.Symbol, e.OrderID); err != nil {
				addEvent(userID, "error", e.Symbol, "撤剩余档失败: "+err.Error())
				continue
			}
		}
		updateEntryStatus(e.ID, "cancelled", "")
		addEvent(userID, "info", e.Symbol, fmt.Sprintf("已成交一档，撤掉同批剩余档 @%.6g", e.Price))
	}
}

func atrOf(symbol, interval string) float64 {
	kl, err := market().FetchKlines(symbol, interval, 120)
	if err != nil || len(kl) < 20 {
		return 0
	}
	highs := make([]float64, 0, len(kl))
	lows := make([]float64, 0, len(kl))
	closes := make([]float64, 0, len(kl))
	for _, b := range kl {
		highs = append(highs, toF(b["high"]))
		lows = append(lows, toF(b["low"]))
		closes = append(closes, toF(b["close"]))
	}
	return atr(highs, lows, closes, 14)
}

func applyFill(userID int64, cfg Config, symbol string, price, qty, fee float64) {
	db := store.GetDB()
	if db == nil {
		return
	}
	atrVal := 0.0
	if cfg.UseATR {
		atrVal = atrOf(symbol, cfg.Interval)
	}
	pos := findOpenPosition(userID, symbol)
	if pos == nil {
		id := uuid.NewString()[:8]
		stop, tp1, tp2, ts, tcb := levelsFor(cfg, price, atrVal)
		_, err := db.Exec(`INSERT INTO xt_dip_bot_positions(id,user_id,symbol,qty,avg_price,cost,high_water,status,atr,stop_price,tp1_price,tp2_price,trail_start,trail_cb)
			VALUES($1,$2,$3,$4,$5,$6,$7,'open',$8,$9,$10,$11,$12,$13)`,
			id, userID, symbol, qty, price, price*qty+fee, price, atrVal, stop, tp1, tp2, ts, tcb)
		if err != nil {
			log.Printf("[dipbot] insert position: %v", err)
		}
		return
	}
	totalQty := pos.Qty + qty
	avg := (pos.Cost + price*qty + fee) / totalQty
	stop, tp1, tp2, ts, tcb := levelsFor(cfg, avg, atrVal)
	_, err := db.Exec(`UPDATE xt_dip_bot_positions SET qty=$2, avg_price=$3, cost=$4,
		high_water=GREATEST(high_water,$3), atr=$5, stop_price=$6, tp1_price=$7, tp2_price=$8, trail_start=$9, trail_cb=$10 WHERE id=$1`,
		pos.ID, totalQty, avg, pos.Cost+price*qty+fee, atrVal, stop, tp1, tp2, ts, tcb)
	if err != nil {
		log.Printf("[dipbot] update position: %v", err)
	}
}

// levelsFor 按均价与入场 ATR 换算四道出场价位；ATR 缺失时返回 0（回落到百分比口径）。
func levelsFor(cfg Config, avg, atrVal float64) (stop, tp1, tp2, trailStart, trailCb float64) {
	if !cfg.UseATR || atrVal <= 0 {
		return 0, 0, 0, 0, 0
	}
	return avg - cfg.StopAtr*atrVal,
		avg + cfg.TP1Atr*atrVal,
		avg + cfg.TP2Atr*atrVal,
		avg + cfg.TrailStartAtr*atrVal,
		cfg.TrailCbAtr * atrVal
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
		stopPrice, tp1Price, tp2Price := p.StopPrice, p.TP1Price, p.TP2Price
		trailStart, trailCb := p.TrailStart, p.TrailCb
		if stopPrice <= 0 || tp1Price <= 0 {
			// 兼容旧仓（ATR 字段为空）：回落到百分比口径
			stopPrice = p.AvgPrice * (1 - cfg.StopPct/100)
			tp1Price = p.AvgPrice * (1 + cfg.TP1Pct/100)
			tp2Price = p.AvgPrice * (1 + cfg.TP2Pct/100)
			trailStart = p.AvgPrice * (1 + cfg.TrailStartPct/100)
			trailCb = p.AvgPrice * cfg.TrailCallbackPct / 100
		}
		// 技术位：只用压力位止盈。支撑位不做止损 —— 支撑是密集成交区，
		// 盘中插针破一下太正常，按"跌破"止损等于把仓位交给随机波动去平；
		// 下行保护统一交给 ATR 硬止损。
		var res float64
		if cfg.StructureExits {
			_, res = StructureLevels(p.Symbol)
		}
		resValid := res > p.AvgPrice*1.005 && price >= res*0.998

		// ① 硬止损（ATR 口径，下行保护的唯一出口）
		if price <= stopPrice {
			if doSell(userID, cfg, ad, p, price, p.Qty, "stop_loss") {
				closePosition(store.GetDB(), userID, p, price, p.Qty)
				addEvent(userID, "trade", p.Symbol, fmt.Sprintf("清仓 stop_loss @%.6g", price))
			}
			continue
		}
		// ② 第一批止盈：卖出 TP1Ratio，剩余仓的止损抬到保本价（含双边手续费）。
		// 之前剩余半仓不抬止损，TP1 后价格回落仍可能亏着离场，看起来像"止盈没生效"。
		// 同时按卖出份额扣减 cost，避免前端"成本"列和 Invested 统计虚高。
		if !p.TP1Done && tp1Price > 0 && price >= tp1Price {
			sellQty := p.Qty * cfg.TP1Ratio
			if doSell(userID, cfg, ad, p, price, sellQty, "tp1") {
				remain := p.Qty - sellQty
				newCost := p.Cost - p.AvgPrice*sellQty
				if newCost < 0 {
					newCost = 0
				}
				beStop := math.Max(p.StopPrice, p.AvgPrice*(1+2*cfg.FeePct))
				_, _ = store.GetDB().Exec(`UPDATE xt_dip_bot_positions SET qty=$2, cost=$3, tp1_done=TRUE, stop_price=$4 WHERE id=$1`,
					p.ID, remain, newCost, beStop)
				addEvent(userID, "trade", p.Symbol, fmt.Sprintf("第一批止盈 @%.6g 卖出 %.6g，剩余 %.6g 止损上移至保本 %.6g", price, sellQty, remain, beStop))
				if remain <= 0 {
					closePosition(store.GetDB(), userID, p, price, sellQty)
					continue
				}
				p.Qty, p.Cost, p.TP1Done = remain, newCost, true
				stopPrice = beStop
			} else {
				continue
			}
		}
		// ③ 全清：压力位 > 第二止盈 > 移动止盈 > 超时。
		// 第二止盈排移动止盈之前：价格一次冲到 +2ATR 时应全清，而不是被回撤线提前扫掉。
		reason := ""
		switch {
		case resValid:
			reason = "resistance_tp"
		case tp2Price > 0 && price >= tp2Price:
			reason = "take_profit_2"
		case p.HighWater >= trailStart && trailCb > 0 && price <= p.HighWater-trailCb:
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
	Atr      float64
	Adx      float64
	Bounce   bool
	Uptrend  bool // 结构：EMA(EmaFast) > EMA(EmaSlow)
	Score    int
	Reasons  []string
	Eligible bool
	Skip     string
}

// lastPoolNote 记住上次播报过的自动选币名单，避免每个周期刷同一条事件。
var lastPoolNote string

// ScanOnce 对 watchlist 跑一遍指标，用于页面「现在扫到什么」展示（只读，不下单）。
func ScanOnce(userID int64) []signal {
	cfg, _ := LoadConfig(userID)
	syms, _ := EffectiveSymbols(cfg)
	return scanOnceWith(userID, cfg, syms)
}

// scanOnceWith 按给定币池跑指标（池由调用方决定，避免重复解析选币器）。
func scanOnceWith(userID int64, cfg Config, syms []string) []signal {
	out := []signal{}
	for _, sym := range syms {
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
	highs := make([]float64, 0, len(kl))
	lows := make([]float64, 0, len(kl))
	high24 := 0.0
	for _, b := range kl {
		closes = append(closes, toF(b["close"]))
		vols = append(vols, toF(b["volume"]))
		hi := toF(b["high"])
		highs = append(highs, hi)
		lows = append(lows, toF(b["low"]))
		if hi > high24 {
			high24 = hi
		}
	}
	last := closes[len(closes)-1]
	s.Price = last
	s.RSI = rsi(closes, 14)
	if high24 > 0 {
		s.DD = (high24 - last) / high24 * 100
	}
	_, lower := bollinger(closes, 20, 2)
	// 量比必须用「已收盘」的 K 线：1h 最后一根是进行中的半根，量通常只有
	// 半天水平，直接拿它比 24 根均值会把量比系统性压低一半，放量条件形同虚设。
	var vsum float64
	n := 24
	if len(vols) < n+2 {
		if len(vols) < 3 {
			n = 0
		} else {
			n = len(vols) - 2
		}
	}
	if n > 0 {
		for _, v := range vols[len(vols)-1-n : len(vols)-1] {
			vsum += v
		}
		if avg := vsum / float64(n); avg > 0 {
			s.VolMult = vols[len(vols)-2] / avg
		}
	}
	e200 := ema(closes, 200)
	eFast := ema(closes, cfg.EmaFast)
	s.Uptrend = eFast > 0 && e200 > 0 && eFast > e200
	s.Atr = atr(highs, lows, closes, 14)
	s.Adx = adx(highs, lows, closes, 14)
	// 反弹确认：本根收阳，或 3 根动量转正（不接还在下砸的刀）
	prev := closes[len(closes)-2]
	s.Bounce = last > prev || (len(closes) >= 4 && last > closes[len(closes)-4])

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
	if cfg.ADXMax > 0 && s.Adx >= cfg.ADXMax {
		if cfg.TrendEntries && s.Uptrend {
			// 强趋势但结构仍是多头：这是换手回调，不是破位，放行
			s.Reasons = append(s.Reasons, "EMA多头")
		} else {
			s.Eligible = false
			if cfg.TrendEntries {
				s.Skip = fmt.Sprintf("ADX%.0f 强趋势且非多头结构", s.Adx)
			} else {
				s.Skip = fmt.Sprintf("ADX%.0f 强趋势，不抄底", s.Adx)
			}
		}
	}
	if cfg.BounceConfirm && !s.Bounce {
		s.Eligible = false
		s.Skip = "等待反弹确认"
	}
	if cfg.UseATR && s.Atr <= 0 {
		s.Eligible = false
		s.Skip = "ATR 不可用"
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
	syms, src := EffectiveSymbols(cfg)
	if src == "auto" || src == "auto-fallback" {
		note := symbolPoolSummary(cfg)
		if note != lastPoolNote {
			lastPoolNote = note
			level := "info"
			if src == "auto-fallback" {
				level = "error"
			}
			addEvent(userID, level, "", note)
		}
	}
	// 盘面感知接入：结论「禁止」直接不放行（瀑布/下跌中继，接就是接刀），
	// 「可候选」优先占仓位名额。感知层自带 60s 缓存，不额外打行情。
	verdict := map[string]string{}
	for _, p := range PerceiveAll(userID) {
		verdict[p.Symbol] = p.Verdict
	}
	type cand struct {
		sig signal
		pri int
	}
	cands := make([]cand, 0, len(syms))
	for _, sym := range syms {
		if held[sym] {
			continue
		}
		if cfg.CooldownMin > 0 {
			if t := lastEntryAt(userID, sym); !t.IsZero() && time.Since(t) < time.Duration(cfg.CooldownMin)*time.Minute {
				continue
			}
		}
		if verdict[sym] == "禁止" {
			continue
		}
		sig := evaluate(sym, cfg)
		if !sig.Eligible {
			continue
		}
		pri := 1
		if verdict[sym] == "可候选" {
			pri = 0
		}
		cands = append(cands, cand{sig: sig, pri: pri})
	}
	// 可候选排前面：仓位只有 3 个，先给盘面最配合的。
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].pri < cands[j].pri })
	for _, c := range cands {
		sig := c.sig
		if placeLadder(userID, cfg, ad, sig) {
			note := verdict[sig.Symbol]
			if note == "" {
				note = "无"
			}
			addEvent(userID, "signal", sig.Symbol, fmt.Sprintf("触发抄底 评分%d %s｜盘面%s @%.6g", sig.Score, strings.Join(sig.Reasons, "/"), note, sig.Price))
		}
		if len(openPositions(userID))+len(pendingEntries(userID)) >= cfg.MaxPositions {
			return
		}
	}
}

// cancelOutOfPoolEntries 撤掉已经掉出选币池的挂单，避免池子轮动后留下一堆
// 没人再盯的旧限价单。持仓不在此列——已有仓位永远继续按止损/止盈管理。
func cancelOutOfPoolEntries(userID int64, cfg Config, ad *adapter.BinanceAdapter, syms []string) {
	keep := make(map[string]bool, len(syms))
	for _, s := range syms {
		keep[s] = true
	}
	for _, e := range pendingEntries(userID) {
		if keep[e.Symbol] {
			continue
		}
		if ad != nil && e.OrderID != "" {
			if _, err := ad.CancelOrder(e.Symbol, e.OrderID); err != nil {
				addEvent(userID, "error", e.Symbol, "出池撤单失败: "+err.Error())
			}
		}
		updateEntryStatus(e.ID, "cancelled", "")
		addEvent(userID, "info", e.Symbol, "已掉出选币池，撤单")
	}
}

func placeLadder(userID int64, cfg Config, ad *adapter.BinanceAdapter, sig signal) bool {
	var levels []float64
	if cfg.UseATR && sig.Atr > 0 && len(cfg.LadderAtr) > 0 {
		for _, k := range cfg.LadderAtr {
			if lvl := sig.Price - k*sig.Atr; lvl > 0 {
				levels = append(levels, lvl)
			}
		}
	} else {
		for _, pct := range cfg.LadderPcts {
			levels = append(levels, sig.Price*(1-pct/100))
		}
	}
	if len(levels) == 0 {
		return false
	}
	tranche := cfg.BudgetPerSymbol / float64(len(levels))
	placed := false
	for _, price := range levels {
		qty := tranche / price
		if price*qty < 6 { // 币安现货最小名义额 5U，留一点余量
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
		orderType := "LIMIT"
		if ad != nil {
			// 实盘一律 post-only：价格压在买一（或更低），保证只做 maker；
			// 万一挂价已经高于卖一，LIMIT_MAKER 会被交易所直接拒，不会变成吃单。
			orderType = "LIMIT_MAKER"
			if tk, terr := ad.GetTicker(sig.Symbol); terr == nil {
				if bid := toF(tk["bidPrice"]); bid > 0 && price > bid {
					price = bid
				}
			}
		}
		if ad != nil {
			resp, err := ad.PlaceOrder(sig.Symbol, "BUY", orderType, price, qty)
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
