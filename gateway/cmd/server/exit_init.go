package main

import (
	"context"
	"log"
	"os"
	"strings"
	"time"

	"github.com/xiaotian-quant/gateway/internal/adapter"
	"github.com/xiaotian-quant/gateway/internal/strategy/cra"
)

// initExitEngine 按开关把逐笔出场裁决接到 Rust ExitEngine。
//
//	EXIT_ENGINE_ENABLED=true  → 接入（MATCHING_ENDPOINT 或默认 matching:50051）
//	未设置 / 其它值            → 保持 Go 本地判定，行为与旧版完全一致
//
// 连接失败不让网关起不来：打 Warn 并留在本地判定，保护不降级。
func initExitEngine() {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("EXIT_ENGINE_ENABLED")), "true") {
		log.Printf("[exit-engine] disabled (EXIT_ENGINE_ENABLED!=true), using local Go judge")
		return
	}
	endpoint := strings.TrimSpace(os.Getenv("MATCHING_ENDPOINT"))
	if endpoint == "" {
		endpoint = "matching:50051"
	}
	client, err := adapter.SharedExitEngine(endpoint)
	if err != nil {
		log.Printf("[exit-engine] WARN init failed (%v), fallback to local Go judge", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.Healthy(ctx); err != nil {
		log.Printf("[exit-engine] WARN health check failed (%v), fallback to local Go judge", err)
		return
	}
	symbols := []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "BNBUSDT", "DOGEUSDT"}
	wctx, wcancel := context.WithTimeout(context.Background(), 3*time.Second)
	acked, err := client.WatchSymbols(wctx, symbols)
	wcancel()
	if err != nil {
		log.Printf("[exit-engine] WARN watch symbols failed: " + err.Error())
	} else {
		log.Printf("[exit-engine] watching " + strings.Join(acked, ",") + " (feed status: pending)")
	}
	cra.SetExitJudge(client)
	log.Printf("[exit-engine] enabled: tick-level TP/SL judged by Rust at %s", endpoint)
}
