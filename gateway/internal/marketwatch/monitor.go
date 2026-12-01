// Package marketwatch 做行情新鲜度巡检与断线降级。
//
// 背景（2026-12-01）：策略的逐笔止盈/止损完全依赖 tick。行情一断，OnTick 不再
// 被调用，仓位就处于"没有任何止损在跑"的状态，而监控面板一切正常——这是最
// 危险的一类静默故障。本包把这件事显式化：
//
//	1. 每个 symbol 记录「最后一次真实 WS tick 的时间」（last_tick_ts）。
//	2. 一秒一扫，按年龄分三档：fresh < 3s ≤ stale < 30s ≤ dead。
//	3. 掉档立即告警（只在状态跃迁时发，避免刷屏），恢复也告警。
//	4. stale/dead 期间启用地量兜底：REST 轮询取价，合成 tick 回灌行情管道，
//	   让策略的止盈止损在 WS 挂掉时**仍然按真实价格工作**（只是精度降到 1s）。
//
// 关键设计：状态判定只看「真实 WS tick」，REST 兜底的合成 tick 不计入新鲜度，
// 否则兜底一启动就把自己伪装成健康，故障永远暴露不出来。
package marketwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/model"
)

// Status 是单个 symbol 的行情健康状态。
type Status string

const (
	StatusUnknown Status = "unknown" // 还没收到过 tick（启动初期）
	StatusFresh   Status = "fresh"
	StatusStale   Status = "stale" // 断流但未到判死阈值：降级为 REST 补价
	StatusDead    Status = "dead"  // 长时间无行情：告警升级
)

// SymbolState 是巡检对外快照（status 接口 / 前端用）。
type SymbolState struct {
	Symbol         string `json:"symbol"`
	Status         Status `json:"status"`
	LastTickAt     int64  `json:"last_tick_at_ms"`
	AgeMs          int64  `json:"age_ms"`
	Price          float64 `json:"price"`
	Source         string `json:"source"`
	Ticks          uint64 `json:"ticks"`
	FallbackActive bool   `json:"fallback_active"`
	FallbackTicks  uint64 `json:"fallback_ticks"`
	LastError      string `json:"last_error,omitempty"`
}

type symbolStat struct {
	lastTickAt    time.Time // 真实 WS tick
	lastFallback  time.Time
	price         float64
	source        string
	ticks         uint64
	fallbackTicks uint64
	status        Status
	quiet         bool // 展示类 symbol（无策略持仓）：阈值放宽、不刷 WARN
	lastAlertAt   time.Time
	lastError     string
}

// Monitor 是行情新鲜度巡检器。并发安全。
type Monitor struct {
	mu      sync.RWMutex
	symbols map[string]*symbolStat
	order   []string

	freshAfter time.Duration
	deadAfter  time.Duration
	// 展示类 symbol 的宽松阈值：这些 symbol 没有策略持仓，行情稀疏是正常的，
	// 用 3s 判活会与真实故障混在一起刷告警（BNBUSDT/DOGEUSDT 现货流即如此）。
	quietFreshAfter time.Duration
	quietDeadAfter  time.Duration
	// altFresh 是第二路行情心跳（Rust feed 的 last_tick_ts），两路取更新者。
	altFresh func(symbol string) (time.Time, bool)

	publish     func(model.Tick)                       // 合成 tick 回灌
	fallback    func(ctx context.Context, symbol string) (float64, error) // REST 取价
	alert       func(level, title, body string)
	alertRepeat time.Duration
	// startedAt 用于启动宽限期：订阅表刚建立、WS 正在拨号时必然有几秒静默，
	// 这段窗口只跟踪状态不告警，避免每次重启都刷一条假故障。
	startedAt time.Time
}

// New 构造巡检器。阈值语义：
//
//	age <  fresh  → fresh（行情正常）
//	age >= fresh  → stale（断流：告警 + 启用地量 REST 补价）
//	age >= dead   → dead （告警升级，人工介入）
//
// 推荐 fresh=3s、dead=30s：币安 trade/markPrice 至少 1s 一次，3s 静默即异常。
func New(fresh, dead time.Duration) *Monitor {
	if fresh <= 0 {
		fresh = 3 * time.Second
	}
	if dead <= fresh {
		dead = 30 * time.Second
	}
	return &Monitor{
		symbols:     make(map[string]*symbolStat),
		freshAfter:      fresh,
		deadAfter:       dead,
		quietFreshAfter: 15 * time.Second,
		quietDeadAfter:  90 * time.Second,
		alertRepeat:     10 * time.Minute,
	}
}

// Watch 登记需要巡检的 symbol（幂等）。
func (m *Monitor) Watch(symbols ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, raw := range symbols {
		s := normalize(raw)
		if s == "" {
			continue
		}
		if _, ok := m.symbols[s]; ok {
			continue
		}
		m.symbols[s] = &symbolStat{status: StatusUnknown}
		m.order = append(m.order, s)
	}
}

// WatchQuiet 把 symbol 登记为展示类（无策略持仓）：用宽松阈值，且只在判死时告警。
func (m *Monitor) WatchQuiet(symbols ...string) {
	m.Watch(symbols...)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, raw := range symbols {
		if st, ok := m.symbols[normalize(raw)]; ok {
			st.quiet = true
		}
	}
}

// SetAltFreshness 注册第二路心跳（Rust feed 的 last_tick_ts）。两路取更新者判定，
// 避免单路 WS 抖动误判断流；回调必须是无阻塞的本地缓存读取。
func (m *Monitor) SetAltFreshness(fn func(symbol string) (time.Time, bool)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.altFresh = fn
}

// MarkTick 由行情适配器在收到**真实** WS tick 时调用。
func (m *Monitor) MarkTick(symbol string, price float64) {
	if price <= 0 {
		return
	}
	s := normalize(symbol)
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.symbols[s]
	if !ok {
		st = &symbolStat{status: StatusUnknown}
		m.symbols[s] = st
		m.order = append(m.order, s)
	}
	st.lastTickAt = time.Now()
	st.price = price
	st.source = "ws"
	st.ticks++
}

// SetPublish 注入「合成 tick 回灌」函数（通常是 WS 适配器的 InjectTick）。
func (m *Monitor) SetPublish(fn func(model.Tick)) { m.mu.Lock(); m.publish = fn; m.mu.Unlock() }

// SetFallback 注入 REST 取价函数；nil 表示不启用兜底。
func (m *Monitor) SetFallback(fn func(ctx context.Context, symbol string) (float64, error)) {
	m.mu.Lock()
	m.fallback = fn
	m.mu.Unlock()
}

// SetAlert 注入告警函数（接 Notifier）。
func (m *Monitor) SetAlert(fn func(level, title, body string)) {
	m.mu.Lock()
	m.alert = fn
	m.mu.Unlock()
}

// Run 启动巡检循环，直到 ctx 结束。
func (m *Monitor) Run(ctx context.Context) {
	m.mu.Lock()
	m.startedAt = time.Now()
	m.mu.Unlock()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.check(ctx, now)
		}
	}
}

func (m *Monitor) check(ctx context.Context, now time.Time) {
	// 先在锁内算状态与跃迁，锁外做 I/O（REST 取价 / 告警），避免阻塞 MarkTick。
	type action struct {
		symbol   string
		status   Status
		age      time.Duration
		fallback bool
		alert    bool
		level    string
		title    string
		body     string
	}
	var actions []action

	m.mu.Lock()
	altFn := m.altFresh
	for _, sym := range m.order {
		st := m.symbols[sym]
		// 双路心跳：Go WS 与 Rust feed 取更新的那条，单路抖动不算断流。
		src := st.lastTickAt
		if altFn != nil {
			if ts, ok := altFn(sym); ok && ts.After(src) {
				src = ts
				st.source = "rust"
			}
		}
		var age time.Duration
		if src.IsZero() {
			age = time.Duration(1<<62 - 1) // 从未收到过
		} else {
			age = now.Sub(src)
		}
		freshThr, deadThr := m.freshAfter, m.deadAfter
		if st.quiet {
			freshThr, deadThr = m.quietFreshAfter, m.quietDeadAfter
		}
		next := StatusFresh
		switch {
		case src.IsZero():
			next = StatusStale
		case age >= deadThr:
			next = StatusDead
		case age >= freshThr:
			next = StatusStale
		default:
			next = StatusFresh
		}
		prev := st.status
		changed := next != prev
		st.status = next

		grace := !m.startedAt.IsZero() && now.Sub(m.startedAt) < 20*time.Second
		needAlert := changed && !grace
		if !needAlert && !grace && next != StatusFresh && now.Sub(st.lastAlertAt) >= m.alertRepeat {
			needAlert = true
		}
		if needAlert && st.quiet && next == StatusStale {
			needAlert = false // 展示类 symbol 稀疏是常态，别拿它当故障喊
		}
		act := action{
			symbol:   sym,
			status:   next,
			age:      age,
			fallback: next != StatusFresh,
			alert:    needAlert,
		}
		if needAlert {
			st.lastAlertAt = now
			switch {
			case next == StatusFresh && (prev == StatusStale || prev == StatusDead):
				act.level, act.title = "INFO", "行情恢复"
				act.body = fmt.Sprintf("%s 行情已恢复（最后 tick %s 前）", sym, humanAge(age))
			case next == StatusDead:
				act.level, act.title = "ERROR", "行情中断·已判死"
				act.body = fmt.Sprintf("%s 已 %s 无行情（阈值 %s，数据源 %s），逐笔止盈止损失去输入，已切换 REST 补价（1s/次）。请检查币安 WS 连通性。", sym, humanAge(age), deadThr, sourceLabel(st.source))
			case next == StatusStale && changed:
				act.level, act.title = "WARN", "行情断流"
				act.body = fmt.Sprintf("%s 已 %s 无 tick（阈值 %s，数据源 %s），已降级为 REST 补价。", sym, humanAge(age), freshThr, sourceLabel(st.source))
			}
		}
		actions = append(actions, act)
	}
	fallbackFn := m.fallback
	publishFn := m.publish
	alertFn := m.alert
	m.mu.Unlock()

	for _, act := range actions {
		if act.alert && alertFn != nil && act.title != "" {
			alertFn(act.level, act.title, act.body)
			log.Printf("[marketwatch] %s %s: %s", act.level, act.title, act.body)
		}
		if !act.fallback || fallbackFn == nil || publishFn == nil {
			continue
		}
		// REST 补价：每个断流 symbol 每秒一次，失败留痕但不重试风暴。
		fctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		price, err := fallbackFn(fctx, act.symbol)
		cancel()
		m.mu.Lock()
		st := m.symbols[act.symbol]
		if err != nil {
			st.lastError = err.Error()
		} else if price > 0 {
			st.lastError = ""
			st.lastFallback = time.Now()
			st.price = price
			st.source = "rest_fallback"
			st.fallbackTicks++
		}
		m.mu.Unlock()
		if err == nil && price > 0 {
			publishFn(model.Tick{
				Symbol:    act.symbol,
				Last:      price,
				Bid:       price * 0.9999,
				Ask:       price * 1.0001,
				Timestamp: time.Now().UnixMilli(),
			})
		} else if err != nil {
			log.Printf("[marketwatch] %s fallback price failed: %v", act.symbol, err)
		}
	}
}

// Snapshot 返回当前巡检快照。
func (m *Monitor) Snapshot() []SymbolState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := time.Now()
	out := make([]SymbolState, 0, len(m.order))
	for _, sym := range m.order {
		st := m.symbols[sym]
		var ageMs int64 = -1
		if !st.lastTickAt.IsZero() {
			ageMs = now.Sub(st.lastTickAt).Milliseconds()
		}
		lastAt := int64(0)
		if !st.lastTickAt.IsZero() {
			lastAt = st.lastTickAt.UnixMilli()
		}
		out = append(out, SymbolState{
			Symbol:         sym,
			Status:         st.status,
			LastTickAt:     lastAt,
			AgeMs:          ageMs,
			Price:          st.price,
			Source:         st.source,
			Ticks:          st.ticks,
			FallbackActive: st.status != StatusFresh,
			FallbackTicks:  st.fallbackTicks,
			LastError:      st.lastError,
		})
	}
	return out
}

// sourceLabel 把内部数据源标识转成告警可读文案。
func sourceLabel(src string) string {
	if src == "" {
		return "go-ws"
	}
	return src
}

// Fresh 报告某 symbol 当前是否 fresh（策略侧可用于判断是否需要额外保守处理）。
func (m *Monitor) Fresh(symbol string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st, ok := m.symbols[normalize(symbol)]
	return ok && st.status == StatusFresh
}

// Overall 汇总健康度：healthy / degraded / down。
func (m *Monitor) Overall() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.order) == 0 {
		return "healthy"
	}
	worst := 0 // 0 fresh, 1 stale, 2 dead
	for _, sym := range m.order {
		switch m.symbols[sym].status {
		case StatusDead:
			worst = 2
		case StatusStale:
			if worst < 1 {
				worst = 1
			}
		}
	}
	switch worst {
	case 2:
		return "unhealthy"
	case 1:
		return "degraded"
	default:
		return "healthy"
	}
}

func normalize(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

func humanAge(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}

// DefaultBinancePriceFetcher 用币安公开 REST 取最新价：优先 U 本位合约
// （策略跑在 swap 上，标记价才是平仓基准），失败回退现货。
func DefaultBinancePriceFetcher(client *http.Client) func(ctx context.Context, symbol string) (float64, error) {
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	return func(ctx context.Context, symbol string) (float64, error) {
		sym := normalize(symbol)
		for _, base := range []string{"https://fapi.binance.com/fapi/v1/ticker/price", "https://api.binance.com/api/v3/ticker/price"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?symbol="+sym, nil)
			if err != nil {
				return 0, err
			}
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			var body struct {
				Price string `json:"price"`
			}
			decErr := decodeJSON(resp, &body)
			resp.Body.Close()
			if decErr != nil {
				continue
			}
			var p float64
			if _, err := fmt.Sscanf(body.Price, "%f", &p); err == nil && p > 0 {
				return p, nil
			}
		}
		return 0, fmt.Errorf("no price for %s", sym)
	}
}

func decodeJSON(resp *http.Response, v any) error {
	return json.NewDecoder(resp.Body).Decode(v)
}
