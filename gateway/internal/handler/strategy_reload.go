package handler

import (
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/store"
	"github.com/xiaotian-quant/gateway/internal/strategy"
)

// 保存即生效（2026-12-01）
//
// 背景：策略参数只在 Start（或网关重启后的 resume）时快照到内存。页面「保存
// 策略」原来只写库，运行中的实例继续按旧参数下单——实证：改杠杆 98→100 后
// 实际仍按旧值计算首单名义，直接触发本地 MIN_NOTIONAL 拦截。
//
// 语义：
//   - 空仓：保存后立刻按新参数重建实例（Stop + Unregister + Start）。
//   - 持仓：不打断正在被保护的仓位，登记为待重载，平仓后 10s 内自动生效。
var pendingReload sync.Map // strategyID -> symbol

var pendingReloadOnce sync.Once

// ReloadStrategyAfterUpdate 在配置写库成功后调用。
func ReloadStrategyAfterUpdate(id string) {
	eng := strategy.GetEngine(nil)
	if eng == nil || eng.Get(id) == nil {
		return // 没在运行：下次 Start 自然读到新参数
	}
	// 重新从 PG 加载，保证拿到刚保存的那份配置（内存态还是旧的）。
	store.LoadStrategyConfigs()
	item := store.GetStrategyConfig(id)
	if item == nil {
		return
	}
	sym, _ := item["symbol"].(string)
	if math.Abs(openNetQty(id, sym)) > 1e-9 {
		pendingReload.Store(id, sym)
		log.Printf("[strategy] %s 参数已保存，但 %s 仍有持仓，暂不重载；平仓后自动生效", id, sym)
		return
	}
	applyStrategyReload(id, item)
}

// applyStrategyReload 按最新配置重建策略实例。
func applyStrategyReload(id string, item map[string]any) {
	if err := startStrategyInEngine(id, item); err != nil {
		log.Printf("[strategy] %s 参数热重载失败: %v", id, err)
		return
	}
	item["status"] = "running"
	item["updated_at"] = float64(time.Now().UnixMilli())
	store.SetStrategyConfig(id, item)
	log.Printf("[strategy] %s 参数已热重载（保存即生效）", id)
}

// startPendingReloadLoop 每 10s 检查一次待重载策略是否已平仓。
func startPendingReloadLoop() {
	pendingReloadOnce.Do(func() {
		go func() {
			tk := time.NewTicker(10 * time.Second)
			defer tk.Stop()
			for range tk.C {
				pendingReload.Range(func(k, v any) bool {
					id, _ := k.(string)
					sym, _ := v.(string)
					if id == "" || math.Abs(openNetQty(id, sym)) > 1e-9 {
						return true
					}
					pendingReload.Delete(id)
					store.LoadStrategyConfigs()
					if item := store.GetStrategyConfig(id); item != nil {
						log.Printf("[strategy] %s 已平仓，应用保存时挂起的参数", id)
						applyStrategyReload(id, item)
					}
					return true
				})
			}
		}()
	})
}

// openNetQty 按成交账本净额判断是否持仓（与启动时仓位恢复同一口径）。
func openNetQty(strategyID, symbol string) float64 {
	if symbol == "" {
		return 0
	}
	fills, err := store.FilledOrdersByStrategy(strategyID, symbol)
	if err != nil {
		return 0 // 查询失败按空仓处理：宁可立刻生效，也不把新参数永久挂起
	}
	net := 0.0
	for _, f := range fills {
		if strings.EqualFold(f.Side, "BUY") {
			net += f.Filled
		} else {
			net -= f.Filled
		}
	}
	return net
}
