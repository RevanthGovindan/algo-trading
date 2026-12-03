package indicators

import (
	"math"
	"testing"
	"time"
)

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestEMA(t *testing.T) {
	xs := []float64{1, 2, 3, 4, 5, 6}
	e := EMA(xs, 3)
	if !math.IsNaN(e[1]) || e[2] != 2 {
		t.Fatalf("seed wrong: %v", e)
	}
	// k=0.5: e3 = 4*.5 + 2*.5 = 3, e4 = 4, e5 = 5
	if e[3] != 3 || e[4] != 4 || e[5] != 5 {
		t.Fatalf("ema wrong: %v", e)
	}
}

func TestRSIBounds(t *testing.T) {
	up := []float64{}
	for i := 0; i < 30; i++ {
		up = append(up, float64(i))
	}
	if RSI(up, 14) != 100 {
		t.Fatal("monotonic up should be 100")
	}
	flat := make([]float64, 30)
	if RSI(flat, 14) != 50 {
		t.Fatal("flat should be 50")
	}
	// Classic Wilder example values (Stockcharts): ~70.46 after 14 periods.
	x := []float64{44.34, 44.09, 44.15, 43.61, 44.33, 44.83, 45.10, 45.42, 45.84, 46.08, 45.89, 46.03, 45.61, 46.28, 46.28}
	if r := RSI(x, 14); !near(r, 70.46, 0.1) {
		t.Fatalf("rsi %v", r)
	}
}

func TestATRAndVWAP(t *testing.T) {
	base := time.Date(2026, 1, 1, 9, 15, 0, 0, time.UTC)
	cs := []Candle{
		{Start: base, Open: 10, High: 12, Low: 9, Close: 11, Volume: 100},
		{Start: base.Add(time.Minute), Open: 11, High: 13, Low: 10, Close: 12, Volume: 300},
	}
	if a := ATR(cs, 2); a != 3 {
		t.Fatalf("atr %v", a)
	}
	v := VWAPSeries(cs)
	want := ((12+9+11)/3.0*100 + (13+10+12)/3.0*300) / 400
	if !near(v[1], want, 1e-9) {
		t.Fatalf("vwap %v want %v", v[1], want)
	}
}

func TestAggregate(t *testing.T) {
	base := time.Date(2026, 1, 1, 3, 45, 0, 0, time.UTC) // 09:15 IST
	var cs []Candle
	for i := 0; i < 4; i++ {
		cs = append(cs, Candle{Start: base.Add(time.Duration(i) * 5 * time.Minute), Open: float64(i), High: float64(i + 1), Low: float64(i), Close: float64(i), Volume: 1})
	}
	agg := Aggregate(cs, 15*time.Minute, 3, true)
	if len(agg) != 1 || agg[0].High != 3 || agg[0].Close != 2 || agg[0].Volume != 3 {
		t.Fatalf("agg %+v", agg)
	}
}
