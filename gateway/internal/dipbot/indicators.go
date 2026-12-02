package dipbot

import "math"

// rsi 计算 Wilder RSI（period 根）。
func rsi(closes []float64, period int) float64 {
	if len(closes) < period+1 {
		return 50
	}
	var gain, loss float64
	for i := len(closes) - period; i < len(closes); i++ {
		d := closes[i] - closes[i-1]
		if d > 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	ag, al := gain/float64(period), loss/float64(period)
	if al == 0 {
		return 100
	}
	rs := ag / al
	return 100 - 100/(1+rs)
}

// ema 返回最后一个 EMA 值。
func ema(values []float64, period int) float64 {
	if len(values) == 0 {
		return 0
	}
	k := 2.0 / float64(period+1)
	e := values[0]
	for _, v := range values[1:] {
		e = v*k + e*(1-k)
	}
	return e
}

// bollinger 返回 (中轨, 下轨)。
func bollinger(closes []float64, period int, mult float64) (mid, lower float64) {
	if len(closes) < period || period <= 0 {
		return 0, 0
	}
	seg := closes[len(closes)-period:]
	var sum float64
	for _, v := range seg {
		sum += v
	}
	mid = sum / float64(period)
	var sq float64
	for _, v := range seg {
		d := v - mid
		sq += d * d
	}
	sd := math.Sqrt(sq / float64(period))
	return mid, mid - mult*sd
}

// atr 返回最近 period 根的真实波幅均值（绝对价格单位）。
func atr(highs, lows, closes []float64, period int) float64 {
	n := len(closes)
	if n < period+1 {
		return 0
	}
	var sum float64
	for i := n - period; i < n; i++ {
		tr := highs[i] - lows[i]
		if v := math.Abs(highs[i] - closes[i-1]); v > tr {
			tr = v
		}
		if v := math.Abs(lows[i] - closes[i-1]); v > tr {
			tr = v
		}
		sum += tr
	}
	return sum / float64(period)
}

// adx 计算 Wilder ADX（简化版：对 DX 做平滑）。数据不足返回 0。
func adx(highs, lows, closes []float64, period int) float64 {
	n := len(closes)
	if n < period*2+1 {
		return 0
	}
	plusDM := make([]float64, 0, n-1)
	minusDM := make([]float64, 0, n-1)
	trs := make([]float64, 0, n-1)
	for i := 1; i < n; i++ {
		up := highs[i] - highs[i-1]
		dn := lows[i-1] - lows[i]
		switch {
		case up > dn && up > 0:
			plusDM = append(plusDM, up)
		default:
			plusDM = append(plusDM, 0)
		}
		switch {
		case dn > up && dn > 0:
			minusDM = append(minusDM, dn)
		default:
			minusDM = append(minusDM, 0)
		}
		tr := highs[i] - lows[i]
		if v := math.Abs(highs[i] - closes[i-1]); v > tr {
			tr = v
		}
		if v := math.Abs(lows[i] - closes[i-1]); v > tr {
			tr = v
		}
		trs = append(trs, tr)
	}
	smooth := func(x []float64) []float64 {
		s := 0.0
		for _, v := range x[:period] {
			s += v
		}
		s /= float64(period)
		out := []float64{s}
		for _, v := range x[period:] {
			s = (s*float64(period-1) + v) / float64(period)
			out = append(out, s)
		}
		return out
	}
	sp, sm, st := smooth(plusDM), smooth(minusDM), smooth(trs)
	dxs := make([]float64, 0, len(sp))
	for i := range sp {
		if st[i] == 0 {
			continue
		}
		pdi := 100 * sp[i] / st[i]
		mdi := 100 * sm[i] / st[i]
		if pdi+mdi == 0 {
			continue
		}
		dxs = append(dxs, 100*math.Abs(pdi-mdi)/(pdi+mdi))
	}
	if len(dxs) < period {
		return 0
	}
	a := 0.0
	for _, v := range dxs[:period] {
		a += v
	}
	a /= float64(period)
	for _, v := range dxs[period:] {
		a = (a*float64(period-1) + v) / float64(period)
	}
	return a
}
