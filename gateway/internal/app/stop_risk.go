package app

import (
	"encoding/json"
	"math"

	"github.com/xiaotian-quant/gateway/internal/model"
)

// defaultStopLossRatio 是持仓未登记止损距离时的兜底假设，与交易所侧
// 兜底止损（PROTECTIVE_STOP_PCT 默认 0.6%）保持同一量级。
const defaultStopLossRatio = 0.006

// resolveStopLossRatio 解析一笔成交对应的止损距离（占成交价百分比）：
//  1. 订单自带 SLPrice（策略把止损价一起下单时最准）；
//  2. 该标的在跑策略配置里的 stop_loss_ratio（CRA 内部管止损，通常走这条）；
//  3. 兜底 0.6%。
func (ctx *Context) resolveStopLossRatio(ord *model.OrderData, price float64) float64 {
	if price <= 0 {
		return 0
	}
	if ord != nil && ord.SLPrice > 0 {
		if r := math.Abs(price-ord.SLPrice) / price; r > 0 && r < 1 {
			return r
		}
	}
	if ctx != nil && ctx.StrategyEngine != nil && ord != nil {
		for _, name := range ctx.StrategyEngine.List() {
			s := ctx.StrategyEngine.Get(name)
			if s == nil || !s.IsRunning() || s.Symbol() != ord.Symbol {
				continue
			}
			params := s.Params()
			if params == nil {
				continue
			}
			if v, ok := params["stop_loss_ratio"]; ok {
				if r, ok2 := toRatio(v); ok2 && r > 0 && r < 1 {
					return r
				}
			}
		}
	}
	return defaultStopLossRatio
}

func toRatio(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	}
	return 0, false
}
