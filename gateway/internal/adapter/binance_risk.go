package adapter

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// FuturesRiskPosition 是 /fapi/v2/positionRisk 的单条记录（字符串字段已转数值）。
type FuturesRiskPosition struct {
	Symbol           string
	PositionSide     string
	MarginType       string
	PositionAmt      float64
	EntryPrice       float64
	MarkPrice        float64
	UnRealizedProfit float64
	LiquidationPrice float64
	Leverage         float64
	IsolatedWallet   float64
	Notional         float64
	MaintMargin      float64
}

// FuturesRiskSnapshot 是 /fapi/v2/account + /fapi/v2/positionRisk 的账户级快照。
// 全仓（cross）下真实保证金占用率与强平价只能取自交易所：按策略配置 mmr 与
// 单策略保证金推算出来的强平价，在全仓账户里没有任何意义（共用同一份权益）。
type FuturesRiskSnapshot struct {
	FetchedAt                   time.Time
	TotalWalletBalance          float64
	TotalMarginBalance          float64
	TotalUnrealizedProfit       float64
	TotalMaintMargin            float64
	TotalPositionInitialMargin  float64
	TotalOpenOrderInitialMargin float64
	AvailableBalance            float64
	AccountMarginRatio          float64
	Positions                   []FuturesRiskPosition
}

func futuresRiskFloat(m map[string]any, key string) float64 {
	v, ok := m[key]
	if !ok {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return t
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0
		}
		return f
	}
	return 0
}

// signedFuturesGETRaw 走 /fapi 签名 GET 并返回原始字节：positionRisk 是数组，
// callExchange 只解对象，故单列一条原始通道（不改动既有下单/查询路径）。
func (b *BinanceAdapter) signedFuturesGETRaw(path string) ([]byte, error) {
	q := url.Values{}
	q.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
	q.Set("recvWindow", "5000")
	q.Set("signature", b.sign(q))
	reqURL := b.fapiBaseURL() + path + "?" + q.Encode()

	b.throttle.Wait()
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-MBX-APIKEY", b.apiKey)
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return body, fmt.Errorf("binance futures %s: HTTP %d %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

// GetFuturesRiskSnapshot 拉取账户级风险快照（净值/维持保证金/初始保证金 +
// 逐 symbol 强平价）。失败一律返回 error，调用方不得用估算值顶替。
func (b *BinanceAdapter) GetFuturesRiskSnapshot() (*FuturesRiskSnapshot, error) {
	if b.apiKey == "" || b.secretKey == "" {
		return nil, fmt.Errorf("binance futures: 缺少 API 凭证")
	}

	acctBody, err := b.signedFuturesGETRaw("/fapi/v2/account")
	if err != nil {
		return nil, err
	}
	var acct map[string]any
	if err := json.Unmarshal(acctBody, &acct); err != nil {
		return nil, fmt.Errorf("解析 /fapi/v2/account: %w", err)
	}

	posBody, err := b.signedFuturesGETRaw("/fapi/v2/positionRisk")
	if err != nil {
		return nil, err
	}
	var rawPos []map[string]any
	if err := json.Unmarshal(posBody, &rawPos); err != nil {
		return nil, fmt.Errorf("解析 /fapi/v2/positionRisk: %w", err)
	}

	snap := &FuturesRiskSnapshot{
		FetchedAt:                   time.Now(),
		TotalWalletBalance:          futuresRiskFloat(acct, "totalWalletBalance"),
		TotalMarginBalance:          futuresRiskFloat(acct, "totalMarginBalance"),
		TotalUnrealizedProfit:       futuresRiskFloat(acct, "totalUnrealizedProfit"),
		TotalMaintMargin:            futuresRiskFloat(acct, "totalMaintMargin"),
		TotalPositionInitialMargin:  futuresRiskFloat(acct, "totalPositionInitialMargin"),
		TotalOpenOrderInitialMargin: futuresRiskFloat(acct, "totalOpenOrderInitialMargin"),
		AvailableBalance:            futuresRiskFloat(acct, "availableBalance"),
		AccountMarginRatio:          futuresRiskFloat(acct, "marginRatio"),
	}
	for _, p := range rawPos {
		amt := futuresRiskFloat(p, "positionAmt")
		if amt == 0 {
			continue
		}
		snap.Positions = append(snap.Positions, FuturesRiskPosition{
			Symbol:           strings.ToUpper(strings.TrimSpace(fmt.Sprintf("%v", p["symbol"]))),
			PositionSide:     fmt.Sprintf("%v", p["positionSide"]),
			MarginType:       fmt.Sprintf("%v", p["marginType"]),
			PositionAmt:      amt,
			EntryPrice:       futuresRiskFloat(p, "entryPrice"),
			MarkPrice:        futuresRiskFloat(p, "markPrice"),
			UnRealizedProfit: futuresRiskFloat(p, "unRealizedProfit"),
			LiquidationPrice: futuresRiskFloat(p, "liquidationPrice"),
			Leverage:         futuresRiskFloat(p, "leverage"),
			IsolatedWallet:   futuresRiskFloat(p, "isolatedWallet"),
			Notional:         futuresRiskFloat(p, "notional"),
			MaintMargin:      futuresRiskFloat(p, "maintMargin"),
		})
	}
	return snap, nil
}
