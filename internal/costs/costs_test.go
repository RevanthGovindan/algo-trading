package costs

import (
	"math"
	"testing"

	"github.com/revanthg/algo-options/internal/config"
)

var cfg = config.Costs{BrokeragePerOrder: 20, STTSellPct: 0.1, ExchangeTxnPct: 0.03503, SEBIPerCrore: 10, StampBuyPct: 0.003, GSTPct: 18}

func TestSellOrder(t *testing.T) {
	b := Order(cfg, Fill{Side: Sell, Price: 40, Qty: 75}) // turnover 3000
	if math.Abs(b.STT-3) > 1e-9 || b.Stamp != 0 {
		t.Fatalf("stt/stamp %+v", b)
	}
	wantGST := (20 + 3000*0.0003503 + 3000*1e-6) * 0.18
	if math.Abs(b.GST-wantGST) > 1e-9 {
		t.Fatalf("gst %v want %v", b.GST, wantGST)
	}
}

func TestBuyOrderHasStampNoSTT(t *testing.T) {
	b := Order(cfg, Fill{Side: Buy, Price: 20, Qty: 75})
	if b.STT != 0 || math.Abs(b.Stamp-0.045) > 1e-9 {
		t.Fatalf("%+v", b)
	}
}

func TestSpreadRoundTripRoughly100(t *testing.T) {
	b := Orders(cfg, []Fill{{Buy, 20, 75}, {Sell, 40, 75}, {Buy, 25, 75}, {Sell, 10, 75}})
	if b.Total < 95 || b.Total > 110 {
		t.Fatalf("round trip %v", b.Total)
	}
}
