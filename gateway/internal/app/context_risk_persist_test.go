package app

import (
	"path/filepath"
	"testing"

	"github.com/xiaotian-quant/gateway/internal/config"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// 回归：PUT /risk/config 持久化到 store 层 risk 段后，重启启动时
// applyPersistedRisk 必须把这些值覆盖回填到启动配置，运行时风控调整不能
// 因重启回退到模板默认值（2026-11-30 实盘 50% 上限重启后才暴露的链路缺口）。
func TestApplyPersistedRiskOverridesDefaults(t *testing.T) {
	tmp := t.TempDir()
	oldPath := store.ConfigFilePath()
	store.SetConfigPath(filepath.Join(tmp, "config.yaml"))
	t.Cleanup(func() { store.SetConfigPath(oldPath) })

	if err := store.SaveRiskSection(map[string]any{
		"max_concurrent_orders":     3,
		"position_limit_pct":       100,
		"profit_protection_enabled": true,
		"online_order_limit":        4,
		"indicator_fail_open":       false,
	}); err != nil {
		t.Fatalf("SaveRiskSection: %v", err)
	}

	cfg := config.Default()
	applyPersistedRisk(cfg)

	if cfg.Risk.MaxConcurrentOrders != 3 {
		t.Errorf("MaxConcurrentOrders = %d, want 3", cfg.Risk.MaxConcurrentOrders)
	}
	if cfg.Risk.PositionLimit != 100 {
		t.Errorf("PositionLimit = %v, want 100", cfg.Risk.PositionLimit)
	}
	if !cfg.Risk.ProfitProtectionEnabled {
		t.Error("ProfitProtectionEnabled = false, want true")
	}
	if cfg.Risk.OnlineOrderLimit != 4 {
		t.Errorf("OnlineOrderLimit = %d, want 4", cfg.Risk.OnlineOrderLimit)
	}
	if cfg.Risk.IndicatorFailOpen == nil || *cfg.Risk.IndicatorFailOpen {
		t.Errorf("IndicatorFailOpen = %v, want ptr-to-false", cfg.Risk.IndicatorFailOpen)
	}
}
