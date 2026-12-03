package dipbot

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// ── 感知层 ────────────────────────────────────────────────
// 不接任何外部模型：在网关本地把 15m / 1h / 4h 三个周期的结构、量能、
// 关键位与 BTC 联动算出来，给页面和（后续）裁量层当"看盘底稿"。
// 全部基于已收盘 K 线，纯函数式计算，无副作用。

type TFView struct {
	TF         string  `json:"tf"`
	Trend      string  `json:"trend"`      // 上升 / 下降 / 震荡 / 瀑布
	AboveSlow  bool    `json:"above_slow"` // 收盘在 EMA200 上方
	SlopePct   float64 `json:"slope_pct"`  // EMA20 近 10 根的斜率（%）
	RSI        float64 `json:"rsi"`
	AtrPct     float64 `json:"atr_pct"`
	VolRatio   float64 `json:"vol_ratio"`
	PosInRange float64 `json:"pos_in_range"` // 24 根区间位置 0~1
	ChangePct  float64 `json:"change_pct"`   // 24 根涨跌
	SwingHigh  float64 `json:"swing_high"`
	SwingLow   float64 `json:"swing_low"`
	Note       string  `json:"note"`
}

type Perception struct {
	Symbol      string            `json:"symbol"`
	Price       float64           `json:"price"`
	TF          map[string]TFView `json:"tf"`
	Structure   string            `json:"structure"` // 多头一致 / 空头一致 / 分歧
	Regime      string            `json:"regime"`    // 趋势 / 震荡 / 瀑布
	Support     float64           `json:"support"`
	Resistance  float64           `json:"resistance"`
	SupportDist float64           `json:"support_dist_pct"`
	ResistDist  float64           `json:"resistance_dist_pct"`
	VolState    string            `json:"vol_state"`
	BTCState    string            `json:"btc_state"`
	Verdict     string            `json:"verdict"` // 可候选 / 观察 / 禁止
	Summary     string            `json:"summary"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

func tfView(tf string, bars []map[string]any) TFView {
	v := TFView{TF: tf}
	n := len(bars)
	if n < 60 {
		v.Trend = "数据不足"
		return v
	}
	closes := make([]float64, 0, n)
	highs := make([]float64, 0, n)
	lows := make([]float64, 0, n)
	vols := make([]float64, 0, n)
	for _, b := range bars {
		closes = append(closes, toF(b["close"]))
		highs = append(highs, toF(b["high"]))
		lows = append(lows, toF(b["low"]))
		vols = append(vols, toF(b["volume"]))
	}
	last := closes[n-1]
	v.RSI = rsi(closes, 14)
	e20 := ema(closes, 20)
	e50 := ema(closes, 50)
	e200 := ema(closes, 200)
	v.AboveSlow = last > e200
	v.SlopePct = (e20/ema(closes[:n-10], 20) - 1) * 100
	if last > 0 {
		v.AtrPct = atr(highs, lows, closes, 14) / last * 100
	}
	// 24 根区间与量能
	win := 24
	if n < win {
		win = n
	}
	hi, lo := 0.0, math.MaxFloat64
	var vsum, avgWin float64
	for i := n - win; i < n; i++ {
		if highs[i] > hi {
			hi = highs[i]
		}
		if lows[i] < lo {
			lo = lows[i]
		}
		vsum += vols[i]
	}
	if hi > lo {
		v.PosInRange = (last - lo) / (hi - lo)
	}
	v.SwingHigh, v.SwingLow = hi, lo
	v.ChangePct = (last/closes[n-win] - 1) * 100
	back := 24
	if n < back*2 {
		back = n / 2
	}
	for _, x := range vols[n-back:] {
		avgWin += x
	}
	avgWin /= float64(back)
	if avgWin > 0 {
		v.VolRatio = vols[n-1] / avgWin
	}

	switch {
	case v.ChangePct <= -6 && v.VolRatio >= 2 && v.AtrPct >= 1.5:
		v.Trend = "瀑布"
	case last > e50 && e50 > e200 && v.SlopePct > 0.05:
		v.Trend = "上升"
	case last < e50 && e50 < e200 && v.SlopePct < -0.05:
		v.Trend = "下降"
	case last > e200 && v.SlopePct > 0.15:
		v.Trend = "上升"
	case last < e200 && v.SlopePct < -0.15:
		v.Trend = "下降"
	default:
		v.Trend = "震荡"
	}
	v.Note = fmt.Sprintf("%s 结构 · 距24根高%.1f%% · 量%.2fx", v.Trend, (hi/last-1)*100, v.VolRatio)
	return v
}

// btcContext 返回 BTC 的短周期状态与 48 根 1h 收益相关性。
func btcContext(bars []map[string]any) (state string, corr float64) {
	n := len(bars)
	if n < 60 {
		return "未知", 0
	}
	closes := make([]float64, 0, n)
	for _, b := range bars {
		closes = append(closes, toF(b["close"]))
	}
	last := closes[n-1]
	e50 := ema(closes, 50)
	chg := (last/closes[n-25] - 1) * 100
	switch {
	case chg <= -3 && last < e50:
		state = "BTC 下跌"
	case chg >= 3 && last > e50:
		state = "BTC 上涨"
	default:
		state = "BTC 震荡"
	}
	return state, 0
}

func correlated(a, b []float64) float64 {
	n := len(a)
	if n < 20 || len(b) < n {
		return 0
	}
	var ma, mb float64
	for i := 0; i < n; i++ {
		ma += a[i]
		mb += b[i]
	}
	ma /= float64(n)
	mb /= float64(n)
	var cov, va, vb float64
	for i := 0; i < n; i++ {
		da, db := a[i]-ma, b[i]-mb
		cov += da * db
		va += da * da
		vb += db * db
	}
	if va == 0 || vb == 0 {
		return 0
	}
	return cov / math.Sqrt(va*vb)
}

// Perceive 单个币的完整感知：三周期 + 关键位 + BTC 联动 + 结论。
func Perceive(symbol string, cfg Config, btcBars []map[string]any) Perception {
	p := Perception{Symbol: symbol, TF: map[string]TFView{}}
	b15, _ := market().FetchKlines(symbol, "15m", 300)
	b1h, _ := market().FetchKlines(symbol, "1h", 300)
	b4h, _ := market().FetchKlines(symbol, "4h", 300)
	p.TF["15m"] = tfView("15m", b15)
	p.TF["1h"] = tfView("1h", b1h)
	p.TF["4h"] = tfView("4h", b4h)
	if len(b1h) > 0 {
		p.Price = toF(b1h[len(b1h)-1]["close"])
	}

	t15, t1h, t4h := p.TF["15m"], p.TF["1h"], p.TF["4h"]
	up := (t1h.Trend == "上升") && (t4h.Trend == "上升")
	down := (t1h.Trend == "下降") && (t4h.Trend == "下降")
	switch {
	case up:
		p.Structure = "多头一致"
	case down:
		p.Structure = "空头一致"
	default:
		p.Structure = "分歧"
	}

	switch {
	case t1h.Trend == "瀑布" || t15.Trend == "瀑布":
		p.Regime = "瀑布"
	case up && (t15.Trend == "上升" || t15.Trend == "震荡"):
		p.Regime = "趋势"
	case down:
		p.Regime = "下跌趋势"
	default:
		p.Regime = "震荡"
	}

	// 关键位：4h 结构最近 24 根的高低点为主，1h 低点做近端支撑
	p.Resistance = t4h.SwingHigh
	p.Support = t4h.SwingLow
	if t1h.SwingLow > p.Support {
		p.Support = t1h.SwingLow
	}
	if p.Price > 0 && p.Support > 0 {
		p.SupportDist = (p.Price/p.Support - 1) * 100
	}
	if p.Price > 0 && p.Resistance > 0 {
		p.ResistDist = (p.Resistance/p.Price - 1) * 100
	}

	switch {
	case t1h.VolRatio >= 1.8:
		p.VolState = "放量"
	case t1h.VolRatio <= 0.7:
		p.VolState = "缩量"
	default:
		p.VolState = "正常"
	}

	// BTC 联动：1h 收益相关性
	var sa, sb []float64
	if len(btcBars) >= 50 && len(b1h) >= 50 {
		for i := len(btcBars) - 48; i < len(btcBars); i++ {
			if i > 0 {
				pa, pb := toF(btcBars[i]["close"]), toF(btcBars[i-1]["close"])
				if pb > 0 {
					sb = append(sb, pa/pb-1)
				}
			}
		}
		for i := len(b1h) - 48; i < len(b1h); i++ {
			if i > 0 {
				pa, pb := toF(b1h[i]["close"]), toF(b1h[i-1]["close"])
				if pb > 0 {
					sa = append(sa, pa/pb-1)
				}
			}
		}
	}
	corr := correlated(sa, sb)
	state, _ := btcContext(btcBars)
	if symbol == "BTCUSDT" {
		p.BTCState = state + " · 基准"
	} else {
		switch {
		case corr > 0.5:
			p.BTCState = state + " · 高联动"
		case corr < -0.2:
			p.BTCState = state + " · 背离"
		default:
			p.BTCState = state + " · 弱联动"
		}
	}

	// 结论：先排除接刀，再谈候选
	switch {
	case p.Regime == "瀑布":
		p.Verdict = "禁止"
	case down && t1h.RSI < 35:
		p.Verdict = "禁止"
	case p.Regime == "震荡" && t15.RSI <= 35 && p.SupportDist < 3:
		p.Verdict = "可候选"
	case p.Regime == "趋势" && cfg.TrendEntries && t15.RSI <= 40:
		p.Verdict = "可候选"
	case p.Regime == "趋势" && t15.Trend == "震荡" && t15.RSI <= 40:
		p.Verdict = "可候选"
	default:
		p.Verdict = "观察"
	}

	p.Summary = fmt.Sprintf("4h %s / 1h %s / 15m %s，%s；支撑 %.6g（%+.1f%%）、压力 %.6g（%+.1f%%），%s，%s → %s",
		t4h.Trend, t1h.Trend, t15.Trend, p.Structure, p.Support, -p.SupportDist, p.Resistance, p.ResistDist,
		p.VolState, p.BTCState, p.Verdict)
	p.UpdatedAt = time.Now()
	return p
}

// ── 结构位（止盈/止损用）：4h 最近 24 根高低点 + 1h 近端低点，60s 缓存 ──
type lvlEntry struct {
	at       time.Time
	sup, res float64
}

var (
	lvlMu    sync.Mutex
	lvlCache = map[string]lvlEntry{}
)

// StructureLevels 返回「最近端」的支撑/压力，供持仓管理按位止盈止损。
// 关键在"近端"：4h 的 24 根高低点是 4 天的极值，价格早跑出老远，
// 拿来当止盈位基本永远打不到、当止损位又太远。所以先在 1h/4h 里各取一个候选，
// 再挑离现价最近的那个，并且只接受 15% 以内的距离。
func StructureLevels(symbol string) (support, resistance float64) {
	lvlMu.Lock()
	if e, ok := lvlCache[symbol]; ok && time.Since(e.at) < 60*time.Second {
		lvlMu.Unlock()
		return e.sup, e.res
	}
	lvlMu.Unlock()

	b1h, _ := market().FetchKlines(symbol, "1h", 300)
	b4h, _ := market().FetchKlines(symbol, "4h", 300)
	if len(b1h) == 0 {
		return 0, 0
	}
	price := toF(b1h[len(b1h)-1]["close"])
	if price <= 0 {
		return 0, 0
	}
	t1, t4 := tfView("1h", b1h), tfView("4h", b4h)

	res := 0.0
	for _, v := range []float64{t1.SwingHigh, t4.SwingHigh} {
		if v > price*1.002 && v < price*1.15 && (res == 0 || v < res) {
			res = v // 取最近的、且不超过 +15% 的压力
		}
	}
	sup := 0.0
	for _, v := range []float64{t1.SwingLow, t4.SwingLow} {
		if v > 0 && v < price*0.998 && v > price*0.85 && v > sup {
			sup = v // 取最近的、且不超过 -15% 的支撑
		}
	}
	lvlMu.Lock()
	lvlCache[symbol] = lvlEntry{at: time.Now(), sup: sup, res: res}
	lvlMu.Unlock()
	return sup, res
}

// ── 缓存：同一用户 60s 内复用，避免每次刷新打 30+ 次行情 ──
var (
	percMu    sync.Mutex
	percCache = map[string]percEntry{}
)

type percEntry struct {
	at   time.Time
	data []Perception
}

// PerceiveAll 返回用户 watchlist 的感知快照（带 60s 缓存）。
func PerceiveAll(userID int64) []Perception {
	cfg, _ := LoadConfig(userID)
	syms, _ := EffectiveSymbols(cfg)
	key := fmt.Sprintf("%d:%v", userID, syms)
	percMu.Lock()
	if e, ok := percCache[key]; ok && time.Since(e.at) < 60*time.Second {
		percMu.Unlock()
		return e.data
	}
	percMu.Unlock()

	btc, _ := market().FetchKlines("BTCUSDT", "1h", 120)
	out := make([]Perception, 0, len(syms))
	for _, sym := range syms {
		out = append(out, Perceive(sym, cfg, btc))
	}
	percMu.Lock()
	percCache[key] = percEntry{at: time.Now(), data: out}
	percMu.Unlock()
	return out
}
