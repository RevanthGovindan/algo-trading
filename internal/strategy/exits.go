package strategy

import (
	"fmt"
	"math"
	"time"

	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/costs"
	ind "github.com/revanthg/algo-options/internal/indicators"
	"github.com/revanthg/algo-options/internal/marketdata"
)

type ExitReason string

const (
	ExitNone         ExitReason = ""
	ExitTime         ExitReason = "TIME_EXIT"
	ExitStopValue    ExitReason = "STOP_SPREAD_VALUE"
	ExitStopSpot     ExitReason = "STOP_SPOT_LEVEL"
	ExitInvalidation ExitReason = "SETUP_INVALIDATED"
	ExitTarget       ExitReason = "TARGET"
	ExitEmergency    ExitReason = "EMERGENCY"
)

// CloseCost is the per-unit cost to close at top of book: buy back shorts at
// ask, sell longs at bid. ok=false if any leg lacks a two-sided book.
func CloseCost(legs []Leg, quotes map[uint32]marketdata.Quote) (float64, bool) {
	total := 0.0
	for _, l := range legs {
		q, ok := quotes[l.Opt.Token]
		if !ok || !q.HasBook() {
			return math.NaN(), false
		}
		if l.Side == costs.Sell {
			total += q.Ask()
		} else {
			total -= q.Bid()
		}
	}
	return total, true
}

type OpenPosition struct {
	Setup       Setup
	Legs        []Leg
	EntryCredit float64 // per unit, actual paper fills
	ShortPut    float64
	ShortCall   float64
	EM          float64
	OpenedAt    time.Time
	ORHigh      float64
	ORLow       float64
}

func (p OpenPosition) StopCost(e config.Exits) float64 { return e.StopCreditMultiple * p.EntryCredit }
func (p OpenPosition) TargetCost(e config.Exits) float64 {
	return (1 - e.TargetCapturePct) * p.EntryCredit
}

// SpotStops returns the 5m-close levels that stop the trade (NaN if unused).
func (p OpenPosition) SpotStops(e config.Exits) (putStop, callStop float64) {
	putStop, callStop = math.NaN(), math.NaN()
	if p.ShortPut > 0 {
		putStop = p.ShortPut + e.SpotStopEMFraction*p.EM
	}
	if p.ShortCall > 0 {
		callStop = p.ShortCall - e.SpotStopEMFraction*p.EM
	}
	return
}

type ExitInput struct {
	Now       time.Time
	CloseCost float64
	CostOK    bool
	Spot5     []ind.Candle // today's completed 5m spot candles
	Fut5      []ind.Candle
	FutVWAP5  []float64
	SquareOff config.Clock
}

// CheckExit returns the first exit rule that fires, in priority order.
func CheckExit(p OpenPosition, in ExitInput, e config.Exits) (ExitReason, string) {
	now := in.Now
	if !now.Before(in.SquareOff.On(now)) {
		return ExitTime, "square-off time " + in.SquareOff.String()
	}
	if in.CostOK && in.CloseCost >= p.StopCost(e) {
		return ExitStopValue, fmt.Sprintf("cost to close %.2f >= stop %.2f", in.CloseCost, p.StopCost(e))
	}
	if n := len(in.Spot5); n > 0 && closedAfter(in.Spot5[n-1], p.OpenedAt) {
		last := in.Spot5[n-1].Close
		ps, cs := p.SpotStops(e)
		if !math.IsNaN(ps) && last <= ps {
			return ExitStopSpot, fmt.Sprintf("NIFTY 5m close %.1f <= %.1f", last, ps)
		}
		if !math.IsNaN(cs) && last >= cs {
			return ExitStopSpot, fmt.Sprintf("NIFTY 5m close %.1f >= %.1f", last, cs)
		}
	}
	if r := invalidated(p, in, e); r != "" {
		return ExitInvalidation, r
	}
	if in.CostOK && in.CloseCost <= p.TargetCost(e) {
		return ExitTarget, fmt.Sprintf("cost to close %.2f <= target %.2f", in.CloseCost, p.TargetCost(e))
	}
	return ExitNone, ""
}

// closedAfter: the 5m candle completed after the position was opened.
func closedAfter(c ind.Candle, t time.Time) bool { return c.Start.Add(5 * time.Minute).After(t) }

func invalidated(p OpenPosition, in ExitInput, e config.Exits) string {
	n := e.InvalidationCloses
	switch p.Setup {
	case BullPut, BearCall:
		if len(in.Fut5) < n {
			return ""
		}
		for i := len(in.Fut5) - n; i < len(in.Fut5); i++ {
			c := in.Fut5[i]
			if !closedAfter(c, p.OpenedAt) || math.IsNaN(in.FutVWAP5[i]) {
				return ""
			}
			wrong := (p.Setup == BullPut && c.Close < in.FutVWAP5[i]) || (p.Setup == BearCall && c.Close > in.FutVWAP5[i])
			if !wrong {
				return ""
			}
		}
		return fmt.Sprintf("%d consecutive futures 5m closes on wrong side of VWAP", n)
	case IronCondor:
		if len(in.Spot5) < n {
			return ""
		}
		for i := len(in.Spot5) - n; i < len(in.Spot5); i++ {
			c := in.Spot5[i]
			if !closedAfter(c, p.OpenedAt) {
				return ""
			}
			if c.Close <= p.ORHigh && c.Close >= p.ORLow {
				return ""
			}
		}
		return fmt.Sprintf("%d consecutive 5m closes outside opening range", n)
	}
	return ""
}
