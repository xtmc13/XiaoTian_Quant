// RemoteEngine 是撮合内核的远程 gRPC 客户端实现（#55）。
//
// 与纯 Go 本地引擎（matching.go）共享同一 adapter.Engine 方法集；当环境变量
// MATCHING_ENDPOINT 指向独立部署的 Rust 撮合进程时，工厂 NewEngine 构造本实现，
// 经 gRPC（matching.v1.MatchingEngine）转发下单/撤单/快照/成交记录与成交事件
// 订阅。行为口径与本地引擎对齐：状态/方向字符串、trades、fills、快照盘口结构
// 保持一致，OMS / 订单簿调用方无需感知传输形态。

package adapter

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/xiaotian-quant/gateway/internal/adapter/matchingpb"
)

// ── 共享 gRPC 连接（多 symbol 复用同一 ClientConn）─────────────────────────

var (
	remoteConnOnce sync.Once
	remoteConn     *grpc.ClientConn
	remoteConnErr  error
)

// remoteEndpoint 返回撮合服务 gRPC 地址；空串表示走本地引擎。
func remoteEndpoint() string {
	return strings.TrimSpace(os.Getenv("MATCHING_ENDPOINT"))
}

func getRemoteClient() (matchingpb.MatchingEngineClient, error) {
	remoteConnOnce.Do(func() {
		endpoint := remoteEndpoint()
		if endpoint == "" {
			remoteConnErr = fmt.Errorf("MATCHING_ENDPOINT not configured")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, err := grpc.DialContext(
			ctx,
			endpoint,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithBlock(),
		)
		if err != nil {
			remoteConnErr = fmt.Errorf("dial matching service %s: %w", endpoint, err)
			return
		}
		remoteConn = conn
	})
	if remoteConnErr != nil {
		return nil, remoteConnErr
	}
	return matchingpb.NewMatchingEngineClient(remoteConn), nil
}

// ── RemoteEngine ──────────────────────────────────────────────────────────

// RemoteEngine 包装一个 symbol 在远程撮合进程中的订单簿。
type RemoteEngine struct {
	symbol string
	client matchingpb.MatchingEngineClient

	mu      sync.Mutex
	balance BalanceProvider
	onFill  func(orderID uint64, filledQty, avgPrice float64)

	// 成交事件订阅后台 goroutine 的取消句柄。
	subCancel context.CancelFunc
}

// NewRemoteEngine 连接撮合服务并确认该 symbol 引擎就绪（CreateEngine 幂等）。
func NewRemoteEngine(symbol string) (*RemoteEngine, error) {
	client, err := getRemoteClient()
	if err != nil {
		return nil, err
	}
	eng := &RemoteEngine{symbol: symbol, client: client}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.CreateEngine(ctx, &matchingpb.CreateEngineRequest{Symbol: symbol}); err != nil {
		return nil, fmt.Errorf("create remote engine %s: %w", symbol, err)
	}

	eng.startFillWatcher()
	return eng, nil
}

// startFillWatcher 后台订阅该 symbol 的成交事件流，把累计成交/VWAP 回写钩子。
// 与 SubmitOrder 响应里的 fills 本地触发互为补充；OMS 端按绝对量语义幂等收敛，
// 重复/乱序事件无害。
func (e *RemoteEngine) startFillWatcher() {
	ctx, cancel := context.WithCancel(context.Background())
	e.subCancel = cancel
	go func() {
		stream, err := e.client.SubscribeFillEvents(ctx, &matchingpb.SymbolRequest{Symbol: e.symbol})
		if err != nil {
			log.Printf("[Matching] subscribe fill events for %s failed: %v", e.symbol, err)
			return
		}
		for {
			ev, err := stream.Recv()
			if err != nil {
				return // 流结束/断连：订阅随下次重建引擎恢复
			}
			e.mu.Lock()
			fn := e.onFill
			e.mu.Unlock()
			if fn != nil {
				fn(ev.OrderId, ev.FilledQty, ev.AvgPrice)
			}
		}
	}()
}

// SetBalanceProvider 注入可用资金校验（上层账本）；nil 表示不校验。
func (e *RemoteEngine) SetBalanceProvider(p BalanceProvider) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.balance = p
}

// SetOnFill 注入成交回写钩子。
func (e *RemoteEngine) SetOnFill(fn func(orderID uint64, filledQty, avgPrice float64)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onFill = fn
}

// available 取用户可用资产；无 provider 或模拟做市（userID=0）返回 +Inf。
func (e *RemoteEngine) available(userID uint64, asset string) float64 {
	e.mu.Lock()
	provider := e.balance
	e.mu.Unlock()
	if provider == nil || userID == 0 {
		return math.Inf(1)
	}
	return provider.Available(userID, asset)
}

// SubmitOrder 提交限价/市价单并立即撮合，返回与 Rust FFI 对齐的结果结构。
func (e *RemoteEngine) SubmitOrder(side, orderType string, price, quantity float64, userID uint64) (map[string]any, error) {
	if math.IsNaN(quantity) || math.IsInf(quantity, 0) || quantity <= 0 {
		return nil, fmt.Errorf("quantity must be positive")
	}
	if math.IsNaN(price) || math.IsInf(price, 0) ||
		(orderType == "limit" && price <= 0) ||
		(orderType == "market" && price < 0) {
		return nil, fmt.Errorf("invalid price for %s order", orderType)
	}
	if side != "buy" && side != "sell" {
		return nil, fmt.Errorf("side must be buy or sell")
	}
	if orderType != "limit" && orderType != "market" {
		return nil, fmt.Errorf("order_type must be limit or market")
	}

	base, quote := splitSymbolAssets(e.symbol)
	req := &matchingpb.SubmitOrderRequest{
		Symbol:    e.symbol,
		Side:      side,
		OrderType: orderType,
		Price:     price,
		Quantity:  quantity,
		UserId:    userID,
	}

	// 前置资金校验（注入 BalanceProvider 后生效），口径对齐 CGo 桥：
	//   - 限价买：可用 quote 不足支付 price*qty → 拒绝
	//   - 限价卖：可用 base 不足 → 拒绝
	//   - 市价买：按可用 quote 截断 → 部分成交（把余额交给服务端约束）
	//   - 市价卖：持仓为零拒绝；不足部分撮合时截断
	if e.balance != nil && userID != 0 {
		switch {
		case orderType == "limit" && side == "buy":
			avail := e.available(userID, quote)
			if err := validateAvailableBalance(quote, avail); err != nil {
				return nil, err
			}
			if price*quantity > avail {
				return nil, fmt.Errorf("insufficient balance: need %.8f %s, available %.8f", price*quantity, quote, math.Max(avail, 0))
			}
		case orderType == "limit" && side == "sell":
			avail := e.available(userID, base)
			if err := validateAvailableBalance(base, avail); err != nil {
				return nil, err
			}
			if quantity > avail {
				return nil, fmt.Errorf("insufficient balance: need %.8f %s, available %.8f", quantity, base, math.Max(avail, 0))
			}
		case orderType == "market" && side == "buy":
			avail := e.available(userID, quote)
			if err := validateAvailableBalance(quote, avail); err != nil {
				return nil, err
			}
			if !math.IsInf(avail, 1) {
				capped := math.Max(avail, 0)
				req.AvailableQuote = &capped
			}
		case orderType == "market" && side == "sell":
			avail := e.available(userID, base)
			if err := validateAvailableBalance(base, avail); err != nil {
				return nil, err
			}
			if avail <= 0 {
				return nil, fmt.Errorf("insufficient balance: no %s available to sell", base)
			}
			if !math.IsInf(avail, 1) {
				req.AvailableBase = &avail
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := e.client.SubmitOrder(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("submit order to matching service: %w", err)
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("%s", resp.Error)
	}
	if resp.Status == "" {
		return nil, fmt.Errorf("matching service response omitted status")
	}

	trades := make([]any, len(resp.Trades))
	for i, trade := range resp.Trades {
		trades[i] = map[string]any{
			"id":            trade.Id,
			"buy_order_id": trade.BuyOrderId,
			"sell_order_id": trade.SellOrderId,
			"price":         trade.Price,
			"quantity":      trade.Quantity,
		}
	}
	fills := make([]any, len(resp.Fills))
	for i, fill := range resp.Fills {
		fills[i] = map[string]any{
			"order_id":   fill.OrderId,
			"filled_qty": fill.FilledQty,
			"avg_price":  fill.AvgPrice,
		}
		e.mu.Lock()
		fn := e.onFill
		e.mu.Unlock()
		if fn != nil {
			fn(fill.OrderId, fill.FilledQty, fill.AvgPrice)
		}
	}

	return map[string]any{
		"status":     resp.Status,
		"order_id":   resp.OrderId,
		"side":       resp.Side,
		"order_type": resp.OrderType,
		"price":      resp.Price,
		"quantity":   resp.Quantity,
		"filled":     resp.Filled,
		"trades":     trades,
		"fills":      fills,
	}, nil
}

// CancelOrder 撤销引擎内挂单；订单不存在视为可容忍（重启后登记簿丢失路径）。
func (e *RemoteEngine) CancelOrder(orderID uint64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := e.client.CancelOrder(ctx, &matchingpb.CancelOrderRequest{
		Symbol:   e.symbol,
		OrderId:  orderID,
	})
	if err != nil {
		return fmt.Errorf("cancel order from matching service: %w", err)
	}
	if !resp.Ok && resp.Error != "" {
		return fmt.Errorf("%s", resp.Error)
	}
	return nil
}

// Snapshot 返回订单簿盘口快照。
func (e *RemoteEngine) Snapshot(depth int) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := e.client.Snapshot(ctx, &matchingpb.SnapshotRequest{
		Symbol: e.symbol,
		Depth:  int32(depth),
	})
	if err != nil {
		return nil, fmt.Errorf("snapshot from matching service: %w", err)
	}

	toLevels := func(levels []*matchingpb.Level) [][]float64 {
		out := make([][]float64, 0, len(levels))
		for _, lvl := range levels {
			out = append(out, []float64{lvl.Price, lvl.Quantity})
		}
		return out
	}

	return map[string]any{
		"symbol":   resp.Symbol,
		"best_bid": resp.BestBid,
		"best_ask": resp.BestAsk,
		"spread":   resp.Spread,
		"bids":     toLevels(resp.Bids),
		"asks":     toLevels(resp.Asks),
	}, nil
}

// TradeCount 返回累计成交笔数。
func (e *RemoteEngine) TradeCount() uint64 {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := e.client.TradeCount(ctx, &matchingpb.SymbolRequest{Symbol: e.symbol})
	if err != nil {
		log.Printf("[Matching] trade count for %s failed: %v", e.symbol, err)
		return 0
	}
	return resp.Count
}

// GetTrades 返回最近 limit 笔成交记录。
func (e *RemoteEngine) GetTrades(limit int) ([]map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := e.client.GetTrades(ctx, &matchingpb.TradesRequest{
		Symbol: e.symbol,
		Limit:  int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("get trades from matching service: %w", err)
	}
	trades := make([]map[string]any, len(resp.Trades))
	for i, trade := range resp.Trades {
		trades[i] = map[string]any{
			"id":            trade.Id,
			"buy_order_id": trade.BuyOrderId,
			"sell_order_id": trade.SellOrderId,
			"price":         trade.Price,
			"quantity":      trade.Quantity,
		}
	}
	return trades, nil
}

// Destroy 销毁该 symbol 的远程引擎并停止事件订阅。
func (e *RemoteEngine) Destroy() {
	if e.subCancel != nil {
		e.subCancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.client.DestroyEngine(ctx, &matchingpb.DestroyEngineRequest{Symbol: e.symbol}); err != nil {
		log.Printf("[Matching] destroy remote engine %s failed: %v", e.symbol, err)
	}
}

// ── 工厂：按 MATCHING_ENDPOINT 选择远程或本地实现 ──────────────────────────

// NewEngine 返回指定 symbol 的撮合引擎实现。配置了 MATCHING_ENDPOINT 时优先走
// 远程 gRPC 客户端；远程连接/建引擎失败时回退本地引擎，避免撮合进程短暂不可用
// 拖垮网关。未配置地址时直接使用本地引擎。
func NewEngine(symbol string) Engine {
	if remoteEndpoint() != "" {
		if eng, err := NewRemoteEngine(symbol); err == nil {
			return eng
		} else {
			log.Printf("[Matching] remote engine unavailable, falling back to local: %v", err)
		}
	}
	return NewMatchingEngine(symbol)
}
