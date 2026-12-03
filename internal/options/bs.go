// Package options prices European index options with Black-Scholes (q=0)
// and computes implied volatility and Greeks.
package options

import (
	"math"
	"sort"
)

type Greeks struct {
	IV    float64 // annualised, decimal
	Delta float64
	Gamma float64
	Theta float64 // per calendar day, in price units
	Vega  float64 // per 1 vol point (0.01)
}

func ncdf(x float64) float64 { return 0.5 * math.Erfc(-x/math.Sqrt2) }
func npdf(x float64) float64 { return math.Exp(-0.5*x*x) / math.Sqrt(2*math.Pi) }

func d1d2(s, k, t, r, v float64) (float64, float64) {
	d1 := (math.Log(s/k) + (r+0.5*v*v)*t) / (v * math.Sqrt(t))
	return d1, d1 - v*math.Sqrt(t)
}

// Price of a call (isCall) or put. t in years.
func Price(isCall bool, s, k, t, r, v float64) float64 {
	if t <= 0 || v <= 0 {
		if isCall {
			return math.Max(s-k, 0)
		}
		return math.Max(k-s, 0)
	}
	d1, d2 := d1d2(s, k, t, r, v)
	if isCall {
		return s*ncdf(d1) - k*math.Exp(-r*t)*ncdf(d2)
	}
	return k*math.Exp(-r*t)*ncdf(-d2) - s*ncdf(-d1)
}

// ImpliedVol solves for v by bisection on [0.005, 3]. Returns NaN if the price
// is outside no-arbitrage bounds.
func ImpliedVol(isCall bool, price, s, k, t, r float64) float64 {
	if t <= 0 || price <= 0 {
		return math.NaN()
	}
	lo, hi := 0.005, 3.0
	plo, phi := Price(isCall, s, k, t, r, lo), Price(isCall, s, k, t, r, hi)
	if price < plo || price > phi {
		return math.NaN()
	}
	for i := 0; i < 100; i++ {
		mid := (lo + hi) / 2
		if Price(isCall, s, k, t, r, mid) < price {
			lo = mid
		} else {
			hi = mid
		}
		if hi-lo < 1e-6 {
			break
		}
	}
	return (lo + hi) / 2
}

func Compute(isCall bool, s, k, t, r, v float64) Greeks {
	g := Greeks{IV: v}
	if t <= 0 || v <= 0 || math.IsNaN(v) {
		g.Delta = math.NaN()
		g.Gamma, g.Theta, g.Vega = math.NaN(), math.NaN(), math.NaN()
		return g
	}
	d1, d2 := d1d2(s, k, t, r, v)
	sq := math.Sqrt(t)
	g.Gamma = npdf(d1) / (s * v * sq)
	g.Vega = s * npdf(d1) * sq / 100
	common := -s * npdf(d1) * v / (2 * sq)
	if isCall {
		g.Delta = ncdf(d1)
		g.Theta = (common - r*k*math.Exp(-r*t)*ncdf(d2)) / 365
	} else {
		g.Delta = ncdf(d1) - 1
		g.Theta = (common + r*k*math.Exp(-r*t)*ncdf(-d2)) / 365
	}
	return g
}

type ParityPair struct{ Strike, Call, Put float64 }

// ImpliedForward estimates the forward from put-call parity,
// F = K + (C - P) * e^{rT}, using the median over the 3 strikes nearest spot.
func ImpliedForward(pairs []ParityPair, spot, t, r float64) (float64, bool) {
	if len(pairs) == 0 || t <= 0 {
		return 0, false
	}
	pairs = append([]ParityPair(nil), pairs...) // don't reorder the caller's slice
	sort.Slice(pairs, func(i, j int) bool { return math.Abs(pairs[i].Strike-spot) < math.Abs(pairs[j].Strike-spot) })
	n := min(3, len(pairs))
	fs := make([]float64, 0, n)
	for _, p := range pairs[:n] {
		fs = append(fs, p.Strike+(p.Call-p.Put)*math.Exp(r*t))
	}
	sort.Float64s(fs)
	f := fs[len(fs)/2]
	// sanity: reject absurd forwards (bad quotes)
	if math.Abs(f/spot-1) > 0.02 {
		return 0, false
	}
	return f, true
}
