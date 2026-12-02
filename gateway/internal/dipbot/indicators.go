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
