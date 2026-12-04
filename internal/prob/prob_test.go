package prob

import (
	"math"
	"testing"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/options"
)

var (
	now    = time.Date(2026, 12, 4, 10, 40, 0, 0, calendar.IST)
	sqoff  = time.Date(2026, 12, 4, 15, 10, 0, 0, calendar.IST)
	expiry = time.Date(2026, 12, 8, 15, 30, 0, 0, calendar.IST)
	years  = expiry.Sub(now).Hours() / (24 * 365)
)

func base(legs []Leg) Input {
	// Fri 10:40 -> Tue 15:30: 290 min today + Mon + Tue = 290 + 2x375; 2 overnights.
	return Input{Spot: 25780, SEffRatio: 1, R: 0.065, Sigma: 0.13, Legs: legs, Now: now, SquareOff: sqoff, Expiry: expiry,
		TradingMinLeft: 290 + 2*375, Overnights: 2, Paths: 4000, Seed: 1}
}

func TestBullPutModelIsFairAndMonotonic(t *testing.T) {
	legs := []Leg{{Call: false, Strike: 25500, Long: false, IV: 0.13}, {Call: false, Strike: 25400, Long: true, IV: 0.13}}
	in := base(legs)
	credit := options.Price(false, in.Spot, 25500, years, in.R, 0.13) - options.Price(false, in.Spot, 25400, years, in.R, 0.13)
	r := Rules{EntryCredit: credit, StopCost: 2 * credit, TargetCost: 0.5 * credit,
		PutStop: 25500 + 0.25*186, CallStop: math.NaN()}
	res := Simulate(in, r)
	t.Logf("credit %.2f: %+v", credit, res)
	if s := res.PTarget + res.PStop + res.PTime; math.Abs(s-1) > 1e-9 {
		t.Fatalf("outcome shares sum to %v", s)
	}
	// No edge in the model: before costs the expected P&L must be ~0.
	if math.Abs(res.MeanPnL) > 0.08*credit {
		t.Fatalf("model mean P&L %.2f not ~0 (credit %.2f): clocks inconsistent?", res.MeanPnL, credit)
	}
	// Further OTM must be more likely to profit.
	far := base([]Leg{{Call: false, Strike: 25300, Long: false, IV: 0.13}, {Call: false, Strike: 25200, Long: true, IV: 0.13}})
	fc := options.Price(false, far.Spot, 25300, years, far.R, 0.13) - options.Price(false, far.Spot, 25200, years, far.R, 0.13)
	fr := Simulate(far, Rules{EntryCredit: fc, StopCost: 2 * fc, TargetCost: 0.5 * fc, PutStop: 25300 + 0.25*186, CallStop: math.NaN()})
	if fr.PoP <= res.PoP {
		t.Fatalf("further OTM PoP %.2f should exceed %.2f", fr.PoP, res.PoP)
	}
}

func TestLongCallATMIsBelowHalf(t *testing.T) {
	legs := []Leg{{Call: true, Strike: 25800, Long: true, IV: 0.13}}
	in := base(legs)
	prem := options.Price(true, in.Spot, 25800, years, in.R, 0.13)
	r := Rules{Long: true, EntryCredit: -prem, StopValue: 0.7 * prem, TargetValue: 1.6 * prem,
		TimeStopMin: 45, TimeStopValue: 1.1 * prem, FailBelow: 25680, FailAbove: math.NaN()}
	res := Simulate(in, r)
	t.Logf("premium %.2f: %+v", prem, res)
	if res.PoP <= 0 || res.PoP >= 0.5 {
		t.Fatalf("ATM long call PoP %.2f, expected in (0, 0.5)", res.PoP)
	}
	if math.Abs(res.MeanPnL) > 0.03*prem {
		t.Fatalf("model mean P&L %.2f not ~0 (premium %.2f): clocks inconsistent?", res.MeanPnL, prem)
	}
	r.CostPerUnit = 2
	if c := Simulate(in, r); c.MeanPnL >= res.MeanPnL || c.PoP > res.PoP {
		t.Fatal("costs must lower mean P&L and PoP")
	}
}

func TestDeterministic(t *testing.T) {
	legs := []Leg{{Call: true, Strike: 25800, Long: true, IV: 0.13}}
	r := Rules{Long: true, EntryCredit: -100, StopValue: 70, TargetValue: 160, FailBelow: math.NaN(), FailAbove: math.NaN()}
	a, b := Simulate(base(legs), r), Simulate(base(legs), r)
	if a != b {
		t.Fatalf("same seed gave %+v vs %+v", a, b)
	}
}

func TestZeroHorizon(t *testing.T) {
	in := base(nil)
	in.Now = sqoff
	if res := Simulate(in, Rules{}); res.PoP != 0 || res.HorizonMin != 0 {
		t.Fatalf("got %+v", res)
	}
}
