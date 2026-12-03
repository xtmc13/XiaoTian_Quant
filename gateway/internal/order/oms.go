package order

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/paper"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// ── Order Status State Machine ──

// ValidateTransition checks if a status transition is valid.
func ValidateTransition(from, to model.OrderStatus) error {
	for _, valid := range model.StatusTransitions[from] {
		if valid == to {
			return nil
		}
	}
	return fmt.Errorf("invalid transition: %s -> %s", from, to)
}

// ── Order Request ──

// Request is the input payload for order placement.
type Request struct {
	Symbol    string          `json:"symbol"`
	Side      model.OrderSide `json:"side"`
	OrderType model.OrderType `json:"order_type"`
	Price     float64         `json:"price"`
	StopPrice float64         `json:"stop_price,omitempty"`
	Quantity  float64         `json:"quantity"`
	Exchange  string          `json:"exchange"`
	UserID    uint64          `json:"user_id"`
	ClientOID string          `json:"client_oid,omitempty"`

	// ── Contract fields ──
	MarketType    model.MarketType   `json:"market_type,omitempty"`
	PositionSide  model.PositionSide `json:"position_side,omitempty"`
	Leverage      float64            `json:"leverage,omitempty"`
	MarginMode    model.MarginMode   `json:"margin_mode,omitempty"`
	TPPrice       float64            `json:"tp_price,omitempty"`
	SLPrice       float64            `json:"sl_price,omitempty"`
	ClosePosition bool               `json:"close_position,omitempty"`
	// ReduceOnly=true 表示减仓方向单（不新开仓），与 ClosePosition 同属降风险动作。
	ReduceOnly bool `json:"reduce_only,omitempty"`

	// ── AI 决策门（aigate） ──
	// Source 标记订单来源（"signal:<strategy>" 等）；空时由决策门从
	// ClientOID 前缀（"dca:botID" 等）推断，再兜底 "manual"。
	Source string `json:"source,omitempty"`
	// AIGateBypass=true 表示本单是条件单触发/高级引擎子单（TWAP/冰山等），
	// 父单的入场决策已审批过，子单不再重复过 AI 门。
	AIGateBypass bool `json:"ai_gate_bypass,omitempty"`

	// ── A2.2 limit-then-market ──
	// LimitTimeoutMs > 0 时启用：限价单超时未完全成交则撤剩余并市价补单。
	LimitTimeoutMs int64 `json:"limit_timeout_ms,omitempty"`
	// NoMarketFallback=true：限价超时只撤单、不市价补。回踩挂单模式用它——
	// 没等到回踩就放弃这次信号，绝不追价（追价等于把 maker 变 taker）。
	NoMarketFallback bool `json:"no_market_fallback,omitempty"`
}

func (r *Request) Validate() error {
	if r.Symbol == "" {
		return fmt.Errorf("symbol is required")
	}
	if r.Side != model.SideBuy && r.Side != model.SideSell {
		return fmt.Errorf("invalid side: %s", r.Side)
	}
	if r.Quantity <= 0 {
		return fmt.Errorf("quantity must be positive")
	}
	if r.OrderType == model.TypeLimit && r.Price <= 0 {
		return fmt.Errorf("limit order requires a positive price")
	}
	if r.OrderType == "" {
		r.OrderType = model.TypeLimit
	}
	if r.Exchange == "" {
		r.Exchange = "paper"
	}
	if r.LimitTimeoutMs < 0 {
		return fmt.Errorf("limit_timeout_ms must be >= 0")
	}
	if r.LimitTimeoutMs > 0 && r.OrderType != model.TypeLimit {
		return fmt.Errorf("limit_timeout_ms only applies to limit orders")
	}
	return nil
}

// ── Order Manager ──

// OrderManager coordinates the full order lifecycle.
type OrderManager struct {
	orders   map[string]*model.OrderData
	orderMu  sync.RWMutex
	orderSeq int64

	// Pipeline hooks (set during integration)
	RiskCheck        func(req *Request) error
	LockBalance      func(req *Request) error
	UnlockBalance    func(order *model.OrderData)
	SubmitToExchange func(order *model.OrderData) (map[string]any, error)
	CancelOnExchange func(order *model.OrderData) error
	OnOrderUpdate    func(order *model.OrderData)

	// ── AI 决策门钩子（aigate 包生产实现，见 app.Context.wireOrderManager）──
	// AIGateCheck 在 RiskCheck 之后、LockBalance 之前调用，仅评估入场单
	// （出场/止损/引擎子单在门内直接放行）。返回 decisionID（空=未评估），
	// error 非空表示 AI 拦截。nil 时完全跳过（零开销）。
	AIGateCheck func(req *Request) (string, error)
	// AIGateOutcome 在订单终态后回写决策记录的 order_id 与成交结果。nil 跳过。
	AIGateOutcome func(decisionID, orderID string, executed bool)

	// Rate limiting
	rateLimitBurst int
	rateWindowMs   int64
	lastOrderTime  int64
}

var (
	instance     *OrderManager
	instanceOnce sync.Once
)

// GetOrderManager returns the global order manager instance.
func GetOrderManager() *OrderManager {
	instanceOnce.Do(func() {
		instance = &OrderManager{
			orders:         make(map[string]*model.OrderData),
			rateLimitBurst: 10,
			rateWindowMs:   100,
		}
	})
	return instance
}

// PlaceOrder processes a new order request through the full pipeline.
func (om *OrderManager) PlaceOrder(req *Request) (*model.OrderData, error) {
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("validation: %w", err)
	}

	// 模拟盘账户开关：paper 单在此统一拦截（手动下单/机器人/网格/条件单
	// 全部经本入口，停用后一律拒绝；撤单与查询不受影响）
	if (req.Exchange == "" || strings.EqualFold(req.Exchange, "paper")) && !paper.GetPaperExchange().IsEnabled() {
		return nil, fmt.Errorf("模拟盘账户已停用，请在资产页开启后再下单")
	}

	// Rate check
	if !om.checkRateLimit() {
		return nil, fmt.Errorf("rate limit exceeded")
	}

	// Create order
	order := &model.OrderData{
		ID:        om.generateID(),
		Symbol:    req.Symbol,
		Side:      req.Side,
		OrderType: req.OrderType,
		Price:     req.Price,
		StopPrice: req.StopPrice,
		Quantity:  req.Quantity,
		Status:    model.StatusCreated,
		Exchange:  req.Exchange,
		UserID:    req.UserID,
		ClientOID: req.ClientOID,
		CreatedAt: time.Now().UnixMilli(),
		UpdatedAt: time.Now().UnixMilli(),

		// ── Contract fields ──
		MarketType:    req.MarketType,
		PositionSide:  req.PositionSide,
		Leverage:      req.Leverage,
		MarginMode:    req.MarginMode,
		TPPrice:       req.TPPrice,
		SLPrice:       req.SLPrice,
		ClosePosition: req.ClosePosition,
	}

	// Risk check
	if om.RiskCheck != nil {
		if err := om.RiskCheck(req); err != nil {
			order.Status = model.StatusRejected
			om.storeOrder(order)
			om.fireOrderUpdate(order)
			return order, fmt.Errorf("risk check: %w", err)
		}
	}

	// AI 决策门（入场单强制审批；出场/止损/引擎子单在门内直接放行；
	// provider 故障 fail-open）。被拒按风控拒绝同口径：REJECTED 落库。
	var gateDecisionID string
	if om.AIGateCheck != nil {
		id, err := om.AIGateCheck(req)
		if err != nil {
			order.Status = model.StatusRejected
			om.storeOrder(order)
			om.fireOrderUpdate(order)
			if id != "" && om.AIGateOutcome != nil {
				om.AIGateOutcome(id, order.ID, false)
			}
			return order, fmt.Errorf("ai gate: %w", err)
		}
		gateDecisionID = id
	}

	// Lock balance
	if om.LockBalance != nil {
		if err := om.LockBalance(req); err != nil {
			order.Status = model.StatusRejected
			om.storeOrder(order)
			om.fireOrderUpdate(order)
			om.reportGateOutcome(gateDecisionID, order.ID, false)
			return order, fmt.Errorf("balance lock: %w", err)
		}
	}

	order.Status = model.StatusPending
	om.storeOrder(order)

	// Submit to exchange
	if om.SubmitToExchange != nil {
		result, err := om.SubmitToExchange(order)
		if err != nil {
			order.Status = model.StatusRejected
			order.UpdatedAt = time.Now().UnixMilli()
			om.storeOrder(order)
			// 拒单必须让策略层可见：signal 策略在信号发出时即乐观记账
			// （inPosition=true），收不到拒单会永久"虚持仓"
			// （2026-10-01 实证：-2010 余额不足单被拒后引擎仍自认持仓）。
			om.fireOrderUpdate(order)
			if om.UnlockBalance != nil {
				om.UnlockBalance(order)
			}
			om.reportGateOutcome(gateDecisionID, order.ID, false)
			return order, fmt.Errorf("exchange submit: %w", err)
		}

		// Update from exchange response
		if id, ok := result["order_id"].(string); ok {
			order.ID = id
		}
		// 交易所侧订单号（成交恢复/reconcile 查询用）：float64 兼容，
		// 由 finalizeLiveSubmitResult 规整为字符串放入 exchange_order_id。
		if exID, ok := result["exchange_order_id"].(string); ok {
			order.ExchangeOrderID = exID
		}
		if status, ok := result["status"].(string); ok {
			order.Status = model.OrderStatus(status)
		}
		if filled, ok := result["filled"].(float64); ok {
			order.Filled = filled
		}
	}

	order.UpdatedAt = time.Now().UnixMilli()
	om.storeOrder(order)
	om.reportGateOutcome(gateDecisionID, order.ID, order.Status == model.StatusFilled)

	// Register conditional orders (TP/SL/Stop-Limit) with the conditional engine
	if order.TPPrice > 0 || order.SLPrice > 0 {
		GetConditionalEngine().RegisterTPSL(order, order.TPPrice, order.SLPrice)
	}
	if order.OrderType == model.TypeStopLossLimit || order.OrderType == model.TypeTakeProfitLimit {
		if order.StopPrice > 0 {
			GetConditionalEngine().RegisterStopLimit(order, order.StopPrice)
		}
	}

	// Handle advanced order types (Iceberg, TWAP, VWAP)
	if order.OrderType == model.TypeIceberg || order.OrderType == model.TypeTWAP || order.OrderType == model.TypeVWAP {
		return om.handleAdvancedOrder(order)
	}

	if om.OnOrderUpdate != nil {
		om.OnOrderUpdate(order)
	}

	return order, nil
}

// handleAdvancedOrder delegates iceberg/TWAP/VWAP orders to the advanced order engine.
func (om *OrderManager) handleAdvancedOrder(order *model.OrderData) (*model.OrderData, error) {
	ae := GetAdvancedOrderEngine()
	var advOrd *AdvancedOrder
	var err error

	switch order.OrderType {
	case model.TypeIceberg:
		// Default: 10% visible, slice = visible amount
		visibleQty := order.Quantity * 0.1
		sliceSize := visibleQty
		advOrd, err = ae.SubmitIceberg(order, visibleQty, sliceSize)
	case model.TypeTWAP:
		advOrd, err = ae.SubmitTWAP(order, 60000, 10) // 1 min, 10 slices
	case model.TypeVWAP:
		advOrd, err = ae.SubmitVWAP(order, 60000, 10) // 1 min, 10 slices
	}

	if err != nil {
		order.Status = model.StatusRejected
		om.storeOrder(order)
		return order, fmt.Errorf("advanced order: %w", err)
	}

	order.Status = model.StatusNew
	om.storeOrder(order)

	// Link the advanced order ID
	order.ClientOID = advOrd.ID

	return order, nil
}

// CancelOrder cancels an active order.
func (om *OrderManager) CancelOrder(orderID, symbol string) (*model.OrderData, error) {
	om.orderMu.RLock()
	current, ok := om.orders[orderID]
	var order model.OrderData
	if ok {
		order = *current
	}
	om.orderMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("order %s not found", orderID)
	}
	if order.IsDone() {
		return nil, fmt.Errorf("order %s already %s", orderID, order.Status)
	}

	// Try to cancel on exchange if applicable
	if om.CancelOnExchange != nil {
		if err := om.CancelOnExchange(&order); err != nil {
			return nil, fmt.Errorf("exchange cancel: %w", err)
		}
	}

	om.orderMu.Lock()
	current, ok = om.orders[orderID]
	if !ok {
		om.orderMu.Unlock()
		return nil, fmt.Errorf("order %s not found", orderID)
	}
	if current.IsDone() {
		status := current.Status
		om.orderMu.Unlock()
		return nil, fmt.Errorf("order %s already %s", orderID, status)
	}
	order = *current
	order.Status = model.StatusCancelled
	order.UpdatedAt = time.Now().UnixMilli()
	om.storeOrderLocked(&order)
	unlockBalance := om.UnlockBalance
	onOrderUpdate := om.OnOrderUpdate
	om.orderMu.Unlock()

	if unlockBalance != nil {
		unlockBalance(&order)
	}
	if onOrderUpdate != nil {
		onOrderUpdate(&order)
	}

	return &order, nil
}

// GetOrder returns an order by ID.
func (om *OrderManager) GetOrder(orderID string) *model.OrderData {
	om.orderMu.RLock()
	defer om.orderMu.RUnlock()
	return om.orders[orderID]
}

// GetOpenOrders returns all active orders, optionally filtered by symbol.
func (om *OrderManager) GetOpenOrders(symbol string) []*model.OrderData {
	om.orderMu.RLock()
	defer om.orderMu.RUnlock()
	var result []*model.OrderData
	for _, o := range om.orders {
		if o.IsActive() && (symbol == "" || o.Symbol == symbol) {
			result = append(result, o)
		}
	}
	return result
}

// GetOrderHistory returns terminal orders.
func (om *OrderManager) GetOrderHistory(symbol string, limit int) []*model.OrderData {
	om.orderMu.RLock()
	defer om.orderMu.RUnlock()
	var result []*model.OrderData
	for _, o := range om.orders {
		if o.IsDone() && (symbol == "" || o.Symbol == symbol) {
			result = append(result, o)
		}
	}
	// Sort by updated_at descending
	for i := 0; i < len(result); i++ {
		for j := i + 1; j < len(result); j++ {
			if result[j].UpdatedAt > result[i].UpdatedAt {
				result[i], result[j] = result[j], result[i]
			}
		}
	}
	if limit > 0 && len(result) > limit {
		result = result[:limit]
	}
	return result
}

// ── Event Handling ──

// HandleOrderUpdate processes an order update from external sources (e.g., WebSocket).
func (om *OrderManager) HandleOrderUpdate(orderData *model.OrderData) {
	om.orderMu.Lock()
	existing, ok := om.orders[orderData.ID]
	if ok {
		*existing = *orderData
	} else {
		om.orders[orderData.ID] = orderData
	}
	om.orderMu.Unlock()

	if om.OnOrderUpdate != nil {
		om.OnOrderUpdate(orderData)
	}
}

// RecordFill 回写撮合引擎成交（paper LIMIT 挂单被后续对手单/模拟做市单成交的场景）。
// filledQty/avgPrice 为累计语义（非增量）：重复或乱序事件收敛到最新累计值，天然幂等；
// 已终态（撤/拒/过期）的订单不回写——撤单与成交竞态时撤单赢。
// 状态/数量实际变化时触发 OnOrderUpdate（走与主动成交相同的组合更新管线）。
func (om *OrderManager) RecordFill(orderID string, filledQty, avgPrice float64) error {
	_, err := om.RecordFillIfActive(orderID, filledQty, avgPrice)
	return err
}

// RecordFillIfActive atomically applies cumulative fill data and reports whether
// the order changed. The boolean lets external fill loops avoid settling the same
// order again after a cancellation or a duplicate fill event.
func (om *OrderManager) RecordFillIfActive(orderID string, filledQty, avgPrice float64) (bool, error) {
	if filledQty <= 0 {
		return false, fmt.Errorf("filled qty must be positive")
	}
	om.orderMu.Lock()
	ord, ok := om.orders[orderID]
	if !ok {
		om.orderMu.Unlock()
		return false, fmt.Errorf("order %s not found", orderID)
	}
	if ord.Status == model.StatusCancelled || ord.Status == model.StatusRejected ||
		ord.Status == model.StatusExpired {
		om.orderMu.Unlock()
		return false, nil
	}
	if filledQty <= ord.Filled {
		om.orderMu.Unlock()
		return false, nil // 重复/旧事件：幂等跳过，不回退
	}
	if filledQty > ord.Quantity {
		filledQty = ord.Quantity // 防御：不得超成
	}

	updated := *ord
	updated.Filled = filledQty
	if avgPrice > 0 {
		updated.AvgFillPrice = avgPrice
	}
	if updated.Filled >= updated.Quantity {
		updated.Status = model.StatusFilled
	} else {
		updated.Status = model.StatusPartiallyFilled
	}
	updated.UpdatedAt = time.Now().UnixMilli()
	om.storeOrderLocked(&updated)
	onOrderUpdate := om.OnOrderUpdate
	om.orderMu.Unlock()

	if onOrderUpdate != nil {
		onOrderUpdate(&updated)
	}
	return true, nil
}

// ── Internal ──

// reportGateOutcome 回写 AI 决策的成交结果（decisionID 为空或钩子未设置时跳过）。
func (om *OrderManager) reportGateOutcome(decisionID, orderID string, executed bool) {
	if decisionID == "" || om.AIGateOutcome == nil {
		return
	}
	om.AIGateOutcome(decisionID, orderID, executed)
}

// fireOrderUpdate 订单状态翻转后广播给订阅者（REJECTED 也必须可达——
// signal 策略靠订单更新回滚乐观记账/确认成交）。
func (om *OrderManager) fireOrderUpdate(o *model.OrderData) {
	if om.OnOrderUpdate != nil {
		om.OnOrderUpdate(o)
	}
}

func (om *OrderManager) storeOrder(order *model.OrderData) {
	om.orderMu.Lock()
	defer om.orderMu.Unlock()
	om.storeOrderLocked(order)
}

func (om *OrderManager) storeOrderLocked(order *model.OrderData) {
	// Make a copy
	copy_ := *order
	if current := om.orders[order.ID]; current != nil {
		if current.Filled > copy_.Filled {
			copy_.Filled = current.Filled
			copy_.AvgFillPrice = current.AvgFillPrice
		}
		if current.IsDone() {
			copy_.Status = current.Status
		} else if current.Status == model.StatusPartiallyFilled &&
			(copy_.Status == model.StatusCreated || copy_.Status == model.StatusPending || copy_.Status == model.StatusNew) {
			copy_.Status = model.StatusPartiallyFilled
		} else if copy_.Filled > current.Filled && copy_.Filled < copy_.Quantity &&
			(copy_.Status == model.StatusCreated || copy_.Status == model.StatusPending || copy_.Status == model.StatusNew) {
			copy_.Status = model.StatusPartiallyFilled
		}
	}
	*order = copy_
	om.orders[order.ID] = &copy_

	// Persist to database via OrderRepo (upsert pattern)
	rec := &store.OrderRecord{
		ID:              copy_.ID,
		Symbol:          copy_.Symbol,
		Side:            string(copy_.Side),
		OrderType:       string(copy_.OrderType),
		Price:           copy_.Price,
		StopPrice:       copy_.StopPrice,
		Quantity:        copy_.Quantity,
		Filled:          copy_.Filled,
		Status:          string(copy_.Status),
		Exchange:        copy_.Exchange,
		UserID:          copy_.UserID,
		ClientOID:       copy_.ClientOID,
		ExchangeOrderID: copy_.ExchangeOrderID,
		AvgFillPrice:    copy_.AvgFillPrice,
		CreatedAt:       copy_.CreatedAt,
		UpdatedAt:       copy_.UpdatedAt,
		MarketType:      string(copy_.MarketType),
		PositionSide:    string(copy_.PositionSide),
		Leverage:        copy_.Leverage,
		MarginMode:      string(copy_.MarginMode),
		TPPrice:         copy_.TPPrice,
		SLPrice:         copy_.SLPrice,
		ClosePosition:   copy_.ClosePosition,
	}

	// 首写插入、状态翻转更新，一次调用完成（原 Update 命中 0 行不报错，
	// 首写永远落不了库）。
	_ = store.GetOrderRepo().Upsert(rec)
}

// recordToOrder 把持久化订单记录反向映射为内存订单对象。
func recordToOrder(rec *store.OrderRecord) *model.OrderData {
	return &model.OrderData{
		ID:              rec.ID,
		Symbol:          rec.Symbol,
		Side:            model.OrderSide(rec.Side),
		OrderType:       model.OrderType(rec.OrderType),
		Price:           rec.Price,
		StopPrice:       rec.StopPrice,
		Quantity:        rec.Quantity,
		Filled:          rec.Filled,
		Status:          model.OrderStatus(rec.Status),
		Exchange:        rec.Exchange,
		UserID:          rec.UserID,
		ClientOID:       rec.ClientOID,
		ExchangeOrderID: rec.ExchangeOrderID,
		AvgFillPrice:    rec.AvgFillPrice,
		CreatedAt:       rec.CreatedAt,
		UpdatedAt:       rec.UpdatedAt,
		MarketType:      model.MarketType(rec.MarketType),
		PositionSide:    model.PositionSide(rec.PositionSide),
		Leverage:        rec.Leverage,
		MarginMode:      model.MarginMode(rec.MarginMode),
		TPPrice:         rec.TPPrice,
		SLPrice:         rec.SLPrice,
		ClosePosition:   rec.ClosePosition,
	}
}

// RestoreActiveOrders 从持久化仓库重建重启前仍处中间态的 paper 挂单到内存。
//
// 安全边界：仅重建本地 paper 撮合订单（账本与挂单都在本机，可完整恢复）；
// live 交易所挂单以交易所侧真实状态为准，不在本地盲目重建，留给对账流程校正。
// 恢复只回填内存视图，不重复触发余额锁/解锁与下单 ACK（账本由 RestorePaperAccount
// 独立恢复）。返回实际重建的 paper 挂单数量。
func (om *OrderManager) RestoreActiveOrders() int {
	recs, err := store.GetOrderRepo().ListActive()
	if err != nil {
		return 0
	}
	om.orderMu.Lock()
	defer om.orderMu.Unlock()
	n := 0
	for _, rec := range recs {
		// live/外部交易所挂单不在本地重建。
		if rec.Exchange != "" && !strings.EqualFold(rec.Exchange, "paper") {
			continue
		}
		ord := recordToOrder(rec)
		if !ord.IsActive() {
			continue
		}
		if om.orders[ord.ID] != nil {
			continue // 内存已有，不覆盖
		}
		om.orders[ord.ID] = ord
		n++
	}
	return n
}

func (om *OrderManager) generateID() string {
	om.orderMu.Lock()
	defer om.orderMu.Unlock()
	om.orderSeq++
	return fmt.Sprintf("ord-%d-%d", time.Now().UnixMilli(), om.orderSeq)
}

func (om *OrderManager) checkRateLimit() bool {
	now := time.Now().UnixMilli()
	om.orderMu.Lock()
	defer om.orderMu.Unlock()

	if now-om.lastOrderTime < om.rateWindowMs {
		om.orderSeq++
		if om.orderSeq > int64(om.rateLimitBurst) {
			return false
		}
	} else {
		om.orderSeq = 0
	}
	om.lastOrderTime = now
	return true
}

// ActiveOrderCount returns the number of active orders.
func (om *OrderManager) ActiveOrderCount() int {
	om.orderMu.RLock()
	defer om.orderMu.RUnlock()
	count := 0
	for _, o := range om.orders {
		if o.IsActive() {
			count++
		}
	}
	return count
}
