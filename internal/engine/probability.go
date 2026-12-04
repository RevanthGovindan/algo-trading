package engine

import (
	"math"
	"time"

	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/prob"
	"github.com/revanthg/algo-options/internal/strategy"
)

// probability runs the Monte Carlo estimate for a just-opened position under
// the same exit rules the engine will apply (see package prob for caveats).
func (e *Engine) probability(d *day, now time.Time, pos strategy.OpenPosition, spot, sEff, atmIV, costPerUnit float64) prob.Result {
	ex := e.cfg.Exits
	var legs []prob.Leg
	for _, l := range pos.Legs {
		iv := l.IV
		if math.IsNaN(iv) || iv <= 0 {
			iv = atmIV
		}
		legs = append(legs, prob.Leg{Call: l.Opt.Type == instruments.CE, Strike: l.Opt.Strike, Long: l.Side == costs.Buy, IV: iv})
	}
	todayLeft := int(e.cfg.Session.Close.On(now).Sub(now).Minutes())
	if todayLeft < 0 {
		todayLeft = 0
	}
	in := prob.Input{
		Spot: spot, SEffRatio: sEff / spot, R: e.cfg.Market.RiskFreeRate, Sigma: atmIV, Legs: legs,
		Now: now, SquareOff: e.cfg.Session.SquareOff.On(now), Expiry: d.expiry,
		TradingMinLeft: todayLeft + d.dte*375, Overnights: d.dte,
		Paths: e.cfg.Probability.Paths, Seed: uint64(now.Unix()),
	}
	r := prob.Rules{Long: pos.Setup.IsLong(), EntryCredit: pos.EntryCredit, CostPerUnit: costPerUnit,
		PutStop: math.NaN(), CallStop: math.NaN(), FailBelow: math.NaN(), FailAbove: math.NaN()}
	if r.Long {
		r.StopValue, r.TargetValue = pos.LongStopValue(ex), pos.LongTargetValue(ex)
		r.TimeStopMin, r.TimeStopValue = ex.LongTimeStopMin, pos.LongTimeStopValue(ex)
		if pos.Setup == strategy.LongCall {
			r.FailBelow = pos.ORHigh
		} else {
			r.FailAbove = pos.ORLow
		}
	} else {
		r.StopCost, r.TargetCost = pos.StopCost(ex), pos.TargetCost(ex)
		r.PutStop, r.CallStop = pos.SpotStops(ex)
	}
	return prob.Simulate(in, r)
}
