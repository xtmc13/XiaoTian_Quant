package risk

import (
	"fmt"
	"time"
)

// 移植自 swing-sentinel-high-volatility 的日亏 UTC 锁存：
// 按 UTC 自然日累计已实现盈亏，触达 MaxDailyLossPct 后锁存到下一个 UTC 日，
// 期间所有新开仓被拒（平仓/减仓在上层 RiskCheck 已豁免，不受影响）。
// 用 UTC 而不是本地时区：交易所资金费与结算都按 UTC 切日，本地日界会让同一段
// 行情在 00:00 UTC 附近被拆进两天，日亏上限算不准。

func utcDayKey() string {
	return time.Now().UTC().Format("2006-01-02")
}

// RecordRealizedPnL 记录一笔已实现盈亏（计价货币，亏损为负）。
// equity<=0 时只累计不判定；MaxDailyLossPct<=0 时只累计不锁存。
func (m *Manager) RecordRealizedPnL(pnl, equity float64) {
	if m == nil || pnl == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollUTCDayLocked()
	m.utcDayPnL += pnl
	limit := m.cfg.MaxDailyLossPct
	if equity > 0 && limit > 0 && m.utcDayPnL <= -equity*limit/100 {
		m.utcDayLocked = true
	}
}

// DailyLossState 返回当前 UTC 日、累计盈亏、上限百分比与锁存状态，供巡检接口使用。
func (m *Manager) DailyLossState() (string, float64, float64, bool) {
	if m == nil {
		return "", 0, 0, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollUTCDayLocked()
	return m.utcDay, m.utcDayPnL, m.cfg.MaxDailyLossPct, m.utcDayLocked
}

// rollUTCDayLocked 切换 UTC 自然日时重置累计与锁存；调用方必须持锁。
func (m *Manager) rollUTCDayLocked() {
	day := utcDayKey()
	if m.utcDay != day {
		m.utcDay = day
		m.utcDayPnL = 0
		m.utcDayLocked = false
	}
}

// checkDailyLossLock 在 Check 主流程里拦截被锁存后的新开仓。
func (m *Manager) checkDailyLossLock() error {
	m.mu.Lock()
	m.rollUTCDayLocked()
	locked, day, pnl, limit := m.utcDayLocked, m.utcDay, m.utcDayPnL, m.cfg.MaxDailyLossPct
	m.mu.Unlock()
	if !locked {
		return nil
	}
	return fmt.Errorf("daily loss lock active (UTC %s pnl %.4f, limit %.2f%%)", day, pnl, limit)
}

// StartDailyLossFeeder 用周期性采样已实现盈亏的方式喂锁存器：
// pnlFn 返回账户累计已实现盈亏，equityFn 返回账户权益。
// 采样差值即该区间新增盈亏；负数跳变超过权益一半视为重启归零，忽略。
func (m *Manager) StartDailyLossFeeder(pnlFn, equityFn func() float64, interval time.Duration) {
	if m == nil || pnlFn == nil || equityFn == nil {
		return
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		last := pnlFn()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			cur := pnlFn()
			equity := equityFn()
			delta := cur - last
			last = cur
			if delta == 0 {
				continue
			}
			if delta < 0 && equity > 0 && -delta > equity*0.5 {
				// 账户累计值被重置（进程重启/对账重算），不当作当日亏损。
				continue
			}
			m.RecordRealizedPnL(delta, equity)
		}
	}()
}
