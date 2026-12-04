package strategy

import (
	"math"
	"testing"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
	ind "github.com/revanthg/algo-options/internal/indicators"
)

var buyCfg = config.Buy{Enabled: true, MaxBreakoutAgeMin: 15, RSIMin: 60, MinDTE: 2, LastEntry: config.Clock{H: 13},
	DeltaMin: 0.40, DeltaMax: 0.60, MaxPremiumPctCapital: 3}

var longExits = config.Exits{StopCreditMultiple: 2, TargetCapturePct: 0.5, SpotStopEMFraction: 0.25, InvalidationCloses: 2,
	LongStopPct: 0.30, LongTargetPct: 0.60, LongTimeStopMin: 45, LongTimeStopMinGainPct: 0.10}

func TestBuyChecksNeedFreshBreakout(t *testing.T) {
	snap, _ := trendDay(ist(2, 10, 30))
	d, err := Derive(snap, sess, reg)
	if err != nil {
		t.Fatal(err)
	}
	at, ok := BreakoutClose(snap, d, true)
	if !ok {
		t.Fatal("synthetic trend day should have a held upside breakout")
	}
	snap.Now = at.Add(10 * time.Minute)
	if c := BuyChecks(snap, d, buyCfg, true, 3); c[0].Name != "fresh_breakout" || !c[0].Pass {
		t.Fatalf("10m-old breakout should be fresh: %+v", c[0])
	}
	snap.Now = at.Add(40 * time.Minute)
	if c := BuyChecks(snap, d, buyCfg, true, 3); c[0].Pass {
		t.Fatalf("40m-old breakout must not count as fresh: %+v", c[0])
	}
	snap.Now = at.Add(5 * time.Minute)
	for _, c := range BuyChecks(snap, d, buyCfg, true, 1) {
		if c.Name == "buy_dte" && c.Pass {
			t.Fatal("DTE 1 must block buying")
		}
	}
}

func TestSelectLongNearATMAndSized(t *testing.T) {
	now := ist(2, 10, 30)
	exp := time.Date(2026, 12, 8, 15, 30, 0, 0, calendar.IST)
	spot := 26000.0
	ch := chain(spot, 0.13, now, exp)
	in := LongInput{SelectInput: SelectInput{Setup: LongCall, Chain: ch, Spot: spot, ATMIV: 0.13, Now: now, Expiry: exp, DTE: 4, RiskBudget: 5000},
		StopPct: 0.30, PremiumCap: 15000}
	c, checks := SelectLong(in, buyCfg, strikesCfg)
	if c == nil {
		t.Fatalf("no candidate: %+v", checks)
	}
	l := c.Legs[0]
	if math.Abs(l.Delta) < 0.40 || math.Abs(l.Delta) > 0.60 || math.Abs(l.Opt.Strike-spot) > 100 {
		t.Fatalf("want near-ATM call, got %.0f delta %.2f", l.Opt.Strike, l.Delta)
	}
	prem := -c.Credit
	perLot := prem * 65
	if float64(c.Lots)*perLot*0.30 > 5000 || float64(c.Lots)*perLot > 15000 {
		t.Fatalf("lots %d violate budget/cap (premium %.2f)", c.Lots, prem)
	}
	if c.NetTheta >= 0 || c.NetDelta <= 0 {
		t.Fatalf("long call should have +delta, -theta: %+v", c)
	}
	in.PremiumCap = prem * 65 * 0.5 // can't afford one lot
	if c, _ := SelectLong(in, buyCfg, strikesCfg); c != nil {
		t.Fatal("premium cap below one lot must reject")
	}
}

func longPos() OpenPosition {
	return OpenPosition{Setup: LongCall, EntryCredit: -100, OpenedAt: ist(2, 10, 30), ORHigh: 26050, ORLow: 25950}
}

func TestLongExitRules(t *testing.T) {
	p := longPos()
	at := func(h, m int, bid float64) ExitInput {
		return ExitInput{Now: ist(2, h, m), CostOK: true, CloseCost: -bid, SquareOff: sess.SquareOff}
	}
	cases := []struct {
		in   ExitInput
		want ExitReason
	}{
		{at(10, 40, 69), ExitStopValue}, // -31%
		{at(10, 40, 161), ExitTarget},   // +61%
		{at(10, 40, 105), ExitNone},     // early, small gain: hold
		{at(11, 20, 105), ExitNoFollow}, // 50m in, < +10%
		{at(11, 20, 115), ExitNone},     // 50m in, > +10%: hold
		{at(15, 10, 130), ExitTime},     // square-off
	}
	for i, c := range cases {
		if r, d := CheckExit(p, c.in, longExits); r != c.want {
			t.Errorf("case %d: want %s, got %s (%s)", i, c.want, r, d)
		}
	}
	// Breakout failure: a completed 5m close back inside the opening range.
	in := at(10, 45, 110)
	in.Spot5 = []ind.Candle{{Start: ist(2, 10, 35), Close: 26040}}
	if r, _ := CheckExit(p, in, longExits); r != ExitInvalidation {
		t.Fatalf("want breakout-failure invalidation, got %s", r)
	}
}
