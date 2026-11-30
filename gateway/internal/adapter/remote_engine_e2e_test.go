package adapter

import (
	"math"
	"os"
	"testing"
)

// TestRemoteEngineE2E 端到端校验 Go remote gRPC 客户端 ↔ Rust 撮合服务。
//
// 仅在设置 MATCHING_ENDPOINT（指向在线撮合进程）时运行；未配置或连接失败时
// 自动 skip，CI / 本地无撮合服务环境不受影响。运行方式：
//
//	MATCHING_ENDPOINT=127.0.0.1:50051 go test ./internal/adapter/ -run TestRemoteEngineE2E -v
func TestRemoteEngineE2E(t *testing.T) {
	if os.Getenv("MATCHING_ENDPOINT") == "" {
		t.Skip("MATCHING_ENDPOINT not set; skipping remote gRPC e2e")
	}

	eng, err := NewRemoteEngine("E2EUSDT")
	if err != nil {
		t.Skipf("remote engine unavailable: %v", err)
	}
	defer eng.Destroy()

	// 注入一个记录型 onFill，验证成交回写钩子经服务端流/响应 fills 触发。
	var fills []struct {
		orderID  uint64
		filled   float64
		avgPrice float64
	}
	eng.SetOnFill(func(orderID uint64, filledQty, avgPrice float64) {
		fills = append(fills, struct {
			orderID  uint64
			filled   float64
			avgPrice float64
		}{orderID, filledQty, avgPrice})
	})

	// 挂一笔 sell maker 限价单。
	sell, err := eng.SubmitOrder("sell", "limit", 70000.0, 0.05, 1)
	if err != nil {
		t.Fatalf("submit sell maker: %v", err)
	}
	if sell["status"] != "NEW" {
		t.Fatalf("sell maker status = %v, want NEW", sell["status"])
	}
	sellID, _ := sell["order_id"].(uint64)

	// 买单吃单，应全额成交。
	buy, err := eng.SubmitOrder("buy", "limit", 70000.0, 0.05, 2)
	if err != nil {
		t.Fatalf("submit buy taker: %v", err)
	}
	if buy["status"] != "FILLED" {
		t.Fatalf("buy status = %v, want FILLED", buy["status"])
	}
	if filled, _ := buy["filled"].(float64); math.Abs(filled-0.05) > 1e-12 {
		t.Fatalf("buy filled = %v, want 0.05", filled)
	}
	trades, _ := buy["trades"].([]any)
	if len(trades) != 1 {
		t.Fatalf("trades = %d, want 1", len(trades))
	}
	buyID, _ := buy["order_id"].(uint64)
	trade0, _ := trades[0].(map[string]any)
	if trade0["buy_order_id"] != buyID || trade0["sell_order_id"] != sellID {
		t.Fatalf("trade sides = buy=%v sell=%v, want buy=%d sell=%d",
			trade0["buy_order_id"], trade0["sell_order_id"], buyID, sellID)
	}

	// 快照应空簿；成交笔数 1；成交记录 1 条。
	snap, err := eng.Snapshot(10)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if bids, _ := snap["bids"].([][]float64); len(bids) != 0 {
		t.Fatalf("bids after full fill = %v, want empty", bids)
	}
	if asks, _ := snap["asks"].([][]float64); len(asks) != 0 {
		t.Fatalf("asks after full fill = %v, want empty", asks)
	}
	if count := eng.TradeCount(); count != 1 {
		t.Fatalf("trade count = %d, want 1", count)
	}
	got, err := eng.GetTrades(10)
	if err != nil {
		t.Fatalf("get trades: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("get trades = %d, want 1", len(got))
	}

	// 撤单成功路径：再挂一笔不成交的 idle buy。
	idle, err := eng.SubmitOrder("buy", "limit", 60000.0, 0.02, 3)
	if err != nil {
		t.Fatalf("submit idle buy: %v", err)
	}
	idleID, _ := idle["order_id"].(uint64)
	if err := eng.CancelOrder(idleID); err != nil {
		t.Fatalf("cancel idle order: %v", err)
	}
	// 不存在订单应容忍，不返回错误。
	if err := eng.CancelOrder(99999999); err != nil {
		t.Fatalf("cancel missing order should be tolerated, got: %v", err)
	}

	// 成交回写钩子应至少被触发（maker + taker 各一次）。
	if len(fills) < 1 {
		t.Fatalf("onFill callbacks = %d, want at least 1", len(fills))
	}
}
