package service

import (
	"testing"
	"time"

	"github.com/xiaotian-quant/gateway/internal/model"
	"github.com/xiaotian-quant/gateway/internal/order"
	"github.com/xiaotian-quant/gateway/internal/store"
)

// 重启恢复：OMS 从仓库回填活动 paper 限价单后，撮合服务应把它们重新挂进引擎簿并恢复
// 登记簿。部分成交单以剩余量挂入，崩溃前已成交部分记入 baseFilled，后续成交回写叠加
// 基数；否则新成交累计量会落不到 OMS 事实源上。
func TestMatchingRestoreActiveOrders(t *testing.T) {
	om := order.GetOrderManager()
	ms := GetMatchingService()

	suffix := time.Now().UnixNano()
	symbolA := "RST_A_" + itoa(suffix) + "_USDT"
	symbolB := "RST_B_" + itoa(suffix) + "_USDT"
	t.Cleanup(func() {
		ms.GetEngine(symbolA).Destroy()
		ms.GetEngine(symbolB).Destroy()
	})

	idA := "rst-a-" + itoa(suffix)
	idB := "rst-b-" + itoa(suffix)
	idC := "rst-c-" + itoa(suffix)

	// A: 全新限价买单，filled=0。
	recA := &store.OrderRecord{
		ID: idA, Symbol: symbolA, Side: "BUY", OrderType: "LIMIT",
		Price: 100, Quantity: 1.0, Filled: 0, Status: "NEW", Exchange: "paper", UserID: 1,
	}
	// B: 部分成交限价卖单，已成交 0.4，剩余 0.6。
	recB := &store.OrderRecord{
		ID: idB, Symbol: symbolB, Side: "SELL", OrderType: "LIMIT",
		Price: 100, Quantity: 1.0, Filled: 0.4, AvgFillPrice: 100,
		Status: "PARTIALLY_FILLED", Exchange: "paper", UserID: 1,
	}
	// C: live 交易所单，不应被本地重建（以交易所侧状态为准）。
	recC := &store.OrderRecord{
		ID: idC, Symbol: symbolA, Side: "BUY", OrderType: "LIMIT",
		Price: 99, Quantity: 1.0, Status: "NEW", Exchange: "binance", UserID: 1,
	}
	for _, r := range []*store.OrderRecord{recA, recB, recC} {
		if err := store.GetOrderRepo().Create(r); err != nil {
			t.Fatalf("seed order %s: %v", r.ID, err)
		}
	}

	// 模拟重启：OMS 先从仓库回填内存，撮合服务再据此重建引擎簿。
	_ = om.RestoreActiveOrders()
	ms.RestoreActiveOrders()

	// 登记簿与历史基数核对。
	ms.orderIDsMu.Lock()
	_, okA := ms.orderIDs[idA]
	_, okB := ms.orderIDs[idB]
	baseA := ms.baseFilled[idA]
	baseB := ms.baseFilled[idB]
	_, hasC := ms.orderIDs[idC]
	ms.orderIDsMu.Unlock()
	if !okA || !okB {
		t.Fatalf("paper 限价单应已挂回引擎簿并登记: A=%v B=%v", okA, okB)
	}
	if hasC {
		t.Fatal("live 交易所挂单不得重建进本地撮合簿")
	}
	if baseA != 0 || baseB != 0.4 {
		t.Fatalf("历史成交基数错误: A=%v B=%v", baseA, baseB)
	}

	// 引擎簿快照：A 买盘 1.0；B 卖盘剩余 0.6。
	snapA, err := ms.GetOrderBook(symbolA, 5)
	if err != nil {
		t.Fatalf("snapshot A: %v", err)
	}
	bidsA := snapA["bids"].([][]float64)
	if len(bidsA) == 0 || bidsA[0][1] != 1.0 {
		t.Fatalf("A 买盘应挂 1.0: %v", bidsA)
	}
	snapB, err := ms.GetOrderBook(symbolB, 5)
	if err != nil {
		t.Fatalf("snapshot B: %v", err)
	}
	asksB := snapB["asks"].([][]float64)
	if len(asksB) == 0 || asksB[0][1] != 0.6 {
		t.Fatalf("B 卖盘应挂剩余 0.6: %v", asksB)
	}

	// 对手买单吃掉 B 剩余 0.6 → B 累计成交应为 1.0（0.4 基数 + 0.6 新成交），
	// 不得因未叠加基数而停在 0.6 / PARTIALLY_FILLED。
	if _, err := ms.PlaceOrder(symbolB, "buy", "limit", 100, 0.6, 2, ""); err != nil {
		t.Fatalf("crossing buy for B: %v", err)
	}
	waitOrderStatus(t, om, idB, model.StatusFilled)
	gotB := om.GetOrder(idB)
	if gotB.Filled != 1.0 {
		t.Fatalf("B 应累计成交 1.0（基数 0.4 + 新成交 0.6），got %v", gotB.Filled)
	}
}

// itoa 避免在测试里引入 strconv 依赖（纯辅助）。
func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
