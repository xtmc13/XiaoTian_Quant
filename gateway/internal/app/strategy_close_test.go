package app

import (
	"testing"

	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/order"
	"github.com/xiaotian-quant/gateway/internal/paper"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// TestCloseAndCancelStrategyPositions 验证删除策略联动：撤销该策略名下未成交
// paper 挂单，并按市价平掉模拟盘净持仓；平仓/撤单回报回写账本与台账。
func TestCloseAndCancelStrategyPositions(t *testing.T) {
	const sid = "del-strat"
	ctx := setupPaperCloseTest(t, solAccountSnap(16.824301207189286))

	// 账本种子：策略已开多 12.52 SOL（与 closePositionFromSignal 兜底口径一致）。
	seedClosedTestLedger(t, sid, "SOLUSDT", 12.519152, 119.64)

	// 未成交挂单：经 OMS 下限价单进入内存订单簿（与生产运行期一致），client_oid
	// 带策略前缀。价格远低于现价，不会即时成交。
	pend, err := order.GetOrderManager().PlaceOrder(&order.Request{
		Symbol:    "SOLUSDT",
		Side:      model.SideBuy,
		OrderType: model.TypeLimit,
		Price:     50,
		Quantity:  5,
		Exchange:  "paper",
		ClientOID: "sig:" + sid + ":pend",
	})
	if err != nil {
		t.Fatalf("seed pending order: %v", err)
	}
	if pend.Status == model.StatusFilled {
		t.Fatal("限价挂单不应即时成交")
	}

	pe := paper.GetPaperExchange()

	// 删除策略前的联动：撤挂单 + 平持仓。
	ctx.CloseAndCancelStrategyPositions(sid, "SOLUSDT")

	// 1) 策略名下不再有活动挂单（已撤）。
	active, err := store.NewOrderRepo().ListActiveByClientOIDPrefix("sig:" + sid + ":")
	if err != nil {
		t.Fatalf("list active orders: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("pending order not cancelled, active=%+v", active)
	}

	// 2) 净持仓被平：paper SOL 只剩 16.82-12.52，账本出现 FILLED 平仓卖出单。
	if got := paperFree(pe, "SOL"); got < 4.30 || got > 4.31 {
		t.Fatalf("平仓后 SOL free = %v, want ≈4.305", got)
	}
	recs, err := store.GetOrderRepo().List(map[string]any{"symbol": "SOLUSDT"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	foundSell := false
	for _, r := range recs {
		if r.Side == "SELL" && r.Status == "REJECTED" {
			t.Fatalf("平仓单不得被拒: %+v", r)
		}
		if r.Side == "SELL" && r.Status == "FILLED" {
			foundSell = true
		}
	}
	if !foundSell {
		t.Fatal("缺少 FILLED 的平仓卖出单")
	}
}

// TestCloseAndCancelStrategyPositionsNoBacking 账户无该币种背书时：不误撤他人
// 挂单以外的仓位、不制造拒单；策略前缀下也无活动挂单残留。
func TestCloseAndCancelStrategyPositionsNoBacking(t *testing.T) {
	const sid = "del-skip"
	ctx := setupPaperCloseTest(t, paper.AccountSnapshot{
		Enabled: true, Balance: 96119, InitialBalance: 100000,
		Balances: map[string]*model.Balance{
			"USDT": {Currency: "USDT", Total: 96119, Free: 96119},
		},
	})
	seedClosedTestLedger(t, sid, "SOLUSDT", 12.519152, 119.64)

	ctx.CloseAndCancelStrategyPositions(sid, "SOLUSDT")

	recs, _ := store.GetOrderRepo().List(map[string]any{"symbol": "SOLUSDT"}, 0)
	for _, r := range recs {
		if r.Side == "SELL" {
			t.Fatalf("零背书不得下单（拒单空转回归）: %+v", r)
		}
	}
}

// TestCloseAndCancelStrategyPositionsEmptyID 空策略 ID 直接跳过，不panic。
func TestCloseAndCancelStrategyPositionsEmptyID(t *testing.T) {
	setupPaperCloseTest(t, paper.AccountSnapshot{
		Enabled: true, Balance: 10000, InitialBalance: 10000,
		Balances: map[string]*model.Balance{
			"USDT": {Currency: "USDT", Total: 10000, Free: 10000},
		},
	})
	ctx := Get()
	ctx.CloseAndCancelStrategyPositions("", "SOLUSDT")
}
