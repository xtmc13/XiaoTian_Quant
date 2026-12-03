package handler

// Edge 图谱：把「有公开证据支撑的加密永续策略」与「当前市场状态」对齐打分。
//   GET /api/research/edge-radar?symbols=SOLUSDT,ETHUSDT,BTCUSDT
//
// 返回：
//   market：每个标的的资金费率（年化）、4h 趋势、EMA200 偏离、ATR%、RSI14、波动分位
//   edges：策略清单，含证据强度/落地难度/本金门槛/当前适配度/在你系统里的落点
//
// 说明：这里只做「有没有 edge、现在适不适合」的判断，不产生交易信号。

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type edgeMarket struct {
	Symbol          string  `json:"symbol"`
	Price           float64 `json:"price"`
	FundingRate     float64 `json:"funding_rate"`
	FundingAnnual   float64 `json:"funding_annual"`
	NextFundingTime int64   `json:"next_funding_time"`
	Trend           string  `json:"trend"`
	EmaDevPct       float64 `json:"ema_dev_pct"`
	AtrPct          float64 `json:"atr_pct"`
	AtrPercentile   float64 `json:"atr_percentile"`
	Rsi14           float64 `json:"rsi14"`
	Change24hPct    float64 `json:"change_24h_pct"`
	Error           string  `json:"error,omitempty"`
}

type edgeItem struct {
	Key          string `json:"key"`
	Name         string `json:"name"`
	Thesis       string `json:"thesis"`
	Evidence     int    `json:"evidence"`
	EvidenceNote string `json:"evidence_note"`
	Source       string `json:"source"`
	Effort       int    `json:"effort"`
	CapitalFloor string `json:"capital_floor"`
	Landing      string `json:"landing"`
	Verdict      string `json:"verdict"`
	Score        int    `json:"score"`
	ScoreNote    string `json:"score_note"`
}

// EdgeRadar GET /api/research/edge-radar
func EdgeRadar(c *gin.Context) {
	raw := c.DefaultQuery("symbols", "SOLUSDT,ETHUSDT,BTCUSDT")
	symbols := make([]string, 0, 4)
	for _, s := range strings.Split(raw, ",") {
		s = strings.ToUpper(strings.TrimSpace(s))
		if len(s) < 5 || len(s) > 20 {
			continue
		}
		ok := true
		for _, r := range s {
			if !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') {
				ok = false
			}
		}
		if ok {
			symbols = append(symbols, s)
		}
		if len(symbols) >= 6 {
			break
		}
	}
	if len(symbols) == 0 {
		symbols = []string{"SOLUSDT", "ETHUSDT", "BTCUSDT"}
	}

	markets := make([]edgeMarket, len(symbols))
	var wg sync.WaitGroup
	for i, s := range symbols {
		wg.Add(1)
		go func(i int, s string) {
			defer wg.Done()
			markets[i] = edgeBuildMarket(s)
		}(i, s)
	}
	wg.Wait()

	edges := edgeCatalog(markets)
	sort.SliceStable(edges, func(i, j int) bool {
		wi := float64(edges[i].Evidence*10) - float64(edges[i].Effort)
		wj := float64(edges[j].Evidence*10) - float64(edges[j].Effort)
		if math.Abs(wi-wj) < 0.01 {
			return edges[i].Score > edges[j].Score
		}
		return wi > wj
	})

	c.JSON(http.StatusOK, gin.H{
		"generated_at": time.Now().UnixMilli(),
		"market":       markets,
		"edges":        edges,
		"note":         "证据强度为公开研究/可复现实测的可靠度（1-5），适配度为当前行情下该策略的适用性（0-100），两者独立。",
	})
}

func edgeBuildMarket(symbol string) edgeMarket {
	m := edgeMarket{Symbol: symbol}
	bars, err := semiFetchKlinesCached(symbol, "4h", 400)
	if err != nil || len(bars) < 60 {
		m.Error = "K 线获取失败"
		m.Trend = "unknown"
		return m
	}
	closes := make([]float64, len(bars))
	for i, b := range bars {
		closes[i] = b.C
	}
	last := len(bars) - 1
	m.Price = closes[last]

	fast := semiEMA(closes, 50)
	slow := semiEMA(closes, 200)
	switch {
	case fast[last] > slow[last]*1.001:
		m.Trend = "up"
	case fast[last] < slow[last]*0.999:
		m.Trend = "down"
	default:
		m.Trend = "flat"
	}
	if slow[last] > 0 {
		m.EmaDevPct = (closes[last]/slow[last] - 1) * 100
	}

	atr := semiATR(bars, 14)
	if closes[last] > 0 {
		m.AtrPct = atr[last] / closes[last] * 100
	}
	m.AtrPercentile = edgePercentile(atr, 120)
	m.Rsi14 = edgeRSI(closes, 14)

	if last >= 6 {
		m.Change24hPct = (closes[last]/closes[last-6] - 1) * 100
	}

	// 资金费率（当期 + 年化，按 8 小时结算）
	if rate, next, err := edgeFunding(symbol); err == nil {
		m.FundingRate = rate
		m.FundingAnnual = rate * 3 * 365 * 100
		m.NextFundingTime = next
	}
	return m
}

func edgeFunding(symbol string) (float64, int64, error) {
	u := fmt.Sprintf("https://fapi.binance.com/fapi/v1/premiumIndex?symbol=%s", symbol)
	resp, err := semiHTTPClient.Get(u)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("status %d", resp.StatusCode)
	}
	var out struct {
		LastFundingRate string `json:"lastFundingRate"`
		NextFundingTime int64  `json:"nextFundingTime"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, 0, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, 0, err
	}
	rate := semiFloat(out.LastFundingRate)
	return rate, out.NextFundingTime, nil
}

func edgePercentile(series []float64, window int) float64 {
	n := len(series)
	if n < 10 {
		return 0
	}
	from := n - window
	if from < 0 {
		from = 0
	}
	cur := series[n-1]
	below := 0
	total := 0
	for i := from; i < n; i++ {
		total++
		if series[i] <= cur {
			below++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(below) / float64(total) * 100
}

func edgeRSI(closes []float64, period int) float64 {
	if len(closes) <= period {
		return 50
	}
	gain, loss := 0.0, 0.0
	for i := len(closes) - period; i < len(closes); i++ {
		d := closes[i] - closes[i-1]
		if d > 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	if loss == 0 {
		return 100
	}
	rs := (gain / float64(period)) / (loss / float64(period))
	return 100 - 100/(1+rs)
}

func edgeCatalog(markets []edgeMarket) []edgeItem {
	var fundingSum, atrSum, devSum, rsiExtreme, pctMax float64
	var trendUp, trendDown, valid int
	for _, m := range markets {
		if m.Error != "" {
			continue
		}
		valid++
		fundingSum += m.FundingAnnual
		atrSum += m.AtrPct
		devSum += math.Abs(m.EmaDevPct)
		rsiExtreme += math.Abs(m.Rsi14 - 50)
		if m.AtrPercentile > pctMax {
			pctMax = m.AtrPercentile
		}
		switch m.Trend {
		case "up":
			trendUp++
		case "down":
			trendDown++
		}
	}
	if valid == 0 {
		valid = 1
	}
	avgFunding := fundingSum / float64(valid)
	avgAtr := atrSum / float64(valid)
	avgDev := devSum / float64(valid)
	avgRsiExtreme := rsiExtreme / float64(valid)

	clamp := func(v float64) int {
		if v < 0 {
			return 0
		}
		if v > 100 {
			return 100
		}
		return int(v)
	}

	carryScore := 0
	carryNote := "资金费率接近零或为负，carry 无收益空间"
	if avgFunding > 1 {
		carryScore = clamp(avgFunding * 4)
		carryNote = fmt.Sprintf("三标的平均年化 %.1f%%，正费率越高 carry 越好", avgFunding)
	} else if avgFunding < 0 {
		carryNote = fmt.Sprintf("平均年化 %.1f%%，反向 carry 受现货借币限制", avgFunding)
	}

	trendDir := "震荡"
	trendScore := 0
	if trendUp == valid || trendDown == valid {
		trendDir = "单边"
		trendScore = clamp(55 + avgDev*4)
	} else {
		trendScore = clamp(20 + avgDev*2)
	}
	trendNote := fmt.Sprintf("%s，EMA200 平均偏离 %.1f%%", trendDir, avgDev)

	mrScore := clamp(avgDev*6 + avgRsiExtreme*3)
	mrNote := fmt.Sprintf("平均偏离 %.1f%%、RSI 极端度 %.0f，偏离越大反转空间越大", avgDev, avgRsiExtreme)

	gridScore := 0
	gridNote := "波动偏低，网格毛利盖不住手续费"
	if avgAtr > 1.2 && trendDir == "震荡" {
		gridScore = clamp(avgAtr * 18)
		gridNote = fmt.Sprintf("ATR %.2f%% 且无单边趋势，适合区间震荡", avgAtr)
	} else if avgAtr > 1.2 {
		gridScore = clamp(avgAtr * 9)
		gridNote = fmt.Sprintf("ATR %.2f%% 够，但存在单边趋势，网格易被穿透", avgAtr)
	}

	liqScore := clamp((pctMax - 70) * 3.3)
	liqNote := fmt.Sprintf("波动分位 %.0f%%（>90%% 为瀑布窗口）", pctMax)

	edges := []edgeItem{
		{
			Key: "carry", Name: "资金费率 / 基差 carry",
			Thesis:       "现货多 + 永续空，赚多头付给空头的资金费，价格风险对冲掉。",
			Evidence:     5,
			EvidenceNote: "CMU 论文样本内年化 Sharpe 7~10；实盘口径 BTC 永续约 6%/年、92% 结算为正。",
			Source:       "andrew.cmu.edu / tdmm.io",
			Effort:       3, CapitalFloor: "≥ 2,000U（现货+合约双腿保证金）",
			Landing: "需新增现货腿与双腿对账，现有 gateway 只有合约腿",
			Verdict: "本金不够", Score: carryScore, ScoreNote: carryNote,
		},
		{
			Key: "tsmom", Name: "时序动量 / 趋势跟踪",
			Thesis:       "只在价格站上长周期均线时做多，跌破离场；吃趋势、躲暴跌。",
			Evidence:     4,
			EvidenceNote: "TSMOM 组合年化 18%→28.6%、Sharpe 0.82→1.22；但 8 年样本的 Sharpe 置信区间 0.1~1.5。",
			Source:       "zenodo / summitward",
			Effort:       2, CapitalFloor: "≥ 200U（低频、低杠杆即可）",
			Landing: "已有：1h 趋势策略 + EMA50/200，可加 4h 定向闸门",
			Verdict: "推荐", Score: trendScore, ScoreNote: trendNote,
		},
		{
			Key: "meanrev", Name: "均值回归（极端偏离）",
			Thesis:       "价格远离均值时反向，赚回归。胜率高，但单笔赚得少、尾部亏得多。",
			Evidence:     2,
			EvidenceNote: "2σ 回归规则胜率 74%，但累计 +23% vs 持有 +494%——胜率幻觉。",
			Source:       "tdmm.io",
			Effort:       3, CapitalFloor: "≥ 500U（需扛尾部）",
			Landing: "与你现有 9 档补仓同源，风险结构已偏这类",
			Verdict: "不建议单独做", Score: mrScore, ScoreNote: mrNote,
		},
		{
			Key: "grid", Name: "网格 / 波动收割",
			Thesis:       "区间内高抛低吸，赚波动不赚方向。",
			Evidence:     3,
			EvidenceNote: "每格毛利必须 > 双边手续费，实务要求 0.4%~0.8% 才覆盖成本。",
			Source:       "cryptgo.co",
			Effort:       3, CapitalFloor: "≥ 300U（区间外要留补仓子弹）",
			Landing: "系统内有网格机器人，但参数需按 ATR 自动定区间",
			Verdict: "可选（震荡市）", Score: gridScore, ScoreNote: gridNote,
		},
		{
			Key: "liquidation", Name: "清算瀑布反向接针",
			Thesis:       "强平连锁砸出瞬时超跌，等第一波卖压衰竭后反向，止损放瀑布极值。",
			Evidence:     3,
			EvidenceNote: "加密特有结构，公开研究少但实盘广泛使用；需要强平数据流，无法用 K 线替代。",
			Source:       "业内实践（无同行评审）",
			Effort:       4, CapitalFloor: "≥ 300U（滑点与冲击成本高）",
			Landing: "Rust 行情层订阅 !forceOrder@arr 即可，改动最小",
			Verdict: "值得试点", Score: liqScore, ScoreNote: liqNote,
		},
		{
			Key: "mm", Name: "做市 / maker 返佣",
			Thesis:       "双边挂单赚价差与返佣。",
			Evidence:     3,
			EvidenceNote: "收益依赖 VIP 费率档与延迟，散户费率下基本为负。",
			Source:       "交易所费率结构",
			Effort:       5, CapitalFloor: "≥ 50,000U + VIP 档",
			Landing: "基础设施要求最高，与当前体量不匹配",
			Verdict: "不适用", Score: 5, ScoreNote: "费率与延迟都不具备优势",
		},
	}
	return edges
}
