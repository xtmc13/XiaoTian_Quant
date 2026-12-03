// Rust ExitEngine 的 gRPC 客户端。
//
// 定位（2026-12-01）：逐笔止盈/止损的**判定**从 Go 迁到 Rust，Go 保留仓位状态、
// 风控、下单、持久化。调用是纯计算往返，不做任何 I/O 与状态写入，所以这里
// 只做协议转换 + 超时保护。
//
// 失败语义：返回 error，由调用方自行决定降级（CRA 的现行做法是回落本地
// 判定并打 Warn 日志），绝不返回"看起来没触发"的假裁决——那会让仓位失去保护。

package adapter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/xiaotian-quant/gateway/internal/adapter/matchingpb"
	"github.com/xiaotian-quant/gateway/internal/exitjudge"
)

// RustExitEngine 把 exitjudge.Query 代理到 Rust 的 matching.v1.ExitEngine。
type RustExitEngine struct {
	conn    *grpc.ClientConn
	client  matchingpb.ExitEngineClient
	timeout time.Duration
}

var (
	exitOnce   sync.Once
	exitShared *RustExitEngine
	exitErr    error
)

// SharedExitEngine 返回进程级单例（gRPC 连接复用，线程安全）。
// endpoint 为空时取 MATCHING_ENDPOINT，仍未配置则返回错误。
func SharedExitEngine(endpoint string) (*RustExitEngine, error) {
	exitOnce.Do(func() {
		exitShared, exitErr = NewRustExitEngine(endpoint)
	})
	return exitShared, exitErr
}

// NewRustExitEngine 建立到 Rust 出场服务的连接（懒连接，首次调用才握手）。
func NewRustExitEngine(endpoint string) (*RustExitEngine, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		ep = strings.TrimSpace(remoteEndpoint())
	}
	if ep == "" {
		return nil, fmt.Errorf("exit engine endpoint not configured (MATCHING_ENDPOINT)")
	}
	conn, err := grpc.NewClient(ep, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("dial exit engine %s: %w", ep, err)
	}
	return &RustExitEngine{
		conn:    conn,
		client:  matchingpb.NewExitEngineClient(conn),
		timeout: 50 * time.Millisecond,
	}, nil
}

// Close 释放连接。
func (e *RustExitEngine) Close() error {
	if e == nil || e.conn == nil {
		return nil
	}
	return e.conn.Close()
}

// Decide 实现 exitjudge.Judge。
func (e *RustExitEngine) Decide(ctx context.Context, q exitjudge.Query) (exitjudge.Verdict, error) {
	if e == nil || e.client == nil {
		return exitjudge.Verdict{}, fmt.Errorf("exit engine not initialized")
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	req := &matchingpb.ExitEvaluateRequest{
		Symbol:        q.Symbol,
		Side:          q.Side,
		EntryPrice:    q.EntryPrice,
		Qty:           q.Qty,
		Price:         q.Price,
		PeakProfitPct: q.PeakProfit,
		StopLossRatio: q.StopLoss,
		Tiers:         make([]*matchingpb.ExitTier, 0, len(q.Tiers)),
	}
	for _, t := range q.Tiers {
		req.Tiers = append(req.Tiers, &matchingpb.ExitTier{Ratio: t.Ratio, Drawback: t.Drawback})
	}

	resp, err := e.client.Evaluate(ctx, req)
	if err != nil {
		return exitjudge.Verdict{}, fmt.Errorf("exit engine evaluate: %w", err)
	}
	return exitjudge.Verdict{
		Exit:       resp.GetExit(),
		Reason:     resp.GetReason(),
		Qty:        resp.GetQty(),
		ProfitPct:  resp.GetProfitPct(),
		PeakProfit: resp.GetPeakProfitPct(),
		Drawdown:   resp.GetDrawdown(),
	}, nil
}

// WatchSymbols 声明网关关心的 symbol。行情接入 Rust 后它按此表订阅 WS；
// 迁移期这一步是前置登记，Health 里会按 symbol 逐个回心跳。
func (e *RustExitEngine) WatchSymbols(ctx context.Context, symbols []string) ([]string, error) {
	if e == nil || e.client == nil {
		return nil, fmt.Errorf("exit engine not initialized")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resp, err := e.client.WatchSymbols(ctx, &matchingpb.ExitWatchRequest{Symbols: symbols})
	if err != nil {
		return nil, fmt.Errorf("exit engine watch symbols: %w", err)
	}
	return resp.GetSymbols(), nil
}

// StreamStatus 是行情心跳的一条（与 Rust ExitStreamStatus 对齐）。
type StreamStatus struct {
	Symbol       string
	Connected    bool
	LastTickTsMs int64
	TickCount    uint64
	Reconnects   uint64
	LastError    string
}

// Streams 拉取每个 symbol 的行情心跳，供 Go 侧新鲜度巡检交叉校验。
func (e *RustExitEngine) Streams(ctx context.Context) ([]StreamStatus, error) {
	if e == nil || e.client == nil {
		return nil, fmt.Errorf("exit engine not initialized")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resp, err := e.client.Health(ctx, &matchingpb.ExitHealthRequest{})
	if err != nil {
		return nil, fmt.Errorf("exit engine health: %w", err)
	}
	out := make([]StreamStatus, 0, len(resp.GetStreams()))
	for _, st := range resp.GetStreams() {
		out = append(out, StreamStatus{
			Symbol:       st.GetSymbol(),
			Connected:    st.GetConnected(),
			LastTickTsMs: st.GetLastTickTsMs(),
			TickCount:    st.GetTickCount(),
			Reconnects:   st.GetReconnectCount(),
			LastError:    st.GetLastError(),
		})
	}
	return out, nil
}

// TickStream 是 StreamTicks 的最小读接口（便于测试替身）。
type TickStream interface {
	Recv() (*matchingpb.ExitTick, error)
}

// StreamTicks 订阅 Rust 侧收来的逐笔行情（symbols 为空 = 全部订阅）。
func (e *RustExitEngine) StreamTicks(ctx context.Context, symbols []string) (TickStream, error) {
	if e == nil || e.client == nil {
		return nil, fmt.Errorf("exit engine not initialized")
	}
	return e.client.StreamTicks(ctx, &matchingpb.ExitTickRequest{Symbols: symbols})
}

// Healthy 供启动自检使用。
func (e *RustExitEngine) Healthy(ctx context.Context) error {
	if e == nil || e.client == nil {
		return fmt.Errorf("exit engine not initialized")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := e.client.Health(ctx, &matchingpb.ExitHealthRequest{}); err != nil {
		return fmt.Errorf("exit engine health: %w", err)
	}
	return nil
}
