package confidence

import (
	"testing"

	"github.com/revanthg/algo-options/internal/config"
)

var p = config.Confidence{MinTrades: 60, MinProfitFactor: 1.3, BootstrapSamples: 2000}

func rep(x float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = x
	}
	return out
}

func TestUnvalidatedBelowMinTrades(t *testing.T) {
	r := Evaluate("b", rep(500, 59), p)
	if r.Category != Unvalidated {
		t.Fatal(r.Category)
	}
}

func TestHighNeedsPositiveLowerBound(t *testing.T) {
	pnls := append(rep(600, 70), rep(-900, 20)...) // mean ~267, PF 2.33
	if r := Evaluate("b", pnls, p); r.Category != High {
		t.Fatalf("%+v", r)
	}
}

func TestHighWinRateNegativeExpectancyIsLow(t *testing.T) {
	// 85% winners but losers are 8x bigger: the classic short-premium trap.
	pnls := append(rep(300, 85), rep(-2400, 15)...)
	r := Evaluate("b", pnls, p)
	if r.Category != Low {
		t.Fatalf("want LOW, got %+v", r)
	}
}

func TestModerateWhenLBNotPositive(t *testing.T) {
	pnls := append(rep(1000, 35), rep(-950, 35)...)
	r := Evaluate("b", pnls, p)
	if r.Category != Moderate {
		t.Fatalf("%+v", r)
	}
}
