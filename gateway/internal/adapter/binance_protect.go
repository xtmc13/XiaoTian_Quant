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
func (b *BinanceAdapter) ListProtectiveStops(symbol string) ([]ProtectiveStop, error) {
	body, err := b.signedFuturesGETWith("/fapi/v1/openOrders", url.Values{"symbol": {strings.ToUpper(symbol)}})
	if err != nil {
		return nil, err
	}
	var raw []map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("解析 /fapi/v1/openOrders: %w", err)
	}
	out := make([]ProtectiveStop, 0, len(raw))
	for _, o := range raw {
		if !strings.EqualFold(fmt.Sprintf("%v", o["type"]), "STOP_MARKET") {
			continue
		}
		if cp, ok := o["closePosition"].(bool); !ok || !cp {
			continue
		}
		id, _ := o["orderId"].(float64)
		out = append(out, ProtectiveStop{
			OrderID:      int64(id),
			Symbol:       fmt.Sprintf("%v", o["symbol"]),
			Side:         fmt.Sprintf("%v", o["side"]),
			PositionSide: fmt.Sprintf("%v", o["positionSide"]),
			StopPrice:    futuresRiskFloat(o, "stopPrice"),
			Type:         fmt.Sprintf("%v", o["type"]),
			ClientID:     fmt.Sprintf("%v", o["clientOrderId"]),
		})
	}
	return out, nil
}

// PlaceStopMarketClose 在交易所侧挂一张 closePosition 的 STOP_MARKET：
// 一旦触发就按当时仓位市价全平，不依赖网关进程活着。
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
	params.Set("symbol", strings.ToUpper(symbol))
	params.Set("side", side)
	params.Set("positionSide", ps)
	params.Set("type", "STOP_MARKET")
	params.Set("stopPrice", stopStr)
	params.Set("closePosition", "true")
	params.Set("workingType", "MARK_PRICE")
	params.Set("newClientOrderId", fmt.Sprintf("%s%d", protectClientTag, time.Now().UnixMilli()))
	params.Set("recvWindow", "5000")
	res, err := b.futuresRequest(http.MethodPost, "/fapi/v1/order", params)
	if err != nil {
		return 0, err
	}
	if id, ok := res["orderId"].(float64); ok {
		return int64(id), nil
	}
	return 0, nil
}

// CancelFuturesOrder 撤销单个合约委托。
func (b *BinanceAdapter) CancelFuturesOrder(symbol string, orderID int64) error {
	params := url.Values{}
	params.Set("symbol", strings.ToUpper(symbol))
	params.Set("orderId", strconv.FormatInt(orderID, 10))
	params.Set("recvWindow", "5000")
	_, err := b.futuresRequest(http.MethodDelete, "/fapi/v1/order", params)
	return err
}
