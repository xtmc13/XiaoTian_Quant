package app

import (
	"context"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xiaotian-quant/gateway/internal/adapter"
	"github.com/xiaotian-quant/gateway/internal/event"
	"github.com/xiaotian-quant/gateway/internal/exchange"
	"github.com/xiaotian-quant/gateway/internal/model"
)

// startRustFeed 把 Rust 侧收来的逐笔行情接进网关。
//
// 分工（RUST_FEED=true 时）：
//   - Rust：连币安 WS、维护 last_tick_ts 心跳、通过 gRPC StreamTicks 推数据
//   - Go  ：只做下单/落库/风控/告警，不再自己生成策略输入
//
// 只有 kind=="trade" 驱动策略（逐笔成交价才是 CRA 的止盈止损依据）；
// mark_price 只用于新鲜度心跳与前端报价，避免同一秒双份价格污染峰值。
func startRustFeed(appCtx *Context, symbols []string) {
	ep := strings.TrimSpace(os.Getenv("MATCHING_ENDPOINT"))
	if ep == "" {
		ep = "matching:50051"
	}
	cli, err := adapter.SharedExitEngine(ep)
	if err != nil || cli == nil {
		log.Printf("[rust-feed] WARN init failed: %v, keeping local WS input", err)
		return
	}
	go func() {
		var total atomic.Uint64
		go func() {
			for range time.Tick(60 * time.Second) {
				log.Printf("[rust-feed] %d ticks published to strategies (last 60s window cumulative)", total.Load())
			}
		}()
		for {
			streamCtx, cancel := context.WithCancel(context.Background())
			stream, err := cli.StreamTicks(streamCtx, symbols)
			if err != nil {
				cancel()
				log.Printf("[rust-feed] WARN stream open failed: %v (retry in 2s)", err)
				time.Sleep(2 * time.Second)
				continue
			}
			log.Printf("[rust-feed] subscribed %s", strings.Join(symbols, ","))
			err = pumpTicks(appCtx, stream, &total)
			cancel()
			log.Printf("[rust-feed] stream ended: %v (reconnect in 1s)", err)
			time.Sleep(time.Second)
		}
	}()
}

func pumpTicks(appCtx *Context, stream adapter.TickStream, total *atomic.Uint64) error {
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		price := msg.GetPrice()
		if price <= 0 {
			continue
		}
		sym := strings.ToUpper(msg.GetSymbol())
		if appCtx.MarketWatch != nil {
			appCtx.MarketWatch.MarkTick(sym, price)
		}
		if msg.GetKind() != "trade" {
			continue // mark_price 只做心跳
		}
		tick := model.Tick{
			Symbol:    sym,
			Last:      price,
			Bid:       price * 0.9999,
			Ask:       price * 1.0001,
			Timestamp: msg.GetTsMs(),
		}
		if appCtx.EventBus != nil {
			appCtx.EventBus.PublishBlocking(event.Event{
				Type:   event.TypeTick,
				Symbol: sym,
				Data:   tick,
			})
		}
		exchange.FrontendPriceFeed(sym, price)
		total.Add(1)
	}
}
