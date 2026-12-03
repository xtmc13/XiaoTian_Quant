package app

import (
	"log"
	"strings"

	"github.com/xiaotian-quant/gateway/internal/adapter"
)

// leverageCaps 是杠杆降档序列：币安对每个 symbol 按名义价值分档给上限，
// 小账户常见 75x/50x/20x。策略允许填到 100，但交易所不接受时整张开仓单会
// 连带失败——杠杆不是订单本身，降档能保住下单，所以这里逐档下探。
var leverageCaps = []int{125, 100, 90, 75, 60, 50, 40, 30, 25, 20, 15, 10, 5, 3, 2, 1}

// leverageLadder 返回从目标值开始的降档序列（严格递减，不含重复）。
func leverageLadder(target int) []int {
	if target < 1 {
		target = 1
	}
	out := []int{target}
	for _, c := range leverageCaps {
		if c < target {
			out = append(out, c)
		}
	}
	return out
}

// isLeverageRejected 判断错误是否是"交易所不接受这个杠杆值"（可降档重试），
// 而不是网络/权限类错误（重试无意义）。
func isLeverageRejected(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "-4028") ||
		strings.Contains(s, "leverage is not valid") ||
		strings.Contains(s, "invalid leverage")
}

// isMarginModeNoop 判断"保证金模式已经是目标值"（币安 -4046：
// No need to change margin type），这属于幂等成功，不能当失败把单拦掉。
func isMarginModeNoop(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "-4046") ||
		strings.Contains(s, "no need to change margin type")
}

// applyLeverageWithFallback 设置杠杆，目标值被拒时逐档下调，返回最终生效值。
// 失败全部档位才返回 error（此时才应该拦单）。
func applyLeverageWithFallback(b *adapter.BinanceAdapter, symbol string, target int) (int, error) {
	var lastErr error
	for _, lev := range leverageLadder(target) {
		err := b.SetLeverage(symbol, lev)
		if err == nil {
			if lev != target {
				log.Printf("[order] WARN %s 杠杆 %dx 不被交易所接受（分档上限），已降档为 %dx 下单", symbol, target, lev)
			}
			return lev, nil
		}
		lastErr = err
		if !isLeverageRejected(err) {
			return 0, err
		}
	}
	return 0, lastErr
}
