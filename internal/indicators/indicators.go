// Package indicators holds candle types and pure indicator functions.
// Every function uses only the candles it is given; callers pass completed
// candles only, so there is no look-ahead.
package indicators

import (
	"math"
	"sort"
	"time"
)

type Candle struct {
	Start  time.Time
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
}

func Closes(cs []Candle) []float64 {
	out := make([]float64, len(cs))
	for i, c := range cs {
		out[i] = c.Close
	}
	return out
}

// EMA returns the EMA series (seeded with the SMA of the first `period`
// values). Entries before the seed are NaN.
func EMA(xs []float64, period int) []float64 {
	out := make([]float64, len(xs))
	for i := range out {
		out[i] = math.NaN()
	}
	if period <= 0 || len(xs) < period {
		return out
	}
	sum := 0.0
	for i := 0; i < period; i++ {
		sum += xs[i]
	}
	out[period-1] = sum / float64(period)
	k := 2.0 / float64(period+1)
	for i := period; i < len(xs); i++ {
		out[i] = xs[i]*k + out[i-1]*(1-k)
	}
	return out
}

// RSI is Wilder's RSI of the last value; NaN if not enough data.
func RSI(xs []float64, period int) float64 {
	if period <= 0 || len(xs) < period+1 {
		return math.NaN()
	}
	var gain, loss float64
	for i := 1; i <= period; i++ {
		d := xs[i] - xs[i-1]
		if d > 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	gain /= float64(period)
	loss /= float64(period)
	for i := period + 1; i < len(xs); i++ {
		d := xs[i] - xs[i-1]
		g, l := 0.0, 0.0
		if d > 0 {
			g = d
		} else {
			l = -d
		}
		gain = (gain*float64(period-1) + g) / float64(period)
		loss = (loss*float64(period-1) + l) / float64(period)
	}
	if loss == 0 {
		if gain == 0 {
			return 50
		}
		return 100
	}
	rs := gain / loss
	return 100 - 100/(1+rs)
}

func TrueRange(c, prev Candle, hasPrev bool) float64 {
	tr := c.High - c.Low
	if hasPrev {
		tr = math.Max(tr, math.Max(math.Abs(c.High-prev.Close), math.Abs(c.Low-prev.Close)))
	}
	return tr
}

// ATRSeries is Wilder's ATR at every index (NaN before enough data).
func ATRSeries(cs []Candle, period int) []float64 {
	out := make([]float64, len(cs))
	for i := range out {
		out[i] = math.NaN()
	}
	if period <= 0 || len(cs) < period {
		return out
	}
	sum := 0.0
	for i := 0; i < period; i++ {
		sum += TrueRange(cs[i], cs[max(i-1, 0)], i > 0)
	}
	out[period-1] = sum / float64(period)
	for i := period; i < len(cs); i++ {
		tr := TrueRange(cs[i], cs[i-1], true)
		out[i] = (out[i-1]*float64(period-1) + tr) / float64(period)
	}
	return out
}

func ATR(cs []Candle, period int) float64 {
	s := ATRSeries(cs, period)
	if len(s) == 0 {
		return math.NaN()
	}
	return s[len(s)-1]
}

// VWAPSeries returns cumulative VWAP (typical price weighted by volume) after
// each candle. Candles must belong to one session.
func VWAPSeries(cs []Candle) []float64 {
	out := make([]float64, len(cs))
	var pv, v float64
	for i, c := range cs {
		tp := (c.High + c.Low + c.Close) / 3
		pv += tp * c.Volume
		v += c.Volume
		if v > 0 {
			out[i] = pv / v
		} else {
			out[i] = math.NaN()
		}
	}
	return out
}

func Median(xs []float64) float64 {
	var v []float64
	for _, x := range xs {
		if !math.IsNaN(x) {
			v = append(v, x)
		}
	}
	if len(v) == 0 {
		return math.NaN()
	}
	sort.Float64s(v)
	m := len(v) / 2
	if len(v)%2 == 1 {
		return v[m]
	}
	return (v[m-1] + v[m]) / 2
}

// Aggregate merges candles into buckets of `every` (aligned to the clock of
// each candle's Start, e.g. 5m -> 15m on :15/:30/:45/:00 for NSE). Only
// complete buckets (with `n` source candles) are returned when complete=true.
func Aggregate(cs []Candle, every time.Duration, n int, complete bool) []Candle {
	var out []Candle
	counts := []int{}
	for _, c := range cs {
		b := c.Start.Truncate(every)
		// Truncate works in UTC; IST is UTC+5:30 so 15m/5m buckets still align.
		if len(out) > 0 && out[len(out)-1].Start.Equal(b) {
			l := &out[len(out)-1]
			l.High = math.Max(l.High, c.High)
			l.Low = math.Min(l.Low, c.Low)
			l.Close = c.Close
			l.Volume += c.Volume
			counts[len(counts)-1]++
			continue
		}
		out = append(out, Candle{Start: b, Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume})
		counts = append(counts, 1)
	}
	if complete {
		var f []Candle
		for i, c := range out {
			if counts[i] >= n {
				f = append(f, c)
			}
		}
		return f
	}
	return out
}
