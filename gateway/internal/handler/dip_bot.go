package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/xiaotian-quant/gateway/internal/dipbot"
)

// ── 现货抄底机器人 API ─────────────────────────────────────
// 所有端点都按登录用户隔离，配置落 xt_dip_bot_configs，状态来自
// xt_dip_bot_positions / entries / events。

func dipBotUID(c *gin.Context) (int64, bool) {
	v, ok := c.Get("user_id")
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "message": "unauthorized"})
		return 0, false
	}
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case float64:
		return int64(x), true
	}
	c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "message": "unauthorized"})
	return 0, false
}

// DipBotConfigGet GET /api/dip-bot/config
func DipBotConfigGet(c *gin.Context) {
	uid, ok := dipBotUID(c)
	if !ok {
		return
	}
	cfg, err := dipbot.LoadConfig(uid)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"config": dipbot.DefaultConfig(), "warning": err.Error()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"config": cfg}})
}

// DipBotConfigSave PUT /api/dip-bot/config  body: {config:{...}} 或直接 {enabled:...}
func DipBotConfigSave(c *gin.Context) {
	uid, ok := dipBotUID(c)
	if !ok {
		return
	}
	var body struct {
		Config dipbot.Config `json:"config"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "message": err.Error()})
		return
	}
	cfg := body.Config
	cfg.Normalize()
	if err := dipbot.SaveConfig(uid, cfg); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"config": cfg}})
}

// DipBotState GET /api/dip-bot/state
func DipBotState(c *gin.Context) {
	uid, ok := dipBotUID(c)
	if !ok {
		return
	}
	cfg, _ := dipbot.LoadConfig(uid)
	positions := dipbot.OpenPositions(uid)
	prices := map[string]float64{}
	rows := make([]gin.H, 0, len(positions))
	for _, p := range positions {
		px, okp := prices[p.Symbol]
		if !okp {
			px = dipbot.PriceOf(p.Symbol)
			prices[p.Symbol] = px
		}
		pnl := 0.0
		if p.AvgPrice > 0 && px > 0 {
			pnl = (px/p.AvgPrice - 1) * 100
		}
		rows = append(rows, gin.H{
			"symbol": p.Symbol, "qty": p.Qty, "avg_price": p.AvgPrice, "cost": p.Cost,
			"price": px, "pnl_pct": pnl, "tp1_done": p.TP1Done, "high_water": p.HighWater,
			"realized": p.Realized, "opened_at": p.OpenedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{
		"config":      cfg,
		"symbol_pool": dipbot.SymbolPoolOf(cfg),
		"positions":   rows,
		"entries":     dipbot.PendingEntries(uid),
		"scan":        dipbot.ScanTable(uid),
		"events":      dipbot.RecentEvents(uid, 80),
		"stats":       dipbot.ComputeStats(uid),
	}})
}

// DipBotClose POST /api/dip-bot/close  body:{symbol}
func DipBotClose(c *gin.Context) {
	uid, ok := dipBotUID(c)
	if !ok {
		return
	}
	var body struct {
		Symbol string `json:"symbol"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Symbol == "" {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "message": "symbol required"})
		return
	}
	if err := dipbot.CloseNow(uid, body.Symbol); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0})
}

// DipBotScan POST /api/dip-bot/scan  立即跑一轮（对账 + 持仓管理 + 找机会）
func DipBotScan(c *gin.Context) {
	uid, ok := dipBotUID(c)
	if !ok {
		return
	}
	// 只读：立即刷新信号表，不下单、不动持仓。真正的下单只由后台引擎在 enabled=true 时执行。
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"scan": dipbot.ScanTable(uid)}})
}

// DipBotReselect POST /api/dip-bot/reselect
// 强制选币器重建 + 清本地缓存，立即返回新币池。
func DipBotReselect(c *gin.Context) {
	uid, ok := dipBotUID(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"symbol_pool": dipbot.Reselect(uid)}})
}

// DipBotPerception GET /api/dip-bot/perception
// 本地多周期感知快照：15m/1h/4h 结构、关键位、量能、BTC 联动与结论。
func DipBotPerception(c *gin.Context) {
	uid, ok := dipBotUID(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"perception": dipbot.PerceiveAll(uid)}})
}
