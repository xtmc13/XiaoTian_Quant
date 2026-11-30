package app

import (
	"strings"

	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/order"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// CloseAndCancelStrategyPositions 撤销该策略名下未成交的 paper 挂单，并按市价
// 平掉其模拟盘净持仓。
//
// 口径：模拟盘是实盘前准备工作，删除策略不能把无主仓位/挂单留在账户里。平仓、
// 撤单回报经 OnOrderUpdate 闭包自动回写 paper 内存镜像、快照与 PG 台账/账本，
// 不另走一套记账。只处理 paper 账户；live 凭证订单不在此联动平仓（删除前应先
// 在实盘侧手动处置）。strategyID 为空或未查到配置时直接跳过。
func (ctx *Context) CloseAndCancelStrategyPositions(strategyID, symbol string) {
	if strategyID == "" {
		return
	}
	prefix := "sig:" + strategyID + ":"

	// 1) 撤销活动挂单：按 client_oid 前缀精确归属（sig:<策略id>:...），只撤 paper。
	repo := store.NewOrderRepo()
	if active, err := repo.ListActiveByClientOIDPrefix(prefix); err == nil {
		for _, o := range active {
			if o.Exchange != "paper" {
				continue
			}
			if _, err := order.GetOrderManager().CancelOrder(o.ID, o.Symbol); err != nil {
				if ctx.Logger != nil {
					ctx.Logger.Warn("Strategy close: cancel paper order failed",
						"strategy", strategyID, "order", o.ID, "symbol", o.Symbol, "error", err.Error())
				}
			} else if ctx.Logger != nil {
				ctx.Logger.Info("Strategy close: cancelled paper pending order",
					"strategy", strategyID, "order", o.ID, "symbol", o.Symbol)
			}
		}
	}

	// 2) 平掉 paper 净持仓：复用 closePositionFromSignal（镜像仓优先，成交账本净额
	//    兜底），全平（signal.Qty=0）。配置仍在内存中时 execution_mode 判定为
	//    paper，平仓单不会发往真实交易所。
	if strings.TrimSpace(symbol) == "" {
		return
	}
	ctx.closePositionFromSignal(model.Signal{
		Strategy:  strategyID,
		Symbol:    strings.ToUpper(strings.TrimSpace(symbol)),
		Direction: "CLOSE",
	})
}
