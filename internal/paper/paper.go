// Package paper simulates fills against the live order book. It never talks
// to the broker: there is no order path in this build.
package paper

import (
	"fmt"
	"math"

	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/strategy"
)

// WalkBook returns the average price for qty units taking liquidity from the
// opposite side (buy -> asks, sell -> bids), plus `slipTicks` ticks against us.
func WalkBook(q marketdata.Quote, side costs.Side, qty int, tick float64, slipTicks int) (float64, error) {
	if !q.HasBook() {
		return 0, fmt.Errorf("no two-sided book")
	}
	remaining := float64(qty)
	cost := 0.0
	for i := 0; i < 5 && remaining > 0; i++ {
		lvl := q.Depth.Sell[i]
		if side == costs.Sell {
			lvl = q.Depth.Buy[i]
		}
		if lvl.Price <= 0 || lvl.Quantity == 0 {
			continue
		}
		take := math.Min(remaining, float64(lvl.Quantity))
		cost += take * lvl.Price
		remaining -= take
	}
	if remaining > 0 {
		return 0, fmt.Errorf("insufficient depth: %d of %d unfilled", int(remaining), qty)
	}
	avg := cost / float64(qty)
	slip := float64(slipTicks) * tick
	if side == costs.Buy {
		avg += slip
	} else {
		avg = math.Max(avg-slip, tick)
	}
	return avg, nil
}

type Result struct {
	Legs   []strategy.Leg
	Credit float64 // per unit: sells - buys
	Mid    float64 // per unit theoretical (mid) credit
	Costs  costs.Breakdown
	Fills  []costs.Fill
}

// Open fills a spread: long (hedge) legs first, then shorts.
func Open(legs []strategy.Leg, quotes map[uint32]marketdata.Quote, qty int, slipTicks int, cc func([]costs.Fill) costs.Breakdown) (Result, error) {
	out := Result{Legs: append([]strategy.Leg(nil), legs...)}
	order := append(indexes(legs, costs.Buy), indexes(legs, costs.Sell)...)
	for _, i := range order {
		l := &out.Legs[i]
		q, ok := quotes[l.Opt.Token]
		if !ok {
			return Result{}, fmt.Errorf("%s: no quote", l.Opt.Symbol)
		}
		px, err := WalkBook(q, l.Side, qty, l.Opt.TickSize, slipTicks)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", l.Opt.Symbol, err)
		}
		l.Fill = px
		out.Fills = append(out.Fills, costs.Fill{Side: l.Side, Price: px, Qty: qty})
		if l.Side == costs.Sell {
			out.Credit += px
			out.Mid += q.Mid()
		} else {
			out.Credit -= px
			out.Mid -= q.Mid()
		}
	}
	out.Costs = cc(out.Fills)
	return out, nil
}

// Close exits: buy back shorts first, then sell longs. Debit is per unit.
func Close(legs []strategy.Leg, quotes map[uint32]marketdata.Quote, qty int, slipTicks int, cc func([]costs.Fill) costs.Breakdown) (legsOut []strategy.Leg, debit, mid float64, b costs.Breakdown, err error) {
	legsOut = append([]strategy.Leg(nil), legs...)
	var fills []costs.Fill
	order := append(indexes(legs, costs.Sell), indexes(legs, costs.Buy)...)
	for _, i := range order {
		l := &legsOut[i]
		exitSide := costs.Buy
		if l.Side == costs.Buy {
			exitSide = costs.Sell
		}
		q, ok := quotes[l.Opt.Token]
		var px float64
		if ok {
			px, err = WalkBook(q, exitSide, qty, l.Opt.TickSize, slipTicks)
		}
		if !ok || err != nil {
			// No usable book: assume the worst plausible price so P&L is not flattered.
			px = worstCase(l, q, ok)
			err = nil
		}
		l.Exit = px
		fills = append(fills, costs.Fill{Side: exitSide, Price: px, Qty: qty})
		m := px
		if ok && q.HasBook() {
			m = q.Mid()
		}
		if exitSide == costs.Buy {
			debit += px
			mid += m
		} else {
			debit -= px
			mid -= m
		}
	}
	return legsOut, debit, mid, cc(fills), nil
}

func worstCase(l *strategy.Leg, q marketdata.Quote, ok bool) float64 {
	ltp := 0.0
	if ok {
		ltp = q.LTP
	}
	if l.Side == costs.Sell { // buying back a short: pay up
		return math.Max(ltp, l.Ask) * 1.10
	}
	return math.Max(math.Min(ltp, l.Bid)*0.90, 0.05) // selling a long: get less
}

func indexes(legs []strategy.Leg, side costs.Side) []int {
	var out []int
	for i, l := range legs {
		if l.Side == side {
			out = append(out, i)
		}
	}
	return out
}
