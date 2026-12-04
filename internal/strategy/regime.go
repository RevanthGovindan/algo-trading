// Package strategy implements the regime-filtered intraday credit-spread rules.
// All functions are pure: same inputs, same decision. They are shared by the
// live paper engine and (later) the backtester.
package strategy

import (
	"fmt"
	"math"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
	ind "github.com/revanthg/algo-options/internal/indicators"
)

type Regime string

const (
	TrendUp   Regime = "TREND_UP"
	TrendDown Regime = "TREND_DOWN"
	Range     Regime = "RANGE"
	NoRegime  Regime = "NONE"
)

type Setup string

const (
	BullPut    Setup = "BULL_PUT"
	BearCall   Setup = "BEAR_CALL"
	IronCondor Setup = "IRON_CONDOR"
	LongCall   Setup = "LONG_CALL"
	LongPut    Setup = "LONG_PUT"
)

// IsLong is true for option-buying setups (single long leg, debit paid).
func (s Setup) IsLong() bool { return s == LongCall || s == LongPut }

// LongSetupFor maps a trend regime to its option-buying setup.
func LongSetupFor(r Regime) (Setup, bool) {
	switch r {
	case TrendUp:
		return LongCall, true
	case TrendDown:
		return LongPut, true
	}
	return "", false
}

func SetupFor(r Regime) (Setup, bool) {
	switch r {
	case TrendUp:
		return BullPut, true
	case TrendDown:
		return BearCall, true
	case Range:
		return IronCondor, true
	}
	return "", false
}

type Check struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

func AllPass(cs []Check) bool {
	for _, c := range cs {
		if !c.Pass {
			return false
		}
	}
	return true
}

func Failed(cs []Check) []Check {
	var out []Check
	for _, c := range cs {
		if !c.Pass {
			out = append(out, c)
		}
	}
	return out
}

// DayContext is computed once per session from history.
type DayContext struct {
	PrevClose, PrevHigh, PrevLow float64
	DailyATR                     float64
	ATR5SlotMedian               map[int]float64 // minute-of-day of 5m candle start -> median ATR(5m)
	FutVolSlotAvg                map[int]float64 // minute-of-day -> avg futures 5m volume
}

// Snapshot is the market as of the last completed 5-minute candle.
type Snapshot struct {
	Now       time.Time
	Spot      float64
	Spot1     []ind.Candle // today, completed 1m (for opening range)
	Spot5     []ind.Candle // prior days + today, completed 5m
	Spot15    []ind.Candle // prior days + today, completed 15m
	Fut5      []ind.Candle // today, completed 5m futures
	FutVWAP5  []float64    // futures session VWAP at each Fut5 close
	FutLTP    float64
	FutVWAP   float64
	VIX       float64
	VIXAt0920 float64
}

// Today5 returns today's completed 5m spot candles.
func (s Snapshot) Today5() []ind.Candle {
	day := calendar.Day(s.Now)
	i := len(s.Spot5)
	for i > 0 && calendar.Day(s.Spot5[i-1].Start) == day {
		i--
	}
	return s.Spot5[i:]
}

type Derived struct {
	ORHigh, ORLow   float64
	DayHigh, DayLow float64
	DayOpen         float64
	RSI             float64
	ATR5            float64
	EMAFast         float64
	EMASlow         float64
	EMAFastPrev     float64
}

func MinuteOfDay(t time.Time) int {
	t = t.In(calendar.IST)
	return t.Hour()*60 + t.Minute()
}

// OpeningRange over 1m candles in [open, orEnd).
func OpeningRange(spot1 []ind.Candle, open, orEnd config.Clock) (hi, lo float64, ok bool) {
	hi, lo = math.Inf(-1), math.Inf(1)
	n := 0
	for _, c := range spot1 {
		m := MinuteOfDay(c.Start)
		if m >= open.Minutes() && m < orEnd.Minutes() {
			hi = math.Max(hi, c.High)
			lo = math.Min(lo, c.Low)
			n++
		}
	}
	// require most of the window (tolerate a couple of missing minutes)
	need := orEnd.Minutes() - open.Minutes() - 3
	return hi, lo, n >= need && n > 0
}

func Derive(s Snapshot, sess config.Session, p config.Regime) (Derived, error) {
	var d Derived
	var ok bool
	d.ORHigh, d.ORLow, ok = OpeningRange(s.Spot1, sess.Open, sess.OREnd)
	if !ok {
		return d, fmt.Errorf("opening range incomplete")
	}
	today := s.Today5()
	if len(today) == 0 {
		return d, fmt.Errorf("no 5m candles today")
	}
	d.DayOpen = today[0].Open
	d.DayHigh, d.DayLow = math.Inf(-1), math.Inf(1)
	for _, c := range today {
		d.DayHigh = math.Max(d.DayHigh, c.High)
		d.DayLow = math.Min(d.DayLow, c.Low)
	}
	d.RSI = ind.RSI(ind.Closes(s.Spot5), p.RSIPeriod)
	d.ATR5 = ind.ATR(s.Spot5, p.ATRPeriod)
	c15 := ind.Closes(s.Spot15)
	ef, es := ind.EMA(c15, p.EMAFast), ind.EMA(c15, p.EMASlow)
	if n := len(c15); n >= 2 {
		d.EMAFast, d.EMASlow, d.EMAFastPrev = ef[n-1], es[n-1], ef[n-2]
	}
	if math.IsNaN(d.RSI) || math.IsNaN(d.ATR5) || math.IsNaN(d.EMASlow) || math.IsNaN(d.EMAFastPrev) {
		return d, fmt.Errorf("insufficient history for indicators")
	}
	return d, nil
}

// Classify returns the regime with every check that was evaluated. A regime
// is assigned only if all of its checks pass; otherwise NoRegime.
func Classify(day DayContext, s Snapshot, d Derived, p config.Regime) (Regime, map[Regime][]Check) {
	out := map[Regime][]Check{}
	up, down := trendChecks(day, s, d, p, true), trendChecks(day, s, d, p, false)
	out[TrendUp], out[TrendDown] = up, down
	if AllPass(up) {
		return TrendUp, out
	}
	if AllPass(down) {
		return TrendDown, out
	}
	if p.EnableIronCondor {
		rc := rangeChecks(day, s, d, p)
		out[Range] = rc
		if AllPass(rc) {
			return Range, out
		}
	}
	return NoRegime, out
}

func trendChecks(day DayContext, s Snapshot, d Derived, p config.Regime, up bool) []Check {
	var cs []Check
	dir := map[bool]string{true: "above", false: "below"}[up]

	// 1. futures closes vs VWAP
	n, cnt := 0, 0
	for i := len(s.Fut5) - 1; i >= 0 && n < p.VWAPWindow; i-- {
		if math.IsNaN(s.FutVWAP5[i]) {
			continue
		}
		n++
		if (up && s.Fut5[i].Close > s.FutVWAP5[i]) || (!up && s.Fut5[i].Close < s.FutVWAP5[i]) {
			cnt++
		}
	}
	cs = append(cs, Check{"vwap_side", n >= p.VWAPWindow && cnt >= p.VWAPMinCount,
		fmt.Sprintf("%d of last %d fut 5m closes %s VWAP (need %d of %d)", cnt, n, dir, p.VWAPMinCount, p.VWAPWindow)})

	// 2. 15m EMA alignment and slope
	emaOK := (up && d.EMAFast > d.EMASlow && d.EMAFast > d.EMAFastPrev) ||
		(!up && d.EMAFast < d.EMASlow && d.EMAFast < d.EMAFastPrev)
	cs = append(cs, Check{"ema_15m", emaOK, fmt.Sprintf("EMA%d %.1f (prev %.1f) vs EMA%d %.1f", p.EMAFast, d.EMAFast, d.EMAFastPrev, p.EMASlow, d.EMASlow)})

	// 3. opening-range breakout that has held
	today := s.Today5()
	brk := -1
	// Candles inside the OR window can't close outside it, so scanning all is safe.
	for i, c := range today {
		if (up && c.Close > d.ORHigh) || (!up && c.Close < d.ORLow) {
			brk = i
			break
		}
	}
	held := brk >= 0
	if held {
		for _, c := range today[brk:] {
			if (up && c.Close <= d.ORHigh) || (!up && c.Close >= d.ORLow) {
				held = false
				break
			}
		}
	}
	cs = append(cs, Check{"or_breakout_held", held, fmt.Sprintf("OR %.1f-%.1f, breakout idx %d, held=%v", d.ORLow, d.ORHigh, brk, held)})

	// 4. not exhausted
	rng := d.DayHigh - d.DayLow
	cs = append(cs, Check{"day_range_vs_atr", rng < p.MaxDayRangeATR*day.DailyATR,
		fmt.Sprintf("day range %.1f vs %.2f x ATR %.1f", rng, p.MaxDayRangeATR, day.DailyATR)})

	// 5. RSI band
	rsiOK := (up && d.RSI >= p.RSITrendMin && d.RSI <= p.RSITrendMax) ||
		(!up && d.RSI <= 100-p.RSITrendMin && d.RSI >= 100-p.RSITrendMax)
	cs = append(cs, Check{"rsi_band", rsiOK, fmt.Sprintf("RSI(5m) %.1f", d.RSI)})

	// 6. breakout candle volume (futures)
	volOK, detail := false, "no breakout candle"
	if brk >= 0 {
		bc := today[brk]
		slot := MinuteOfDay(bc.Start)
		avg := day.FutVolSlotAvg[slot]
		var fv float64 = math.NaN()
		for _, f := range s.Fut5 {
			if f.Start.Equal(bc.Start) {
				fv = f.Volume
			}
		}
		volOK = avg > 0 && !math.IsNaN(fv) && fv >= p.BreakoutVolMult*avg
		detail = fmt.Sprintf("breakout fut vol %.0f vs %.1fx avg %.0f", fv, p.BreakoutVolMult, avg)
	}
	cs = append(cs, Check{"breakout_volume", volOK, detail})
	return cs
}

func rangeChecks(day DayContext, s Snapshot, d Derived, p config.Regime) []Check {
	var cs []Check
	crosses := 0
	prev := 0
	for i, c := range s.Fut5 {
		if math.IsNaN(s.FutVWAP5[i]) {
			continue
		}
		side := 1
		if c.Close < s.FutVWAP5[i] {
			side = -1
		}
		if prev != 0 && side != prev {
			crosses++
		}
		prev = side
	}
	cs = append(cs, Check{"vwap_crosses", crosses >= p.RangeMinVWAPCrosses, fmt.Sprintf("%d crosses (need %d)", crosses, p.RangeMinVWAPCrosses)})

	w := d.ORHigh - d.ORLow
	cs = append(cs, Check{"or_width", w < p.RangeMaxORWidthATR*day.DailyATR, fmt.Sprintf("OR width %.1f vs %.2f x ATR %.1f", w, p.RangeMaxORWidthATR, day.DailyATR)})

	today := s.Today5()
	slot := MinuteOfDay(today[len(today)-1].Start)
	med := day.ATR5SlotMedian[slot]
	cs = append(cs, Check{"atr5_below_median", med > 0 && d.ATR5 < med, fmt.Sprintf("ATR(5m) %.1f vs slot median %.1f", d.ATR5, med)})

	cs = append(cs, Check{"rsi_neutral", d.RSI >= p.RangeRSIMin && d.RSI <= p.RangeRSIMax, fmt.Sprintf("RSI %.1f", d.RSI)})

	last := today[len(today)-1].Close
	cs = append(cs, Check{"inside_or", last <= d.ORHigh && last >= d.ORLow, fmt.Sprintf("last %.1f in OR %.1f-%.1f", last, d.ORLow, d.ORHigh)})
	return cs
}

// Gates are the hard NO-TRADE filters that do not depend on the regime.
func Gates(s Snapshot, d Derived, day DayContext, f config.Filters, sess config.Session, cal *calendar.Calendar, dte int, isExpiryDay bool) []Check {
	var cs []Check
	now := s.Now.In(calendar.IST)
	m := MinuteOfDay(now)
	cs = append(cs, Check{"entry_window", m >= sess.EntryStart.Minutes() && m < sess.EntryEnd.Minutes(),
		fmt.Sprintf("%s within %s-%s", now.Format("15:04"), sess.EntryStart, sess.EntryEnd)})

	ev, isEvent := cal.Event(now)
	cs = append(cs, Check{"no_event_day", !isEvent, ev})

	cs = append(cs, Check{"vix_range", s.VIX >= f.VIXMin && s.VIX <= f.VIXMax, fmt.Sprintf("VIX %.2f in [%.0f, %.0f]", s.VIX, f.VIXMin, f.VIXMax)})
	rise := math.NaN()
	if s.VIXAt0920 > 0 {
		rise = (s.VIX/s.VIXAt0920 - 1) * 100
	}
	cs = append(cs, Check{"vix_not_rising", !math.IsNaN(rise) && rise <= f.VIXMaxRisePct, fmt.Sprintf("VIX %+.1f%% since 09:20", rise)})

	gap := (d.DayOpen/day.PrevClose - 1) * 100
	gapOK := math.Abs(gap) <= f.GapMaxPct
	if !gapOK {
		// big gap is OK only if price traded back into yesterday's range during the OR
		if gap > 0 && d.ORLow <= day.PrevHigh {
			gapOK = true
		}
		if gap < 0 && d.ORHigh >= day.PrevLow {
			gapOK = true
		}
	}
	cs = append(cs, Check{"gap", gapOK, fmt.Sprintf("open gap %+.2f%%", gap)})

	dteOK := dte >= f.MinDTE && dte <= f.MaxDTE
	if isExpiryDay && !f.AllowExpiryDay {
		dteOK = false
	}
	cs = append(cs, Check{"dte", dteOK, fmt.Sprintf("DTE %d in [%d,%d], expiry-day trading %v", dte, f.MinDTE, f.MaxDTE, f.AllowExpiryDay)})
	return cs
}
