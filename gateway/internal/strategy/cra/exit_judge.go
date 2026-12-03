// 出场判定外置：把逐笔止盈/止损的裁决交给 Rust ExitEngine。
//
// 分工（2026-12-01）：
//   - Rust：纯价格判定，无状态、无 I/O、O(档数)，可以拿 Go 的实现逐位对拍。
//   - Go（本包）：仍是仓位状态的唯一 owner——均价、峰值浮盈、在途平仓单、
//     资金与下单全在 Go，Rust 只回答问题「这个价格该不该出」。
//
// 降级：RPC 失败（超时/服务没起）时回落本地 Go 判定并打 Warn，绝不因为
// 远程不可用而让仓位裸奔——宁可慢一点，也不能没有止损。

package cra

import (
	"context"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/exitjudge"
)

var (
	exitJudgeMu sync.RWMutex
	exitJudge   exitjudge.Judge
)

// SetExitJudge 注入远程裁决器；传 nil 表示回到纯本地判定。
func SetExitJudge(j exitjudge.Judge) {
	exitJudgeMu.Lock()
	exitJudge = j
	exitJudgeMu.Unlock()
}

// ActiveExitJudge 返回当前裁决器（可能为 nil）。
func ActiveExitJudge() exitjudge.Judge {
	exitJudgeMu.RLock()
	defer exitJudgeMu.RUnlock()
	return exitJudge
}

// judgeExit 调用远程裁决器；未配置时 ok=false，调用方走本地兜底。
func (s *BaseCRAStrategy) judgeExit(price float64) (exitjudge.Verdict, bool) {
	j := ActiveExitJudge()
	if j == nil || s.state == nil || s.params == nil || s.state.AvgEntryPrice <= 0 {
		return exitjudge.Verdict{}, false
	}
	p := s.params
	side := "buy"
	if s.state.Side == SideShort {
		side = "sell"
	}
	q := exitjudge.Query{
		StrategyID: s.name,
		Symbol:     s.symbol,
		Side:       side,
		EntryPrice: s.state.AvgEntryPrice,
		Qty:        s.state.TotalQty,
		Price:      price,
		PeakProfit: s.state.HighestProfitPct,
		Tiers:      make([]exitjudge.Tier, 0, len(p.MovingTakeProfitTiers)),
	}
	if p.StopLossEnabled && p.StopLossType == "ratio" {
		q.StopLoss = p.StopLossRatio
	}
	for _, t := range p.MovingTakeProfitTiers {
		if t == nil {
			continue
		}
		q.Tiers = append(q.Tiers, exitjudge.Tier{Ratio: t.Ratio, Drawback: t.Drawback})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	v, err := j.Decide(ctx, q)
	if err != nil {
		s.logger.Warn("exit engine unavailable, fallback to local judge",
			"strategy", s.name, "symbol", s.symbol, "error", err.Error())
		return exitjudge.Verdict{}, false
	}
	return v, true
}
