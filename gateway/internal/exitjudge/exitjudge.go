// Package exitjudge 定义「逐笔出场裁决」的中立契约。
//
// 谁实现：Rust 的 matching.v1.ExitEngine（经 adapter.RustExitEngine 代理）。
// 谁使用：CRA 策略的 OnTick 出场路径。
// 为什么单独一层：cra 与 adapter 互相不引用，两边都只依赖本包的类型，
// 避免 cycle，也避免策略包知道 gRPC 的存在。
package exitjudge

import "context"

// Tier 是移动止盈的一档：浮盈达到 Ratio 后，回撤 Drawback 即触发。
type Tier struct {
	Ratio    float64
	Drawback float64
}

// Query 是一次裁决请求：仓位事实由 Go 提供（它是唯一的状态持有者）。
type Query struct {
	StrategyID string
	Symbol     string
	Side       string // buy | sell
	EntryPrice float64
	Qty        float64
	Price      float64
	PeakProfit float64 // 调用方已记录的浮盈峰值
	StopLoss   float64 // >0 才启用比例止损
	Tiers      []Tier
}

// Verdict 是裁决结果。PeakProfit 必须由调用方写回——峰值是 Go 侧状态，
// Rust 无状态，只做计算并在本次回答里把更新后的峰值带回来。
type Verdict struct {
	Exit       bool
	Reason     string  // stop_loss | moving_take_profit
	Qty        float64 // 0 = 全平
	ProfitPct  float64
	PeakProfit float64
	Drawdown   float64
}

// Judge 是出场裁决器。
type Judge interface {
	Decide(ctx context.Context, q Query) (Verdict, error)
}
