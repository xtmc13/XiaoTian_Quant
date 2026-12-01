package handler

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/xiaotian-quant/gateway/internal/liquidation"
)

// LiquidationTape GET /api/research/liquidation?symbols=SOLUSDT,ETHUSDT,BTCUSDT
//
// 返回实时强平流快照：每个标的的 1m/5m/60m 强平名义、24h 分钟中位数基准、
// 相对倍数（ratio）、状态（normal/elevated/cascade）与主导方向。
// 数据源为 WS !forceOrder@arr 逐笔采集；采集器未启动时 enabled=false。
func LiquidationTape(c *gin.Context) {
	col := liquidation.Get()
	if col == nil {
		c.JSON(http.StatusOK, gin.H{"enabled": false, "items": []any{}, "message": "强平采集器未启动"})
		return
	}
	var symbols []string
	if raw := strings.TrimSpace(c.Query("symbols")); raw != "" {
		for _, s := range strings.Split(raw, ",") {
			s = strings.ToUpper(strings.TrimSpace(s))
			if s != "" {
				symbols = append(symbols, s)
			}
		}
	}
	c.JSON(http.StatusOK, col.Take(symbols))
}
