package risk

import "fmt"

// PortfolioStopRisk 以「所有持仓同时打到止损」口径限制组合风险敞口：
// Σ(持仓数量 × 现价 × 止损距离) + 候选单风险，不得超过权益的 maxPct%。
// 与 NetExposure（名义/保证金口径）互补：敞口管的是杠杆占用，这一条管的是
// 一次同向行情把多少本金打掉——相关性按 1 处理，极端行情下不指望分散。
func PortfolioStopRisk(maxPct float64) CheckFn {
	return func(ctx *Context) error {
		if maxPct <= 0 || ctx == nil || ctx.TotalEquity <= 0 {
			return nil
		}
		limit := ctx.TotalEquity * maxPct / 100
		if ctx.OpenStopRisk > limit {
			return fmt.Errorf("portfolio stop risk %.4f exceeds %.2f%% of equity (limit %.4f)",
				ctx.OpenStopRisk, maxPct, limit)
		}
		return nil
	}
}
