package service

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/adapter"
	"github.com/xiaotian-quant/gateway/internal/order"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// MatchingService provides order matching across multiple symbols.
// Engines are created via adapter.NewEngine: when MATCHING_ENDPOINT is set the
// gateway reaches the standalone Rust matching service over gRPC; otherwise it
// falls back to the local pure-Go engine. The legacy Rust CGo bridge is an
// opt-in build-tag variant and is not part of the default build.
type MatchingService struct {
	engines map[string]adapter.Engine
	mu      sync.RWMutex

	// simOrderIDs 记录每个 symbol 最近一轮模拟做市单的引擎订单 id。
	// SimulateTrading 每轮先撤旧单再挂新单——修复旧实现每 3s 叠加 4 张
	// 限价单导致盘口（及 WS 订阅）无限堆积重复展示的问题。
	simOrderIDs   map[string][]uint64
	simOrderIDsMu sync.Mutex

	// orderIDs 是 store 订单号 → 引擎订单号的内部登记簿（C2.2）：
	// OMS 是订单唯一事实源，撮合镜像不再回写展示层（legacy store），
	// 撤单时按登记簿找到引擎单号撤引擎单。
	orderIDs   map[string]uint64
	orderIDsMu sync.Mutex
	orderSeq   uint64

	// engineToStoreIDs 是反向登记簿（C2.3）：symbol → 引擎订单号 → OMS 订单号。
	// 挂单（maker）被后续对手单/模拟做市单撮合成交时，按它找到 OMS 事实源订单
	// 回写 FILLED/均价/数量——否则 paper LIMIT 单成交后 OMS 里仍挂 NEW。
	engineToStoreIDs map[string]map[uint64]string

	// baseFilled 记录重启恢复挂单在崩溃前的历史已成交基数（store 订单号 → 已成交量）。
	// 引擎内重建新单 Filled 从 0 起算，成交回调推送的是引擎内累计量；回写 OMS 时
	// 需叠加历史基数，否则会被 RecordFill 的幂等保护（filledQty <= ord.Filled）跳过，
	// 部分成交单的后续新成交将回写不上。
	baseFilled map[string]float64

	balanceProvider adapter.BalanceProvider
}

var (
	matchSvc     *MatchingService
	matchSvcOnce sync.Once
)

// dataFeedHTTPClient has a short timeout so the background simulated-trading
// feed skips a cycle quickly when the network is unreachable.
var dataFeedHTTPClient = &http.Client{Timeout: 3 * time.Second}

// GetMatchingService returns the singleton matching service.
func GetMatchingService() *MatchingService {
	matchSvcOnce.Do(func() {
		matchSvc = &MatchingService{
			engines:          make(map[string]adapter.Engine),
			simOrderIDs:      make(map[string][]uint64),
			orderIDs:         make(map[string]uint64),
			engineToStoreIDs: make(map[string]map[uint64]string),
			baseFilled:       make(map[string]float64),
		}
	})
	return matchSvc
}

// SetBalanceProvider 给引擎注入资金校验（生产由 app 上下文接上层账本）。
// 已创建的引擎同步注入；引擎在构建时也会继承（见 GetEngine）。
func (ms *MatchingService) SetBalanceProvider(p adapter.BalanceProvider) {
	ms.mu.Lock()
	ms.balanceProvider = p
	engs := make([]adapter.Engine, 0, len(ms.engines))
	for _, e := range ms.engines {
		engs = append(engs, e)
	}
	ms.mu.Unlock()
	for _, e := range engs {
		e.SetBalanceProvider(p)
	}
}

// GetEngine returns or creates an engine for a symbol.
func (ms *MatchingService) GetEngine(symbol string) adapter.Engine {
	ms.mu.RLock()
	eng, ok := ms.engines[symbol]
	ms.mu.RUnlock()
	if ok {
		return eng
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	// Double-check
	if eng, ok = ms.engines[symbol]; ok {
		return eng
	}
	eng = adapter.NewEngine(symbol)
	if ms.balanceProvider != nil {
		eng.SetBalanceProvider(ms.balanceProvider)
	}
	// C2.3：成交回写钩子，挂单成交后回写 OMS 事实源（handler 闭包捕获 symbol）。
	eng.SetOnFill(func(orderID uint64, filledQty, avgPrice float64) {
		ms.handleEngineFill(symbol, orderID, filledQty, avgPrice)
	})
	ms.engines[symbol] = eng
	return eng
}

// handleEngineFill 引擎成交回调：把 maker 侧的累计成交回写 OMS。
// taker 侧在下单当下已由 OMS 提交结果回写（且此刻反向登记簿尚未登记 taker，
// 天然跳过），这里只处理引擎里已登记的挂单。引擎锁内触发，OMS 写库/事件较重，
// 异步化防引擎锁长占与重入死锁；累计量语义 + RecordFill 幂等，乱序收敛。
func (ms *MatchingService) handleEngineFill(symbol string, engineOrderID uint64, filledQty, avgPrice float64) {
	ms.orderIDsMu.Lock()
	storeOrderID := ms.engineToStoreIDs[symbol][engineOrderID]
	baseFilled := ms.baseFilled[storeOrderID]
	ms.orderIDsMu.Unlock()
	if storeOrderID == "" {
		return // 模拟做市单/未登记引擎单：不回写
	}
	om := order.GetOrderManager()
	if om.GetOrder(storeOrderID) == nil {
		return // 非 OMS 订单（内部铸造的 mord- 号）：无事实源可回写
	}
	// filledQty 是引擎内累计量（重建单从 0 起算）；叠加崩溃前的历史基数得到 OMS 口径累计量。
	writeback := baseFilled + filledQty
	go func() {
		if err := om.RecordFill(storeOrderID, writeback, avgPrice); err != nil {
			log.Printf("[Matching] fill write-back to OMS failed: order=%s err=%v", storeOrderID, err)
		}
	}()
}

// PlaceOrder places an order and matches it against the book.
// storeOrderID 为展示层事实源（OMS）订单号；为空时内部铸造 "mord-" 前缀号。
// C2.2：撮合镜像不再回写 legacy store（修复 paper LIMIT 单重复展示），
// store 订单号 → 引擎订单号 的映射由内存登记簿维护，供撤单查找。
func (ms *MatchingService) PlaceOrder(symbol, side, orderType string, price, quantity float64, userID uint64, storeOrderID string) (map[string]any, error) {
	eng := ms.GetEngine(symbol)
	result, err := eng.SubmitOrder(side, orderType, price, quantity, userID)
	if err != nil {
		return nil, err
	}

	engineOrderID, _ := result["order_id"].(uint64)
	if storeOrderID == "" {
		ms.orderIDsMu.Lock()
		ms.orderSeq++
		storeOrderID = fmt.Sprintf("mord-%d-%d", time.Now().UnixMilli(), ms.orderSeq)
		ms.orderIDsMu.Unlock()
	}
	ms.orderIDsMu.Lock()
	ms.orderIDs[storeOrderID] = engineOrderID
	if ms.engineToStoreIDs[symbol] == nil {
		ms.engineToStoreIDs[symbol] = make(map[uint64]string)
	}
	ms.engineToStoreIDs[symbol][engineOrderID] = storeOrderID
	ms.orderIDsMu.Unlock()

	result["store_order_id"] = storeOrderID
	return result, nil
}

// RestoreActiveOrders 从 OMS 内存活动单重建本地 paper 限价挂单到撮合簿并恢复登记簿。
//
// 须在 OrderManager.RestoreActiveOrders() 之后调用（OMS 内存已回填中间态挂单），
// 且应在资金校验 provider 注入之后，以便重建单同样走余额/持仓校验。
//
// 安全边界（与 OMS 恢复口径对齐）：
//   - 仅重建本地 paper 挂单；live/外部交易所单以交易所侧状态为准，不在本地盲目重建。
//   - 仅重挂限价 resting 单；市价/止损/条件单重启后不进撮合簿（市价单本就不留存）。
//   - 剩余量（Quantity - Filled）<= 0 的单跳过。
//
// 部分成交单以剩余量挂入引擎，崩溃前已成交部分记入 baseFilled，后续成交回写时叠加基数，
// 避免被 OMS 幂等保护跳过。返回实际挂回引擎簿的订单数。
func (ms *MatchingService) RestoreActiveOrders() int {
	om := order.GetOrderManager()
	open := om.GetOpenOrders("")
	n := 0
	for _, ord := range open {
		if ord.Exchange != "" && !strings.EqualFold(ord.Exchange, "paper") {
			continue
		}
		side := strings.ToLower(string(ord.Side))
		otype := strings.ToLower(string(ord.OrderType))
		if side != "buy" && side != "sell" {
			continue
		}
		if otype != "limit" {
			continue
		}
		remaining := ord.Quantity - ord.Filled
		if remaining <= 0 || ord.Price <= 0 {
			continue
		}

		eng := ms.GetEngine(ord.Symbol)
		result, err := eng.SubmitOrder(side, otype, ord.Price, remaining, ord.UserID)
		if err != nil {
			log.Printf("[Matching] restore order %s (%s) to book failed: %v", ord.ID, ord.Symbol, err)
			continue
		}
		engineOrderID, _ := result["order_id"].(uint64)

		ms.orderIDsMu.Lock()
		ms.orderIDs[ord.ID] = engineOrderID
		if ms.engineToStoreIDs[ord.Symbol] == nil {
			ms.engineToStoreIDs[ord.Symbol] = make(map[uint64]string)
		}
		ms.engineToStoreIDs[ord.Symbol][engineOrderID] = ord.ID
		ms.baseFilled[ord.ID] = ord.Filled
		ms.orderIDsMu.Unlock()

		// 兜底：重建单挂入瞬间若立即成交（对手有 demo 流动性或价格穿越），响应 fills
		// 携带本单引擎内累计量；登记簿在 SubmitOrder 返回后才建立，首轮 onFill 回调
		// 可能跳过，这里从响应里补回写本单成交。
		ms.writebackRestoreFill(ord.ID, engineOrderID, result)
		n++
	}
	if n > 0 {
		log.Printf("[Matching] restored %d active paper limit orders into matching book", n)
	}
	return n
}

// writebackRestoreFill 回写重建单挂入瞬间的即时成交（首轮 onFill 因登记簿尚未建立可能被跳过）。
func (ms *MatchingService) writebackRestoreFill(storeOrderID string, engineOrderID uint64, result map[string]any) {
	fills, _ := result["fills"].([]any)
	for _, f := range fills {
		fill, ok := f.(map[string]any)
		if !ok {
			continue
		}
		id, _ := fill["order_id"].(uint64)
		if id != engineOrderID {
			continue
		}
		filledQty, _ := fill["filled_qty"].(float64)
		avgPrice, _ := fill["avg_price"].(float64)
		if filledQty <= 0 {
			continue
		}
		ms.orderIDsMu.Lock()
		base := ms.baseFilled[storeOrderID]
		ms.orderIDsMu.Unlock()
		om := order.GetOrderManager()
		if om.GetOrder(storeOrderID) == nil {
			continue
		}
		if err := om.RecordFill(storeOrderID, base+filledQty, avgPrice); err != nil {
			log.Printf("[Matching] restore fill write-back failed: order=%s err=%v", storeOrderID, err)
		}
		return
	}
}

// CancelOrder cancels an order by store order ID.
// 引擎里没有该单（重启后登记簿丢失/纯展示层单）时不算错误：
// 继续把展示层事实源置 CANCELLED，找不到记录则容忍。
func (ms *MatchingService) CancelOrder(symbol string, storeOrderID string) error {
	ms.orderIDsMu.Lock()
	engineID, ok := ms.orderIDs[storeOrderID]
	if ok {
		delete(ms.orderIDs, storeOrderID)
		delete(ms.engineToStoreIDs[symbol], engineID)
		delete(ms.baseFilled, storeOrderID)
	}
	ms.orderIDsMu.Unlock()

	if !ok {
		// 兼容修复前落库的镜像记录（engine_order_id 在 legacy store 里）。
		if order := store.GetOrderByID(storeOrderID); order != nil {
			if id, ok2 := order["engine_order_id"].(uint64); ok2 && id > 0 {
				engineID, ok = id, true
			}
		}
	}

	if ok {
		eng := ms.GetEngine(symbol)
		if err := eng.CancelOrder(engineID); err != nil {
			return err
		}
	}

	// 展示层事实源（OMS/xt_orders）同步置 CANCELLED；镜像已不落库，
	// 纯引擎单/已清理记录查不到不算错误。
	_ = store.CancelOrder(storeOrderID)
	return nil
}

// RemoveOrderFromBook removes the internal resting order without changing its
// OMS state. The paper price-feed matcher uses this after it fills an order.
func (ms *MatchingService) RemoveOrderFromBook(symbol, storeOrderID string) error {
	ms.orderIDsMu.Lock()
	engineID, ok := ms.orderIDs[storeOrderID]
	if ok {
		delete(ms.orderIDs, storeOrderID)
		delete(ms.engineToStoreIDs[symbol], engineID)
		delete(ms.baseFilled, storeOrderID)
	}
	ms.orderIDsMu.Unlock()
	if !ok {
		return nil
	}

	if err := ms.GetEngine(symbol).CancelOrder(engineID); err != nil &&
		!strings.Contains(err.Error(), "not found") &&
		!strings.Contains(err.Error(), "already filled") {
		return err
	}
	return nil
}

// GetOrderBook returns the order book snapshot for a symbol.
func (ms *MatchingService) GetOrderBook(symbol string, depth int) (map[string]any, error) {
	eng := ms.GetEngine(symbol)
	return eng.Snapshot(depth)
}

// SimulateTrading places a fresh set of simulated market-making orders around
// the current price. Previous simulated orders for the symbol are cancelled
// first so the book (and any WS orderbook consumers) shows exactly one set of
// simulated levels instead of accumulating stale duplicates every tick.
func (ms *MatchingService) SimulateTrading(symbol string, price float64) {
	eng := ms.GetEngine(symbol)

	// Cancel the previous round (ignore errors: filled or gone orders are fine).
	ms.simOrderIDsMu.Lock()
	prev := ms.simOrderIDs[symbol]
	ms.simOrderIDsMu.Unlock()
	for _, id := range prev {
		_ = eng.CancelOrder(id)
	}

	go func() {
		// Place simulated buy/sell orders around the current price
		levels := []struct {
			side      string
			offsetPct float64
			qty       float64
		}{
			{"buy", -0.001, 0.1},
			{"buy", -0.002, 0.2},
			{"sell", 0.001, 0.1},
			{"sell", 0.002, 0.2},
		}

		var newIDs []uint64
		for _, level := range levels {
			px := price * (1 + level.offsetPct)
			res, err := eng.SubmitOrder(level.side, "limit", px, level.qty, 0)
			if err != nil {
				log.Printf("[Matching] Simulated order error for %s: %v", symbol, err)
				continue
			}
			if id, ok := res["order_id"].(uint64); ok {
				newIDs = append(newIDs, id)
			}
		}
		ms.simOrderIDsMu.Lock()
		ms.simOrderIDs[symbol] = newIDs
		ms.simOrderIDsMu.Unlock()
	}()
}

// demoLiquidityEnabled reports whether the paper book should be seeded with
// simulated market-making levels. Default false: a paper account should only
// trade against the real book, otherwise fills are an artifact of fake depth.
func demoLiquidityEnabled() bool {
	if v := strings.TrimSpace(os.Getenv("PAPER_DEMO_LIQUIDITY")); v != "" {
		if enabled, err := strconv.ParseBool(v); err == nil {
			return enabled
		}
	}
	cfg := store.GetConfig()
	for _, section := range []string{"paper", "paper_trading"} {
		m, _ := cfg[section].(map[string]any)
		if m == nil {
			continue
		}
		if enabled, ok := m["demo_liquidity"].(bool); ok {
			return enabled
		}
	}
	return false
}

// StartDataFeed begins periodic simulated trading for configured symbols.
// Prices are fetched from Binance public API; hard-coded fake prices are no
// longer used. Symbols without a real price are skipped. Disabled unless
// paper.demo_liquidity is explicitly enabled.
func (ms *MatchingService) StartDataFeed() {
	if !demoLiquidityEnabled() {
		log.Printf("[Matching] demo liquidity disabled (paper.demo_liquidity=false); real book only")
		return
	}
	symbols := []string{"BTCUSDT", "ETHUSDT", "SOLUSDT"}
	lastPrices := make(map[string]float64)
	var priceMu sync.Mutex

	ticker := time.NewTicker(3 * time.Second)
	go func() {
		for range ticker.C {
			for _, sym := range symbols {
				price := fetchLastPrice(sym)
				if price <= 0 {
					// Fallback to last known price if available.
					priceMu.Lock()
					price = lastPrices[sym]
					priceMu.Unlock()
					if price <= 0 {
						log.Printf("[Matching] No price available for %s, skipping simulation", sym)
						continue
					}
				}
				priceMu.Lock()
				lastPrices[sym] = price
				priceMu.Unlock()
				ms.SimulateTrading(sym, price)
			}
		}
	}()
}

// fetchLastPrice retrieves the latest price from Binance public API.
// Short timeout so a dead network skips a cycle instead of wedging the feed.
func fetchLastPrice(symbol string) float64 {
	resp, err := dataFeedHTTPClient.Get("https://api.binance.com/api/v3/ticker/price?symbol=" + symbol)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		return 0
	}
	if priceStr, ok := result["price"].(string); ok {
		f, _ := strconv.ParseFloat(priceStr, 64)
		return f
	}
	return 0
}
