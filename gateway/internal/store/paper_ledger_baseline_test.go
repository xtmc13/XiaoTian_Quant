package store

import (
	"testing"
	"time"
)

// 模拟盘账本重置基线（2026-11-28）：重置账户清空 paper 持仓后，账本里该时刻
// 之前的 paper 成交不得再计入净持仓/绩效——否则出现「账本净额 7.042 SOL、
// 账户背书 0.025 SOL」的幽灵仓位。live 成交不受基线影响。
func TestPaperLedgerResetBaseline(t *testing.T) {
	cleanup := setupTestDB(t)
	defer cleanup()

	if got := PaperResetAtMs(); got != 0 {
		t.Fatalf("fresh DB should have no baseline, got %d", got)
	}

	nowMs := time.Now().UnixMilli()
	before := float64(nowMs - 3_600_000) // 重置前的 paper 成交
	after := float64(nowMs)              // 重置后的 paper 成交
	mk := func(id, side, exch string, qty, avg, ts float64) *OrderRecord {
		return &OrderRecord{
			ID: id, Symbol: "SOLUSDT", Side: side, OrderType: "MARKET",
			Quantity: qty, Filled: qty, Status: "FILLED", Exchange: exch,
			ClientOID: "sig:cfgR:" + id, AvgFillPrice: avg,
			CreatedAt: int64(ts), UpdatedAt: int64(ts),
		}
	}
	repo := NewOrderRepo()
	// 重置前：paper 买入 7.017（幽灵量）
	if err := repo.Create(mk("o-before", "BUY", "paper", 7.017, 71.27, before)); err != nil {
		t.Fatal(err)
	}
	// 重置后：paper 卖出 7.034 + 买回 0.017
	if err := repo.Create(mk("o-sell", "SELL", "paper", 7.034, 71.13, after)); err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(mk("o-buy2", "BUY", "paper", 0.017, 71.19, after+1)); err != nil {
		t.Fatal(err)
	}
	// live 成交（重置前的）必须继续计入
	if err := repo.Create(mk("o-live", "BUY", "binance", 1.0, 100, before)); err != nil {
		t.Fatal(err)
	}

	// 无基线：全量口径 7.017 - 7.034 + 0.017 + 1.0 = 1.0
	if net, _, err := NetFilledByStrategy("cfgR", "SOLUSDT"); err != nil {
		t.Fatal(err)
	} else if net < 0.9999 || net > 1.0001 {
		t.Fatalf("no baseline net = %v, want 1.0", net)
	}

	// 基线落在重置前成交与重置后成交之间
	if err := SavePaperResetAt(nowMs - 1_800_000); err != nil {
		t.Fatalf("save baseline: %v", err)
	}
	if got := PaperResetAtMs(); got != nowMs-1_800_000 {
		t.Fatalf("baseline round-trip = %d", got)
	}

	// 基线后：-7.034 + 0.017 + 1.0(live) = -6.017
	net, _, err := NetFilledByStrategy("cfgR", "SOLUSDT")
	if err != nil {
		t.Fatalf("net with baseline: %v", err)
	}
	if net < -6.0171 || net > -6.0169 {
		t.Fatalf("baseline net = %v, want -6.017", net)
	}

	fills, err := FilledOrdersByStrategy("cfgR", "SOLUSDT")
	if err != nil {
		t.Fatalf("fills: %v", err)
	}
	if len(fills) != 3 {
		t.Fatalf("baseline fills = %d, want 3 (2 paper after + 1 live before)", len(fills))
	}
	if fills[0].ClientOID != "sig:cfgR:o-live" || fills[1].ClientOID != "sig:cfgR:o-sell" {
		t.Fatalf("fills order/attribution unexpected: %+v", fills)
	}

	// 绩效口径：重置前那笔 7.017 不再算开仓成本/手续费
	b := StrategyPaperPnLBreakdown("cfgR", "SOLUSDT", 71.0, 0.001, true)
	if b.NetQty < -6.0171 || b.NetQty > -6.0169 {
		t.Fatalf("breakdown net = %v, want -6.017", b.NetQty)
	}
	if b.TotalFees <= 0 {
		t.Fatalf("fees should still be counted for post-baseline fills: %+v", b)
	}
}
