package app

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/adapter"
)

// 交易所侧兜底止损：给每个真实持仓维持一张 closePosition=true 的 STOP_MARKET。
//
// 为什么需要：策略的止盈/止损/反向出场全是网关进程在 tick 上算出来再发市价单。
// 进程挂了、行情断了、或者自家风控错误地把平仓单拦掉（2026-12-01 实盘事故），
// 仓位就完全裸奔。这张单挂在交易所，触发时按当时仓位市价全平，与网关是否存活无关。
//
// 开关：PROTECTIVE_STOP_DISABLED=true 关闭；PROTECTIVE_STOP_PCT 设距离（默认 0.006）。
var (
	protMu    sync.Mutex
	protStops = map[string]int64{} // "SOLUSDT|LONG" -> exchange orderID
)

func (ctx *Context) startProtectiveStopWorker() {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("PROTECTIVE_STOP_DISABLED")), "true") {
		if ctx.Logger != nil {
			ctx.Logger.Info("protective stop worker disabled by env")
		}
		return
	}
	pct := 0.006
	if v := strings.TrimSpace(os.Getenv("PROTECTIVE_STOP_PCT")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			pct = f
		}
	}
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for range t.C {
			ctx.ensureProtectiveStops(pct)
		}
	}()
	if ctx.Logger != nil {
		ctx.Logger.Info("protective stop worker started", "pct", pct)
	}
}

// ensureProtectiveStops 对齐交易所持仓与本系统挂的兜底单：
// 有仓没单就补一张，仓位平了就把残留单撤掉。
func (ctx *Context) ensureProtectiveStops(pct float64) {
	apiKey, secret, _ := adapter.GetCredential("binance")
	if apiKey == "" || secret == "" {
		return
	}
	ad := adapter.NewBinanceAdapter(apiKey, secret, false)
	snap, err := ad.GetFuturesRiskSnapshot()
	if err != nil {
		return
	}

	live := map[string]bool{}
	for _, p := range snap.Positions {
		if p.PositionAmt == 0 {
			continue
		}
		ps := strings.ToUpper(strings.TrimSpace(p.PositionSide))
		if ps == "" || ps == "BOTH" {
			if p.PositionAmt > 0 {
				ps = "LONG"
			} else {
				ps = "SHORT"
			}
		}
		key := strings.ToUpper(p.Symbol) + "|" + ps
		live[key] = true

		entry := p.EntryPrice
		if entry <= 0 {
			entry = p.MarkPrice
		}
		if entry <= 0 {
			continue
		}
		// 兜底单必须比强平价更早触发，否则等于没挂。配置距离占到强平距离
		// 六成以上时，收紧到强平距离的一半。
		usePct := pct
		if p.LiquidationPrice > 0 {
			liqDist := (p.LiquidationPrice - entry) / entry
			if ps == "SHORT" {
				liqDist = (entry - p.LiquidationPrice) / entry
			}
			if liqDist > 0 && usePct > liqDist*0.6 {
				usePct = liqDist * 0.5
			}
		}
		stop := entry * (1 - usePct)
		if ps == "SHORT" {
			stop = entry * (1 + usePct)
		}

		existing, err := ad.ListProtectiveStops(p.Symbol)
		if err != nil {
			continue
		}
		haveID := int64(0)
		for _, s := range existing {
			side := strings.ToUpper(strings.TrimSpace(s.PositionSide))
			if side != "" && side != ps {
				continue
			}
			haveID = s.OrderID
			break
		}
		if haveID != 0 {
			protMu.Lock()
			protStops[key] = haveID
			protMu.Unlock()
			continue
		}
		id, err := ad.PlaceStopMarketClose(p.Symbol, ps, stop)
		if ctx.Logger != nil {
			if err != nil {
				ctx.Logger.Warn("protective stop place failed", "symbol", p.Symbol, "side", ps, "err", err.Error())
			} else {
				ctx.Logger.Info("protective stop placed", "symbol", p.Symbol, "side", ps, "stop", stop, "order_id", id)
			}
		}
		if err == nil && id != 0 {
			protMu.Lock()
			protStops[key] = id
			protMu.Unlock()
		}
	}

	// 仓位已平的 symbol：撤掉残留兜底单，避免下次开仓被旧单误触发。
	protMu.Lock()
	stale := make(map[string]int64)
	for k, id := range protStops {
		if !live[k] {
			stale[k] = id
			delete(protStops, k)
		}
	}
	protMu.Unlock()
	for k, id := range stale {
		sym := strings.SplitN(k, "|", 2)[0]
		if err := ad.CancelFuturesOrder(sym, id); err != nil && ctx.Logger != nil {
			ctx.Logger.Warn("protective stop cancel failed", "key", k, "order_id", id, "err", err.Error(), "note", fmt.Sprint("残留单不影响持仓"))
		}
	}
}
