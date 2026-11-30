package app

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/xiaotian-quant/gateway/internal/execution"
	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/paper"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// 本文件把 paper 模拟盘成交/持仓/现金流水镜像到 PG 台账与复式账本。
//
// 口径边界（重要）：paper 账户是全局单例，余额与持仓真值在内存 + 快照 JSON
// （RestoreAccount 重启恢复）。这里的 PG 记录只作成交留痕、组合/对账视图读取与
// 审计，不回写余额、不切换余额真值，也不参与交易所对账。store 未初始化（单测）
// 或订单无成交时整体跳过。

// recordPaperTrade 把 paper 成交补录进 trades 台账（幂等，按订单号一条累计成交
// 记录）。
func recordPaperTrade(ord *model.OrderData) {
	if ord == nil || ord.Filled <= 0 || store.GetDB() == nil {
		return
	}
	id := "paper:" + ord.ID
	tradeRepo := store.NewTradeRepo()
	if tradeRepo.Exists(id) {
		return
	}
	avg := ord.AvgFillPrice
	if avg <= 0 {
		avg = ord.Price
	}
	_ = tradeRepo.Create(&store.TradeRecord{
		ID:        id,
		UserID:    int64(ord.UserID),
		OrderID:   ord.ID,
		Symbol:    ord.Symbol,
		Side:      strings.ToUpper(string(ord.Side)),
		Price:     avg,
		Quantity:  ord.Filled,
		Exchange:  ord.Exchange,
		ExecPhase: "paper",
		CreatedAt: ord.UpdatedAt,
	})
}

// syncPaperPositions 把 paper 快照持仓镜像到 positions 台账：快照内有持仓则
// Upsert（开仓 Create / 加仓 Update 加权均价与数量）；台账仍 OPEN 但快照已无
// 对应持仓的，置 CLOSED 并记录平仓盈亏。按 symbol 单持仓匹配（与 paper 内部
// posID=symbol-spot 一致）。
func syncPaperPositions(ord *model.OrderData) {
	if store.GetDB() == nil {
		return
	}
	pe := paper.GetPaperExchange()
	snap := pe.SnapshotAccount()
	repo := store.NewPositionRepo()

	existing, err := repo.List(map[string]any{"exchange": "paper", "status": "OPEN"}, 0)
	if err != nil {
		return
	}
	bySymbol := make(map[string]*store.PositionRecord, len(existing))
	for _, p := range existing {
		bySymbol[p.Symbol] = p
	}

	seen := make(map[string]bool)
	now := time.Now().UnixMilli()
	for _, ps := range snap.Positions {
		pd := ps.Data
		if pd.Quantity == 0 || pd.Side == "FLAT" {
			continue
		}
		seen[pd.Symbol] = true
		qty := math.Abs(pd.Quantity)
		costBasis := qty * pd.AvgEntryPrice

		if rec, ok := bySymbol[pd.Symbol]; ok {
			rec.Side = pd.Side
			rec.Quantity = qty
			rec.AvgEntryPrice = pd.AvgEntryPrice
			rec.CurrentPrice = pd.CurrentPrice
			rec.UnrealizedPnL = pd.UnrealizedPnL
			rec.CostBasis = costBasis
			rec.Exchange = "paper"
			_ = repo.Update(rec)
		} else {
			openedAt := pd.OpenedAt
			if openedAt == 0 {
				openedAt = now
			}
			_ = repo.Create(&store.PositionRecord{
				ID:            "paper:" + pd.Symbol,
				UserID:        0,
				Symbol:        pd.Symbol,
				Side:          pd.Side,
				Quantity:      qty,
				AvgEntryPrice: pd.AvgEntryPrice,
				CurrentPrice:  pd.CurrentPrice,
				UnrealizedPnL: pd.UnrealizedPnL,
				CostBasis:     costBasis,
				Exchange:      "paper",
				Status:        "OPEN",
				OpenedAt:      openedAt,
			})
		}
	}

	// 台账 OPEN 但快照已无该持仓 → 平仓落 CLOSED。
	for sym, rec := range bySymbol {
		if seen[sym] {
			continue
		}
		rec.Status = "CLOSED"
		rec.ClosedAt = now
		rec.Quantity = 0
		if ord != nil {
			rec.RealizedPnL = ord.RealizedPnL
		}
		_ = repo.Update(rec)
	}
}

// recordPaperLedger 把成交的 USDT 现金收支与手续费过账到 ledger_entries（审计
// 流水）。base 币种持仓由 positions 台账跟踪，不在现金账本记负负债。冻结/释放
// 属锁内流转且锁单时内部订单号尚未生成，本期不逐笔过账；流水派生余额暂不启用
// 对账。幂等键按订单号 + 业务类型去重，重复成交回报不双记。
func recordPaperLedger(ord *model.OrderData) {
	if ord == nil || ord.Filled <= 0 || store.GetDB() == nil {
		return
	}
	pe := paper.GetPaperExchange()
	avg := ord.AvgFillPrice
	if avg <= 0 {
		avg = ord.Price
	}
	notional := avg * ord.Filled
	if notional <= 0 {
		return
	}
	fee := execution.Fee(notional, pe.ExecutionConfig())
	balanceAfter := pe.SnapshotAccount().Balance
	uid := int64(ord.UserID)
	ts := ord.UpdatedAt
	if ts == 0 {
		ts = time.Now().UnixMilli()
	}
	repo := store.GetLedgerRepo()

	side := strings.ToUpper(string(ord.Side))

	if ord.MarketType == model.MarketSwap {
		// 合约：现金侧只记手续费与平仓已实现盈亏；开/平仓名义 notional 是头寸
		// 价值而非现金收支，不入现金账本。保证金锁定/释放属锁内流转，本期不记。
		if fee > 0 {
			appendPaperLedger(repo, uid, store.LedgerDebit, fee, balanceAfter,
				store.LedgerBizFee, ord.ID, "paper:fee:"+ord.ID, "swap fee", ts)
		}
		switch {
		case ord.RealizedPnL > 0:
			appendPaperLedger(repo, uid, store.LedgerCredit, ord.RealizedPnL, balanceAfter,
				store.LedgerBizFill, ord.ID, "paper:pnl:"+ord.ID, "realized profit", ts)
		case ord.RealizedPnL < 0:
			appendPaperLedger(repo, uid, store.LedgerDebit, math.Abs(ord.RealizedPnL), balanceAfter,
				store.LedgerBizFill, ord.ID, "paper:pnl:"+ord.ID, "realized loss", ts)
		}
		return
	}

	fillDetail := fmt.Sprintf("%s %s %.4f @ %.2f", side, ord.Symbol, ord.Filled, avg)
	if ord.Side == model.SideBuy {
		// 现货买入：USDT 支出成交额（trade_fill debit）+ 手续费（fee debit）。
		appendPaperLedger(repo, uid, store.LedgerDebit, notional, balanceAfter,
			store.LedgerBizFill, ord.ID, "paper:fill:"+ord.ID, fillDetail, ts)
		if fee > 0 {
			appendPaperLedger(repo, uid, store.LedgerDebit, fee, balanceAfter,
				store.LedgerBizFee, ord.ID, "paper:fee:"+ord.ID, "buy fee", ts)
		}
	} else {
		// 现货卖出：USDT 收入成交额（trade_fill credit），手续费另记 debit。
		appendPaperLedger(repo, uid, store.LedgerCredit, notional, balanceAfter,
			store.LedgerBizFill, ord.ID, "paper:fill:"+ord.ID, fillDetail, ts)
		if fee > 0 {
			appendPaperLedger(repo, uid, store.LedgerDebit, fee, balanceAfter,
				store.LedgerBizFee, ord.ID, "paper:fee:"+ord.ID, "sell fee", ts)
		}
	}
}

// appendPaperLedger 单条过账，幂等冲突静默跳过。
func appendPaperLedger(repo *store.LedgerRepo, uid int64, direction string, amount, balanceAfter float64, bizType, bizID, idempotencyKey, detail string, ts int64) {
	if amount <= 0 {
		return
	}
	_, _ = repo.Append(&store.LedgerEntry{
		UserID:         uid,
		Account:        "paper",
		Asset:          "USDT",
		Direction:      direction,
		Amount:         amount,
		BalanceAfter:   balanceAfter,
		BizType:        bizType,
		BizID:          bizID,
		IdempotencyKey: idempotencyKey,
		Detail:         detail,
		CreatedAt:      ts,
	})
}
