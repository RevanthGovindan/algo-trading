package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/confidence"
	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/prob"
	"github.com/revanthg/algo-options/internal/risk"
	"github.com/revanthg/algo-options/internal/strategy"
)

func readyFixture(at string) readyView {
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, calendar.IST)
	hm := func(s string) time.Time {
		t, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-04 "+s, calendar.IST)
		return t
	}
	return readyView{
		Underlying: "NIFTY", Now: hm(at), Mode: "paper", Expiry: day.AddDate(0, 0, 4), DTE: 2, Lot: 65,
		PrevClose: 25648.5, DailyATR: 357, Equity: 500000,
		SessionOpen: hm("09:15"), EntryStart: hm("09:45"), EntryEnd: hm("14:00"),
	}
}

func TestFormatReadyPreMarket(t *testing.T) {
	msg := formatReady(readyFixture("08:45"))
	t.Log("\n" + msg)
	for _, want := range []string{"NIFTY ready</b>", "Fri 04 Dec 08:45", "live data connected", "Tue 08 Dec (DTE 2)", "lot 65", "not halted", "Entries 09:45–14:00"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "mid-session") {
		t.Error("pre-market start labelled mid-session")
	}
}

func TestFormatReadyMidSessionAndHalt(t *testing.T) {
	v := readyFixture("11:20")
	v.Halt = &risk.Halt{Scope: risk.ScopeManual, Reason: "4 consecutive losses"}
	msg := formatReady(v)
	if !strings.Contains(msg, "started mid-session") || !strings.Contains(msg, "HALTED") || !strings.Contains(msg, "4 consecutive losses") {
		t.Fatalf("got:\n%s", msg)
	}
}

func TestFormatLongSignalShowsProbability(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 40, 0, 0, calendar.IST)
	leg := strategy.Leg{Opt: instruments.Option{Symbol: "NIFTY26D0825800CE", Strike: 25800, Type: instruments.CE}, Side: costs.Buy,
		Bid: 142.9, Ask: 143.2, Mid: 143.05, Delta: 0.52, IV: 0.131, Theta: -18.4, Fill: 143.25}
	pos := strategy.OpenPosition{Setup: strategy.LongCall, Legs: []strategy.Leg{leg}, EntryCredit: -143.25, OpenedAt: now, ORHigh: 25680, ORLow: 25568}
	lp := &livePos{Pos: pos, Lots: 1, LotSize: 65, MaxLoss: 143.25 * 65, MidCredit: -143.05, Width: 0}
	c := &strategy.Candidate{Setup: strategy.LongCall, Expiry: time.Date(2026, 12, 8, 15, 30, 0, 0, calendar.IST), DTE: 2,
		Legs: []strategy.Leg{leg}, Credit: -143.2, NetDelta: 0.52, NetTheta: -18.4}
	ex := config.Exits{LongStopPct: 0.3, LongTargetPct: 0.6, LongTimeStopMin: 45, LongTimeStopMinGainPct: 0.1}
	v := signalView{TradeID: 7, Now: now, ValidUntil: now.Add(5 * time.Minute), Underlying: "NIFTY", C: c, P: lp,
		Conf:      confidence.Result{Category: confidence.Unvalidated, Basis: "0 out-of-sample trades in this bucket; 60 needed"},
		StopValue: pos.LongStopValue(ex), TargetValue: pos.LongTargetValue(ex), TimeStopValue: pos.LongTimeStopValue(ex), TimeStopMin: 45,
		EntryMax: 150.36, StopLoss: 143.25 * 0.3 * 65, TargetGross: 143.25 * 0.6 * 65, RoundTrip: 62, TargetNet: 143.25*0.6*65 - 62,
		Spot: 25790, VIX: 15.4, SquareOff: "15:10",
		Prob: prob.Result{Paths: 2000, HorizonMin: 270, Sigma: 0.131, PoP: 0.4575, PTarget: 0.0965, PStop: 0.162, PTime: 0.7415}}
	msg := formatSignal(v)
	t.Log("\n" + msg)
	for _, want := range []string{"Long Call (option buy)", "premium 143.25", "option bid ≤ 100.27", "option bid ≥ 229.20",
		"Probability of profit (model): 46%", "target 10%", "Track record: UNVALIDATED", "not a track record"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q", want)
		}
	}
}
