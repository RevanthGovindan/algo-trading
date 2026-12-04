// Package prob estimates, by Monte Carlo, how a position is likely to end
// under the engine's own exit rules. It is a MODEL estimate: spot follows a
// driftless lognormal walk at the option-implied volatility, IVs stay
// constant, options are valued at Black-Scholes mid, and the VWAP-based
// invalidation exits are not simulated. It says nothing about whether the
// setup has an edge; that comes only from the confidence track record.
//
// Time is measured on one variance clock for both spot moves and option
// values: IntradayVarShare of each trading day's variance accrues over its
// 375 minutes, the rest overnight. (Mixing a trading-minute clock for moves
// with a calendar clock for decay hands long options a free lunch.)
package prob

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/revanthg/algo-options/internal/options"
)

// Leg is one option in the position. Long=true means we own it.
type Leg struct {
	Call   bool
	Strike float64
	Long   bool
	IV     float64
}

// Rules mirror strategy.CheckExit (prices are per unit).
type Rules struct {
	Long        bool    // single long option (debit) vs credit structure
	EntryCredit float64 // signed: credit > 0, debit < 0
	CostPerUnit float64 // estimated round-trip costs / quantity

	// Credit structures: exit when cost to close crosses these.
	StopCost, TargetCost float64
	// Credit structures: 5m spot closes that stop the trade (NaN if unused).
	PutStop, CallStop float64

	// Long options: exit when the option's value crosses these.
	StopValue, TargetValue float64
	TimeStopMin            int     // 0 = off
	TimeStopValue          float64 // after TimeStopMin, exit if value < this
	// Long options: breakout failure, spot back inside the opening range (NaN if unused).
	FailBelow, FailAbove float64
}

type Input struct {
	Spot      float64
	SEffRatio float64 // price options off spot x ratio (parity-implied forward, discounted)
	R         float64
	Sigma     float64 // ATM IV (calendar-time basis, as computed by the engine)
	Legs      []Leg   // IVs on the same calendar-time basis
	Now       time.Time
	SquareOff time.Time
	Expiry    time.Time

	TradingMinLeft int // trading minutes from Now to expiry (today's rest + 375 per session)
	Overnights     int // overnight gaps before expiry (= trading sessions after today)

	Paths int
	Seed  uint64
}

// IntradayVarShare is the fraction of a trading day's variance assumed to
// occur during market hours (the rest is the overnight gap).
const IntradayVarShare = 0.75

type Result struct {
	Paths      int     `json:"paths"`
	HorizonMin int     `json:"horizon_min"`
	Sigma      float64 `json:"sigma"`
	PoP        float64 `json:"pop"`      // P(net P&L > 0) at exit
	PTarget    float64 `json:"p_target"` // exited at target
	PStop      float64 `json:"p_stop"`   // exited at a stop (value, spot or breakout failure)
	PTime      float64 `json:"p_time"`   // exited at square-off or no-follow-through
	MeanPnL    float64 `json:"mean_pnl"` // per unit, net of costs, under the model
}

const minutesPerYear = 252 * 375

// tau is variance-time (years) left to expiry after m simulated minutes.
func (in Input) tau(m int) float64 {
	return IntradayVarShare*float64(in.TradingMinLeft-m)/minutesPerYear + (1-IntradayVarShare)*float64(in.Overnights)/252
}

// value of the position (per unit) at spot after m minutes; k rescales the
// calendar-basis IVs to the variance clock.
func (in Input) value(spot float64, m int, k float64) float64 {
	s := spot * in.SEffRatio
	tau := math.Max(in.tau(m), 1e-9)
	v := 0.0
	for _, l := range in.Legs {
		px := options.Price(l.Call, s, l.Strike, tau, in.R, l.IV*k)
		if l.Long {
			v += px
		} else {
			v -= px
		}
	}
	return v
}

// Simulate runs the paths minute by minute until the first exit rule fires.
func Simulate(in Input, r Rules) Result {
	horizon := int(in.SquareOff.Sub(in.Now).Minutes())
	res := Result{Paths: in.Paths, HorizonMin: horizon, Sigma: in.Sigma}
	if horizon > in.TradingMinLeft {
		horizon = in.TradingMinLeft
	}
	if in.Paths <= 0 || horizon <= 0 || in.Sigma <= 0 || in.Spot <= 0 {
		return res
	}
	if in.SEffRatio == 0 {
		in.SEffRatio = 1
	}
	tau0 := in.tau(0)
	cal0 := in.Expiry.Sub(in.Now).Hours() / (24 * 365)
	if tau0 <= 0 || cal0 <= 0 {
		return res
	}
	// Same total variance to expiry on both clocks: IV_cal^2 * T_cal = IV_var^2 * tau.
	k := math.Sqrt(cal0 / tau0)
	sigma := in.Sigma * k
	dt := IntradayVarShare / minutesPerYear // variance-time per trading minute
	drift := -0.5 * sigma * sigma * dt
	vol := sigma * math.Sqrt(dt)
	rng := rand.New(rand.NewPCG(in.Seed, 0x5eed))
	var wins, target, stop, timed int
	var sum float64
	for p := 0; p < in.Paths; p++ {
		s := in.Spot
		exitV := math.NaN()
		kind := 0 // 1 target, 2 stop, 3 time
		for m := 1; m <= horizon; m++ {
			s *= math.Exp(drift + vol*rng.NormFloat64())
			v := in.value(s, m, k)
			fiveMin := m%5 == 0
			if r.Long {
				switch {
				case v <= r.StopValue:
					kind = 2
				case fiveMin && (s <= r.FailBelow || s >= r.FailAbove):
					kind = 2
				case v >= r.TargetValue:
					kind = 1
				case r.TimeStopMin > 0 && m >= r.TimeStopMin && v < r.TimeStopValue:
					kind = 3
				}
			} else {
				closeCost := -v
				switch {
				case closeCost >= r.StopCost:
					kind = 2
				case fiveMin && (s <= r.PutStop || s >= r.CallStop):
					kind = 2
				case closeCost <= r.TargetCost:
					kind = 1
				}
			}
			if kind != 0 || m == horizon {
				if kind == 0 {
					kind = 3
				}
				exitV = v
				break
			}
		}
		pnl := r.EntryCredit + exitV - r.CostPerUnit
		sum += pnl
		if pnl > 0 {
			wins++
		}
		switch kind {
		case 1:
			target++
		case 2:
			stop++
		default:
			timed++
		}
	}
	n := float64(in.Paths)
	res.PoP, res.PTarget, res.PStop, res.PTime = float64(wins)/n, float64(target)/n, float64(stop)/n, float64(timed)/n
	res.MeanPnL = sum / n
	return res
}
