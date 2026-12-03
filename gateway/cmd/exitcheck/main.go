// 一次性联调工具：验证 Rust ExitEngine 的裁决口径与行情心跳。
// 用法：EXIT_ENDPOINT=matching:50051 go run ./cmd/exitcheck
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/xiaotian-quant/gateway/internal/adapter"
	"github.com/xiaotian-quant/gateway/internal/exitjudge"
)

func main() {
	ep := os.Getenv("EXIT_ENDPOINT")
	c, err := adapter.NewRustExitEngine(ep)
	if err != nil {
		panic(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Healthy(ctx); err != nil {
		panic(err)
	}

	if st, err := c.Streams(ctx); err == nil {
		for _, s := range st {
			fmt.Printf("[feed] %s connected=%v ticks=%d last_tick_ts=%d err=%q\n",
				s.Symbol, s.Connected, s.TickCount, s.LastTickTsMs, s.LastError)
		}
	}

	tiers := []exitjudge.Tier{{Ratio: 0.011, Drawback: 0.15}, {Ratio: 0.02, Drawback: 0.10}, {Ratio: 0.03, Drawback: 0.10}, {Ratio: 0.04, Drawback: 0.10}}
	cases := []exitjudge.Query{
		{Symbol: "SOLUSDT", Side: "buy", EntryPrice: 100, Qty: 10, Price: 103, StopLoss: 0.03, Tiers: tiers},
		{Symbol: "SOLUSDT", Side: "buy", EntryPrice: 100, Qty: 10, Price: 101, PeakProfit: 0.02, StopLoss: 0.03, Tiers: tiers},
		{Symbol: "SOLUSDT", Side: "buy", EntryPrice: 100, Qty: 10, Price: 96, StopLoss: 0.03, Tiers: tiers},
		{Symbol: "SOLUSDT", Side: "sell", EntryPrice: 100, Qty: 10, Price: 97, StopLoss: 0.03, Tiers: tiers},
	}
	for i, q := range cases {
		v, err := c.Decide(ctx, q)
		if err != nil {
			fmt.Printf("case%d ERROR %v\n", i+1, err)
			continue
		}
		fmt.Printf("case%d price=%.2f peak_in=%.3f -> exit=%v reason=%q profit=%.4f peak_out=%.4f drawdown=%.4f\n",
			i+1, q.Price, q.PeakProfit, v.Exit, v.Reason, v.ProfitPct, v.PeakProfit, v.Drawdown)
	}
}
