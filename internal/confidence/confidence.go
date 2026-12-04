// Package confidence rates a setup from out-of-sample trade outcomes in its
// bucket, not from indicator scores. With too few outcomes the honest answer
// is UNVALIDATED.
package confidence

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
)

type Category string

const (
	High        Category = "HIGH"
	Moderate    Category = "MODERATE"
	Low         Category = "LOW"
	Unvalidated Category = "UNVALIDATED"
)

type Result struct {
	Bucket       string   `json:"bucket"`
	Category     Category `json:"category"`
	N            int      `json:"n"`
	WinRate      float64  `json:"win_rate"`
	WinRateLB    float64  `json:"win_rate_lb95"` // Wilson lower bound
	MeanPnL      float64  `json:"mean_pnl"`
	MeanPnLLB    float64  `json:"mean_pnl_lb95"` // bootstrap 2.5th percentile
	ProfitFactor float64  `json:"profit_factor"`
	Basis        string   `json:"basis"`
}

func dteBand(dte int) string {
	switch {
	case dte <= 1:
		return "DTE1"
	case dte <= 3:
		return "DTE2-3"
	case dte <= 7:
		return "DTE4-7"
	case dte <= 14:
		return "DTE8-14"
	default:
		return "DTE15+"
	}
}

func vixBand(v float64) string {
	switch {
	case v < 12:
		return "VIX<12"
	case v < 16:
		return "VIX12-16"
	case v <= 22:
		return "VIX16-22"
	default:
		return "VIX>22"
	}
}

func timeBand(t time.Time) string {
	t = t.In(calendar.IST)
	m := t.Hour()*60 + t.Minute()
	switch {
	case m < 11*60:
		return "T0945-1100"
	case m < 12*60+30:
		return "T1100-1230"
	default:
		return "T1230-1400"
	}
}

// Bucket groups comparable trades: index, setup, DTE band, VIX band, time band.
func Bucket(underlying, setup string, dte int, vix float64, t time.Time) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s", underlying, setup, dteBand(dte), vixBand(vix), timeBand(t))
}

func wilsonLB(wins, n int) float64 {
	if n == 0 {
		return 0
	}
	z := 1.96
	p := float64(wins) / float64(n)
	nn := float64(n)
	den := 1 + z*z/nn
	centre := p + z*z/(2*nn)
	adj := z * math.Sqrt(p*(1-p)/nn+z*z/(4*nn*nn))
	return (centre - adj) / den
}

func bootstrapMeanLB(xs []float64, samples int) float64 {
	if len(xs) == 0 || samples <= 0 {
		return math.NaN()
	}
	r := rand.New(rand.NewPCG(42, 7)) // deterministic
	means := make([]float64, samples)
	for s := range means {
		sum := 0.0
		for range xs {
			sum += xs[r.IntN(len(xs))]
		}
		means[s] = sum / float64(len(xs))
	}
	sort.Float64s(means)
	return means[int(0.025*float64(samples))]
}

// Evaluate computes the category for a bucket from its outcomes' net P&L.
func Evaluate(bucket string, pnls []float64, p config.Confidence) Result {
	r := Result{Bucket: bucket, N: len(pnls)}
	wins := 0
	var gw, gl, sum float64
	for _, x := range pnls {
		sum += x
		if x > 0 {
			wins++
			gw += x
		} else {
			gl -= x
		}
	}
	if r.N > 0 {
		r.WinRate = float64(wins) / float64(r.N)
		r.MeanPnL = sum / float64(r.N)
	}
	r.WinRateLB = wilsonLB(wins, r.N)
	r.MeanPnLLB = bootstrapMeanLB(pnls, p.BootstrapSamples)
	if gl > 0 {
		r.ProfitFactor = gw / gl
	} else if gw > 0 {
		r.ProfitFactor = math.Inf(1)
	}

	switch {
	case r.N < p.MinTrades:
		r.Category = Unvalidated
		r.Basis = fmt.Sprintf("%d out-of-sample trades in this bucket; %d needed before any confidence is claimed", r.N, p.MinTrades)
	case r.MeanPnLLB > 0 && r.ProfitFactor >= p.MinProfitFactor:
		r.Category = High
		r.Basis = fmt.Sprintf("n=%d, win %.0f%% (95%% LB %.0f%%), mean ₹%.0f (95%% LB ₹%.0f), PF %.2f", r.N, r.WinRate*100, r.WinRateLB*100, r.MeanPnL, r.MeanPnLLB, r.ProfitFactor)
	case r.MeanPnL > 0:
		r.Category = Moderate
		r.Basis = fmt.Sprintf("n=%d, mean ₹%.0f but 95%% LB ₹%.0f ≤ 0 or PF %.2f < %.2f", r.N, r.MeanPnL, r.MeanPnLLB, r.ProfitFactor, p.MinProfitFactor)
	default:
		r.Category = Low
		r.Basis = fmt.Sprintf("n=%d, mean ₹%.0f ≤ 0", r.N, r.MeanPnL)
	}
	return r
}
