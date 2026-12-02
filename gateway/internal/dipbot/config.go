package dipbot

import "strings"

// 现货抄底机器人：配置与默认值。
// 设计原则：只做多、只做现货、不用杠杆；阶梯限价接针（maker），
// 出场按 分批止盈 + 移动止盈 + 硬止损 + 最长持有 四道闸。

// Config 是单个用户的抄底机器人配置，整块以 JSONB 落库。
type Config struct {
	Enabled  bool     `json:"enabled"`
	DryRun   bool     `json:"dry_run"` // true=模拟撮合，false=真实下单
	Symbols  []string `json:"symbols"`
	Interval string   `json:"interval"` // 信号 K 线周期，默认 1h

	BudgetPerSymbol  float64   `json:"budget_per_symbol"` // 单个币种总投入（USDT），按阶梯均分
	MaxPositions     int       `json:"max_positions"`
	LadderPcts       []float64 `json:"ladder_pcts"`   // 相对信号收盘价的下跌百分比，如 [0.2,1.2,2.5]
	OrderTTLMin      int       `json:"order_ttl_min"` // 挂单有效期
	CooldownMin      int       `json:"cooldown_min"`  // 同一币种两次开仓的最小间隔
	MaxEntriesPerDay int       `json:"max_entries_per_day"`
	ScanIntervalSec  int       `json:"scan_interval_sec"`

	TP1Pct   float64 `json:"tp1_pct"`
	TP2Pct   float64 `json:"tp2_pct"`
	TP1Ratio float64 `json:"tp1_ratio"` // 第一批止盈卖出比例
	StopPct  float64 `json:"stop_pct"`

	TrailStartPct    float64 `json:"trail_start_pct"`
	TrailCallbackPct float64 `json:"trail_callback_pct"`
	MaxHoldHours     int     `json:"max_hold_hours"`

	DDPct           float64 `json:"dd_pct"` // 距 24 根高点回撤
	RSIMax          float64 `json:"rsi_max"`
	VolMult         float64 `json:"vol_mult"`
	MinScore        int     `json:"min_score"`
	RequireAboveEma bool    `json:"require_above_ema"`

	// ── v2：ATR 定档 + 趋势/反弹确认（同数据回测 PF 1.02 → 1.71）──
	UseATR        bool      `json:"use_atr"`
	LadderAtr     []float64 `json:"ladder_atr"`
	StopAtr       float64   `json:"stop_atr"`
	TP1Atr        float64   `json:"tp1_atr"`
	TP2Atr        float64   `json:"tp2_atr"`
	TrailStartAtr float64   `json:"trail_start_atr"`
	TrailCbAtr    float64   `json:"trail_cb_atr"`
	ADXMax        float64   `json:"adx_max"`
	BounceConfirm bool      `json:"bounce_confirm"`

	// 多头结构放行：ADX 高（强趋势）但 1h EMA50>EMA200 时仍可接回调，
	// 只放宽「震荡才做」这一道，反弹确认与评分照旧。涨幅榜回测 PF 1.72 → 3.0。
	TrendEntries bool `json:"trend_entries"`
	EmaFast      int  `json:"ema_fast"`
	EmaSlow      int  `json:"ema_slow"`

	// 自动选币：直接吃项目内置选币器（pairlist）的名单，不用手写 symbols。
	// 取不到名单时自动回退 Symbols，机器人不会因选币失败停摆。
	AutoSymbols     bool     `json:"auto_symbols"`
	AutoSymbolsTop  int      `json:"auto_symbols_top"`
	AutoMinQuoteVol float64  `json:"auto_min_quote_vol"`  // 24h 成交额下限（USDT），过滤薄盘
	AutoMinBars     int      `json:"auto_min_bars"`       // 1h 最少历史根数，过滤刚上线的新币
	AutoRank        string   `json:"auto_rank"`           // gainers=24h涨幅榜 / losers=跌幅榜 / none=不排序
	AutoMinRangePct float64  `json:"auto_min_range_pct"`  // 24h (高-低)/低 下限%，剔掉横成一条线的稳定币/RWA
	AutoMinDepth    float64  `json:"auto_min_depth_usdt"` // 买卖前5档合计名义 ≥ 该值（USDT）
	AutoMaxZeroVol  float64  `json:"auto_max_zero_vol"`   // 7 天内零成交K线占比上限，超了视为代币化股票/僵尸币
	AutoExclude     []string `json:"auto_exclude"`        // 永久排除的基础币（代币化股票等）

	// 「起步带」：只接刚启动的，不接已经拉完的。
	AutoMinChangePct float64  `json:"auto_min_change_pct"` // 24h 涨幅下限%，低于它说明还在底部没启动
	AutoMaxChangePct float64  `json:"auto_max_change_pct"` // 24h 涨幅上限%，超过它算末段追高
	AutoMaxExtAtr    float64  `json:"auto_max_ext_atr"`    // 收盘距 EMA20 的最大 ATR 倍数，0=关闭
	AutoMinVolSurge  float64  `json:"auto_min_vol_surge"`  // 近24h成交额/前7日日均 下限，量能要跟上
	AutoPin          []string `json:"auto_pin"`            // 固定必选：不受涨幅带限制，只过流动性与深度

	FeePct float64 `json:"fee_pct"` // 单边手续费率，默认 0.1%
}

// DefaultConfig 返回保守的默认参数：模拟盘、10 个主流币、单币 100U 三档。
func DefaultConfig() Config {
	return Config{
		Enabled:          false,
		DryRun:           true,
		Symbols:          []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "BNBUSDT", "XRPUSDT", "DOGEUSDT", "ADAUSDT", "AVAXUSDT", "LINKUSDT", "SUIUSDT"},
		Interval:         "1h",
		BudgetPerSymbol:  100,
		MaxPositions:     3,
		LadderPcts:       []float64{0.2, 1.2, 2.5},
		OrderTTLMin:      60,
		CooldownMin:      120,
		MaxEntriesPerDay: 6,
		ScanIntervalSec:  300,
		TP1Pct:           1.2,
		TP2Pct:           2.5,
		TP1Ratio:         0.5,
		StopPct:          5,
		TrailStartPct:    1.0,
		TrailCallbackPct: 0.6,
		MaxHoldHours:     72,
		DDPct:            4,
		RSIMax:           30,
		VolMult:          2.0,
		MinScore:         2,
		RequireAboveEma:  false,
		UseATR:           true,
		LadderAtr:        []float64{0.5, 1.2, 2.0},
		StopAtr:          2.5,
		TP1Atr:           1.5,
		TP2Atr:           2.0,
		TrailStartAtr:    1.0,
		TrailCbAtr:       0.6,
		ADXMax:           25,
		BounceConfirm:    true,
		TrendEntries:     true,
		EmaFast:          50,
		EmaSlow:          200,
		AutoSymbols:      true,
		AutoSymbolsTop:   8,
		AutoMinQuoteVol:  5000000,
		AutoMinBars:      200,
		AutoRank:         "gainers",
		AutoMinRangePct:  1.5,
		AutoMinDepth:     10000,
		AutoMaxZeroVol:   0.25,
		AutoMinChangePct: 0.5,
		AutoMaxChangePct: 60,
		AutoMaxExtAtr:    6,
		AutoMinVolSurge:  1,
		AutoPin:          []string{},
		AutoExclude:      []string{"NVDAB", "GOOGLB", "SOXSB", "CBRSB", "FLNCB", "AAPLB", "MSFTB", "TSLAB", "AMZNB", "METAB", "NFLXB", "SPYB", "XAUT", "PAXG", "USDC", "FDUSD", "TUSD", "DAI", "USD1", "RLUSD", "USDE", "BUSD", "EUR"},
		FeePct:           0.001,
	}
}

// Normalize 兜住前端可能给出的空值/越界值，保证引擎不会因坏配置炸掉。
func (c *Config) Normalize() {
	d := DefaultConfig()
	if len(c.Symbols) == 0 {
		c.Symbols = d.Symbols
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(c.Symbols))
	for _, s := range c.Symbols {
		s = strings.ToUpper(strings.TrimSpace(s))
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	c.Symbols = out
	if c.Interval == "" {
		c.Interval = d.Interval
	}
	if c.BudgetPerSymbol <= 0 {
		c.BudgetPerSymbol = d.BudgetPerSymbol
	}
	if c.MaxPositions <= 0 {
		c.MaxPositions = d.MaxPositions
	}
	if len(c.LadderPcts) == 0 {
		c.LadderPcts = d.LadderPcts
	}
	if c.OrderTTLMin <= 0 {
		c.OrderTTLMin = d.OrderTTLMin
	}
	if c.CooldownMin < 0 {
		c.CooldownMin = d.CooldownMin
	}
	if c.MaxEntriesPerDay <= 0 {
		c.MaxEntriesPerDay = d.MaxEntriesPerDay
	}
	if c.ScanIntervalSec < 30 {
		c.ScanIntervalSec = d.ScanIntervalSec
	}
	if c.TP1Pct <= 0 {
		c.TP1Pct = d.TP1Pct
	}
	if c.TP2Pct <= 0 {
		c.TP2Pct = d.TP2Pct
	}
	if c.TP1Ratio <= 0 || c.TP1Ratio >= 1 {
		c.TP1Ratio = d.TP1Ratio
	}
	if c.StopPct <= 0 {
		c.StopPct = d.StopPct
	}
	if c.TrailStartPct <= 0 {
		c.TrailStartPct = d.TrailStartPct
	}
	if c.TrailCallbackPct <= 0 {
		c.TrailCallbackPct = d.TrailCallbackPct
	}
	if c.MaxHoldHours <= 0 {
		c.MaxHoldHours = d.MaxHoldHours
	}
	if c.DDPct <= 0 {
		c.DDPct = d.DDPct
	}
	if c.RSIMax <= 0 || c.RSIMax >= 60 {
		c.RSIMax = d.RSIMax
	}
	if c.VolMult <= 0 {
		c.VolMult = d.VolMult
	}
	if c.MinScore < 1 || c.MinScore > 4 {
		c.MinScore = d.MinScore
	}
	if len(c.LadderAtr) == 0 {
		c.LadderAtr = d.LadderAtr
	}
	if c.StopAtr <= 0 {
		c.StopAtr = d.StopAtr
	}
	if c.TP1Atr <= 0 {
		c.TP1Atr = d.TP1Atr
	}
	if c.TP2Atr <= 0 {
		c.TP2Atr = d.TP2Atr
	}
	if c.TrailStartAtr <= 0 {
		c.TrailStartAtr = d.TrailStartAtr
	}
	if c.TrailCbAtr <= 0 {
		c.TrailCbAtr = d.TrailCbAtr
	}
	if c.ADXMax < 0 {
		c.ADXMax = 0
	}
	if c.AutoSymbolsTop <= 0 {
		c.AutoSymbolsTop = 8
	}
	if c.AutoMinQuoteVol < 0 {
		c.AutoMinQuoteVol = 0
	}
	switch c.AutoRank {
	case "gainers", "losers", "none":
	default:
		c.AutoRank = "gainers"
	}
	if c.AutoMinDepth < 0 {
		c.AutoMinDepth = 0
	}
	if c.AutoMaxZeroVol <= 0 || c.AutoMaxZeroVol > 1 {
		c.AutoMaxZeroVol = 0.25
	}
	if c.AutoMinRangePct < 0 {
		c.AutoMinRangePct = 0
	}
	if c.AutoMinChangePct < 0 {
		c.AutoMinChangePct = 0
	}
	if c.AutoMaxChangePct <= 0 {
		c.AutoMaxChangePct = 60
	}
	if c.AutoMaxChangePct < c.AutoMinChangePct {
		c.AutoMaxChangePct = c.AutoMinChangePct
	}
	if c.AutoMaxExtAtr < 0 {
		c.AutoMaxExtAtr = 0
	}
	if c.AutoMinVolSurge < 0 {
		c.AutoMinVolSurge = 0
	}
	if c.AutoMinBars <= 0 {
		c.AutoMinBars = 200
	}
	if c.AutoSymbolsTop > 50 {
		c.AutoSymbolsTop = 50
	}
	if c.EmaFast <= 0 {
		c.EmaFast = 50
	}
	if c.EmaSlow <= c.EmaFast {
		c.EmaSlow = 200
	}
	if c.FeePct <= 0 || c.FeePct > 0.01 {
		c.FeePct = d.FeePct
	}
}
