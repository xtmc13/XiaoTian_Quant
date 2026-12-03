package handler

import (
	"math"
	"strings"
	"sync"
	"time"

	"github.com/xiaotian-quant/gateway/internal/adapter"
)

// 实盘风控快照缓存：账户级数据（净值/维持保证金/强平价）只能来自交易所
// /fapi/v2/account + /fapi/v2/positionRisk。列表接口一次请求可能渲染多个
// 策略，若每条都打交易所会被限频，故做进程级 3s TTL 缓存 + 单飞。
const liveRiskTTL = 3 * time.Second

var (
	liveRiskMu  sync.Mutex
	liveRiskAt  time.Time
	liveRiskVal *adapter.FuturesRiskSnapshot
	liveRiskErr error
)

// loadLiveRiskSnapshot 返回最近 3s 内的交易所风控快照（无凭证/请求失败返回错误，
// 调用方不得用估算值顶替）。
func loadLiveRiskSnapshot() (*adapter.FuturesRiskSnapshot, error) {
	liveRiskMu.Lock()
	defer liveRiskMu.Unlock()

	if !liveRiskAt.IsZero() && time.Since(liveRiskAt) < liveRiskTTL {
		return liveRiskVal, liveRiskErr
	}

	apiKey, secret, _ := adapter.GetCredential("binance")
	if apiKey == "" || secret == "" {
		liveRiskAt = time.Now()
		liveRiskVal, liveRiskErr = nil, nil
		return nil, nil
	}
	ad := adapter.NewBinanceAdapter(apiKey, secret, false)
	snap, err := ad.GetFuturesRiskSnapshot()
	liveRiskAt = time.Now()
	liveRiskVal, liveRiskErr = snap, err
	return snap, err
}

// attachLiveRiskToStrategyView 把交易所口径的风控字段并入策略视图，并覆盖此前
// 按配置 mmr 推算的 liquidation_price / maintenance_margin_rate。
//
// 全仓口径：权益 = 账户 totalMarginBalance（多策略共用），占用率 =
// totalPositionInitialMargin ÷ totalMarginBalance，距强平 = |强平价 − 标记价| ÷ 标记价。
// 空仓策略也返回账户级字段（占用率/权益有意义），但强平价按 symbol 匹配，
// 无持仓时不返回该键——绝不填估算值。
func attachLiveRiskToStrategyView(result map[string]any, sym string, allowShort bool) {
	if result == nil {
		return
	}
	snap, err := loadLiveRiskSnapshot()
	if err != nil || snap == nil {
		return
	}

	result["account_equity"] = snap.TotalMarginBalance
	result["account_wallet_balance"] = snap.TotalWalletBalance
	result["account_available_balance"] = snap.AvailableBalance
	result["account_maint_margin"] = snap.TotalMaintMargin
	result["account_initial_margin"] = snap.TotalPositionInitialMargin
	result["account_unrealized_pnl"] = snap.TotalUnrealizedProfit
	result["account_margin_ratio"] = snap.AccountMarginRatio
	if snap.TotalMarginBalance > 0 {
		result["margin_usage_pct"] = snap.TotalPositionInitialMargin / snap.TotalMarginBalance * 100
	}
	result["risk_snapshot_at"] = snap.FetchedAt.UTC().Format(time.RFC3339)

	if !allowShort || sym == "" {
		result["risk_data_source"] = "账户级权益/保证金占用率取自交易所 /fapi/v2/account 实时值；现货无强平价"
		return
	}

	for _, p := range snap.Positions {
		if !strings.EqualFold(p.Symbol, sym) || math.Abs(p.PositionAmt) < 1e-12 {
			continue
		}
		notional := math.Abs(p.PositionAmt) * p.MarkPrice
		result["exchange_position_amt"] = p.PositionAmt
		result["exchange_margin_mode"] = strings.ToLower(p.MarginType)
		result["exchange_leverage"] = p.Leverage
		result["exchange_entry_price"] = p.EntryPrice
		result["exchange_mark_price"] = p.MarkPrice
		if p.LiquidationPrice > 0 {
			result["liquidation_price"] = p.LiquidationPrice
			result["liquidation_price_source"] = "exchange"
			if p.MarkPrice > 0 {
				result["dist_to_liq_pct"] = math.Abs(p.LiquidationPrice-p.MarkPrice) / p.MarkPrice * 100
			}
		}
		if notional > 0 && p.MaintMargin > 0 {
			result["maintenance_margin_rate"] = p.MaintMargin / notional
			result["position_maint_margin"] = p.MaintMargin
		}
		result["risk_data_source"] = "交易所口径（全仓）：权益/占用率/维持保证金取自 /fapi/v2/account，" +
			"强平价/维持保证金率取自 /fapi/v2/positionRisk 的该 symbol 实时持仓；非按配置 mmr 推算"
		return
	}

	// 该 symbol 无持仓：保留账户级真实值，不伪造强平价。
	result["risk_data_source"] = "交易所口径（全仓）：该交易对当前无持仓，仅透出账户级权益/占用率；强平价不适用"
}
