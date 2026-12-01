package risk

import "strings"

// IsStrategyOrder 判断订单是否由策略信号发起（Source 形如 "signal:cra_contract"）。
//
// 组合级闸门（单笔仓位占比、组合净敞口、回撤）只管人工单和其他来源：
// 策略自身已有首单/补仓/止损/移动止盈的完整仓位规则，再用组合闸门去截断它，
// 只会让策略停在它本来要走的那一档之前——这正是 2026-12-01 现场被反复
// 追问的问题。真正需要守住的是「策略自己算错」这类异常，交给逐单的价格/
// 数量校验和交易所侧兜底止损。
func IsStrategyOrder(ctx *Context) bool {
	if ctx == nil {
		return false
	}
	return strings.HasPrefix(ctx.OrderSource, "signal:")
}
