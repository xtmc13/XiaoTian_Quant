package dipbot

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/store"
)

// ── 表结构 ───────────────────────────────────────────────

func ensureTables() error {
	db := store.GetDB()
	if db == nil {
		return fmt.Errorf("db not ready")
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS xt_dip_bot_configs (
			user_id BIGINT PRIMARY KEY,
			config JSONB NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE TABLE IF NOT EXISTS xt_dip_bot_entries (
			id TEXT PRIMARY KEY,
			user_id BIGINT NOT NULL,
			symbol TEXT NOT NULL,
			price DOUBLE PRECISION NOT NULL,
			qty DOUBLE PRECISION NOT NULL,
			status TEXT NOT NULL,
			exchange_order_id TEXT NOT NULL DEFAULT '',
			dry_run BOOLEAN NOT NULL DEFAULT TRUE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			expires_at TIMESTAMPTZ NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_dip_entries_status ON xt_dip_bot_entries(user_id, status)`,
		`CREATE TABLE IF NOT EXISTS xt_dip_bot_positions (
			id TEXT PRIMARY KEY,
			user_id BIGINT NOT NULL,
			symbol TEXT NOT NULL,
			qty DOUBLE PRECISION NOT NULL,
			avg_price DOUBLE PRECISION NOT NULL,
			cost DOUBLE PRECISION NOT NULL,
			tp1_done BOOLEAN NOT NULL DEFAULT FALSE,
			high_water DOUBLE PRECISION NOT NULL DEFAULT 0,
			atr DOUBLE PRECISION NOT NULL DEFAULT 0,
			stop_price DOUBLE PRECISION NOT NULL DEFAULT 0,
			tp1_price DOUBLE PRECISION NOT NULL DEFAULT 0,
			tp2_price DOUBLE PRECISION NOT NULL DEFAULT 0,
			trail_start DOUBLE PRECISION NOT NULL DEFAULT 0,
			trail_cb DOUBLE PRECISION NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			realized DOUBLE PRECISION NOT NULL DEFAULT 0,
			opened_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			closed_at TIMESTAMPTZ
		)`,
		`CREATE INDEX IF NOT EXISTS idx_dip_pos_status ON xt_dip_bot_positions(user_id, status)`,
		`ALTER TABLE xt_dip_bot_positions ADD COLUMN IF NOT EXISTS atr DOUBLE PRECISION NOT NULL DEFAULT 0`,
		`ALTER TABLE xt_dip_bot_positions ADD COLUMN IF NOT EXISTS stop_price DOUBLE PRECISION NOT NULL DEFAULT 0`,
		`ALTER TABLE xt_dip_bot_positions ADD COLUMN IF NOT EXISTS tp1_price DOUBLE PRECISION NOT NULL DEFAULT 0`,
		`ALTER TABLE xt_dip_bot_positions ADD COLUMN IF NOT EXISTS tp2_price DOUBLE PRECISION NOT NULL DEFAULT 0`,
		`ALTER TABLE xt_dip_bot_positions ADD COLUMN IF NOT EXISTS trail_start DOUBLE PRECISION NOT NULL DEFAULT 0`,
		`ALTER TABLE xt_dip_bot_positions ADD COLUMN IF NOT EXISTS trail_cb DOUBLE PRECISION NOT NULL DEFAULT 0`,
		`CREATE TABLE IF NOT EXISTS xt_dip_bot_events (
			id BIGSERIAL PRIMARY KEY,
			user_id BIGINT NOT NULL,
			ts TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			level TEXT NOT NULL,
			symbol TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL,
			meta JSONB
		)`,
		`CREATE INDEX IF NOT EXISTS idx_dip_events_user ON xt_dip_bot_events(user_id, ts DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// 建表只做一次；失败则下次重试（DB 可能尚未就绪）。
var tablesMu sync.Mutex
var tablesReady bool

func ensureTablesCached() error {
	tablesMu.Lock()
	defer tablesMu.Unlock()
	if tablesReady {
		return nil
	}
	if err := ensureTables(); err != nil {
		return err
	}
	tablesReady = true
	return nil
}

// ── 配置 ────────────────────────────────────────────────

func LoadConfig(userID int64) (Config, error) {
	cfg := DefaultConfig()
	db := store.GetDB()
	if db == nil {
		return cfg, fmt.Errorf("db not ready")
	}
	if err := ensureTablesCached(); err != nil {
		return cfg, err
	}
	var raw []byte
	err := db.QueryRow(`SELECT config FROM xt_dip_bot_configs WHERE user_id=$1`, userID).Scan(&raw)
	if err == sql.ErrNoRows {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return DefaultConfig(), err
	}
	// 老配置没有 use_atr 键：整套落到 v2 默认（ATR 定档 + ADX 闸门 + 反弹确认）
	var probe map[string]any
	if json.Unmarshal(raw, &probe) == nil {
		if _, ok := probe["auto_symbols"]; !ok {
			d := DefaultConfig()
			cfg.AutoSymbols, cfg.AutoSymbolsTop = d.AutoSymbols, d.AutoSymbolsTop
			cfg.AutoMinQuoteVol, cfg.AutoMinBars = d.AutoMinQuoteVol, d.AutoMinBars
			cfg.AutoRank = d.AutoRank
			cfg.AutoMinRangePct = d.AutoMinRangePct
			cfg.AutoMinDepth, cfg.AutoMaxZeroVol = d.AutoMinDepth, d.AutoMaxZeroVol
			cfg.AutoExclude = d.AutoExclude
		}
		if _, ok := probe["auto_min_change_pct"]; !ok {
			d := DefaultConfig()
			cfg.AutoMinChangePct, cfg.AutoMaxChangePct = d.AutoMinChangePct, d.AutoMaxChangePct
			cfg.AutoMaxExtAtr, cfg.AutoMinVolSurge = d.AutoMaxExtAtr, d.AutoMinVolSurge
		}
		if _, ok := probe["auto_pin"]; !ok {
			cfg.AutoPin = DefaultConfig().AutoPin
		}
		if _, ok := probe["trend_entries"]; !ok {
			d := DefaultConfig()
			cfg.TrendEntries, cfg.EmaFast, cfg.EmaSlow = d.TrendEntries, d.EmaFast, d.EmaSlow
		}
		if _, ok := probe["use_atr"]; !ok {
			d := DefaultConfig()
			cfg.UseATR = d.UseATR
			cfg.LadderAtr = d.LadderAtr
			cfg.StopAtr, cfg.TP1Atr, cfg.TP2Atr = d.StopAtr, d.TP1Atr, d.TP2Atr
			cfg.TrailStartAtr, cfg.TrailCbAtr = d.TrailStartAtr, d.TrailCbAtr
			cfg.ADXMax, cfg.BounceConfirm = d.ADXMax, d.BounceConfirm
		}
	}
	cfg.Normalize()
	return cfg, nil
}

func SaveConfig(userID int64, cfg Config) error {
	cfg.Normalize()
	if err := ensureTables(); err != nil {
		return err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = store.GetDB().Exec(
		`INSERT INTO xt_dip_bot_configs(user_id, config, updated_at) VALUES($1,$2,NOW())
		 ON CONFLICT (user_id) DO UPDATE SET config=EXCLUDED.config, updated_at=NOW()`, userID, raw)
	return err
}

func listUsers() []int64 {
	db := store.GetDB()
	if db == nil {
		return nil
	}
	rows, err := db.Query(`SELECT user_id FROM xt_dip_bot_configs`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var uid int64
		if rows.Scan(&uid) == nil && uid > 0 {
			out = append(out, uid)
		}
	}
	return out
}

// ── 数据类型 ──────────────────────────────────────────────

type Entry struct {
	ID        string    `json:"id"`
	UserID    int64     `json:"-"`
	Symbol    string    `json:"symbol"`
	Price     float64   `json:"price"`
	Qty       float64   `json:"qty"`
	Status    string    `json:"status"`
	OrderID   string    `json:"exchange_order_id"`
	DryRun    bool      `json:"dry_run"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Position struct {
	ID         string     `json:"id"`
	Symbol     string     `json:"symbol"`
	Qty        float64    `json:"qty"`
	AvgPrice   float64    `json:"avg_price"`
	Cost       float64    `json:"cost"`
	TP1Done    bool       `json:"tp1_done"`
	HighWater  float64    `json:"high_water"`
	Atr        float64    `json:"atr"`
	StopPrice  float64    `json:"stop_price"`
	TP1Price   float64    `json:"tp1_price"`
	TP2Price   float64    `json:"tp2_price"`
	TrailStart float64    `json:"trail_start"`
	TrailCb    float64    `json:"trail_cb"`
	Status     string     `json:"status"`
	Realized   float64    `json:"realized"`
	OpenedAt   time.Time  `json:"opened_at"`
	ClosedAt   *time.Time `json:"closed_at,omitempty"`
}

type Event struct {
	TS      time.Time `json:"ts"`
	Level   string    `json:"level"`
	Symbol  string    `json:"symbol"`
	Message string    `json:"message"`
}

func addEvent(userID int64, level, symbol, msg string) {
	db := store.GetDB()
	if db == nil {
		return
	}
	_, _ = db.Exec(`INSERT INTO xt_dip_bot_events(user_id, level, symbol, message) VALUES($1,$2,$3,$4)`,
		userID, level, symbol, msg)
}

func pendingEntries(userID int64) []Entry {
	db := store.GetDB()
	out := []Entry{}
	rows, err := db.Query(`SELECT id, symbol, price, qty, status, exchange_order_id, dry_run, created_at, expires_at
		FROM xt_dip_bot_entries WHERE user_id=$1 AND status='pending' ORDER BY created_at`, userID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		if rows.Scan(&e.ID, &e.Symbol, &e.Price, &e.Qty, &e.Status, &e.OrderID, &e.DryRun, &e.CreatedAt, &e.ExpiresAt) == nil {
			out = append(out, e)
		}
	}
	return out
}

func openPositions(userID int64) []Position {
	db := store.GetDB()
	out := []Position{}
	rows, err := db.Query(`SELECT id, symbol, qty, avg_price, cost, tp1_done, high_water, status, realized, opened_at, closed_at,
		COALESCE(atr,0), COALESCE(stop_price,0), COALESCE(tp1_price,0), COALESCE(tp2_price,0), COALESCE(trail_start,0), COALESCE(trail_cb,0)
		FROM xt_dip_bot_positions WHERE user_id=$1 AND status='open' ORDER BY opened_at`, userID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p Position
		if rows.Scan(&p.ID, &p.Symbol, &p.Qty, &p.AvgPrice, &p.Cost, &p.TP1Done, &p.HighWater, &p.Status, &p.Realized, &p.OpenedAt, &p.ClosedAt,
			&p.Atr, &p.StopPrice, &p.TP1Price, &p.TP2Price, &p.TrailStart, &p.TrailCb) == nil {
			out = append(out, p)
		}
	}
	return out
}

func updateEntryStatus(id, status, orderID string) {
	_, _ = store.GetDB().Exec(`UPDATE xt_dip_bot_entries SET status=$2, exchange_order_id=CASE WHEN $3='' THEN exchange_order_id ELSE $3 END WHERE id=$1`, id, status, orderID)
}

func insertEntry(e Entry) {
	_, _ = store.GetDB().Exec(`INSERT INTO xt_dip_bot_entries(id,user_id,symbol,price,qty,status,exchange_order_id,dry_run,expires_at)
		VALUES($1,$2,$3,$4,$5,'pending',$6,$7,$8)`,
		e.ID, e.UserID, e.Symbol, e.Price, e.Qty, e.OrderID, e.DryRun, e.ExpiresAt)
}

func entryCountToday(userID int64) int {
	var n int
	_ = store.GetDB().QueryRow(`SELECT COUNT(DISTINCT symbol) FROM xt_dip_bot_entries WHERE user_id=$1 AND status='filled' AND created_at > NOW() - INTERVAL '24 hours'`, userID).Scan(&n)
	return n
}

func lastEntryAt(userID int64, symbol string) time.Time {
	var t time.Time
	_ = store.GetDB().QueryRow(`SELECT created_at FROM xt_dip_bot_entries WHERE user_id=$1 AND symbol=$2 ORDER BY created_at DESC LIMIT 1`, userID, symbol).Scan(&t)
	return t
}
