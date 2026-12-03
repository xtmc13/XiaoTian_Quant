package cra

import (
	"math"
	"strings"

	"github.com/xiaotian-quant/gateway/internal/model"
)

// EMA computes the exponential moving average over closes.
func EMA(closes []float64, period int) []float64 {
	if period <= 0 || len(closes) == 0 {
		return nil
	}
	multiplier := 2.0 / float64(period+1)
	out := make([]float64, len(closes))
	out[0] = closes[0]
	for i := 1; i < len(closes); i++ {
		out[i] = (closes[i]-out[i-1])*multiplier + out[i-1]
	}
	return out
}

// SMA computes simple moving average.
func SMA(closes []float64, period int) []float64 {
	if period <= 0 || len(closes) < period {
		return nil
	}
	out := make([]float64, len(closes)-period+1)
	var sum float64
	for i := 0; i < period; i++ {
		sum += closes[i]
	}
	out[0] = sum / float64(period)
	for i := period; i < len(closes); i++ {
		sum += closes[i] - closes[i-period]
		out[i-period+1] = sum / float64(period)
	}
	return out
}

// MACD returns the MACD line, signal line and histogram for the given closes.
func MACD(closes []float64, fast, slow, signal int) ([]float64, []float64, []float64) {
	emaFast := EMA(closes, fast)
	emaSlow := EMA(closes, slow)
	if len(emaFast) != len(emaSlow) || len(emaFast) == 0 {
		return nil, nil, nil
	}
	macd := make([]float64, len(emaFast))
	for i := range emaFast {
		macd[i] = emaFast[i] - emaSlow[i]
	}
	signalLine := EMA(macd, signal)
	offset := len(macd) - len(signalLine)
	hist := make([]float64, len(signalLine))
	for i := range signalLine {
		hist[i] = macd[offset+i] - signalLine[i]
	}
	return macd, signalLine, hist
}

// BarsToCloses extracts close prices from bars in chronological order.
func BarsToCloses(bars []model.Bar) []float64 {
	out := make([]float64, len(bars))
	for i, b := range bars {
		out[i] = b.Close
	}
	return out
}

// EMACrossDetect returns true if the fast EMA crossed above the slow EMA at the last bar.
func EMACrossDetect(bars []model.Bar, fast, slow int) bool {
	closes := BarsToCloses(bars)
	emaFast := EMA(closes, fast)
	emaSlow := EMA(closes, slow)
	if len(emaFast) < 2 || len(emaSlow) < 2 {
		return false
	}
	last := len(emaFast) - 1
	return emaFast[last-1] <= emaSlow[last-1] && emaFast[last] > emaSlow[last]
}

// MACDBullish returns true if the MACD histogram turned positive at the last bar.
func MACDBullish(bars []model.Bar) bool {
	return MACDBullishWithTunables(bars, MACDTunables{})
}

// MACDBearish returns true if the MACD histogram turned negative at the last bar.
func MACDBearish(bars []model.Bar) bool {
	return MACDBearishWithTunables(bars, MACDTunables{})
}

// MACDTunables carries user-configured MACD periods (A3); zero fields fall
// back to the engine's historical hardcoded defaults (12/26/9).
type MACDTunables struct {
	Fast   int
	Slow   int
	Signal int
}

func (t MACDTunables) withDefaults() MACDTunables {
	if t.Fast < 1 {
		t.Fast = 12
	}
	if t.Slow < 1 {
		t.Slow = 26
	}
	if t.Signal < 1 {
		t.Signal = 9
	}
	return t
}

// EMATunables carries user-configured dual-EMA periods (A3); zero fields fall
// back to the engine's historical hardcoded defaults (5/15).
type EMATunables struct {
	Fast int
	Slow int
}

func (t EMATunables) withDefaults() EMATunables {
	if t.Fast < 1 {
		t.Fast = 5
	}
	if t.Slow < 1 {
		t.Slow = 15
	}
	return t
}

// MACDBullishWithTunables 是 MACDBullish 的参数化版本（金叉=柱值由负变正，
// 币富语义不变，仅周期可配）。
func MACDBullishWithTunables(bars []model.Bar, t MACDTunables) bool {
	t = t.withDefaults()
	closes := BarsToCloses(bars)
	_, _, hist := MACD(closes, t.Fast, t.Slow, t.Signal)
	if len(hist) < 2 {
		return false
	}
	last := len(hist) - 1
	return hist[last-1] <= 0 && hist[last] > 0
}

// MACDBearishWithTunables 是 MACDBearish 的参数化版本（死叉=柱值由正变负）。
func MACDBearishWithTunables(bars []model.Bar, t MACDTunables) bool {
	t = t.withDefaults()
	closes := BarsToCloses(bars)
	_, _, hist := MACD(closes, t.Fast, t.Slow, t.Signal)
	if len(hist) < 2 {
		return false
	}
	last := len(hist) - 1
	return hist[last-1] >= 0 && hist[last] < 0
}

// BreakoutConfirmed 趋势跟随进场：方向由趋势闸门（EMA）给出后，要求收盘价
// 突破前 lookback 根的高点（多）/跌破前 lookback 根的低点（空）才进场。
// 与"等 MACD 金叉"的本质区别是不要求动量指标先掉头，因此能吃到趋势启动的
// 第一段（本例 09:45~10:00 就会触发，金叉要等到 10:30）。
// DIFSlopeAllows 是趋势闸门的"提前量"档（open_trend_gate_mode=dif_slope）：
// 只要求 MACD 的 DIF 斜率支持该方向——做多 DIF 由降转升、做空由升转降，
// 不等 EMA 快慢线排列翻转（那要再晚 1~3 根）。本质是用动能拐点替代方向确认，
// 换来更早的入场，代价是假信号更多。
func DIFSlopeAllows(bars []model.Bar, t MACDTunables, side PositionSide) bool {
	t = t.withDefaults()
	closes := BarsToCloses(bars)
	if len(closes) < 3 {
		return false
	}
	dif, _, _ := MACD(closes, t.Fast, t.Slow, t.Signal)
	n := len(dif)
	if n < 2 {
		return false
	}
	if side == SideShort {
		return dif[n-1] < dif[n-2]
	}
	return dif[n-1] > dif[n-2]
}

func BreakoutConfirmed(bars []model.Bar, lookback int, side PositionSide) bool {
	if lookback < 1 {
		lookback = 3
	}
	if len(bars) < lookback+1 {
		return false
	}
	last := len(bars) - 1
	if side == SideShort {
		low := bars[last-lookback].Low
		for i := last - lookback + 1; i < last; i++ {
			if bars[i].Low < low {
				low = bars[i].Low
			}
		}
		return bars[last].Close < low
	}
	high := bars[last-lookback].High
	for i := last - lookback + 1; i < last; i++ {
		if bars[i].High > high {
			high = bars[i].High
		}
	}
	return bars[last].Close > high
}

// MACDDifTurnConfirmed 预判式开仓门槛：不要求十字星交叉（那要等收盘那根走完），
// 只要求 DIF 拐头——多头 DIF 由降转升、空头由升转降。柱体此时仍可能同向为
// 负/正，属于"动量先拐、价格后确认"的提前量。实盘回测（SOLUSDT 15m，1000 根，
// 持有 8 根）胜率 66.7%、均值 +0.17%；而"价格拐头但 DIF 仍在降"的样本胜率仅
// 24.4%（09:45 那根属此类），所以提前量只能用 DIF，不能用单纯价格反弹。
func MACDDifTurnConfirmed(bars []model.Bar, t MACDTunables, side PositionSide) bool {
	t = t.withDefaults()
	closes := BarsToCloses(bars)
	if len(closes) < 3 {
		return false
	}
	dif, _, _ := MACD(closes, t.Fast, t.Slow, t.Signal)
	n := len(dif)
	if n < 3 {
		return false
	}
	if side == SideShort {
		return dif[n-1] < dif[n-2] && dif[n-2] >= dif[n-3]
	}
	return dif[n-1] > dif[n-2] && dif[n-2] <= dif[n-3]
}

// InflectionUp detects an upward turning point on closes: the latest close
// rebounds while the previous one was still falling or flat
// (close[-1] > close[-2] && close[-2] <= close[-3]).
func InflectionUp(closes []float64) bool {
	n := len(closes)
	if n < 3 {
		return false
	}
	return closes[n-1] > closes[n-2] && closes[n-2] <= closes[n-3]
}

// BollingerTunables carries user-configured Bollinger band parameters; zero
// fields fall back to the standard defaults (period 20, std multiplier 2).
type BollingerTunables struct {
	Period int
	Std    float64
}

func (t BollingerTunables) withDefaults() BollingerTunables {
	if t.Period < 2 {
		t.Period = 20
	}
	if t.Std <= 0 {
		t.Std = 2
	}
	return t
}

// BollingerBands returns upper/mid/lower bands (SMA ± stdMult·population
// stddev). Output index j corresponds to closes index j+period-1; nil when the
// series is shorter than period.
func BollingerBands(closes []float64, period int, stdMult float64) (upper, mid, lower []float64) {
	if period < 1 || len(closes) < period || stdMult <= 0 {
		return nil, nil, nil
	}
	n := len(closes) - period + 1
	upper = make([]float64, n)
	mid = make([]float64, n)
	lower = make([]float64, n)
	var sum, sumSq float64
	for i := 0; i < period; i++ {
		sum += closes[i]
		sumSq += closes[i] * closes[i]
	}
	fill := func(j int) {
		mean := sum / float64(period)
		variance := sumSq/float64(period) - mean*mean
		if variance < 0 { // 滚动累加的浮点误差钳位
			variance = 0
		}
		sd := math.Sqrt(variance)
		mid[j] = mean
		upper[j] = mean + stdMult*sd
		lower[j] = mean - stdMult*sd
	}
	fill(0)
	for i := period; i < len(closes); i++ {
		sum += closes[i] - closes[i-period]
		sumSq += closes[i]*closes[i] - closes[i-period]*closes[i-period]
		fill(i - period + 1)
	}
	return upper, mid, lower
}

// BollingerConfirmed 布林带开仓门槛（与既有 EMA/MACD 门槛同风格，参数化
// period/std）：做多 = 上一根收盘跌破下轨、末根收回轨内（假跌破反转），或
// 末根收盘仍低于下轨且收盘序列出现向上拐点；做空镜像（突破上轨后收回轨内，
// 或收盘高于上轨出现向下拐点）。序列不足 period+1 时不确认。
func BollingerConfirmed(bars []model.Bar, t BollingerTunables, side PositionSide) bool {
	t = t.withDefaults()
	closes := BarsToCloses(bars)
	if len(closes) < t.Period+1 {
		return false
	}
	upper, _, lower := BollingerBands(closes, t.Period, t.Std)
	if len(upper) < 2 {
		return false
	}
	// 带序列下标 j 对齐收盘价下标 j+period-1：末根/前一根对应带序列末两项。
	lb := len(upper) - 1
	lastC, prevC := closes[len(closes)-1], closes[len(closes)-2]
	if side == SideShort {
		recoverIn := prevC > upper[lb-1] && lastC < upper[lb]
		return recoverIn || (lastC > upper[lb] && InflectionDown(closes))
	}
	recoverIn := prevC < lower[lb-1] && lastC > lower[lb]
	return recoverIn || (lastC < lower[lb] && InflectionUp(closes))
}

// InflectionDown detects a downward turning point (mirror of InflectionUp).
func InflectionDown(closes []float64) bool {
	n := len(closes)
	if n < 3 {
		return false
	}
	return closes[n-1] < closes[n-2] && closes[n-2] >= closes[n-3]
}

// TrendEmaConfirmed 顺势 EMA 门槛（A4，顺向确认；币富"均线以上+快线拐点"
// 语义的确定性实现）：做多要求快线 > 慢线且收盘价站稳慢线之上；做空镜像。
func TrendEmaConfirmed(bars []model.Bar, t EMATunables, side PositionSide) bool {
	t = t.withDefaults()
	closes := BarsToCloses(bars)
	if len(closes) == 0 {
		return false
	}
	emaFast := EMA(closes, t.Fast)
	emaSlow := EMA(closes, t.Slow)
	last := len(closes) - 1
	if side == SideShort {
		return emaFast[last] < emaSlow[last] && closes[last] < emaSlow[last]
	}
	return emaFast[last] > emaSlow[last] && closes[last] > emaSlow[last]
}

// CounterEmaConfirmed 逆势 EMA 门槛（A4，反转确认；币富"EMA 标准线以上做空/
// 以下做多、振幅决定时机"语义）：逆势做多要求收盘价低于慢线（偏离）且出现
// 向上拐点（回归）；逆势做空镜像（高于慢线 + 向下拐点）。
func CounterEmaConfirmed(bars []model.Bar, t EMATunables, side PositionSide) bool {
	t = t.withDefaults()
	closes := BarsToCloses(bars)
	if len(closes) < 3 {
		return false
	}
	emaSlow := EMA(closes, t.Slow)
	last := len(closes) - 1
	if side == SideShort {
		return closes[last] > emaSlow[last] && InflectionDown(closes)
	}
	return closes[last] < emaSlow[last] && InflectionUp(closes)
}

// legacyEmaConfirmed 是旧版共享 EMA 门槛（add_ema 补仓门槛沿用，行为不变）：
// 做多=金叉(快/慢)或收盘价站上慢线；做空=无金叉且收于慢线之下。
func legacyEmaConfirmed(bars []model.Bar, t EMATunables, side PositionSide) bool {
	t = t.withDefaults()
	if len(bars) == 0 {
		return false
	}
	closes := BarsToCloses(bars)
	emaSlow := EMA(closes, t.Slow)
	last := len(bars) - 1
	if side == SideShort {
		return !EMACrossDetect(bars, t.Fast, t.Slow) && bars[last].Close < emaSlow[last]
	}
	return EMACrossDetect(bars, t.Fast, t.Slow) || bars[last].Close > emaSlow[last]
}

// RSI 计算 Wilder 平滑 RSI 序列（与前端 technicalIndicators.ts calculateRSI
// 同口径：首个有效值在索引 period，之前为 0 需忽略；avgLoss=0 时 rs 取 100）。
func RSI(closes []float64, period int) []float64 {
	if period <= 0 || len(closes) <= period {
		return nil
	}
	out := make([]float64, len(closes))
	var avgGain, avgLoss float64
	for i := 1; i <= period; i++ {
		diff := closes[i] - closes[i-1]
		if diff > 0 {
			avgGain += diff
		} else {
			avgLoss -= diff
		}
	}
	avgGain /= float64(period)
	avgLoss /= float64(period)
	out[period] = rsiValue(avgGain, avgLoss)
	for i := period + 1; i < len(closes); i++ {
		diff := closes[i] - closes[i-1]
		gain, loss := 0.0, 0.0
		if diff > 0 {
			gain = diff
		} else {
			loss = -diff
		}
		avgGain = (avgGain*float64(period-1) + gain) / float64(period)
		avgLoss = (avgLoss*float64(period-1) + loss) / float64(period)
		out[i] = rsiValue(avgGain, avgLoss)
	}
	return out
}

func rsiValue(avgGain, avgLoss float64) float64 {
	rs := 100.0
	if avgLoss != 0 {
		rs = avgGain / avgLoss
	}
	return 100 - 100/(1+rs)
}

// RSIOversoldReboundConfirmed RSI 超卖反弹门槛（开仓指标选择器 rsi）：做多=
// 上一根 RSI 仍低于超卖线、当前根回升站上超卖线（离开超卖区=反弹确认，与
// strategies/classic.go RSIStrategy "RSI exit oversold" 同口径）；做空镜像
// （上一根高于超买线、当前根回落跌破超买线）。序列不足（< period+2）不确认。
func RSIOversoldReboundConfirmed(bars []model.Bar, period, oversold, overbought int, side PositionSide) bool {
	if period < 2 || len(bars) < period+2 {
		return false
	}
	if oversold < 1 {
		oversold = 30
	}
	if overbought < 1 {
		overbought = 70
	}
	r := RSI(BarsToCloses(bars), period)
	last := len(bars) - 1
	prev, cur := r[last-1], r[last]
	if side == SideShort {
		return prev > float64(overbought) && cur <= float64(overbought)
	}
	return prev < float64(oversold) && cur >= float64(oversold)
}

// RSINeutralBandConfirmed 震荡门槛（开仓指标选择器 range）：当前 RSI 处于
// 50±neutralBand 的中性区才放行——只在震荡行情开仓，避开超买/超卖极端区
// （高抛低吸网格的入场环境过滤，方向无关）。序列不足不确认。
func RSINeutralBandConfirmed(bars []model.Bar, period, neutralBand int) bool {
	if period < 2 || len(bars) < period+2 {
		return false
	}
	if neutralBand < 1 {
		neutralBand = 10
	}
	r := RSI(BarsToCloses(bars), period)
	cur := r[len(bars)-1]
	return cur >= 50-float64(neutralBand) && cur <= 50+float64(neutralBand)
}

// TrendMAConfirmed 趋势确认门槛（开仓指标选择器 trend）：收盘价站上
// MA(period) 放行做多、跌破放行做空（预设文案"价格在均线之上确认趋势后
// 开仓"的一一对应实现）。ma_type 支持 EMA/SMA，缺省/未知一律 EMA（前端
// 选项只有这两种，钳制口径与 ValidateIndicatorParams 的宽松校验一致）。
func TrendMAConfirmed(bars []model.Bar, period int, maType string, side PositionSide) bool {
	if period < 2 || len(bars) < period+1 {
		return false
	}
	closes := BarsToCloses(bars)
	last := len(closes) - 1
	var ma float64
	if strings.EqualFold(strings.TrimSpace(maType), "SMA") {
		s := SMA(closes, period)
		if len(s) == 0 {
			return false
		}
		ma = s[len(s)-1]
	} else {
		e := EMA(closes, period)
		if len(e) == 0 {
			return false
		}
		ma = e[last]
	}
	if side == SideShort {
		return closes[last] < ma
	}
	return closes[last] > ma
}

// IndicatorConfirmed decides whether an entry/add-position is allowed by the configured indicator switch.
func IndicatorConfirmed(bars []model.Bar, enabled bool, period string, indicatorType string, side PositionSide) bool {
	return IndicatorConfirmedWithTunables(bars, enabled, period, indicatorType, side, MACDTunables{}, EMATunables{})
}

// IndicatorConfirmedWithTunables 是 IndicatorConfirmed 的参数化版本（A3/A4）：
// macd/ema 周期缺省维持历史硬编码；indicatorType 额外支持 "ema_trend"
// （顺势 EMA，A4 顺向确认）与 "ema_counter"（逆势 EMA，A4 反转确认），
// 旧 "ema" 共享语义保留给补仓门槛。
//
// enabled 才是该指标门槛的开关：false 时不设门槛直接放行。period 仅决定
// 指标在哪个周期的 bar 上评估——"close"/空/等于工作周期时由调用方
// indicatorBars 回退到主周期工作 bar 评估，不再短路放行。
func IndicatorConfirmedWithTunables(bars []model.Bar, enabled bool, period string, indicatorType string, side PositionSide, macd MACDTunables, ema EMATunables) bool {
	if !enabled {
		return true
	}
	// The gateway bar feed resolution is matched to the configured timeframe by
	// the strategy (A2 multi-timeframe feed); the indicator runs on the bar
	// history supplied by the caller with standard lookback windows.
	switch indicatorType {
	case "ema":
		return legacyEmaConfirmed(bars, ema, side)
	case "ema_trend":
		return TrendEmaConfirmed(bars, ema, side)
	case "ema_counter":
		return CounterEmaConfirmed(bars, ema, side)
	case "macd":
		if side == SideShort {
			return MACDBearishWithTunables(bars, macd)
		}
		return MACDBullishWithTunables(bars, macd)
	}
	return true
}

// IsFeedablePeriod 报告 period 是否为可经 kline_feeder 订阅的指标周期档位
// （币富 5m/15m/30m/1h/4h/8h，均为 Binance 支持的 interval）。"close"/空串/
// 未知值不可订阅，由调用方降级为工作周期。
func IsFeedablePeriod(period string) bool {
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "5m", "15m", "30m", "1h", "4h", "8h":
		return true
	}
	return false
}

// PeriodToBars maps a frontend period string to a recommended number of bars for indicator lookback.
func PeriodToBars(period string) int {
	switch period {
	case "5m":
		return 20
	case "15m":
		return 20
	default:
		return 50
	}
}
