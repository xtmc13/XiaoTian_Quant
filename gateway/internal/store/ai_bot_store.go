package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"
)

// ── Catalog ──

func GetAIBotCatalog() []map[string]any {
	rows, err := db.Query(`
		SELECT id, name, description, strategy_type, market_type, risk_level,
		       fee_model, fee_percent, monthly_fee, performance_json, config_json,
		       is_builtin, is_active, created_at, updated_at
		FROM ai_bot_catalog WHERE is_active=1 ORDER BY created_at DESC
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	return scanAIBotCatalogRows(rows)
}

func GetAIBotCatalogByID(id string) map[string]any {
	row := db.QueryRow(`
		SELECT id, name, description, strategy_type, market_type, risk_level,
		       fee_model, fee_percent, monthly_fee, performance_json, config_json,
		       is_builtin, is_active, created_at, updated_at
		FROM ai_bot_catalog WHERE id=$1`, id)
	return scanAIBotCatalogRow(row)
}

// ── Instances ──

func GetAIBotInstances(userID int) []map[string]any {
	var rows *sql.Rows
	var err error
	if userID > 0 {
		rows, err = db.Query(`
			SELECT id, user_id, catalog_id, name, strategy_type, symbol, market_type,
			       status, execution_mode, config_json, exchange_id,
			       unrealized_pnl, realized_pnl, total_return_pct, max_drawdown_pct,
			       sharpe_ratio, win_rate, total_trades, initial_balance, error_message,
			       origin_listing_id, created_at, updated_at, started_at, stopped_at
			FROM ai_bot_instances WHERE user_id=$1 ORDER BY updated_at DESC
		`, userID)
	} else {
		rows, err = db.Query(`
			SELECT id, user_id, catalog_id, name, strategy_type, symbol, market_type,
			       status, execution_mode, config_json, exchange_id,
			       unrealized_pnl, realized_pnl, total_return_pct, max_drawdown_pct,
			       sharpe_ratio, win_rate, total_trades, initial_balance, error_message,
			       origin_listing_id, created_at, updated_at, started_at, stopped_at
			FROM ai_bot_instances ORDER BY updated_at DESC
		`)
	}
	if err != nil {
		return nil
	}
	defer rows.Close()
	return scanAIBotInstanceRows(rows)
}

func GetAIBotInstanceByID(id string, userID int) map[string]any {
	row := db.QueryRow(`
		SELECT id, user_id, catalog_id, name, strategy_type, symbol, market_type,
		       status, execution_mode, config_json, exchange_id,
		       unrealized_pnl, realized_pnl, total_return_pct, max_drawdown_pct,
		       sharpe_ratio, win_rate, total_trades, initial_balance, error_message,
		       origin_listing_id, created_at, updated_at, started_at, stopped_at
		FROM ai_bot_instances WHERE id=$1 AND user_id=$2`, id, userID)
	return scanAIBotInstanceRow(row)
}

// GetAIBotInstanceOwner 返回实例属主 user_id（found=false 表示不存在）。
// 供越权判别：区分"不存在"(404)与"存在但属他人"(403)。
func GetAIBotInstanceOwner(id string) (int, bool) {
	if db == nil {
		return 0, false
	}
	var userID int
	err := db.QueryRow(`SELECT user_id FROM ai_bot_instances WHERE id=$1`, id).Scan(&userID)
	if err != nil {
		return 0, false
	}
	return userID, true
}

// FindAIBotInstanceByOrigin 查用户名下克隆自某市场条目的实例（0060，
// 订阅实例化幂等用）；无则返回 nil。
func FindAIBotInstanceByOrigin(userID int, listingID string) map[string]any {
	if db == nil || listingID == "" {
		return nil
	}
	row := db.QueryRow(`
		SELECT id, user_id, catalog_id, name, strategy_type, symbol, market_type,
		       status, execution_mode, config_json, exchange_id,
		       unrealized_pnl, realized_pnl, total_return_pct, max_drawdown_pct,
		       sharpe_ratio, win_rate, total_trades, initial_balance, error_message,
		       origin_listing_id, created_at, updated_at, started_at, stopped_at
		FROM ai_bot_instances WHERE user_id=$1 AND origin_listing_id=$2
		ORDER BY created_at DESC LIMIT 1`, userID, listingID)
	return scanAIBotInstanceRow(row)
}

func SaveAIBotInstance(item map[string]any) {
	id := getString(item, "id", "")
	if id == "" {
		return
	}
	configJSON := "{}"
	if c, ok := item["config_json"].(map[string]any); ok {
		b, _ := json.Marshal(c)
		configJSON = string(b)
	} else if s, ok := item["config_json"].(string); ok {
		configJSON = s
	}
	_, err := db.Exec(`
		INSERT INTO ai_bot_instances
		(id, user_id, catalog_id, name, strategy_type, symbol, market_type,
		 status, execution_mode, config_json, exchange_id,
		 unrealized_pnl, realized_pnl, total_return_pct, max_drawdown_pct,
		 sharpe_ratio, win_rate, total_trades, initial_balance, error_message,
		 origin_listing_id, created_at, updated_at, started_at, stopped_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
		ON CONFLICT(id) DO UPDATE SET
			user_id=excluded.user_id, catalog_id=excluded.catalog_id, name=excluded.name,
			strategy_type=excluded.strategy_type, symbol=excluded.symbol, market_type=excluded.market_type,
			status=excluded.status, execution_mode=excluded.execution_mode, config_json=excluded.config_json,
			exchange_id=excluded.exchange_id, unrealized_pnl=excluded.unrealized_pnl, realized_pnl=excluded.realized_pnl,
			total_return_pct=excluded.total_return_pct, max_drawdown_pct=excluded.max_drawdown_pct, sharpe_ratio=excluded.sharpe_ratio,
			win_rate=excluded.win_rate, total_trades=excluded.total_trades, initial_balance=excluded.initial_balance,
			error_message=excluded.error_message, origin_listing_id=excluded.origin_listing_id, created_at=excluded.created_at,
			updated_at=excluded.updated_at, started_at=excluded.started_at, stopped_at=excluded.stopped_at
	`, id, getInt(item, "user_id", 0), getString(item, "catalog_id", ""),
		getString(item, "name", ""), getString(item, "strategy_type", ""),
		getString(item, "symbol", ""), getString(item, "market_type", "spot"),
		getString(item, "status", "stopped"), getString(item, "execution_mode", "paper"),
		configJSON, getString(item, "exchange_id", ""),
		getFloat(item, "unrealized_pnl", 0), getFloat(item, "realized_pnl", 0),
		getFloat(item, "total_return_pct", 0), getFloat(item, "max_drawdown_pct", 0),
		getFloat(item, "sharpe_ratio", 0), getFloat(item, "win_rate", 0),
		getInt(item, "total_trades", 0), getFloat(item, "initial_balance", 10000), getString(item, "error_message", ""),
		getString(item, "origin_listing_id", ""), getInt64(item, "created_at", 0), getInt64(item, "updated_at", 0),
		getInt64(item, "started_at", 0), getInt64(item, "stopped_at", 0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "[AIBotStore] save error: %v\n", err)
	}
}

func DeleteAIBotInstance(id string, userID int) {
	db.Exec("DELETE FROM ai_bot_instances WHERE id=$1 AND user_id=$2", id, userID)
	db.Exec("DELETE FROM ai_bot_snapshots WHERE bot_instance_id=$1", id)
}

// ── Snapshots ──

func SaveAIBotSnapshot(botInstanceID string, equity, unrealized, realized, totalReturn float64) {
	_, err := db.Exec(`
		INSERT INTO ai_bot_snapshots
		(bot_instance_id, total_equity, unrealized_pnl, realized_pnl, total_return_pct, timestamp)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, botInstanceID, equity, unrealized, realized, totalReturn, time.Now().Unix())
	if err != nil {
		fmt.Fprintf(os.Stderr, "[AIBotStore] snapshot error: %v\n", err)
	}
}

func GetAIBotSnapshots(botInstanceID string, limit int) []map[string]any {
	if limit <= 0 {
		limit = 30
	}
	rows, err := db.Query(`
		SELECT id, bot_instance_id, total_equity, unrealized_pnl, realized_pnl,
		       total_return_pct, timestamp
		FROM ai_bot_snapshots WHERE bot_instance_id=$1 ORDER BY timestamp DESC LIMIT $2
	`, botInstanceID, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id int
		var botID string
		var totalEquity, unrealizedPnl, realizedPnl, totalReturnPct float64
		var timestamp int64
		if err := rows.Scan(&id, &botID, &totalEquity, &unrealizedPnl, &realizedPnl, &totalReturnPct, &timestamp); err != nil {
			continue
		}
		result = append(result, map[string]any{
			"id": id, "bot_instance_id": botID,
			"total_equity": totalEquity, "unrealized_pnl": unrealizedPnl,
			"realized_pnl": realizedPnl, "total_return_pct": totalReturnPct,
			"timestamp": timestamp,
		})
	}
	return result
}

func DeleteAIBotSnapshots(botInstanceID string) {
	db.Exec("DELETE FROM ai_bot_snapshots WHERE bot_instance_id=$1", botInstanceID)
}

// ── Trades ──

func SaveAIBotTrade(item map[string]any) int {
	var id int64
	err := db.QueryRow(`
		INSERT INTO ai_bot_trades
		(bot_instance_id, symbol, side, entry_price, exit_price, quantity, pnl, pnl_pct, tp_price, sl_price, close_reason, opened_at, closed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id
	`, getString(item, "bot_instance_id", ""), getString(item, "symbol", ""), getString(item, "side", ""),
		getFloat(item, "entry_price", 0), getFloat(item, "exit_price", 0), getFloat(item, "quantity", 0),
		getFloat(item, "pnl", 0), getFloat(item, "pnl_pct", 0), getFloat(item, "tp_price", 0),
		getFloat(item, "sl_price", 0), getString(item, "close_reason", ""),
		getInt64(item, "opened_at", 0), getInt64(item, "closed_at", 0)).Scan(&id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[AIBotStore] trade save error: %v\n", err)
		return 0
	}
	return int(id)
}

func GetAIBotTrades(botInstanceID string, limit int) []map[string]any {
	if limit <= 0 {
		limit = 50
	}
	rows, err := db.Query(`
		SELECT id, bot_instance_id, symbol, side, entry_price, exit_price, quantity,
		       pnl, pnl_pct, tp_price, sl_price, close_reason, opened_at, closed_at
		FROM ai_bot_trades WHERE bot_instance_id=$1 ORDER BY closed_at DESC, opened_at DESC LIMIT $2
	`, botInstanceID, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id int
		var botID, symbol, side, closeReason string
		var entryPrice, exitPrice, qty, pnl, pnlPct, tpPrice, slPrice float64
		var openedAt, closedAt int64
		if err := rows.Scan(&id, &botID, &symbol, &side, &entryPrice, &exitPrice, &qty,
			&pnl, &pnlPct, &tpPrice, &slPrice, &closeReason, &openedAt, &closedAt); err != nil {
			continue
		}
		result = append(result, map[string]any{
			"id": id, "bot_instance_id": botID, "symbol": symbol, "side": side,
			"entry_price": entryPrice, "exit_price": exitPrice, "quantity": qty,
			"pnl": pnl, "pnl_pct": pnlPct, "tp_price": tpPrice, "sl_price": slPrice,
			"close_reason": closeReason, "opened_at": openedAt, "closed_at": closedAt,
		})
	}
	return result
}

func UpdateAIBotInstanceMetrics(id string, unrealized, realized, totalReturn, maxDrawdown, sharpe, winRate float64, totalTrades int) {
	db.Exec(`
		UPDATE ai_bot_instances
		SET unrealized_pnl=$1, realized_pnl=$2, total_return_pct=$3, max_drawdown_pct=$4,
		    sharpe_ratio=$5, win_rate=$6, total_trades=$7, updated_at=$8
		WHERE id=$9
	`, unrealized, realized, totalReturn, maxDrawdown, sharpe, winRate, totalTrades, time.Now().Unix(), id)
}

// ── Subscriptions ──

func GetAIBotSubscriptions(userID int) []map[string]any {
	rows, err := db.Query(`
		SELECT id, user_id, bot_instance_id, fee_type, fee_percent, monthly_fee,
		       next_billing_at, status, created_at
		FROM ai_bot_subscriptions WHERE user_id=$1 ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var id int
		var uid int
		var botID, feeType, status string
		var feePercent, monthlyFee float64
		var nextBilling, createdAt int64
		if err := rows.Scan(&id, &uid, &botID, &feeType, &feePercent, &monthlyFee, &nextBilling, &status, &createdAt); err != nil {
			continue
		}
		result = append(result, map[string]any{
			"id": id, "user_id": uid, "bot_instance_id": botID,
			"fee_type": feeType, "fee_percent": feePercent,
			"monthly_fee": monthlyFee, "next_billing_at": nextBilling,
			"status": status, "created_at": createdAt,
		})
	}
	return result
}

func GetAIBotSubscriptionByInstance(userID int, botInstanceID string) map[string]any {
	row := db.QueryRow(`
		SELECT id, user_id, bot_instance_id, fee_type, fee_percent, monthly_fee,
		       next_billing_at, status, created_at
		FROM ai_bot_subscriptions WHERE user_id=$1 AND bot_instance_id=$2 LIMIT 1
	`, userID, botInstanceID)
	var id int
	var uid int
	var botID, feeType, status string
	var feePercent, monthlyFee float64
	var nextBilling, createdAt int64
	if err := row.Scan(&id, &uid, &botID, &feeType, &feePercent, &monthlyFee, &nextBilling, &status, &createdAt); err != nil {
		return nil
	}
	return map[string]any{
		"id": id, "user_id": uid, "bot_instance_id": botID,
		"fee_type": feeType, "fee_percent": feePercent,
		"monthly_fee": monthlyFee, "next_billing_at": nextBilling,
		"status": status, "created_at": createdAt,
	}
}

func CreateAIBotSubscription(userID int, body map[string]any) int {
	var id int64
	err := db.QueryRow(`
		INSERT INTO ai_bot_subscriptions
		(user_id, bot_instance_id, fee_type, fee_percent, monthly_fee, next_billing_at, status, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id
	`, userID, getString(body, "bot_instance_id", ""),
		getString(body, "fee_type", "profit_share"),
		getFloat(body, "fee_percent", 0), getFloat(body, "monthly_fee", 0),
		time.Now().AddDate(0, 1, 0).Unix(), "active", time.Now().Unix()).Scan(&id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[AIBotStore] subscription error: %v\n", err)
		return 0
	}
	return int(id)
}

func CancelAIBotSubscription(id int, userID int) {
	db.Exec("UPDATE ai_bot_subscriptions SET status='cancelled' WHERE id=$1 AND user_id=$2", id, userID)
}

// ── Seed data ──

// clearFakeSeedPerformance 清空种子 catalog 的编造业绩（P1：AI 机器人市场
// 编造业绩修复）。catalog.performance_json 的唯一写者是本文件的种子逻辑
// （全库无其他 UPDATE 写者），真实运行业绩独立存于 ai_bot_instances —— 故
// is_builtin=1 且非空即种子编造，幂等清空是安全的，不会误清真实数据。
func clearFakeSeedPerformance() {
	if db == nil {
		return
	}
	res, err := db.Exec(`UPDATE ai_bot_catalog SET performance_json = NULL, updated_at = $1
		WHERE is_builtin = 1 AND performance_json IS NOT NULL AND performance_json != '' AND performance_json != 'null'`,
		time.Now().Unix())
	if err != nil {
		fmt.Fprintf(os.Stderr, "[AIBotStore] clear fake seed performance: %v\n", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		fmt.Fprintf(os.Stderr, "[AIBotStore] 已清空 %d 条种子编造业绩（真实运行业绩见 ai_bot_instances）\n", n)
	}
}

func SeedAIBotCatalog() {
	clearFakeSeedPerformance()
	count := 0
	if err := db.QueryRow("SELECT COUNT(*) FROM ai_bot_catalog").Scan(&count); err != nil {
		fmt.Fprintf(os.Stderr, "[AIBotStore] seed count error: %v\n", err)
		return
	}
	if count > 0 {
		return
	}
	now := time.Now().Unix()
	bots := []map[string]any{
		{
			"id": "optimus", "name": "Optimus", "description": "稳定型现货机器人，适合非剧烈波动市场，ALT/BTC 或 ALT/USDT 交易对",
			"strategy_type": "optimus", "market_type": "spot", "risk_level": "low",
			"fee_model": "profit_share", "fee_percent": 10, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"1h","first_order_amount":100,"order_count":7,"add_position_spread":3,"take_profit_ratio":1.3}`,
		},
		{
			"id": "cyberbot", "name": "CyberBot", "description": "熊市防御型现货机器人，专为下跌行情设计",
			"strategy_type": "cyberbot", "market_type": "spot", "risk_level": "medium",
			"fee_model": "profit_share", "fee_percent": 12, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"1h","first_order_amount":100,"order_count":5,"add_position_spread":4,"take_profit_ratio":1.5}`,
		},
		{
			"id": "mono-optimus", "name": "Mono Optimus", "description": "Optimus 单币对优化版，简化配置",
			"strategy_type": "mono_optimus", "market_type": "spot", "risk_level": "low",
			"fee_model": "free", "fee_percent": 0, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"1h","first_order_amount":150,"order_count":5,"add_position_spread":2.5,"take_profit_ratio":1.2}`,
		},
		{
			"id": "mono-cyberbot", "name": "Mono CyberBot", "description": "CyberBot 单币对优化版",
			"strategy_type": "mono_cyberbot", "market_type": "spot", "risk_level": "medium",
			"fee_model": "free", "fee_percent": 0, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"1h","first_order_amount":150,"order_count":5,"add_position_spread":3.5,"take_profit_ratio":1.4}`,
		},
		{
			"id": "crypto-future", "name": "Crypto Future", "description": "合约自适应机器人，支持保守/稳健/激进三种风险偏好",
			"strategy_type": "crypto_future", "market_type": "futures", "risk_level": "high",
			"fee_model": "profit_share", "fee_percent": 15, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"15m","leverage":3,"risk_profile":"moderate","tp_sl_ratio":2.0}`,
		},
		{
			"id": "ai-alpha", "name": "AI Alpha", "description": "AI/机器学习驱动的现货+合约机器人，基于 AI 分析做趋势判断",
			"strategy_type": "ai_alpha", "market_type": "spot", "risk_level": "medium",
			"fee_model": "profit_share", "fee_percent": 28, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"1h","model":"ai_alpha_v1","confidence_threshold":0.72}`,
		},
		{
			"id": "ai-alpha-futures", "name": "AI Alpha Futures", "description": "AI Alpha 合约版，基于机器学习进行多空判断",
			"strategy_type": "ai_alpha_futures", "market_type": "futures", "risk_level": "high",
			"fee_model": "profit_share", "fee_percent": 28, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"15m","leverage":2,"model":"ai_alpha_v1","confidence_threshold":0.75}`,
		},
		{
			"id": "terminator-volatility", "name": "Terminator Volatility", "description": "波动率/反转策略机器人，捕捉短期市场机会",
			"strategy_type": "terminator_volatility", "market_type": "spot", "risk_level": "high",
			"fee_model": "profit_share", "fee_percent": 18, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"5m","volatility_threshold":2.5,"holding_period":12}`,
		},
		{
			"id": "alt-volatility", "name": "ALT+ Volatility Bot", "description": "Altcoin 波动率套利机器人",
			"strategy_type": "alt_volatility", "market_type": "spot", "risk_level": "high",
			"fee_model": "profit_share", "fee_percent": 20, "monthly_fee": 0,
			"performance_json": nil,
			"config_json":      `{"timeframe":"5m","altcoin_count":10,"volatility_threshold":3.0}`,
		},
		{
			"id": "trade-holder", "name": "Trade Holder", "description": "长期囤币/建仓机器人，适合长期 portfolio building",
			"strategy_type": "trade_holder", "market_type": "spot", "risk_level": "low",
			"fee_model": "monthly", "fee_percent": 0, "monthly_fee": 15,
			"performance_json": nil,
			"config_json":      `{"timeframe":"1d","dca_amount":100,"dca_interval":"1w","take_profit_ratio":10.0}`,
		},
		{
			"id": "noah", "name": "Noah", "description": "高流动性币对机器人，针对 BTC/USDT、ETH/USDT 等主流交易对",
			"strategy_type": "noah", "market_type": "spot", "risk_level": "low",
			"fee_model": "monthly", "fee_percent": 0, "monthly_fee": 25,
			"performance_json": nil,
			"config_json":      `{"timeframe":"30m","first_order_amount":200,"order_count":4,"take_profit_ratio":0.8}`,
		},
	}
	for _, bot := range bots {
		_, err := db.Exec(`
			INSERT INTO ai_bot_catalog
			(id, name, description, strategy_type, market_type, risk_level,
			 fee_model, fee_percent, monthly_fee, performance_json, config_json,
			 is_builtin, is_active, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			ON CONFLICT (id) DO NOTHING
		`, bot["id"], bot["name"], bot["description"], bot["strategy_type"], bot["market_type"], bot["risk_level"],
			bot["fee_model"], bot["fee_percent"], bot["monthly_fee"], bot["performance_json"], bot["config_json"],
			1, 1, now, now)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[AIBotStore] seed error %s: %v\n", bot["id"], err)
		}
	}
	fmt.Fprintln(os.Stderr, "[AIBotStore] seeded default catalog")
}

// SeedAIBotSignalProviders inserts default signal provider catalog rows.
func SeedAIBotSignalProviders() {
	clearFakeSeedPerformance()
	count := 0
	if err := db.QueryRow("SELECT COUNT(*) FROM ai_bot_catalog WHERE strategy_type='signal_provider'").Scan(&count); err != nil {
		return
	}
	if count > 0 {
		return
	}
	now := time.Now().Unix()
	providers := []map[string]any{
		{"id": "kuresofa", "name": "Kuresofa", "description": "订阅制信号源", "risk_level": "medium", "monthly_fee": 30, "performance_json": nil, "config_json": `{"exchanges":["binance","bitget","mexc","xt"]}`},
		{"id": "crypto-crescente", "name": "Crypto Crescente", "description": "稳健型订阅制信号源", "risk_level": "medium", "monthly_fee": 15, "performance_json": nil, "config_json": `{"exchanges":["binance","bybit","kucoin","mexc","okx","xt"]}`},
		{"id": "cryptoleks", "name": "Cryptoleks", "description": "优质 altcoin 信号源", "risk_level": "high", "monthly_fee": 25, "performance_json": nil, "config_json": `{"exchanges":["binance","binance_futures","bitget","bybit"]}`},
		{"id": "ai-alpha-signals", "name": "AI Alpha Signals", "description": "AI Alpha 信号频道", "risk_level": "high", "fee_percent": 28, "performance_json": nil, "config_json": `{"exchanges":["binance","binance_futures"]}`},
		{"id": "jumper-stars", "name": "Jumper Stars", "description": "高风险高收益信号源", "risk_level": "high", "fee_percent": 23, "performance_json": nil, "config_json": `{"exchanges":["binance","bybit"]}`},
		{"id": "flash-signals", "name": "Flash Signals", "description": "短线快闪信号", "risk_level": "high", "fee_percent": 18, "performance_json": nil, "config_json": `{"exchanges":["binance","okx"]}`},
	}
	for _, p := range providers {
		feeModel := "monthly"
		feePercent := getFloat(p, "fee_percent", 0)
		if feePercent > 0 {
			feeModel = "profit_share"
		}
		_, err := db.Exec(`
			INSERT INTO ai_bot_catalog
			(id, name, description, strategy_type, market_type, risk_level,
			 fee_model, fee_percent, monthly_fee, performance_json, config_json,
			 is_builtin, is_active, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			ON CONFLICT (id) DO NOTHING
		`, p["id"], p["name"], p["description"], "signal_provider", "spot", p["risk_level"],
			feeModel, feePercent, p["monthly_fee"], p["performance_json"], p["config_json"],
			1, 1, now, now)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[AIBotStore] provider seed error %s: %v\n", p["id"], err)
		}
	}
	fmt.Fprintln(os.Stderr, "[AIBotStore] seeded default signal providers")
}

// ── Scan helpers ──

func scanAIBotCatalogRows(rows *sql.Rows) []map[string]any {
	var result []map[string]any
	for rows.Next() {
		var id, name, description, strategyType, marketType, riskLevel, feeModel string
		var feePercent, monthlyFee float64
		// performance_json 种子数据为 NULL，必须用 NullString 承接，否则整行 Scan
		// 报错被 continue 跳过，catalog 列表恒为空（线上实测踩坑）。
		var performanceJSON, configJSON sql.NullString
		var isBuiltin, isActive int
		var createdAt, updatedAt int64
		if err := rows.Scan(&id, &name, &description, &strategyType, &marketType, &riskLevel,
			&feeModel, &feePercent, &monthlyFee, &performanceJSON, &configJSON,
			&isBuiltin, &isActive, &createdAt, &updatedAt); err != nil {
			continue
		}
		result = append(result, map[string]any{
			"id": id, "name": name, "description": description,
			"strategy_type": strategyType, "market_type": marketType,
			"risk_level": riskLevel, "fee_model": feeModel,
			"fee_percent": feePercent, "monthly_fee": monthlyFee,
			"performance_json": nullStr(performanceJSON), "config_json": nullStr(configJSON),
			"is_builtin": isBuiltin, "is_active": isActive,
			"created_at": createdAt, "updated_at": updatedAt,
		})
	}
	return result
}

func scanAIBotCatalogRow(row *sql.Row) map[string]any {
	var id, name, description, strategyType, marketType, riskLevel, feeModel string
	var feePercent, monthlyFee float64
	var performanceJSON, configJSON sql.NullString
	var isBuiltin, isActive int
	var createdAt, updatedAt int64
	err := row.Scan(&id, &name, &description, &strategyType, &marketType, &riskLevel,
		&feeModel, &feePercent, &monthlyFee, &performanceJSON, &configJSON,
		&isBuiltin, &isActive, &createdAt, &updatedAt)
	if err != nil {
		return nil
	}
	return map[string]any{
		"id": id, "name": name, "description": description,
		"strategy_type": strategyType, "market_type": marketType,
		"risk_level": riskLevel, "fee_model": feeModel,
		"fee_percent": feePercent, "monthly_fee": monthlyFee,
		"performance_json": nullStr(performanceJSON), "config_json": nullStr(configJSON),
		"is_builtin": isBuiltin, "is_active": isActive,
		"created_at": createdAt, "updated_at": updatedAt,
	}
}

// nullStr 把 sql.NullString 转成普通 string（NULL → 空串）。
func nullStr(ns sql.NullString) string {
	if !ns.Valid {
		return ""
	}
	return ns.String
}

func scanAIBotInstanceRows(rows *sql.Rows) []map[string]any {
	var result []map[string]any
	for rows.Next() {
		var id, catalogID, name, strategyType, symbol, marketType, status, executionMode, configJSON string
		var exchangeID, errorMessage, originListingID sql.NullString
		var userID int
		var unrealizedPnl, realizedPnl, totalReturnPct, maxDrawdownPct, sharpeRatio, winRate, initialBalance float64
		var totalTrades int
		var createdAt, updatedAt, startedAt, stoppedAt int64
		if err := rows.Scan(&id, &userID, &catalogID, &name, &strategyType, &symbol, &marketType,
			&status, &executionMode, &configJSON, &exchangeID,
			&unrealizedPnl, &realizedPnl, &totalReturnPct, &maxDrawdownPct,
			&sharpeRatio, &winRate, &totalTrades, &initialBalance, &errorMessage,
			&originListingID, &createdAt, &updatedAt, &startedAt, &stoppedAt); err != nil {
			continue
		}
		result = append(result, map[string]any{
			"id": id, "user_id": userID, "catalog_id": catalogID,
			"name": name, "strategy_type": strategyType, "symbol": symbol,
			"market_type": marketType, "status": status,
			"execution_mode": executionMode, "config_json": configJSON,
			"exchange_id":    nullStr(exchangeID),
			"unrealized_pnl": unrealizedPnl, "realized_pnl": realizedPnl,
			"total_return_pct": totalReturnPct, "max_drawdown_pct": maxDrawdownPct,
			"sharpe_ratio": sharpeRatio, "win_rate": winRate,
			"total_trades": totalTrades, "initial_balance": initialBalance, "error_message": nullStr(errorMessage),
			"origin_listing_id": nullStr(originListingID),
			"created_at":        createdAt, "updated_at": updatedAt,
			"started_at": startedAt, "stopped_at": stoppedAt,
		})
	}
	return result
}

func scanAIBotInstanceRow(row *sql.Row) map[string]any {
	var id, catalogID, name, strategyType, symbol, marketType, status, executionMode, configJSON string
	var exchangeID, errorMessage, originListingID sql.NullString
	var userID int
	var unrealizedPnl, realizedPnl, totalReturnPct, maxDrawdownPct, sharpeRatio, winRate, initialBalance float64
	var totalTrades int
	var createdAt, updatedAt, startedAt, stoppedAt int64
	err := row.Scan(&id, &userID, &catalogID, &name, &strategyType, &symbol, &marketType,
		&status, &executionMode, &configJSON, &exchangeID,
		&unrealizedPnl, &realizedPnl, &totalReturnPct, &maxDrawdownPct,
		&sharpeRatio, &winRate, &totalTrades, &initialBalance, &errorMessage,
		&originListingID, &createdAt, &updatedAt, &startedAt, &stoppedAt)
	if err != nil {
		return nil
	}
	return map[string]any{
		"id": id, "user_id": userID, "catalog_id": catalogID,
		"name": name, "strategy_type": strategyType, "symbol": symbol,
		"market_type": marketType, "status": status,
		"execution_mode": executionMode, "config_json": configJSON,
		"exchange_id":    nullStr(exchangeID),
		"unrealized_pnl": unrealizedPnl, "realized_pnl": realizedPnl,
		"total_return_pct": totalReturnPct, "max_drawdown_pct": maxDrawdownPct,
		"sharpe_ratio": sharpeRatio, "win_rate": winRate,
		"total_trades": totalTrades, "initial_balance": initialBalance, "error_message": nullStr(errorMessage),
		"origin_listing_id": nullStr(originListingID),
		"created_at":        createdAt, "updated_at": updatedAt,
		"started_at": startedAt, "stopped_at": stoppedAt,
	}
}

// getInt returns an int from a map with a default.
func getInt(m map[string]any, key string, def int) int {
	if v, ok := m[key]; ok {
		switch val := v.(type) {
		case int:
			return val
		case int64:
			return int(val)
		case float64:
			return int(val)
		case string:
			if i, err := strconv.Atoi(val); err == nil {
				return i
			}
		}
	}
	return def
}

func getInt64(m map[string]any, key string, def int64) int64 {
	if v, ok := m[key]; ok {
		switch val := v.(type) {
		case int64:
			return val
		case int:
			return int64(val)
		case float64:
			return int64(val)
		case string:
			if i, err := strconv.ParseInt(val, 10, 64); err == nil {
				return i
			}
		}
	}
	return def
}
