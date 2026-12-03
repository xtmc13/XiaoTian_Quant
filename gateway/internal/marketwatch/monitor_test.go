package marketwatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/xiaotian-quant/gateway/internal/model"
)

func newTestMonitor() (*Monitor, *[]string, *[]model.Tick) {
	m := New(3*time.Second, 30*time.Second)
	m.Watch("solusdt")
	alerts := &[]string{}
	pubs := &[]model.Tick{}
	m.SetAlert(func(level, title, body string) {
		*alerts = append(*alerts, level+"|"+title)
	})
	m.SetPublish(func(t model.Tick) { *pubs = append(*pubs, t) })
	m.SetFallback(func(ctx context.Context, symbol string) (float64, error) {
		return 70.5, nil
	})
	return m, alerts, pubs
}

func TestStaleTransitionAlertsAndFallsBack(t *testing.T) {
	m, alerts, pubs := newTestMonitor()
	now := time.Now()
	m.MarkTick("SOLUSDT", 71.0)

	m.check(context.Background(), now)
	if got := m.Overall(); got != "healthy" {
		t.Fatalf("overall = %s, want healthy", got)
	}

	// 5s 无 tick → stale：告警 + REST 补价回灌
	m.check(context.Background(), now.Add(5*time.Second))
	if len(*alerts) == 0 || !strings.HasPrefix((*alerts)[0], "WARN|行情断流") {
		t.Fatalf("alerts = %v, want WARN 行情断流", *alerts)
	}
	if len(*pubs) != 1 || (*pubs)[0].Last != 70.5 {
		t.Fatalf("fallback publish = %+v, want one tick @70.5", *pubs)
	}

	// 补价不得刷新新鲜度：状态仍是 stale，且不会误报恢复
	m.check(context.Background(), now.Add(6*time.Second))
	if got := m.Overall(); got != "degraded" {
		t.Fatalf("overall = %s, want degraded (fallback must not look healthy)", got)
	}
}

func TestDeadEscalationThenRecovery(t *testing.T) {
	m, alerts, _ := newTestMonitor()
	now := time.Now()
	m.MarkTick("SOLUSDT", 71.0)

	m.check(context.Background(), now.Add(31*time.Second))
	if got := m.Overall(); got != "unhealthy" {
		t.Fatalf("overall = %s, want unhealthy", got)
	}
	found := false
	for _, a := range *alerts {
		if strings.HasPrefix(a, "ERROR|") {
			found = true
		}
	}
	if !found {
		t.Fatalf("alerts = %v, want ERROR escalation", *alerts)
	}

	// 行情恢复 → 状态回到 fresh 且发恢复通知
	before := len(*alerts)
	m.MarkTick("SOLUSDT", 71.2)
	m.check(context.Background(), time.Now())
	if got := m.Overall(); got != "healthy" {
		t.Fatalf("overall after recovery = %s, want healthy", got)
	}
	if len(*alerts) <= before || !strings.HasPrefix((*alerts)[len(*alerts)-1], "INFO|行情恢复") {
		t.Fatalf("alerts = %v, want INFO 行情恢复", *alerts)
	}
}

func TestNeverTickedSymbolIsStale(t *testing.T) {
	m := New(3*time.Second, 30*time.Second)
	m.Watch("BTCUSDT")
	m.check(context.Background(), time.Now())
	if got := m.Overall(); got != "degraded" {
		t.Fatalf("overall = %s, want degraded for never-ticked symbol", got)
	}
}
