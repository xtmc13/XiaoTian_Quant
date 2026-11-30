package adapter

// Engine 是撮合引擎抽象接口。
//
// 现有两个实现形态共享同一方法集：
//   - 远程 Rust 撮合服务 gRPC 客户端（remote_engine.go，按 MATCHING_ENDPOINT 接入，优先）
//   - 纯 Go 本地引擎（matching.go，无远程端点或远程不可用时的回退）
//
// MatchingService 依赖本接口而非具体类型，便于在 local 引擎与 remote 引擎间切换，
// 新增实现只需满足该方法集，无需改动 OMS / 订单簿调用方。
type Engine interface {
	// SubmitOrder 提交限价/市价单并立即撮合，返回与 Rust FFI 对齐的结果结构。
	SubmitOrder(side, orderType string, price, quantity float64, userID uint64) (map[string]any, error)

	// CancelOrder 撤销引擎内挂单；订单不存在返回错误。
	CancelOrder(orderID uint64) error

	// Snapshot 返回订单簿盘口快照（bids/asks/best_bid/best_ask/spread）。
	Snapshot(depth int) (map[string]any, error)

	// TradeCount 返回累计成交笔数。
	TradeCount() uint64

	// GetTrades 返回最近 limit 笔成交记录。
	GetTrades(limit int) ([]map[string]any, error)

	// SetBalanceProvider 注入可用资金校验（上层账本）；nil 表示不校验。
	SetBalanceProvider(p BalanceProvider)

	// SetOnFill 注入成交回写钩子：每笔成交后对买卖双方各触发一次，
	// 推送累计成交量与 VWAP 均价。回调在引擎锁内触发，实现不得再回调本引擎方法。
	SetOnFill(fn func(orderID uint64, filledQty, avgPrice float64))

	// Destroy 销毁该 symbol 的引擎并释放内部状态。
	Destroy()
}
