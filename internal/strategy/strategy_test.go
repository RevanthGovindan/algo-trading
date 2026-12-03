package strategy

import (
	"math"
	"testing"
	"time"

	"github.com/zerodha/gokiteconnect/v4/models"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/costs"
	ind "github.com/revanthg/algo-options/internal/indicators"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/options"
)

var sess = config.Session{
	Open: config.Clock{H: 9, M: 15}, OREnd: config.Clock{H: 9, M: 45}, EntryStart: config.Clock{H: 9, M: 45},
	EntryEnd: config.Clock{H: 14}, SquareOff: config.Clock{H: 15, M: 10}, Close: config.Clock{H: 15, M: 30},
}

var reg = config.Regime{
	VWAPWindow: 6, VWAPMinCount: 5, EMAFast: 20, EMASlow: 50, MaxDayRangeATR: 0.8, RSIPeriod: 14,
	RSITrendMin: 55, RSITrendMax: 75, BreakoutVolMult: 1.2, LookbackDays: 20, ATRPeriod: 14,
	RangeMinVWAPCrosses: 4, RangeMaxORWidthATR: 0.4, RangeRSIMin: 40, RangeRSIMax: 60, EnableIronCondor: true,
}

var strikesCfg = config.Strikes{
	ShortDeltaMin: 0.15, ShortDeltaMax: 0.30, EMMultiple: 1.25, LevelATRBuffer: 0.5, Widths: []float64{50, 100, 150},
	MinCreditPctWidth: 0.20, MaxLegSpreadAbs: 0.5, MaxLegSpreadPct: 0.03, MaxCombinedSpreadPctCredit: 0.10,
	MinDepthMultiple: 3, MinVolumeLots: 1000, MinOILots: 5000, MaxQuoteAgeSec: 10,
}

var exitsCfg = config.Exits{StopCreditMultiple: 2, TargetCapturePct: 0.5, SpotStopEMFraction: 0.25, InvalidationCloses: 2}

func ist(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, calendar.IST) }

// trendDay builds a synthetic up-trending session: a quiet opening range,
// then a steady climb with rising futures volume above VWAP. It returns a
// snapshot as of `upto` (exclusive) on Dec 2.
func trendDay(upto time.Time) (Snapshot, DayContext) {
	var hist5 []ind.Candle
	px := 25800.0
	// 3 prior days of gently rising 5m candles (enough for EMA50 on 15m).
	for d := 0; d < 3; d++ {
		for m := 0; m < 75; m++ {
			st := ist(27+d, 9, 15).Add(time.Duration(m*5) * time.Minute)
			if d == 2 {
				st = ist(1, 9, 15).Add(time.Duration(m*5) * time.Minute)
			}
			o := px
			px += 0.6 + 2*math.Sin(float64(m)) // net drift up, with noise
			hist5 = append(hist5, ind.Candle{Start: st, Open: o, High: math.Max(o, px) + 3, Low: math.Min(o, px) - 3, Close: px})
		}
	}
	prevClose := px
	var spot1, fut1 []ind.Candle
	p := prevClose + 10
	for t := ist(2, 9, 15); t.Before(upto); t = t.Add(time.Minute) {
		o := p
		m := t.Sub(ist(2, 9, 15)).Minutes()
		switch {
		case m < 30: // tight opening range
			p += 1.5 * math.Sin(m)
		default: // trend with small pullbacks
			p += 0.9 + 6.0*math.Sin(m/2.5)
		}
		c := ind.Candle{Start: t, Open: o, High: math.Max(o, p) + 1, Low: math.Min(o, p) - 1, Close: p}
		spot1 = append(spot1, c)
		vol := 20000.0
		if m >= 30 {
			vol = 60000
		}
		fut1 = append(fut1, ind.Candle{Start: t, Open: o + 60, High: c.High + 60, Low: c.Low + 60, Close: p + 60, Volume: vol})
	}
	today5 := ind.Aggregate(spot1, 5*time.Minute, 0, false)
	spot5 := append(append([]ind.Candle(nil), hist5...), today5...)
	fut5 := ind.Aggregate(fut1, 5*time.Minute, 0, false)
	vw1 := ind.VWAPSeries(fut1)
	fvw := make([]float64, len(fut5))
	for i := range fut5 {
		fvw[i] = vw1[(i+1)*5-1]
	}
	slotVol := map[int]float64{}
	for m := 9*60 + 15; m < 15*60+30; m += 5 {
		slotVol[m] = 150000 // 5 x 30000 typical
	}
	day := DayContext{PrevClose: prevClose, PrevHigh: prevClose + 20, PrevLow: prevClose - 150, DailyATR: 260, FutVolSlotAvg: slotVol, ATR5SlotMedian: map[int]float64{}}
	snap := Snapshot{
		Now: upto, Spot: p, Spot1: spot1, Spot5: spot5, Spot15: ind.Aggregate(spot5, 15*time.Minute, 0, false),
		Fut5: fut5, FutVWAP5: fvw, FutLTP: p + 60, FutVWAP: vw1[len(vw1)-1], VIX: 13, VIXAt0920: 13,
	}
	return snap, day
}

func TestTrendUpClassified(t *testing.T) {
	snap, day := trendDay(ist(2, 10, 30))
	d, err := Derive(snap, sess, reg)
	if err != nil {
		t.Fatal(err)
	}
	r, checks := Classify(day, snap, d, reg)
	if r != TrendUp {
		t.Fatalf("want TREND_UP, got %s; failed: %+v (rsi %.1f)", r, Failed(checks[TrendUp]), d.RSI)
	}
	if AllPass(checks[TrendDown]) {
		t.Fatal("down checks must not pass on an up day")
	}
}

func TestExhaustedTrendRejected(t *testing.T) {
	snap, day := trendDay(ist(2, 10, 30))
	day.DailyATR = 80 // the day's range is now > 0.8 x ATR
	d, _ := Derive(snap, sess, reg)
	if r, _ := Classify(day, snap, d, reg); r == TrendUp {
		t.Fatal("exhausted move should not qualify")
	}
}

func TestGates(t *testing.T) {
	snap, day := trendDay(ist(2, 10, 30))
	d, _ := Derive(snap, sess, reg)
	f := config.Filters{VIXMin: 10, VIXMax: 22, VIXMaxRisePct: 8, GapMaxPct: 1, MinDTE: 1, MaxDTE: 4}
	cal := calendar.New(nil, nil)
	if g := Gates(snap, d, day, f, sess, cal, 3, false); !AllPass(g) {
		t.Fatalf("gates should pass: %+v", Failed(g))
	}
	snap.VIX = 25
	if AllPass(Gates(snap, d, day, f, sess, cal, 3, false)) {
		t.Fatal("VIX above max must block")
	}
	snap.VIX = 13
	evCal := calendar.New(nil, map[string]string{"2026-12-02": "RBI policy"})
	if AllPass(Gates(snap, d, day, f, sess, evCal, 3, false)) {
		t.Fatal("event day must block")
	}
	if AllPass(Gates(snap, d, day, f, sess, cal, 0, true)) {
		t.Fatal("expiry day must block when disabled")
	}
	snap.Now = ist(2, 14, 5)
	if AllPass(Gates(snap, d, day, f, sess, cal, 3, false)) {
		t.Fatal("after entry window must block")
	}
}

// ---- selection ----

func depth(bid, ask float64, qty uint32) models.Depth {
	var d models.Depth
	for i := 0; i < 5; i++ {
		d.Buy[i] = models.DepthItem{Price: math.Max(bid-float64(i)*0.05, 0.05), Quantity: qty}
		d.Sell[i] = models.DepthItem{Price: ask + float64(i)*0.05, Quantity: qty}
	}
	return d
}

func chain(spot, iv float64, now, exp time.Time) []ChainQuote {
	tt := exp.Sub(now).Hours() / (24 * 365)
	var out []ChainQuote
	tok := uint32(1)
	for k := spot - 1000; k <= spot+1000; k += 50 {
		k = math.Round(k/50) * 50
		for _, typ := range []instruments.OptType{instruments.CE, instruments.PE} {
			call := typ == instruments.CE
			mid := options.Price(call, spot, k, tt, 0.065, iv)
			if mid < 0.1 {
				continue
			}
			half := math.Max(0.05, math.Round(mid*0.004/0.05)*0.05)
			bid, ask := math.Round((mid-half)/0.05)*0.05, math.Round((mid+half)/0.05)*0.05
			q := marketdata.Quote{Token: tok, LTP: mid, Depth: depth(bid, ask, 5000), Volume: 65 * 5000, OI: 65 * 20000, RecvTime: now}
			g := options.Compute(call, spot, k, tt, 0.065, options.ImpliedVol(call, q.Mid(), spot, k, tt, 0.065))
			out = append(out, ChainQuote{Opt: instruments.Option{Token: tok, Symbol: "X", Strike: k, Type: typ, Expiry: exp, LotSize: 65, TickSize: 0.05}, Q: q, Greeks: g})
			tok++
		}
	}
	return out
}

func TestSelectBullPut(t *testing.T) {
	now := ist(2, 10, 30)
	exp := time.Date(2026, 12, 8, 15, 30, 0, 0, calendar.IST)
	spot := 26000.0
	ch := chain(spot, 0.13, now, exp)
	iv := ATMIV(ch, spot)
	em := ExpectedMove(spot, iv, 300)
	c, checks := Select(SelectInput{
		Setup: BullPut, Chain: ch, Spot: spot, EM: em, ATMIV: iv, Now: now, Expiry: exp, DTE: 4,
		Levels: Levels{PutMax: 25900, CallMin: math.Inf(1)}, RiskBudget: 5000,
	}, strikesCfg)
	if c == nil {
		t.Fatalf("no candidate: %+v", checks)
	}
	if c.ShortPut >= spot-strikesCfg.EMMultiple*em || c.ShortPut > 25900 {
		t.Fatalf("short put %v too close (EM %.0f)", c.ShortPut, em)
	}
	var short, long Leg
	for _, l := range c.Legs {
		if l.Side == costs.Sell {
			short = l
		} else {
			long = l
		}
	}
	if math.Abs(short.Delta) < 0.15 || math.Abs(short.Delta) > 0.30 {
		t.Fatalf("short delta %v", short.Delta)
	}
	if long.Opt.Strike != short.Opt.Strike-c.Width {
		t.Fatal("long leg must be width below short")
	}
	if c.Credit < 0.2*c.Width {
		t.Fatalf("credit %v < 20%% of %v", c.Credit, c.Width)
	}
	if loss := c.MaxLossPerUnit * float64(c.LotSize*c.Lots); loss > 5000 {
		t.Fatalf("max loss %v exceeds budget", loss)
	}
	if c.NetTheta <= 0 {
		t.Fatalf("credit spread should have positive theta, got %v", c.NetTheta)
	}
}

func TestSelectRejectsWideSpreads(t *testing.T) {
	now := ist(2, 10, 30)
	exp := time.Date(2026, 12, 8, 15, 30, 0, 0, calendar.IST)
	ch := chain(26000, 0.13, now, exp)
	for i := range ch {
		b, a := ch[i].Q.Bid(), ch[i].Q.Ask()
		ch[i].Q.Depth = depth(b-1, a+1, 5000)
	}
	c, _ := Select(SelectInput{Setup: BullPut, Chain: ch, Spot: 26000, EM: 120, ATMIV: 0.13, Now: now, Expiry: exp, DTE: 4,
		Levels: Levels{PutMax: 25900, CallMin: math.Inf(1)}, RiskBudget: 5000}, strikesCfg)
	if c != nil {
		t.Fatal("illiquid chain must be rejected")
	}
}

func TestSelectRejectsTinyBudget(t *testing.T) {
	now := ist(2, 10, 30)
	exp := time.Date(2026, 12, 8, 15, 30, 0, 0, calendar.IST)
	ch := chain(26000, 0.13, now, exp)
	c, checks := Select(SelectInput{Setup: BullPut, Chain: ch, Spot: 26000, EM: 120, ATMIV: 0.13, Now: now, Expiry: exp, DTE: 4,
		Levels: Levels{PutMax: 25900, CallMin: math.Inf(1)}, RiskBudget: 500}, strikesCfg)
	if c != nil || AllPass(checks) {
		t.Fatal("must reject when even 1 lot exceeds budget")
	}
}

// ---- exits ----

func pos() OpenPosition {
	return OpenPosition{Setup: BullPut, EntryCredit: 20, ShortPut: 25750, EM: 120, OpenedAt: ist(2, 10, 30), ORHigh: 26050, ORLow: 25950}
}

func TestExitPriority(t *testing.T) {
	p := pos()
	base := ExitInput{Now: ist(2, 11, 0), CostOK: true, SquareOff: sess.SquareOff}

	in := base
	in.CloseCost = 40
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitStopValue {
		t.Fatalf("want stop, got %s", r)
	}
	in.CloseCost = 10
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitTarget {
		t.Fatalf("want target, got %s", r)
	}
	in.CloseCost = 15
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitNone {
		t.Fatalf("want hold, got %s", r)
	}
	in.Now = ist(2, 15, 10)
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitTime {
		t.Fatalf("want time exit, got %s", r)
	}
}

func TestSpotStopOnlyAfterEntry(t *testing.T) {
	p := pos() // put stop at 25750 + 30 = 25780
	in := ExitInput{Now: ist(2, 10, 40), CostOK: true, CloseCost: 15, SquareOff: sess.SquareOff}
	in.Spot5 = []ind.Candle{{Start: ist(2, 10, 25), Close: 25700}} // closed at 10:30, not after entry
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitNone {
		t.Fatalf("pre-entry candle must not stop: %s", r)
	}
	in.Spot5 = append(in.Spot5, ind.Candle{Start: ist(2, 10, 30), Close: 25779})
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitStopSpot {
		t.Fatalf("want spot stop, got %s", r)
	}
}

func TestInvalidationTwoClosesBelowVWAP(t *testing.T) {
	p := pos()
	in := ExitInput{Now: ist(2, 10, 50), CostOK: true, CloseCost: 15, SquareOff: sess.SquareOff,
		Fut5:     []ind.Candle{{Start: ist(2, 10, 35), Close: 100}, {Start: ist(2, 10, 40), Close: 99}},
		FutVWAP5: []float64{101, 101}}
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitInvalidation {
		t.Fatalf("want invalidation, got %s", r)
	}
	in.FutVWAP5 = []float64{101, 98}
	if r, _ := CheckExit(p, in, exitsCfg); r != ExitNone {
		t.Fatalf("one close below is not enough, got %s", r)
	}
}

func TestCloseCostNeedsBooks(t *testing.T) {
	legs := []Leg{{Opt: instruments.Option{Token: 1}, Side: costs.Sell}, {Opt: instruments.Option{Token: 2}, Side: costs.Buy}}
	q := map[uint32]marketdata.Quote{1: {Depth: depth(30, 30.5, 100)}, 2: {Depth: depth(10, 10.2, 100)}}
	c, ok := CloseCost(legs, q)
	if !ok || math.Abs(c-20.5) > 1e-9 {
		t.Fatalf("cost %v ok %v", c, ok)
	}
	delete(q, 2)
	if _, ok := CloseCost(legs, q); ok {
		t.Fatal("missing leg must not be ok")
	}
}
