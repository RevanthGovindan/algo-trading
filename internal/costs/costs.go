// Package costs computes Zerodha F&O option charges per executed order.
package costs

import (
	"github.com/revanthg/algo-options/internal/config"
)

type Side string

const (
	Buy  Side = "BUY"
	Sell Side = "SELL"
)

type Fill struct {
	Side  Side
	Price float64
	Qty   int
}

type Breakdown struct {
	Brokerage float64 `json:"brokerage"`
	STT       float64 `json:"stt"`
	Exchange  float64 `json:"exchange"`
	SEBI      float64 `json:"sebi"`
	Stamp     float64 `json:"stamp"`
	GST       float64 `json:"gst"`
	Total     float64 `json:"total"`
}

func (b *Breakdown) Add(o Breakdown) {
	b.Brokerage += o.Brokerage
	b.STT += o.STT
	b.Exchange += o.Exchange
	b.SEBI += o.SEBI
	b.Stamp += o.Stamp
	b.GST += o.GST
	b.Total += o.Total
}

// Order returns charges for one executed order.
func Order(c config.Costs, f Fill) Breakdown {
	turnover := f.Price * float64(f.Qty)
	b := Breakdown{
		Brokerage: c.BrokeragePerOrder,
		Exchange:  turnover * c.ExchangeTxnPct / 100,
		SEBI:      turnover * c.SEBIPerCrore / 1e7,
	}
	if f.Side == Sell {
		b.STT = turnover * c.STTSellPct / 100
	} else {
		b.Stamp = turnover * c.StampBuyPct / 100
	}
	b.GST = (b.Brokerage + b.Exchange + b.SEBI) * c.GSTPct / 100
	b.Total = b.Brokerage + b.STT + b.Exchange + b.SEBI + b.Stamp + b.GST
	return b
}

func Orders(c config.Costs, fs []Fill) Breakdown {
	var b Breakdown
	for _, f := range fs {
		b.Add(Order(c, f))
	}
	return b
}
