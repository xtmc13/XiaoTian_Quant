package app

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/paper"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// fillPaperOrder 灌入一笔 paper 成交（先入 paper 内存账户，再镜像到 trades/
// positions/ledger 台账），与生产 OnOrderUpdate 闭包顺序一致。
func fillPaperOrder(t *testing.T, ord *model.OrderData) {
	t.Helper()
	pe := paper.GetPaperExchange()
	pe.ApplySimulatedFill(ord.ID, model.TradeData{
		Symbol:    ord.Symbol,
		ID:        ord.ID,
		Price:     ord.AvgFillPrice,
		Quantity:  ord.Filled,
		Side:      strings.ToUpper(string(ord.Side)),
		Timestamp: ord.UpdatedAt,
	})
	recordPaperTrade(ord)
	syncPaperPositions(ord)
	recordPaperLedger(ord)
}

func newFillOrder(id, symbol string, side model.OrderSide, qty, price float64, realizedPnL float64) *model.OrderData {
	return &model.OrderData{
		ID:           id,
		Symbol:       symbol,
		Side:         side,
		Status:       model.StatusFilled,
		Exchange:     "paper",
		MarketType:   model.MarketSpot,
		Quantity:     qty,
		Filled:       qty,
		AvgFillPrice: price,
		RealizedPnL:  realizedPnL,
		UserID:       0,
		UpdatedAt:    time.Now().UnixMilli(),
	}
}

// TestRecordPaperTradeLedger 验证成交台账字段正确、按订单号幂等不双记。
func TestRecordPaperTradeLedger(t *testing.T) {
	setupPaperCloseTest(t, paper.AccountSnapshot{
		Enabled: true, Balance: 10000, InitialBalance: 10000,
		Balances: map[string]*model.Balance{
			"USDT": {Currency: "USDT", Total: 10000, Free: 10000},
		},
	})

	ord := newFillOrder("ord-ledger-1", "SOLUSDT", model.SideSell, 1.374, 72.77, 0)
	fillPaperOrder(t, ord)

	repo := store.NewTradeRepo()
	rec, err := repo.GetByID("paper:ord-ledger-1")
	if err != nil {
		t.Fatalf("trade ledger record not written: %v", err)
	}
	if rec.OrderID != ord.ID || rec.Symbol != ord.Symbol {
		t.Fatalf("unexpected order/symbol: %+v", rec)
	}
	if rec.Side != "SELL" || rec.Exchange != "paper" || rec.ExecPhase != "paper" {
		t.Fatalf("unexpected side/exchange/phase: %+v", rec)
	}
	if rec.Quantity != 1.374 || rec.Price != 72.77 {
		t.Fatalf("unexpected qty/price: %+v", rec)
	}

	// 重复回报：幂等，不双记。
	fillPaperOrder(t, ord)
	recs, err := repo.List(map[string]any{"order_id": ord.ID}, 10)
	if err != nil {
		t.Fatalf("list trades: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("idempotency broken: got %d trade records, want 1", len(recs))
	}
}

// TestSyncPaperPositionsOpenThenClose 验证持仓台账：建仓 Upsert OPEN 多头，
// 反向等量平仓后置 CLOSED 并记录平仓盈亏。
func TestSyncPaperPositionsOpenThenClose(t *testing.T) {
	setupPaperCloseTest(t, paper.AccountSnapshot{
		Enabled: true, Balance: 10000, InitialBalance: 10000,
		Balances: map[string]*model.Balance{
			"USDT": {Currency: "USDT", Total: 10000, Free: 10000},
		},
	})

	buy := newFillOrder("ord-pos-1", "XRPUSDT", model.SideBuy, 100, 0.5, 0)
	fillPaperOrder(t, buy)

	posRepo := store.NewPositionRepo()
	openList, err := posRepo.List(map[string]any{"exchange": "paper", "status": "OPEN"}, 10)
	if err != nil {
		t.Fatalf("list open positions: %v", err)
	}
	if len(openList) != 1 {
		t.Fatalf("want 1 OPEN position, got %d", len(openList))
	}
	opened := openList[0]
	if opened.Symbol != "XRPUSDT" || opened.Side != "LONG" || opened.Quantity != 100 {
		t.Fatalf("unexpected open position: %+v", opened)
	}

	// 反向等量平仓，平仓盈亏 5 USDT。
	sell := newFillOrder("ord-pos-2", "XRPUSDT", model.SideSell, 100, 0.55, 5)
	fillPaperOrder(t, sell)

	closed, err := posRepo.List(map[string]any{"exchange": "paper", "status": "CLOSED"}, 10)
	if err != nil {
		t.Fatalf("list closed positions: %v", err)
	}
	if len(closed) != 1 {
		t.Fatalf("want 1 CLOSED position, got %d", len(closed))
	}
	if closed[0].RealizedPnL != 5 || closed[0].Quantity != 0 {
		t.Fatalf("unexpected closed position: %+v", closed[0])
	}
}

// TestRecordPaperLedgerSwap 验证合约口径：开仓只记手续费（名义 notional 不入
// 现金账本）；平仓盈利记 credit 已实现盈亏。
func TestRecordPaperLedgerSwap(t *testing.T) {
	setupPaperCloseTest(t, paper.AccountSnapshot{
		Enabled: true, Balance: 10000, InitialBalance: 10000,
		Balances: map[string]*model.Balance{
			"USDT": {Currency: "USDT", Total: 10000, Free: 10000},
		},
	})

	openShort := newFillOrder("ord-swap-1", "SOLUSDT", model.SideSell, 1.374, 72.77, 0)
	openShort.MarketType = model.MarketSwap
	fillPaperOrder(t, openShort)

	ledger := store.GetLedgerRepo()
	entries, err := ledger.List(0, "paper", "USDT", 20)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	if len(entries) != 1 || entries[0].BizType != store.LedgerBizFee {
		t.Fatalf("open swap should record only fee, got %+v", entries)
	}

	closeBuy := newFillOrder("ord-swap-2", "SOLUSDT", model.SideBuy, 1.374, 72.0, 1.0)
	closeBuy.MarketType = model.MarketSwap
	fillPaperOrder(t, closeBuy)

	entries, _ = ledger.List(0, "paper", "USDT", 20)
	var pnl *store.LedgerEntry
	for i := range entries {
		if entries[i].IdempotencyKey == "paper:pnl:ord-swap-2" {
			pnl = &entries[i]
		}
	}
	if pnl == nil || pnl.Direction != store.LedgerCredit || math.Abs(pnl.Amount-1.0) > 1e-9 {
		t.Fatalf("missing realized profit credit: %+v", entries)
	}
}

// TestRecordPaperLedgerEntries 验证成交现金收支与手续费过账：买入记两笔 USDT
// debit（成交额 + 手续费），卖出记一笔 credit（成交额）+ 一笔 fee debit。
func TestRecordPaperLedgerEntries(t *testing.T) {
	setupPaperCloseTest(t, paper.AccountSnapshot{
		Enabled: true, Balance: 10000, InitialBalance: 10000,
		Balances: map[string]*model.Balance{
			"USDT": {Currency: "USDT", Total: 10000, Free: 10000},
		},
	})

	buy := newFillOrder("ord-led-1", "XRPUSDT", model.SideBuy, 100, 0.5, 0)
	fillPaperOrder(t, buy)

	ledger := store.GetLedgerRepo()
	entries, err := ledger.List(0, "paper", "USDT", 20)
	if err != nil {
		t.Fatalf("list ledger: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("want 2 ledger entries (fill+fee), got %d", len(entries))
	}
	var fill, fee *store.LedgerEntry
	for i := range entries {
		switch entries[i].BizType {
		case store.LedgerBizFill:
			fill = &entries[i]
		case store.LedgerBizFee:
			fee = &entries[i]
		}
	}
	if fill == nil || fee == nil {
		t.Fatalf("missing fill/fee entry: %+v", entries)
	}
	if fill.Direction != store.LedgerDebit || math.Abs(fill.Amount-50) > 1e-9 {
		t.Fatalf("unexpected fill entry: %+v", fill)
	}
	if fee.Direction != store.LedgerDebit || fee.Amount <= 0 {
		t.Fatalf("unexpected fee entry: %+v", fee)
	}

	// 卖出：成交额 credit，手续费 debit。
	sell := newFillOrder("ord-led-2", "XRPUSDT", model.SideSell, 100, 0.55, 5)
	fillPaperOrder(t, sell)
	entries, _ = ledger.List(0, "paper", "USDT", 20)
	var sellFill *store.LedgerEntry
	for i := range entries {
		if entries[i].BizType == store.LedgerBizFill && entries[i].BizID == sell.ID {
			sellFill = &entries[i]
		}
	}
	if sellFill == nil || sellFill.Direction != store.LedgerCredit || math.Abs(sellFill.Amount-55) > 1e-9 {
		t.Fatalf("unexpected sell fill entry: %+v", sellFill)
	}
}
