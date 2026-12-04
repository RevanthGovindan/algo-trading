package strategy

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/instruments"
)

// BreakoutClose returns when the held opening-range breakout candle closed
// (ok=false if there is no breakout that has held since).
func BreakoutClose(s Snapshot, d Derived, up bool) (time.Time, bool) {
	today := s.Today5()
	brk := -1
	for i, c := range today {
		if (up && c.Close > d.ORHigh) || (!up && c.Close < d.ORLow) {
			brk = i
			break
		}
	}
	if brk < 0 {
		return time.Time{}, false
	}
	for _, c := range today[brk:] {
		if (up && c.Close <= d.ORHigh) || (!up && c.Close >= d.ORLow) {
			return time.Time{}, false
		}
	}
	return today[brk].Start.Add(5 * time.Minute), true
}

// BuyChecks are the extra conditions for buying an option on a trend day
// (on top of every TREND_UP / TREND_DOWN check). They select for fresh
// momentum with enough time left; otherwise the credit spread is used.
func BuyChecks(s Snapshot, d Derived, b config.Buy, up bool, dte int) []Check {
	var cs []Check
	at, ok := BreakoutClose(s, d, up)
	age := s.Now.Sub(at)
	cs = append(cs, Check{"fresh_breakout", ok && age <= time.Duration(b.MaxBreakoutAgeMin)*time.Minute,
		fmt.Sprintf("breakout closed %s ago (max %dm)", age.Round(time.Minute), b.MaxBreakoutAgeMin)})
	rsiOK := (up && d.RSI >= b.RSIMin) || (!up && d.RSI <= 100-b.RSIMin)
	cs = append(cs, Check{"rsi_momentum", rsiOK, fmt.Sprintf("RSI(5m) %.1f (calls >= %.0f, puts <= %.0f)", d.RSI, b.RSIMin, 100-b.RSIMin)})
	cs = append(cs, Check{"buy_dte", dte >= b.MinDTE, fmt.Sprintf("DTE %d (min %d)", dte, b.MinDTE)})
	cs = append(cs, Check{"buy_time", MinuteOfDay(s.Now) < b.LastEntry.Minutes(), fmt.Sprintf("before %s", b.LastEntry)})
	return cs
}

// LongInput carries what SelectLong needs beyond SelectInput.
type LongInput struct {
	SelectInput
	StopPct    float64 // exit when premium falls by this fraction
	PremiumCap float64 // rupees: max total premium paid
}

// SelectLong picks a near-ATM option to buy and sizes it so the loss at the
// premium stop fits the risk budget and the total premium fits the cap.
func SelectLong(in LongInput, b config.Buy, p config.Strikes) (*Candidate, []Check) {
	t := instruments.CE
	if in.Setup == LongPut {
		t = instruments.PE
	}
	var cands []ChainQuote
	for _, c := range in.Chain {
		if c.Opt.Type != t || math.IsNaN(c.Greeks.Delta) {
			continue
		}
		if ad := math.Abs(c.Greeks.Delta); ad >= b.DeltaMin && ad <= b.DeltaMax {
			cands = append(cands, c)
		}
	}
	if len(cands) == 0 {
		return nil, []Check{{string(t) + ":long_strike", false, fmt.Sprintf("no %s with |delta| %.2f-%.2f", t, b.DeltaMin, b.DeltaMax)}}
	}
	// Closest to ATM (|delta| nearest 0.5) first.
	sort.Slice(cands, func(i, j int) bool {
		return math.Abs(math.Abs(cands[i].Greeks.Delta)-0.5) < math.Abs(math.Abs(cands[j].Greeks.Delta)-0.5)
	})
	var lastFail []Check
	for _, c := range cands {
		liq := LiquidityChecks(c, p, in.Now)
		if !AllPass(liq) {
			lastFail = Failed(liq)
			continue
		}
		prem := c.Q.Ask()
		lot := c.Opt.LotSize
		perLot := prem * float64(lot)
		lots := int(math.Floor(in.RiskBudget / (perLot * in.StopPct)))
		if byCap := int(math.Floor(in.PremiumCap / perLot)); byCap < lots {
			lots = byCap
		}
		if byDepth := int(math.Floor(c.Q.DepthQty(false) / (p.MinDepthMultiple * float64(lot)))); byDepth < lots {
			lots = byDepth // buys lift offers
		}
		size := Check{"position_size", lots >= 1, fmt.Sprintf(
			"premium ₹%.0f/lot, loss at %.0f%% stop ₹%.0f/lot, budget ₹%.0f, premium cap ₹%.0f, lots %d",
			perLot, in.StopPct*100, perLot*in.StopPct, in.RiskBudget, in.PremiumCap, lots)}
		if lots < 1 {
			lastFail = []Check{size}
			continue
		}
		leg := mkLeg(c, costs.Buy)
		return &Candidate{
			Setup: in.Setup, Expiry: in.Expiry, DTE: in.DTE, Legs: []Leg{leg},
			Credit: -prem, MidCredit: -c.Q.Mid(), MaxLossPerUnit: prem, LotSize: lot, Lots: lots,
			EM: in.EM, ATMIV: in.ATMIV,
			NetDelta: leg.Delta, NetTheta: leg.Theta, NetGamma: leg.Gamma, NetVega: leg.Vega,
		}, []Check{size}
	}
	return nil, lastFail
}
