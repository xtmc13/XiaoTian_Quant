package store

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// ── Order Repository ──

type OrderRecord struct {
	ID        string  `json:"id"`
	Symbol    string  `json:"symbol"`
	Side      string  `json:"side"`
	OrderType string  `json:"order_type"`
	Price     float64 `json:"price"`
	StopPrice float64 `json:"stop_price"`
	Quantity  float64 `json:"quantity"`
	Filled    float64 `json:"filled"`
	Status    string  `json:"status"`
	Exchange  string  `json:"exchange"`
	UserID    uint64  `json:"user_id"`
	ClientOID string  `json:"client_oid"`
	// ExchangeOrderID 交易所侧订单号（如币安数字 orderId），下单ACK后回填，
	// 成交恢复(reconcile)按它查询交易所最新状态/成交明细。
	ExchangeOrderID string  `json:"exchange_order_id"`
	AvgFillPrice    float64 `json:"avg_fill_price"`
	CreatedAt       int64   `json:"created_at"`
	UpdatedAt       int64   `json:"updated_at"`

	// Contract fields
	MarketType    string  `json:"market_type,omitempty"`
	PositionSide  string  `json:"position_side,omitempty"`
	Leverage      float64 `json:"leverage,omitempty"`
	MarginMode    string  `json:"margin_mode,omitempty"`
	TPPrice       float64 `json:"tp_price,omitempty"`
	SLPrice       float64 `json:"sl_price,omitempty"`
	ClosePosition bool    `json:"close_position,omitempty"`
}

type OrderRepo struct {
	mu sync.RWMutex
}

func NewOrderRepo() *OrderRepo { return &OrderRepo{} }

// scanOrder 统一扫描一行订单：created_at/updated_at 为 double precision 先收 float64，
// close_position 为 BIGINT 布尔列先收 int 再转 bool。
func scanOrder(s rowScanner, o *OrderRecord) error {
	var createdF, updatedF float64
	var closePos int
	if err := s.Scan(&o.ID, &o.Symbol, &o.Side, &o.OrderType, &o.Price, &o.StopPrice, &o.Quantity, &o.Filled, &o.Status, &o.Exchange,
		&o.UserID, &o.ClientOID, &o.ExchangeOrderID, &o.AvgFillPrice, &createdF, &updatedF,
		&o.MarketType, &o.PositionSide, &o.Leverage, &o.MarginMode, &o.TPPrice, &o.SLPrice, &closePos); err != nil {
		return err
	}
	o.CreatedAt = int64(createdF)
	o.UpdatedAt = int64(updatedF)
	o.ClosePosition = closePos != 0
	return nil
}

func (r *OrderRepo) Create(o *OrderRecord) error {
	if o.ID == "" {
		o.ID = fmt.Sprintf("ord-%d", time.Now().UnixMilli())
	}
	if o.CreatedAt == 0 {
		o.CreatedAt = time.Now().UnixMilli()
	}
	if o.UpdatedAt == 0 {
		o.UpdatedAt = o.CreatedAt
	}
	if o.Status == "" {
		o.Status = "NEW"
	}
	if o.Exchange == "" {
		o.Exchange = "BINANCE"
	}
	_, err := db.Exec(
		`INSERT INTO xt_orders (id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)`,
		o.ID, o.Symbol, o.Side, o.OrderType, o.Price, o.StopPrice, o.Quantity, o.Filled, o.Status, o.Exchange,
		o.UserID, o.ClientOID, o.ExchangeOrderID, o.AvgFillPrice, o.CreatedAt, o.UpdatedAt,
		o.MarketType, o.PositionSide, o.Leverage, o.MarginMode, o.TPPrice, o.SLPrice, boolToInt(o.ClosePosition),
	)
	return err
}

func (r *OrderRepo) GetByID(id string) (*OrderRecord, error) {
	row := db.QueryRow(`SELECT id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position FROM xt_orders WHERE id=$1`, id)
	var o OrderRecord
	if err := scanOrder(row, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

func (r *OrderRepo) List(filter map[string]any, limit int) ([]*OrderRecord, error) {
	query := "SELECT id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position FROM xt_orders"
	allowedCols := map[string]bool{
		"id": true, "symbol": true, "side": true, "order_type": true, "status": true,
		"exchange": true, "user_id": true, "client_oid": true, "exchange_order_id": true, "market_type": true,
		"position_side": true, "created_at": true, "updated_at": true,
	}
	args, where, next := buildFilter(filter, allowedCols, 1)
	if where != "" {
		query += " WHERE " + where
	}
	query += " ORDER BY created_at DESC"
	if limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", next)
		args = append(args, limit)
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*OrderRecord
	for rows.Next() {
		var o OrderRecord
		if err := scanOrder(rows, &o); err != nil {
			return nil, err
		}
		result = append(result, &o)
	}
	return result, nil
}

// ListActive 返回所有仍处中间态（未终结）的订单：NEW/PENDING/PARTIALLY_FILLED/CREATED，
// 按创建时间升序。OMS 重启恢复扫描用。
func (r *OrderRepo) ListActive() ([]*OrderRecord, error) {
	rows, err := db.Query(`SELECT id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position
		FROM xt_orders WHERE status IN ('NEW','PENDING','PARTIALLY_FILLED','CREATED') ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*OrderRecord
	for rows.Next() {
		var o OrderRecord
		if err := scanOrder(rows, &o); err != nil {
			return nil, err
		}
		result = append(result, &o)
	}
	return result, nil
}

// ListActiveByClientOIDPrefix 返回 client_oid 带指定前缀且仍在活动状态
// （NEW/PENDING/PARTIALLY_FILLED）的订单，按创建时间升序。
// ltm 重启恢复扫描用：父单前缀 "ltm-"，市价补单前缀 "ltm-mkt:<parentID>"。
func (r *OrderRepo) ListActiveByClientOIDPrefix(prefix string) ([]*OrderRecord, error) {
	rows, err := db.Query(`SELECT id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position
		FROM xt_orders WHERE client_oid LIKE $1 AND status IN ('NEW','PENDING','PARTIALLY_FILLED') ORDER BY created_at ASC`, prefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*OrderRecord
	for rows.Next() {
		var o OrderRecord
		if err := scanOrder(rows, &o); err != nil {
			return nil, err
		}
		result = append(result, &o)
	}
	return result, nil
}

func (r *OrderRepo) Update(o *OrderRecord) error {
	o.UpdatedAt = time.Now().UnixMilli()
	_, err := db.Exec(
		`UPDATE xt_orders SET symbol=$1, side=$2, order_type=$3, price=$4, stop_price=$5, quantity=$6, filled=$7, status=$8, exchange=$9, user_id=$10, client_oid=$11, exchange_order_id=$12, avg_fill_price=$13, market_type=$14, position_side=$15, leverage=$16, margin_mode=$17, tp_price=$18, sl_price=$19, close_position=$20 WHERE id=$21`,
		o.Symbol, o.Side, o.OrderType, o.Price, o.StopPrice, o.Quantity, o.Filled, o.Status, o.Exchange, o.UserID,
		o.ClientOID, o.ExchangeOrderID, o.AvgFillPrice, o.MarketType, o.PositionSide, o.Leverage, o.MarginMode, o.TPPrice, o.SLPrice, boolToInt(o.ClosePosition), o.ID,
	)
	return err
}

// Upsert 按主键 id 存在即更新、不存在即插入。
// 修正原 "Update 失败再 Create" 的伪 upsert：UPDATE 命中 0 行并不报错，
// 导致首写永远落不了库（OMS 订单只有经 handler/镜像绕行才有 DB 行）。
func (r *OrderRepo) Upsert(o *OrderRecord) error {
	if o.ID == "" {
		o.ID = fmt.Sprintf("ord-%d", time.Now().UnixMilli())
	}
	if o.CreatedAt == 0 {
		o.CreatedAt = time.Now().UnixMilli()
	}
	o.UpdatedAt = time.Now().UnixMilli()
	if o.Status == "" {
		o.Status = "NEW"
	}
	if o.Exchange == "" {
		o.Exchange = "BINANCE"
	}
	_, err := db.Exec(
		`INSERT INTO xt_orders (id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
		 ON CONFLICT(id) DO UPDATE SET symbol=excluded.symbol, side=excluded.side, order_type=excluded.order_type,
		 price=excluded.price, stop_price=excluded.stop_price, quantity=excluded.quantity, filled=excluded.filled,
		 status=excluded.status, exchange=excluded.exchange, user_id=excluded.user_id, client_oid=excluded.client_oid,
		 exchange_order_id=excluded.exchange_order_id, avg_fill_price=excluded.avg_fill_price, updated_at=excluded.updated_at, market_type=excluded.market_type,
		 position_side=excluded.position_side, leverage=excluded.leverage, margin_mode=excluded.margin_mode,
		 tp_price=excluded.tp_price, sl_price=excluded.sl_price, close_position=excluded.close_position`,
		o.ID, o.Symbol, o.Side, o.OrderType, o.Price, o.StopPrice, o.Quantity, o.Filled, o.Status, o.Exchange,
		o.UserID, o.ClientOID, o.ExchangeOrderID, o.AvgFillPrice, o.CreatedAt, o.UpdatedAt,
		o.MarketType, o.PositionSide, o.Leverage, o.MarginMode, o.TPPrice, o.SLPrice, boolToInt(o.ClosePosition),
	)
	return err
}

func (r *OrderRepo) Delete(id string) error {
	_, err := db.Exec("DELETE FROM xt_orders WHERE id=$1", id)
	return err
}

// ListRecent 返回 updated_at >= sinceMs 的订单（新→旧），偏差监控等扫描用。
func (r *OrderRepo) ListRecent(sinceMs int64, limit int) ([]*OrderRecord, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := db.Query(`SELECT id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position
		FROM xt_orders WHERE updated_at >= $1 ORDER BY updated_at DESC LIMIT $2`, sinceMs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*OrderRecord
	for rows.Next() {
		var o OrderRecord
		if err := scanOrder(rows, &o); err != nil {
			return nil, err
		}
		result = append(result, &o)
	}
	return result, nil
}

// ListFilledByClientOIDPrefix 返回 client_oid 带指定前缀的已成交订单（新→旧），
// 成交记录页按策略过滤用（sig:<策略id>:% 打标归属）。
func (r *OrderRepo) ListFilledByClientOIDPrefix(prefix, symbol string, limit int) ([]*OrderRecord, error) {
	q := `SELECT id, symbol, side, order_type, price, stop_price, quantity, filled, status, exchange, user_id, client_oid, exchange_order_id, avg_fill_price, created_at, updated_at, market_type, position_side, leverage, margin_mode, tp_price, sl_price, close_position
		FROM xt_orders WHERE client_oid LIKE $1 AND status='FILLED' AND filled>0 AND avg_fill_price>0`
	args := []any{prefix + "%"}
	next := 2
	if symbol != "" {
		q += fmt.Sprintf(" AND UPPER(symbol)=UPPER($%d)", next)
		args = append(args, symbol)
		next++
	}
	q += fmt.Sprintf(" ORDER BY updated_at DESC LIMIT $%d", next)
	args = append(args, limit)
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*OrderRecord
	for rows.Next() {
		var o OrderRecord
		if err := scanOrder(rows, &o); err != nil {
			return nil, err
		}
		result = append(result, &o)
	}
	return result, nil
}

// NetFilledByStrategy 汇总某策略的已成交净买量与入场侧 VWAP：
// signal 下单链路给订单打标 client_oid "sig:<策略配置id>:<nonce>"，
// 据此把成交归属到策略（orders 表无 strategy 列，Source 不落库）。
// 重启仓位重建用：净量 = Σ买入filled − Σ卖出filled，带符号——正=净多持仓、
// 负=净空持仓（合约空单先 SELL 开仓，2026-10-09 H1 片起支持空单重建，
// 此前负净额被钳到 0 丢弃）。VWAP 为持仓入场侧均价：净多取各买单
// avg_fill_price 加权、净空取各卖单加权（聚合兜底合成单档的开仓成本）。
// 无记录返回 0。
//
// 口径说明：本引擎策略均为"每循环单侧"持仓（CRA resolveContractSide 循环起点
// 选边、InPosition 期间不开新首单；MACD 单仓位），同一策略账本不存在多空同时
// 持仓，双边轧差后的符号即当前未平仓循环方向（dual 历史循环逐循环全平、互相
// 抵消为 0 不影响当前循环）。逐笔口径见 cra.replayFills（超量反向成交=翻向，
// 与本函数净额符号严格一致）。
func NetFilledByStrategy(strategyID, symbol string) (netQty, entryVWAP float64, err error) {
	prefix := "sig:" + strategyID + ":%"
	// 模拟盘重置基线（store.PaperResetAtMs）：重置账户会清空 paper 持仓，账本
	// 不随之清空——基线之前的 paper 成交一律不计入，两边从同一时刻重新记账；
	// live 成交（exchange<>paper）不受影响。
	q := `SELECT side, COALESCE(SUM(filled),0), COALESCE(SUM(filled*avg_fill_price),0)
		 FROM xt_orders WHERE client_oid LIKE $1 AND UPPER(symbol)=UPPER($2)
		 AND status='FILLED' AND filled>0 AND avg_fill_price>0`
	args := []any{prefix, symbol}
	if since := PaperResetAtMs(); since > 0 {
		q += fmt.Sprintf(` AND (COALESCE(exchange,'') <> 'paper' OR COALESCE(updated_at,0) >= $%d)`, len(args)+1)
		args = append(args, float64(since))
	}
	q += ` GROUP BY side`
	rows, err := db.Query(q, args...)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	var buyQty, sellQty, buyCost, sellCost float64
	for rows.Next() {
		var side string
		var qty, cost float64
		if err := rows.Scan(&side, &qty, &cost); err != nil {
			return 0, 0, err
		}
		switch strings.ToUpper(side) {
		case "BUY":
			buyQty, buyCost = qty, cost
		case "SELL":
			sellQty, sellCost = qty, cost
		}
	}
	netQty = buyQty - sellQty
	if netQty >= 0 {
		if buyQty > 0 {
			entryVWAP = buyCost / buyQty
		}
	} else if sellQty > 0 {
		entryVWAP = sellCost / sellQty
	}
	return netQty, entryVWAP, nil
}

// OrderFill 一笔已成交订单的重建视图（重启分档重建输入）。
// ClientOID 保留归属打标：G1 手动补仓单带 ":manual:" 中缀，策略侧重放时
// 据此恢复 Manual 档（手动补仓重启后依然不推自动阶梯）。
type OrderFill struct {
	Side         string  `json:"side"` // BUY | SELL
	Filled       float64 `json:"filled"`
	AvgFillPrice float64 `json:"avg_fill_price"`
	ClientOID    string  `json:"client_oid"`
	// UpdatedAt 成交落地时刻（Unix 毫秒，同 xt_orders.updated_at 口径）：
	// 供「在仓时长」按真实首笔成交起算，重启重建也不丢锚点。
	UpdatedAt float64 `json:"updated_at"`
}

// FilledOrdersByStrategy 按成交时间升序返回策略的已成交明细（归属口径同
// NetFilledByStrategy：client_oid "sig:<id>:" 打标 + FILLED + filled>0 +
// avg_fill_price>0）。CRA 分档持仓重启重建（尾单/首尾止盈的各档成本）用，
// 由策略侧重放（cra.RebuildLotsFromFills）。
func FilledOrdersByStrategy(strategyID, symbol string) ([]OrderFill, error) {
	prefix := "sig:" + strategyID + ":%"
	// 与 NetFilledByStrategy 同口径：按模拟盘重置基线过滤 paper 成交，保证
	// 分档重建（RebuildLotsFromFills）与聚合净额看到的是同一份成交。
	q := `SELECT side, filled, avg_fill_price, COALESCE(client_oid,''), COALESCE(updated_at,0) FROM xt_orders
		 WHERE client_oid LIKE $1 AND UPPER(symbol)=UPPER($2)
		 AND status='FILLED' AND filled>0 AND avg_fill_price>0`
	args := []any{prefix, symbol}
	if since := PaperResetAtMs(); since > 0 {
		q += fmt.Sprintf(` AND (COALESCE(o.exchange,'') <> 'paper' OR COALESCE(o.updated_at,0) >= $%d)`, len(args)+1)
		args = append(args, float64(since))
	}
	q += ` ORDER BY o.updated_at ASC, o.created_at ASC, o.id ASC`
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrderFill
	for rows.Next() {
		var f OrderFill
		if err := rows.Scan(&f.Side, &f.Filled, &f.AvgFillPrice, &f.ClientOID, &f.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// PaperPnLBreakdown 是策略模拟盘绩效的完整明细，供列表接口对齐前端单一持仓
// 快照模型（web/src/lib/positionMetrics.ts）。所有字段均来自成交账本逐笔计提，
// 不填任何估算值：资金费 paper 未结算，真实就是 0。
type PaperPnLBreakdown struct {
	NetQty     float64 // 净持仓（带符号，负数 = 净空）
	AvgCost    float64 // 账本平均成本
	Realized   float64 // 已平仓扣费后净额（平仓手续费归此）
	Unrealized float64 // 在仓扣费后净额（开仓手续费摊入此）
	TotalPnl   float64 // = Realized + Unrealized
	OpenFee    float64 // 开仓手续费合计
	CloseFee   float64 // 平仓手续费合计
	TotalFees  float64 // = OpenFee + CloseFee
	FundingFee float64 // paper 未结算，真实为 0
	HasTrades  bool    // 无成交记录时为 false
}

// StrategyPaperPnL 按成交账本（client_oid "sig:<id>:" 打标）用平均成本法逐笔
// 匹配，计算策略实例的模拟盘绩效。返回的 realized 为已平仓扣费后净额，
// unrealized 为在仓扣费后净额（开仓手续费摊入浮动），total 为两者合计。
// 手续费按 feeRate 双边计提（与 paper 账户结算同口径）；资金费 paper 暂未
// 结算，按 0 预留。
// allowShort=true（合约）时支持双向：SELL 开/加空、BUY 平空，盈亏按
// (开空价−价)×量计；现货策略保持净多口径，超出持仓的 SELL 被保护性忽略
// （对账/重建行防卖穿）。
// ok=false 表示无任何成交记录（调用方不应覆盖既有展示值）。
func StrategyPaperPnL(strategyID, symbol string, markPrice, feeRate float64, allowShort bool) (netQty, avgCost, realized, unrealized, totalPnl float64, ok bool) {
	n, a, r, u, t, _, _, has := strategyPaperPnL(strategyID, symbol, markPrice, feeRate, allowShort)
	return n, a, r, u, t, has
}

// StrategyPaperPnLBreakdown 返回与 StrategyPaperPnL 完全同口径的完整明细，
// 额外透出费用拆分，供列表接口补齐前端持仓快照的 total_fees / funding_fee。
func StrategyPaperPnLBreakdown(strategyID, symbol string, markPrice, feeRate float64, allowShort bool) PaperPnLBreakdown {
	n, a, r, u, t, openFee, closeFee, has := strategyPaperPnL(strategyID, symbol, markPrice, feeRate, allowShort)
	return PaperPnLBreakdown{
		NetQty: n, AvgCost: a, Realized: r, Unrealized: u, TotalPnl: t,
		OpenFee: openFee, CloseFee: closeFee, TotalFees: openFee + closeFee,
		FundingFee: 0, // paper 未结算，非估算值
		HasTrades:  has,
	}
}

// strategyPaperPnL 是唯一的账本计算核心（两个导出函数共用），保证列表接口
// 与绩效测试绝不出现两套口径。命名返回值额外带出 openFee / closeFee。
func strategyPaperPnL(strategyID, symbol string, markPrice, feeRate float64, allowShort bool) (netQty, avgCost, realized, unrealized, totalPnl, openFee, closeFee float64, ok bool) {
	prefix := "sig:" + strategyID + ":%"
	// 绩效口径同样受模拟盘重置基线约束：重置前的 paper 成交已不在账户里，
	// 其净持仓/已实现/手续费都不能再进 KPI（2026-11-28「幽灵仓位」实证）。
	// 手续费来源（2026-12-01 口径修正）：优先用交易所回填的真实佣金
	// （reconcile 把 userTrades.commission 写进 trades.fee，按 order_id 关联回来），
	// 只有查不到真实佣金（模拟盘 / 回填前）才按费率计提。此前一律用 0.1% 计提，
	// 实盘 taker 0.05% 被放大一倍，面板费用与交易所账单对不上。
	q := `SELECT o.side, o.filled, o.avg_fill_price, COALESCE(tf.fee, 0)
		FROM xt_orders o
		LEFT JOIN (SELECT order_id, SUM(fee) AS fee FROM trades GROUP BY order_id) tf ON tf.order_id = o.id
		WHERE o.client_oid LIKE $1 AND UPPER(o.symbol)=UPPER($2) AND o.status='FILLED' AND o.filled>0 AND o.avg_fill_price>0`
	args := []any{prefix, symbol}
	if since := PaperResetAtMs(); since > 0 {
		q += fmt.Sprintf(` AND (COALESCE(exchange,'') <> 'paper' OR COALESCE(updated_at,0) >= $%d)`, len(args)+1)
		args = append(args, float64(since))
	}
	q += ` ORDER BY updated_at ASC, created_at ASC, id ASC`
	rows, err := db.Query(q, args...)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, false
	}
	defer rows.Close()
	// 手续费分摊（2026-11-28 口径）：平仓手续费归已实现盈亏，开仓手续费归浮动盈亏。
	// 资金费当前 paper 未结算，按 0 预留；total = 已实现净额 + 浮动净额。
	// openFee / closeFee 为命名返回值（零值即 0），此处不重复声明。
	for rows.Next() {
		var side string
		var qty, price, orderFee float64
		if rows.Scan(&side, &qty, &price, &orderFee) != nil {
			return 0, 0, 0, 0, 0, 0, 0, false
		}
		// unitFee = 该笔成交的每单位手续费：有交易所实收佣金就用真实值，
		// 否则按 feeRate 计提（price × feeRate）。
		unitFee := price * feeRate
		if orderFee > 0 && qty > 0 {
			unitFee = orderFee / qty
		}
		ok = true
		switch strings.ToUpper(side) {
		case "BUY":
			if netQty < 0 && allowShort {
				// 平空：低价买回盈利。
				closeQty := qty
				if closeQty > -netQty {
					closeQty = -netQty
				}
				closeFee += unitFee * closeQty // 平仓费归已实现（真实佣金）
				realized += (avgCost - price) * closeQty
				netQty += closeQty
				if rest := qty - closeQty; rest > 0 {
					// 超出部分转为开多。
					openFee += unitFee * rest // 开仓费归浮动（真实佣金）
					newQty := netQty + rest
					avgCost = (avgCost*netQty + price*rest) / newQty
					netQty = newQty
				}
			} else {
				openFee += unitFee * qty // 开仓费归浮动（真实佣金）
				newQty := netQty + qty
				if newQty > 0 {
					avgCost = (avgCost*netQty + price*qty) / newQty
				}
				netQty = newQty
			}
		case "SELL":
			if netQty > 0 {
				sellQty := qty
				if sellQty > netQty {
					sellQty = netQty // 平仓量截断到现有多仓（现货防卖穿；合约超出部分转开空）
				}
				if sellQty > 0 {
					closeFee += unitFee * sellQty // 平仓费归已实现（真实佣金）
					realized += (price - avgCost) * sellQty
					netQty -= sellQty
				}
				if allowShort {
					if rest := qty - sellQty; rest > 0 {
						// 多余部分开空。
						openFee += unitFee * rest // 开仓费归浮动（真实佣金）
						newShort := -netQty + rest
						avgCost = (avgCost*(-netQty) + price*rest) / newShort
						netQty = -newShort
					}
				}
			} else if allowShort {
				// 开空/加空。
				openFee += unitFee * qty // 开仓费归浮动（真实佣金）
				newShort := -netQty + qty
				avgCost = (avgCost*(-netQty) + price*qty) / newShort
				netQty = -newShort
			}
			// 现货且无多仓：SELL 整笔忽略（无费、无仓位变化）。
		}
	}
	switch {
	case netQty > 1e-12 && markPrice > 0:
		unrealized = (markPrice - avgCost) * netQty
	case netQty < -1e-12 && markPrice > 0:
		unrealized = (avgCost - markPrice) * (-netQty) // 空单：价跌盈利
	}
	// 已实现/浮动均为扣费后净额；资金费预留 0。total = 已实现净额 + 浮动净额。
	realized -= closeFee
	unrealized -= openFee
	totalPnl = realized + unrealized
	return netQty, avgCost, realized, unrealized, totalPnl, openFee, closeFee, ok
}
