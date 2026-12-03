package paper

import (
	"math"
	"testing"

	"github.com/zerodha/gokiteconnect/v4/models"

	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/strategy"
)

func book(bid, ask float64, qty uint32) marketdata.Quote {
	var d models.Depth
	for i := 0; i < 5; i++ {
		d.Buy[i] = models.DepthItem{Price: bid - float64(i)*0.05, Quantity: qty}
		d.Sell[i] = models.DepthItem{Price: ask + float64(i)*0.05, Quantity: qty}
	}
	return marketdata.Quote{Depth: d, LTP: (bid + ask) / 2}
}

func TestWalkBook(t *testing.T) {
	q := book(10, 10.2, 50)
	px, err := WalkBook(q, costs.Buy, 75, 0.05, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := (50*10.2 + 25*10.25) / 75
	if math.Abs(px-want) > 1e-9 {
		t.Fatalf("%v want %v", px, want)
	}
	if _, err := WalkBook(q, costs.Sell, 1000, 0.05, 0); err == nil {
		t.Fatal("expected insufficient depth")
	}
	px, _ = WalkBook(q, costs.Sell, 10, 0.05, 1)
	if math.Abs(px-9.95) > 1e-9 {
		t.Fatalf("slippage: %v", px)
	}
}

func TestOpenCloseBullPut(t *testing.T) {
	short := instruments.Option{Token: 1, Symbol: "S", TickSize: 0.05}
	long := instruments.Option{Token: 2, Symbol: "L", TickSize: 0.05}
	legs := []strategy.Leg{{Opt: long, Side: costs.Buy}, {Opt: short, Side: costs.Sell}}
	quotes := map[uint32]marketdata.Quote{1: book(40, 40.5, 1000), 2: book(20, 20.3, 1000)}
	zero := func([]costs.Fill) costs.Breakdown { return costs.Breakdown{} }
	r, err := Open(legs, quotes, 75, 0, zero)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(r.Credit-(40-20.3)) > 1e-9 {
		t.Fatalf("credit %v", r.Credit)
	}
	quotes[1], quotes[2] = book(20, 20.4, 1000), book(8, 8.2, 1000)
	_, debit, _, _, _ := Close(r.Legs, quotes, 75, 0, zero)
	if math.Abs(debit-(20.4-8)) > 1e-9 {
		t.Fatalf("debit %v", debit)
	}
}
