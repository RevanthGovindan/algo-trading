package engine

import (
	"context"
	"fmt"
	"math"
	"time"

	kiteconnect "github.com/zerodha/gokiteconnect/v4"

	"github.com/revanthg/algo-options/internal/calendar"
	ind "github.com/revanthg/algo-options/internal/indicators"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/strategy"
)

func toCandles(hs []kiteconnect.HistoricalData) []ind.Candle {
	out := make([]ind.Candle, 0, len(hs))
	for _, h := range hs {
		out = append(out, ind.Candle{Start: h.Date.Time.In(calendar.IST), Open: h.Open, High: h.High, Low: h.Low, Close: h.Close, Volume: float64(h.Volume)})
	}
	return out
}

func before(cs []ind.Candle, t time.Time) []ind.Candle {
	var out []ind.Candle
	for _, c := range cs {
		if c.Start.Before(t) {
			out = append(out, c)
		}
	}
	return out
}

// completedBy keeps candles whose interval ended by `now`.
func completedBy(cs []ind.Candle, iv time.Duration, now time.Time) []ind.Candle {
	var out []ind.Candle
	for _, c := range cs {
		if !c.Start.Add(iv).After(now) {
			out = append(out, c)
		}
	}
	return out
}

// warmup loads history so indicators are valid from the first evaluation and
// a mid-session restart sees the whole day.
func (e *Engine) warmup(ctx context.Context, d *day, now time.Time) error {
	today := d.date
	idx := int(d.uni.IndexToken)
	fut := int(d.uni.Future.Token)
	lookback := e.cfg.Regime.LookbackDays

	daily, err := d.kc.Historical(ctx, idx, "day", today.AddDate(0, 0, -90), now, false)
	if err != nil {
		return fmt.Errorf("daily spot: %w", err)
	}
	prior := before(toCandles(daily), today)
	if len(prior) < e.cfg.Regime.ATRPeriod+1 {
		return fmt.Errorf("only %d daily candles", len(prior))
	}
	last := prior[len(prior)-1]
	d.ctx.PrevClose, d.ctx.PrevHigh, d.ctx.PrevLow = last.Close, last.High, last.Low
	d.ctx.DailyATR = ind.ATR(prior, e.cfg.Regime.ATRPeriod)

	from := today.AddDate(0, 0, -(lookback*7/5 + 10))
	h5, err := d.kc.Historical(ctx, idx, "5minute", from, today, false)
	if err != nil {
		return fmt.Errorf("5m spot: %w", err)
	}
	d.hist5 = before(toCandles(h5), today)
	d.ctx.ATR5SlotMedian = slotMedianATR(d.hist5, e.cfg.Regime.ATRPeriod, lookback)

	f5, err := d.kc.Historical(ctx, fut, "5minute", from, today, true)
	if err != nil || len(f5) == 0 {
		f5, err = d.kc.Historical(ctx, fut, "5minute", from, today, false)
		if err != nil {
			return fmt.Errorf("5m futures: %w", err)
		}
	}
	d.ctx.FutVolSlotAvg = slotAvgVolume(before(toCandles(f5), today), lookback)

	d.spot1 = marketdata.NewBuilder(time.Minute)
	d.fut1 = marketdata.NewBuilder(time.Minute)
	// Only regular-session ticks build candles (no pre-open / connect snapshot).
	ist := now.In(calendar.IST)
	open, closeAt := e.cfg.Session.Open.On(ist), e.cfg.Session.Close.On(ist)
	d.spot1.Session(open, closeAt)
	d.fut1.Session(open, closeAt)
	if now.After(open) {
		s1, err := d.kc.Historical(ctx, idx, "minute", open, now, false)
		if err != nil {
			return fmt.Errorf("1m spot today: %w", err)
		}
		d.spot1.Seed(completedBy(toCandles(s1), time.Minute, now))
		f1, err := d.kc.Historical(ctx, fut, "minute", open, now, false)
		if err != nil {
			return fmt.Errorf("1m futures today: %w", err)
		}
		d.fut1.Seed(completedBy(toCandles(f1), time.Minute, now))
		v1, err := d.kc.Historical(ctx, int(d.uni.VIXToken), "minute", open, now, false)
		if err == nil {
			for _, c := range completedBy(toCandles(v1), time.Minute, now) {
				if strategy.MinuteOfDay(c.Start) == 9*60+20 {
					d.vix0920 = c.Close
				}
				d.vix = c.Close
			}
		}
		// Don't re-trigger evaluations for 5m candles that completed before startup.
		d.lastFive = d.spot1.CompletedThrough().Truncate(5 * time.Minute)
	}
	return nil
}

func slotMedianATR(hist []ind.Candle, period, days int) map[int]float64 {
	atr := ind.ATRSeries(hist, period)
	keep := lastNDays(hist, days)
	bySlot := map[int][]float64{}
	for i, c := range hist {
		if keep[calendar.Day(c.Start)] && !math.IsNaN(atr[i]) {
			s := strategy.MinuteOfDay(c.Start)
			bySlot[s] = append(bySlot[s], atr[i])
		}
	}
	out := map[int]float64{}
	for s, v := range bySlot {
		out[s] = ind.Median(v)
	}
	return out
}

func slotAvgVolume(hist []ind.Candle, days int) map[int]float64 {
	keep := lastNDays(hist, days)
	sum, n := map[int]float64{}, map[int]int{}
	for _, c := range hist {
		if keep[calendar.Day(c.Start)] && c.Volume > 0 {
			s := strategy.MinuteOfDay(c.Start)
			sum[s] += c.Volume
			n[s]++
		}
	}
	out := map[int]float64{}
	for s := range sum {
		out[s] = sum[s] / float64(n[s])
	}
	return out
}

func lastNDays(cs []ind.Candle, n int) map[string]bool {
	var daysSeen []string
	seen := map[string]bool{}
	for _, c := range cs {
		k := calendar.Day(c.Start)
		if !seen[k] {
			seen[k] = true
			daysSeen = append(daysSeen, k)
		}
	}
	if len(daysSeen) > n {
		daysSeen = daysSeen[len(daysSeen)-n:]
	}
	out := map[string]bool{}
	for _, k := range daysSeen {
		out[k] = true
	}
	return out
}
