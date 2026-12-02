package dipbot

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/adapter"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// ── 供 HTTP 层使用的只读/操作入口 ─────────────────────────────

func OpenPositions(userID int64) []Position { return openPositions(userID) }

func PendingEntries(userID int64) []Entry { return pendingEntries(userID) }

func RecentEvents(userID int64, limit int) []Event {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out := []Event{}
	db := store.GetDB()
	if db == nil {
		return out
	}
	rows, err := db.Query(`SELECT ts, level, symbol, message FROM xt_dip_bot_events
		WHERE user_id=$1 ORDER BY ts DESC LIMIT $2`, userID, limit)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e Event
		if rows.Scan(&e.TS, &e.Level, &e.Symbol, &e.Message) == nil {
			out = append(out, e)
		}
	}
	return out
}

type Stats struct {
	OpenCount     int     `json:"open_count"`
	Invested      float64 `json:"invested"`
	MarketValue   float64 `json:"market_value"`
	Unrealized    float64 `json:"unrealized"`
	RealizedTotal float64 `json:"realized_total"`
	Realized30d   float64 `json:"realized_30d"`
	ClosedCount   int     `json:"closed_count"`
	WinRate       float64 `json:"win_rate"`
	TodayEntries  int     `json:"today_entries"`
}

func ComputeStats(userID int64) Stats {
	st := Stats{}
	db := store.GetDB()
	if db == nil {
		return st
	}
	for _, p := range openPositions(userID) {
		px := lastPrice(p.Symbol)
		st.OpenCount++
		st.Invested += p.Cost
		st.MarketValue += px * p.Qty
		st.RealizedTotal += p.Realized
	}
	st.Unrealized = st.MarketValue - (st.Invested - 0) // 未扣已实现部分，仅展示参考
	_ = db.QueryRow(`SELECT COALESCE(SUM(realized),0) FROM xt_dip_bot_positions WHERE user_id=$1`, userID).Scan(&st.RealizedTotal)
	_ = db.QueryRow(`SELECT COALESCE(SUM(realized),0) FROM xt_dip_bot_positions WHERE user_id=$1 AND closed_at > NOW() - INTERVAL '30 days'`, userID).Scan(&st.Realized30d)
	var wins int
	_ = db.QueryRow(`SELECT COUNT(*) FROM xt_dip_bot_positions WHERE user_id=$1 AND status='closed'`, userID).Scan(&st.ClosedCount)
	_ = db.QueryRow(`SELECT COUNT(*) FROM xt_dip_bot_positions WHERE user_id=$1 AND status='closed' AND realized > 0`, userID).Scan(&wins)
	if st.ClosedCount > 0 {
		st.WinRate = float64(wins) / float64(st.ClosedCount) * 100
	}
	st.TodayEntries = entryCountToday(userID)
	return st
}

// CloseNow 手动市价清仓某个持仓（模拟盘按现价模拟成交）。
func CloseNow(userID int64, symbol string) error {
	cfg, err := LoadConfig(userID)
	if err != nil {
		return err
	}
	p := findOpenPosition(userID, symbol)
	if p == nil {
		return fmt.Errorf("no open position for %s", symbol)
	}
	px := lastPrice(symbol)
	if px <= 0 {
		return fmt.Errorf("price unavailable for %s", symbol)
	}
	var ad *adapter.BinanceAdapter
	if !cfg.DryRun {
		a, err := liveAdapter()
		if err != nil {
			return err
		}
		ad = a
	}
	if !doSell(userID, cfg, ad, *p, px, p.Qty, "manual") {
		return fmt.Errorf("sell failed")
	}
	closePosition(store.GetDB(), userID, *p, px, p.Qty)
	addEvent(userID, "trade", symbol, fmt.Sprintf("手动清仓 @%.6g", px))
	return nil
}

// 手动触发一轮扫描（含对账/持仓管理）。
func ScanNow(userID int64) error { return ForceScan(userID) }

// 供页面展示的「当前信号表」。
type SignalRow struct {
	Symbol   string   `json:"symbol"`
	Price    float64  `json:"price"`
	RSI      float64  `json:"rsi"`
	DD       float64  `json:"dd"`
	VolMult  float64  `json:"vol_mult"`
	Adx      float64  `json:"adx"`
	Uptrend  bool     `json:"uptrend"`
	Score    int      `json:"score"`
	Reasons  []string `json:"reasons"`
	Eligible bool     `json:"eligible"`
	Verdict  string   `json:"verdict"`
	Skip     string   `json:"skip"`
}

// 扫描表缓存：前端 15s 轮询，行情缓存 30s，没缓存的话隔一次就要打 8 次 K 线请求。
var (
	scanMu   sync.Mutex
	scanKey  string
	scanAt   time.Time
	scanRows []SignalRow
)

func ScanTable(userID int64) []SignalRow {
	cfg, _ := LoadConfig(userID)
	syms, src := EffectiveSymbols(cfg)
	key := fmt.Sprintf("%d|%s|%s|%v", userID, src, strings.Join(syms, ","), cfg.TrendEntries)
	scanMu.Lock()
	if scanRows != nil && key == scanKey && time.Since(scanAt) < 20*time.Second {
		out := scanRows
		scanMu.Unlock()
		return out
	}
	scanMu.Unlock()
	rows := scanOnceWith(userID, cfg, syms)
	if rows == nil {
		return []SignalRow{}
	}
	verdict := map[string]string{}
	for _, p := range PerceiveAll(userID) {
		verdict[p.Symbol] = p.Verdict
	}
	out := make([]SignalRow, 0, len(rows))
	for _, s := range rows {
		v := verdict[s.Symbol]
		eligible, skip := s.Eligible, s.Skip
		if v == "禁止" {
			eligible, skip = false, "盘面禁止"
		}
		reasons := s.Reasons
		if reasons == nil {
			reasons = []string{}
		}
		out = append(out, SignalRow{
			Symbol: s.Symbol, Price: s.Price, RSI: s.RSI, DD: s.DD,
			VolMult: s.VolMult, Adx: s.Adx, Uptrend: s.Uptrend, Score: s.Score, Reasons: reasons,
			Verdict: v, Eligible: eligible, Skip: skip,
		})
	}
	scanMu.Lock()
	scanKey, scanAt, scanRows = key, time.Now(), out
	scanMu.Unlock()
	return out
}

// PriceOf 返回最新价（页面展示用）。
func PriceOf(symbol string) float64 { return lastPrice(symbol) }
