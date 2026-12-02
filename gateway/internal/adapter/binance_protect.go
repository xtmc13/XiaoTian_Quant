package adapter

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProtectiveStop 是交易所侧的一张兜底止损单（STOP_MARKET + closePosition=true）。
type ProtectiveStop struct {
	OrderID      int64
	Symbol       string
	Side         string
	PositionSide string
	StopPrice    float64
	Type         string
	ClientID     string
}

// protectClientTag 是兜底单 clientOrderId 前缀：只清理自己挂的单，不碰其它委托。
const protectClientTag = "xt_ps_"

var (
	tickMu    sync.RWMutex
	tickCache = map[string]float64{}
)

// FuturesTickSize 返回该 symbol 的 PRICE_FILTER tickSize（缓存；拉不到返回 0）。
func (b *BinanceAdapter) FuturesTickSize(symbol string) float64 {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	tickMu.RLock()
	if v, ok := tickCache[symbol]; ok {
		tickMu.RUnlock()
		return v
	}
	tickMu.RUnlock()

	b.throttle.Wait()
	req, err := http.NewRequest(http.MethodGet, b.fapiBaseURL()+"/fapi/v1/exchangeInfo", nil)
	if err != nil {
		return 0
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	var info struct {
		Symbols []struct {
			Symbol  string `json:"symbol"`
			Filters []struct {
				Type     string `json:"filterType"`
				TickSize string `json:"tickSize"`
			} `json:"filters"`
		} `json:"symbols"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return 0
	}
	tickMu.Lock()
	for _, s := range info.Symbols {
		for _, f := range s.Filters {
			if f.Type == "PRICE_FILTER" {
				if v, err := strconv.ParseFloat(f.TickSize, 64); err == nil {
					tickCache[strings.ToUpper(s.Symbol)] = v
				}
			}
		}
	}
	tickMu.Unlock()
	tickMu.RLock()
	defer tickMu.RUnlock()
	return tickCache[symbol]
}

// signedFuturesGETWith 走 /fapi 签名 GET（带业务查询参数），返回原始字节。
func (b *BinanceAdapter) signedFuturesGETWith(path string, extra url.Values) ([]byte, error) {
	q := url.Values{}
	for k, v := range extra {
		q[k] = v
	}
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

// ListProtectiveStops 返回该 symbol 上由本系统挂的 closePosition STOP_MARKET 单。
// 条件单已迁移到 Algo Service：/fapi/v1/order 挂 STOP_MARKET 会返回 -4120
// "Order type not supported for this endpoint"，读取改走 /fapi/v1/openAlgoOrders。
func (b *BinanceAdapter) ListProtectiveStops(symbol string) ([]ProtectiveStop, error) {
	body, err := b.signedFuturesGETWith("/fapi/v1/openAlgoOrders", url.Values{"symbol": {strings.ToUpper(symbol)}})
	if err != nil {
		return nil, err
	}
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("解析 /fapi/v1/openAlgoOrders: %w", err)
	}
	rows := algoOrderRows(payload)
	out := make([]ProtectiveStop, 0, len(rows))
	for _, o := range rows {
		typ := strings.ToUpper(firstStr(o, "orderType", "type", "algoType"))
		if !strings.Contains(typ, "STOP") || strings.Contains(typ, "TAKE_PROFIT") {
			continue
		}
		if !algoBool(o["closePosition"]) {
			continue
		}
		out = append(out, ProtectiveStop{
			OrderID:      algoInt64(o, "algoId", "orderId"),
			Symbol:       firstStr(o, "symbol"),
			Side:         firstStr(o, "side"),
			PositionSide: firstStr(o, "positionSide"),
			StopPrice:    algoFloat(o, "triggerPrice", "stopPrice"),
			Type:         typ,
			ClientID:     firstStr(o, "clientAlgoId", "clientOrderId"),
		})
	}
	return out, nil
}

// algoOrderRows 兼容数组与 {orders:[...]} / {rows:[...]} / {data:[...]} 三种返回形状。
func algoOrderRows(v any) []map[string]any {
	switch t := v.(type) {
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, it := range t {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case map[string]any:
		for _, key := range []string{"orders", "rows", "data"} {
			if inner, ok := t[key]; ok {
				if rows := algoOrderRows(inner); len(rows) > 0 {
					return rows
				}
			}
		}
	}
	return nil
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			s := strings.TrimSpace(fmt.Sprintf("%v", v))
			if s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

func algoFloat(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return v
		case string:
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return f
			}
		}
	}
	return 0
}

func algoInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return int64(v)
		case string:
			if f, err := strconv.ParseInt(v, 10, 64); err == nil {
				return f
			}
		}
	}
	return 0
}

func algoBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true")
	}
	return false
}

// PlaceStopMarketClose 在交易所侧挂一张 closePosition 的 STOP_MARKET：
// 一旦触发就按当时仓位市价全平，不依赖网关进程活着。
// 币安已把条件单迁到 Algo Service（2026-04 起 /fapi/v1/order 挂 STOP_MARKET
// 返回 -4120），因此走 POST /fapi/v1/algoOrder + algoType=CONDITIONAL，
// 触发价字段名也从 stopPrice 变为 triggerPrice。
func (b *BinanceAdapter) PlaceStopMarketClose(symbol, positionSide string, stopPrice float64) (int64, error) {
	if b.apiKey == "" || b.secretKey == "" {
		return 0, fmt.Errorf("binance futures: 缺少 API 凭证")
	}
	ps := strings.ToUpper(strings.TrimSpace(positionSide))
	side := "SELL"
	if ps == "SHORT" {
		side = "BUY"
	}
	tick := b.FuturesTickSize(symbol)
	rounded := stopPrice
	if tick > 0 {
		rounded = float64(int64(stopPrice/tick+0.5)) * tick
	}
	stopStr := strconv.FormatFloat(rounded, 'f', -1, 64)
	params := url.Values{}
	params.Set("algoType", "CONDITIONAL")
	params.Set("symbol", strings.ToUpper(symbol))
	params.Set("side", side)
	params.Set("positionSide", ps)
	params.Set("type", "STOP_MARKET")
	params.Set("triggerPrice", stopStr)
	params.Set("closePosition", "true")
	params.Set("workingType", "MARK_PRICE")
	params.Set("recvWindow", "5000")
	res, err := b.futuresRequest(http.MethodPost, "/fapi/v1/algoOrder", params)
	if err != nil {
		return 0, err
	}
	if id := algoInt64(res, "algoId", "orderId"); id != 0 {
		return id, nil
	}
	return 0, nil
}

// CancelFuturesOrder 撤销单张合约委托：先按 Algo 条件单撤（algoId），
// 失败再回落到普通单（orderId），兼容迁移前后的两种单。
func (b *BinanceAdapter) CancelFuturesOrder(symbol string, orderID int64) error {
	algoParams := url.Values{}
	algoParams.Set("algoId", strconv.FormatInt(orderID, 10))
	algoParams.Set("recvWindow", "5000")
	if _, err := b.futuresRequest(http.MethodDelete, "/fapi/v1/algoOrder", algoParams); err == nil {
		return nil
	}
	params := url.Values{}
	params.Set("symbol", strings.ToUpper(symbol))
	params.Set("orderId", strconv.FormatInt(orderID, 10))
	params.Set("recvWindow", "5000")
	_, err := b.futuresRequest(http.MethodDelete, "/fapi/v1/order", params)
	return err
}
