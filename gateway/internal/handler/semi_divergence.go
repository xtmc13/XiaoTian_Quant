package handler

// 半神/半木夏 MACD 背离（13/34/9）研究接口：
//   GET /api/research/semi-divergence?interval=1h&symbols=SOLUSDT,ETHUSDT,BTCUSDT
//
// 返回两部分：
//   1) backtest：服务器上 scripts/research/semi_backtest.py 已跑出的回测口径（多标的 × 周期 × 成本）；
//   2) items：按回测完全相同的规则，对最近 K 线做实时形态扫描（波谷抬高 + 价格新低 + 柱收缩）。
//
// 规则（做多，做空镜像）：
//   MACD 13/34/9 柱；零轴下方相邻两波谷抬高且幅度差 >= 1.2 倍；对应 K 线低点降低；
//   第二波谷确认后 8 根内，柱第一次收缩的那根收盘 = 关键 K；下一根开盘入场；
//   止损 = 关键 K 低点 − ATR(13)。

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	semiFast       = 13
	semiSlow       = 34
	semiSignal     = 9
	semiPivotSpan  = 2
	semiRatioMin   = 1.2
	semiTrigWindow = 8
	semiBarLimit   = 600
)

var semiHTTPClient = &http.Client{Timeout: 12 * time.Second}

type semiCacheEntry struct {
	at   time.Time
	bars []semiBar
	err  string
}

var (
	semiCacheMu sync.Mutex
	semiCache   = map[string]semiCacheEntry{}
)

const semiCacheTTL = 45 * time.Second

type semiBar struct {
	T    int64
	O    float64
	H    float64
	L    float64
	C    float64
}

type semiPeak struct {
	T     int64   `json:"t"`
	Hist  float64 `json:"hist"`
	Price float64 `json:"price"`
	Side  string  `json:"side"`
}

type semiSetup struct {
	Direction  string   `json:"direction"`
	Pivot1     semiPeak `json:"pivot1"`
	Pivot2     semiPeak `json:"pivot2"`
	Triggered  bool     `json:"triggered"`
	TriggerT   int64    `json:"trigger_t"`
	TriggerIdx int      `json:"trigger_idx"`
	BarsSince  int      `json:"bars_since"`
	Entry      float64  `json:"entry"`
	Stop       float64  `json:"stop"`
	R          float64  `json:"r"`
	RiskPct    float64  `json:"risk_pct"`
	Expired    bool     `json:"expired"`
	HistNow    float64  `json:"hist_now"`
	HistPrev   float64  `json:"hist_prev"`
	NeedHist   float64  `json:"need_hist"`
	Note       string   `json:"note"`
}

type semiScanItem struct {
	Symbol         string     `json:"symbol"`
	Price          float64    `json:"price"`
	ATR13          float64    `json:"atr13"`
	Hist           []float64  `json:"hist"`
	Times          []int64    `json:"times"`
	HigherTrend    string     `json:"higher_trend"`
	HigherInterval string     `json:"higher_interval"`
	State          string     `json:"state"`
	Peaks          []semiPeak `json:"peaks"`
	Setup          *semiSetup `json:"setup,omitempty"`
	UpdatedAt      int64      `json:"updated_at"`
	Error          string     `json:"error,omitempty"`
}

type semiBacktestRow struct {
	Symbol  string  `json:"symbol"`
	Interval string `json:"interval"`
	Filter  string  `json:"filter"`
	Peaks   int     `json:"peaks"`
	Signals int     `json:"signals"`
	WinRate float64 `json:"win_rate"`
	PF10    float64 `json:"pf10"`
	PF4     float64 `json:"pf4"`
	Mean10  float64 `json:"mean10"`
	Days    float64 `json:"days"`
}

// semiBacktestRows 与 scripts/research/semi_backtest.py + semi_filter.py 的实际输出一致
// （成本口径：10bp / 4bp 已按 bps/100 折算为百分比）。
var semiBacktestRows = []semiBacktestRow{
	{Symbol: "SOLUSDT", Interval: "15m", Filter: "none", Peaks: 2, Signals: 109, WinRate: 35.8, PF10: 0.72, PF4: 0.85, Mean10: -0.115, Days: 62.5},
	{Symbol: "ETHUSDT", Interval: "15m", Filter: "none", Peaks: 2, Signals: 89, WinRate: 37.1, PF10: 0.72, PF4: 0.88, Mean10: -0.099, Days: 62.5},
	{Symbol: "BTCUSDT", Interval: "15m", Filter: "none", Peaks: 2, Signals: 84, WinRate: 34.5, PF10: 0.68, PF4: 0.88, Mean10: -0.089, Days: 62.5},
	{Symbol: "SOLUSDT", Interval: "15m", Filter: "none", Peaks: 3, Signals: 38, WinRate: 26.3, PF10: 0.38, PF4: 0.46, Mean10: -0.283, Days: 62.5},
	{Symbol: "ETHUSDT", Interval: "15m", Filter: "none", Peaks: 3, Signals: 27, WinRate: 29.6, PF10: 0.41, PF4: 0.52, Mean10: -0.216, Days: 62.5},
	{Symbol: "BTCUSDT", Interval: "15m", Filter: "none", Peaks: 3, Signals: 29, WinRate: 34.5, PF10: 0.64, PF4: 0.85, Mean10: -0.092, Days: 62.5},
	{Symbol: "SOLUSDT", Interval: "15m", Filter: "1h EMA50/200 同向", Peaks: 2, Signals: 52, WinRate: 30.8, PF10: 0.72, PF4: 0.86, Mean10: -0.107, Days: 62.5},
	{Symbol: "ETHUSDT", Interval: "15m", Filter: "1h EMA50/200 同向", Peaks: 2, Signals: 48, WinRate: 47.9, PF10: 1.15, PF4: 1.42, Mean10: 0.042, Days: 62.5},
	{Symbol: "BTCUSDT", Interval: "15m", Filter: "1h EMA50/200 同向", Peaks: 2, Signals: 44, WinRate: 38.6, PF10: 0.94, PF4: 1.25, Mean10: -0.014, Days: 62.5},
	{Symbol: "SOLUSDT", Interval: "1h", Filter: "none", Peaks: 2, Signals: 43, WinRate: 39.5, PF10: 1.09, PF4: 1.19, Mean10: 0.065, Days: 125},
	{Symbol: "ETHUSDT", Interval: "1h", Filter: "none", Peaks: 2, Signals: 39, WinRate: 53.8, PF10: 1.96, PF4: 2.16, Mean10: 0.450, Days: 125},
	{Symbol: "BTCUSDT", Interval: "1h", Filter: "none", Peaks: 2, Signals: 53, WinRate: 41.5, PF10: 0.89, PF4: 1.01, Mean10: -0.056, Days: 125},
}

// SemiDivergenceScan GET /api/research/semi-divergence
func SemiDivergenceScan(c *gin.Context) {
	interval := strings.TrimSpace(c.DefaultQuery("interval", "1h"))
	switch interval {
	case "15m", "30m", "1h", "2h", "4h":
	default:
		interval = "1h"
	}

	raw := c.DefaultQuery("symbols", "SOLUSDT,ETHUSDT,BTCUSDT")
	symbols := make([]string, 0, 4)
	seen := map[string]bool{}
	for _, s := range strings.Split(raw, ",") {
		s = strings.ToUpper(strings.TrimSpace(s))
		if len(s) < 5 || len(s) > 20 || seen[s] {
			continue
		}
		ok := true
		for _, r := range s {
			if !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		seen[s] = true
		symbols = append(symbols, s)
		if len(symbols) >= 6 {
			break
		}
	}
	if len(symbols) == 0 {
		symbols = []string{"SOLUSDT", "ETHUSDT", "BTCUSDT"}
	}

	items := make([]semiScanItem, len(symbols))
	var wg sync.WaitGroup
	for i, s := range symbols {
		wg.Add(1)
		go func(i int, s string) {
			defer wg.Done()
			items[i] = semiScanSymbol(s, interval)
		}(i, s)
	}
	wg.Wait()

	c.JSON(http.StatusOK, gin.H{
		"interval":        interval,
		"higher_interval": semiHigherInterval(interval),
		"macd": gin.H{
			"fast":    semiFast,
			"slow":    semiSlow,
			"signal":  semiSignal,
			"pivot":   semiPivotSpan,
			"ratio":   semiRatioMin,
			"trigger": semiTrigWindow,
		},
		"backtest": semiBacktestRows,
		"items":    items,
		"scanned_at": time.Now().UnixMilli(),
	})
}

func semiScanSymbol(symbol, interval string) semiScanItem {
	item := semiScanItem{Symbol: symbol, UpdatedAt: time.Now().UnixMilli()}
	bars, err := semiFetchKlinesCached(symbol, interval, semiBarLimit)
	if err != nil {
		item.Error = err.Error()
		item.State = "none"
		return item
	}
	if len(bars) < semiSlow+20 {
		item.Error = "K 线不足"
		item.State = "none"
		return item
	}

	closes := make([]float64, len(bars))
	for i, b := range bars {
		closes[i] = b.C
	}
	hist := semiMACDHist(closes)
	atr := semiATR(bars, 13)
	last := len(bars) - 1

	item.Price = bars[last].C
	item.ATR13 = atr[last]

	from := last - 59
	if from < 0 {
		from = 0
	}
	item.Hist = append([]float64{}, hist[from:]...)
	item.Times = make([]int64, 0, last-from+1)
	for i := from; i <= last; i++ {
		item.Times = append(item.Times, bars[i].T)
	}

	item.HigherInterval = semiHigherInterval(interval)
	item.HigherTrend = semiHigherTrend(symbol, item.HigherInterval)

	longSetup := semiEvalDirection(bars, hist, atr, true)
	shortSetup := semiEvalDirection(bars, hist, atr, false)
	setup := longSetup
	if setup == nil || (shortSetup != nil && shortSetup.TriggerIdx > setup.TriggerIdx) {
		if shortSetup != nil {
			setup = shortSetup
		}
	}
	if setup != nil {
		item.Setup = setup
		switch {
		case setup.Triggered && !setup.Expired:
			item.State = setup.Direction + "_trigger"
		case setup.Triggered && setup.Expired:
			item.State = setup.Direction + "_expired"
		default:
			item.State = setup.Direction + "_watch"
		}
	} else {
		item.State = "none"
	}

	// 最近 4 个枢轴（零下波谷 / 零上波峰）
	lows, highs := semiPivots(hist, semiPivotSpan)
	picked := make([]semiPeak, 0, 4)
	for _, i := range lows {
		if i > last-120 {
			picked = append(picked, semiPeak{T: bars[i].T, Hist: hist[i], Price: bars[i].L, Side: "long"})
		}
	}
	for _, i := range highs {
		if i > last-120 {
			picked = append(picked, semiPeak{T: bars[i].T, Hist: hist[i], Price: bars[i].H, Side: "short"})
		}
	}
	if len(picked) > 4 {
		picked = picked[len(picked)-4:]
	}
	item.Peaks = picked
	return item
}

// semiEvalDirection 按回测规则找最近一个成立的背离形态（含触发状态）。
func semiEvalDirection(bars []semiBar, hist, atr []float64, long bool) *semiSetup {
	lows, highs := semiPivots(hist, semiPivotSpan)
	seq := lows
	side := "long"
	if !long {
		seq = highs
		side = "short"
	}
	last := len(bars) - 1
	for k := len(seq) - 1; k >= 1; k-- {
		i2, i1 := seq[k], seq[k-1]
		if long && !(hist[i2] > hist[i1]) {
			continue
		}
		if !long && !(hist[i2] < hist[i1]) {
			continue
		}
		a1, a2 := math.Abs(hist[i1]), math.Abs(hist[i2])
		big, small := math.Max(a1, a2), math.Min(a1, a2)
		if small <= 0 || big/small < semiRatioMin {
			continue
		}
		if long && !(bars[i2].L < bars[i1].L) {
			continue
		}
		if !long && !(bars[i2].H > bars[i1].H) {
			continue
		}
		if i2 >= last-1 {
			continue // 第二波谷尚未确认（需要其后 span 根）
		}

		st := &semiSetup{
			Direction: side,
			Pivot1:    semiPeak{T: bars[i1].T, Hist: hist[i1], Price: bars[i1].L, Side: side},
			Pivot2:    semiPeak{T: bars[i2].T, Hist: hist[i2], Price: bars[i2].L, Side: side},
			HistNow:   hist[last],
			HistPrev:  hist[last-1],
			NeedHist:  a2,
		}
		if !long {
			st.Pivot1.Price = bars[i1].H
			st.Pivot2.Price = bars[i2].H
		}

		trigger := -1
		start := i2 + semiPivotSpan
		end := start + semiTrigWindow - 1
		if end > len(hist)-3 {
			end = len(hist) - 3
		}
		for m := start; m <= end; m++ {
			if m < 1 || m+1 >= len(bars) {
				break
			}
			if math.Abs(hist[m]) < a2 {
				trigger = m
				break
			}
		}

		if trigger < 0 {
			st.Note = "柱尚未收缩，等待关键 K 收盘"
			return st
		}

		st.Triggered = true
		st.TriggerIdx = trigger
		st.TriggerT = bars[trigger].T
		st.Entry = bars[trigger+1].O
		if long {
			st.Stop = bars[trigger].L - atr[trigger]
			st.R = st.Entry - st.Stop
		} else {
			st.Stop = bars[trigger].H + atr[trigger]
			st.R = st.Stop - st.Entry
		}
		if st.R > 0 && st.Entry > 0 {
			st.RiskPct = st.R / st.Entry * 100
		}
		st.BarsSince = last - trigger
		st.Expired = st.BarsSince > 6
		if st.Expired {
			st.Note = "信号已过有效期（>6 根），仅作复盘"
		} else if st.BarsSince == 0 {
			st.Note = "关键 K 刚收盘，下一根开盘可入场"
		} else {
			st.Note = fmt.Sprintf("触发后第 %d 根，入场窗口仍有效（建议市价/限价追）", st.BarsSince)
		}
		return st
	}
	return nil
}

func semiHigherInterval(interval string) string {
	switch interval {
	case "4h":
		return "1d"
	case "1h", "2h":
		return "4h"
	default:
		return "4h"
	}
}

func semiHigherTrend(symbol, interval string) string {
	bars, err := semiFetchKlinesCached(symbol, interval, 400)
	if err != nil || len(bars) < 210 {
		return "unknown"
	}
	closes := make([]float64, len(bars))
	for i, b := range bars {
		closes[i] = b.C
	}
	fast := semiEMA(closes, 50)
	slow := semiEMA(closes, 200)
	last := len(closes) - 1
	switch {
	case fast[last] > slow[last]*1.0005:
		return "up"
	case fast[last] < slow[last]*0.9995:
		return "down"
	default:
		return "flat"
	}
}

func semiFetchKlinesCached(symbol, interval string, limit int) ([]semiBar, error) {
	key := fmt.Sprintf("%s|%s|%d", symbol, interval, limit)
	semiCacheMu.Lock()
	if e, ok := semiCache[key]; ok && time.Since(e.at) < semiCacheTTL {
		semiCacheMu.Unlock()
		if e.err != "" {
			return nil, fmt.Errorf("%s", e.err)
		}
		return e.bars, nil
	}
	semiCacheMu.Unlock()

	bars, err := semiFetchKlines(symbol, interval, limit)
	entry := semiCacheEntry{at: time.Now(), bars: bars}
	if err != nil {
		entry.err = err.Error()
	}
	semiCacheMu.Lock()
	semiCache[key] = entry
	if len(semiCache) > 128 {
		for k := range semiCache {
			delete(semiCache, k)
			break
		}
	}
	semiCacheMu.Unlock()
	return bars, err
}

func semiFetchKlines(symbol, interval string, limit int) ([]semiBar, error) {
	u := fmt.Sprintf("https://fapi.binance.com/fapi/v1/klines?symbol=%s&interval=%s&limit=%d",
		symbol, interval, limit)
	resp, err := semiHTTPClient.Get(u)
	if err != nil {
		return nil, fmt.Errorf("拉取 K 线失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("币安返回 %d", resp.StatusCode)
	}
	var raw [][]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("解析 K 线失败: %w", err)
	}
	if len(raw) < 3 {
		return nil, fmt.Errorf("K 线数据不足")
	}
	out := make([]semiBar, 0, len(raw)-1)
	for _, k := range raw[:len(raw)-1] { // 丢弃仍在形成的最新一根
		if len(k) < 5 {
			continue
		}
		out = append(out, semiBar{
			T: semiInt64(k[0]),
			O: semiFloat(k[1]),
			H: semiFloat(k[2]),
			L: semiFloat(k[3]),
			C: semiFloat(k[4]),
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("K 线为空")
	}
	return out, nil
}

func semiFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return 0
	}
}

func semiInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	case json.Number:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}

func semiEMA(v []float64, period int) []float64 {
	out := make([]float64, len(v))
	if len(v) == 0 {
		return out
	}
	m := 2.0 / float64(period+1)
	out[0] = v[0]
	for i := 1; i < len(v); i++ {
		out[i] = (v[i]-out[i-1])*m + out[i-1]
	}
	return out
}

// semiMACDHist 返回 (DIF-DEA)*2，与回测脚本一致。
func semiMACDHist(closes []float64) []float64 {
	fast := semiEMA(closes, semiFast)
	slow := semiEMA(closes, semiSlow)
	dif := make([]float64, len(closes))
	for i := range closes {
		dif[i] = fast[i] - slow[i]
	}
	dea := semiEMA(dif, semiSignal)
	hist := make([]float64, len(closes))
	for i := range closes {
		hist[i] = (dif[i] - dea[i]) * 2
	}
	return hist
}

func semiATR(bars []semiBar, period int) []float64 {
	out := make([]float64, len(bars))
	if len(bars) == 0 {
		return out
	}
	tr := make([]float64, len(bars))
	for i := 1; i < len(bars); i++ {
		tr[i] = math.Max(bars[i].H-bars[i].L,
			math.Max(math.Abs(bars[i].H-bars[i-1].C), math.Abs(bars[i].L-bars[i-1].C)))
	}
	acc := 0.0
	for i := range bars {
		acc += tr[i]
		if i >= period {
			acc -= tr[i-period]
		}
		n := i + 1
		if n > period {
			n = period
		}
		out[i] = acc / float64(n)
	}
	return out
}

func semiPivots(hist []float64, span int) (lows, highs []int) {
	for i := span; i < len(hist)-span; i++ {
		isMin, isMax := true, true
		for j := i - span; j <= i+span; j++ {
			if hist[j] < hist[i] {
				isMin = false
			}
			if hist[j] > hist[i] {
				isMax = false
			}
		}
		if isMin && hist[i] < 0 {
			lows = append(lows, i)
		}
		if isMax && hist[i] > 0 {
			highs = append(highs, i)
		}
	}
	return lows, highs
}
