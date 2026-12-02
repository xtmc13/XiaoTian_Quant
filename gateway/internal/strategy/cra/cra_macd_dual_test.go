package cra

import (
	"testing"

	"github.com/xiaotian-quant/gateway/internal/model"
)

// ── 双向合约「金叉直进」验证（2026-12-02）──
//
// 断言：
//  1) 金叉那根 bar 就开多、死叉那根 bar 就开空，方向由交叉本身给出；
//  2) 不被 EMA20 预先锁方向：金叉出现在价格仍低于 EMA20 的下跌尾部也做多，
//     死叉出现在价格仍在 EMA20 上方的上涨尾部也做空；
//  3) 不提前、不推后：首单就落在交叉当根（无延迟回归）；暖机不足时不开假仓。

func risingThenCrossSeries() []float64 {
	closes := make([]float64, 0, 43)
	p := 100.0
	for i := 0; i < 40; i++ {
		closes = append(closes, p)
		p += 0.4
	}
	for i := 0; i < 3; i++ {
		p -= 0.2
		closes = append(closes, p)
	}
	return closes
}

func startDualMACD(t *testing.T) *BaseCRAStrategy {
	t.Helper()
	s := NewCRAContractStrategy("macd_dual", "BTCUSDT")
	if err := s.Start(map[string]any{
		"symbol":                 "BTCUSDT",
		"market_type":            "swap",
		"timeframe":              "15m",
		"direction":              "dual",
		"leverage":               10,
		"first_order_amount":     100,
		"tp_mode":                "static",
		"take_profit_ratio":      0.5,
		"stop_loss_ratio":        0.5,
		"open_indicator":         "macd",
		"open_macd_enabled":      true,
		"open_macd_period":       "15m",
		"open_trend_ema_enabled": false,
	}); err != nil {
		t.Fatalf("start: %v", err)
	}
	return s
}

// expectedCrossIndex 用引擎同口径（MACD 12/26/9，柱翻正/翻负）算出第一根交叉 bar。
func expectedCrossIndex(closes []float64, bullish bool) int {
	mt := MACDTunables{Fast: 12, Slow: 26, Signal: 9}
	minBars := mt.Slow + mt.Signal + 2
	for i := minBars - 1; i < len(closes); i++ {
		window := closes[:i+1]
		if len(window) > 50 {
			window = window[len(window)-50:]
		}
		bars := make([]model.Bar, 0, len(window))
		for _, c := range window {
			bars = append(bars, model.Bar{Symbol: "BTCUSDT", Interval: "15m", Close: c, High: c, Low: c})
		}
		if bullish && MACDBullishWithTunables(bars, mt) {
			return i
		}
		if !bullish && MACDBearishWithTunables(bars, mt) {
			return i
		}
	}
	return -1
}

func entryIndex(s *BaseCRAStrategy, closes []float64) (int, *model.Signal) {
	for i, c := range closes {
		sig, err := s.OnBar(model.Bar{Symbol: "BTCUSDT", Interval: "15m", Close: c, High: c, Low: c}, nil)
		if err != nil {
			return -1, nil
		}
		if sig != nil {
			return i, sig
		}
	}
	return -1, nil
}

func TestCRAContractDualGoldenCrossOpensLong(t *testing.T) {
	series := decliningThenCrossSeries()
	want := expectedCrossIndex(series, true)
	if want < 0 {
		t.Fatal("测试序列本身没有金叉，构造有误")
	}
	idx, sig := entryIndex(startDualMACD(t), series)
	if sig == nil {
		t.Fatal("金叉应直接开仓，实际未开")
	}
	if sig.Direction != "LONG" {
		t.Fatalf("金叉方向 = %s, want LONG", sig.Direction)
	}
	if idx != want {
		t.Fatalf("金叉首单落在第 %d 根, want 第 %d 根", idx, want)
	}
	if sig.Qty <= 0 {
		t.Fatalf("首单数量 = %v, want > 0", sig.Qty)
	}
}

func TestCRAContractDualDeathCrossOpensShort(t *testing.T) {
	series := risingThenCrossSeries()
	want := expectedCrossIndex(series, false)
	if want < 0 {
		t.Fatal("测试序列本身没有死叉，构造有误")
	}
	idx, sig := entryIndex(startDualMACD(t), series)
	if sig == nil {
		t.Fatal("死叉应直接开仓，实际未开")
	}
	if sig.Direction != "SHORT" {
		t.Fatalf("死叉方向 = %s, want SHORT", sig.Direction)
	}
	if idx != want {
		t.Fatalf("死叉首单落在第 %d 根, want 第 %d 根", idx, want)
	}
	if sig.Qty <= 0 {
		t.Fatalf("首单数量 = %v, want > 0", sig.Qty)
	}
}

// 无交叉不许开：纯阴跌/纯上涨都不产生首单（暖机不足的"0 翻正"假信号也不许放行）。
func TestCRAContractDualNoCrossNoEntry(t *testing.T) {
	declining := make([]float64, 60)
	p := 100.0
	for i := range declining {
		declining[i] = p
		p -= 0.3
	}
	if _, sig := entryIndex(startDualMACD(t), declining); sig != nil {
		t.Fatalf("纯阴跌无金叉不应开仓，实际 %s", sig.Direction)
	}

	rising := make([]float64, 60)
	p = 100.0
	for i := range rising {
		rising[i] = p
		p += 0.3
	}
	if _, sig := entryIndex(startDualMACD(t), rising); sig != nil {
		t.Fatalf("纯上涨无死叉不应开仓，实际 %s", sig.Direction)
	}
}
