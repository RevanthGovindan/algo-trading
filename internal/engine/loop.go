package engine

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/zerodha/gokiteconnect/v4/models"

	"github.com/revanthg/algo-options/internal/calendar"
	ind "github.com/revanthg/algo-options/internal/indicators"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/notify"
	"github.com/revanthg/algo-options/internal/options"
	"github.com/revanthg/algo-options/internal/risk"
	"github.com/revanthg/algo-options/internal/store"
	"github.com/revanthg/algo-options/internal/strategy"
)

const (
	candleGrace  = 2 * time.Second
	readyTimeout = 2 * time.Minute
)

// sendReady tells the ops chat the day is set up and the feed is live, so a
// missing message by ~08:50 is itself the alarm.
func (e *Engine) sendReady(ctx context.Context, d *day, now time.Time) {
	open := 0
	if d.pos != nil {
		open = 1
	}
	e.tg.Ops(ctx, formatReady(readyView{
		Underlying: d.u.Name, Now: now, Mode: e.cfg.Mode, Expiry: d.expiry, DTE: d.dte, IsExpiryDay: d.isExpiry,
		Lot: d.uni.Future.LotSize, PrevClose: d.ctx.PrevClose, DailyATR: d.ctx.DailyATR,
		Halt: e.risk.Halt, DayPnL: e.risk.DayPnL(now), WeekPnL: e.risk.WeekPnL(now), MonthPnL: e.risk.MonthPnL(now),
		Equity: e.risk.Equity(), OpenPositions: open,
		SessionOpen: e.cfg.Session.Open.On(now), EntryStart: e.cfg.Session.EntryStart.On(now), EntryEnd: e.cfg.Session.EntryEnd.On(now),
	}))
}

// loop runs every index of the session in this one goroutine: ticks are
// routed to the indices that subscribed to them, and the 1-second clock steps
// each index in turn. It returns after every index has sent its daily report.
func (e *Engine) loop(ctx context.Context, ss *session) error {
	sec := time.NewTicker(time.Second)
	defer sec.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Canceled
		case st := <-ss.stream.Status:
			e.log.Info("ticker", "status", st)
			if st == "connected" {
				for _, d := range ss.days {
					if !d.readySent {
						d.readySent = true
						e.sendReady(ctx, d, time.Now().In(calendar.IST))
					}
				}
			}
		case tk := <-ss.stream.C:
			for _, d := range ss.days {
				if d.subs[tk.InstrumentToken] { // INDIA VIX goes to every index
					e.onTick(d, tk)
				}
			}
		case now := <-sec.C:
			now = now.In(calendar.IST)
			done := true
			for _, d := range ss.days {
				if !d.reported {
					e.step(ctx, d, now)
				}
				done = done && d.reported
			}
			if done {
				return nil
			}
		}
	}
}

// step advances one index by one second.
func (e *Engine) step(ctx context.Context, d *day, now time.Time) {
	s := e.cfg.Session
	d.spot1.Flush(now, candleGrace)
	d.fut1.Flush(now, candleGrace)
	inSession := !now.Before(s.Open.On(now)) && now.Before(s.Close.On(now))

	// Startup watchdog: pre-market there are no health checks, so
	// say so loudly if the feed hasn't connected 2 minutes after start.
	if !d.readySent && !d.readyAlerted && now.Sub(d.preparedAt) >= readyTimeout {
		d.readyAlerted = true
		e.log.Warn("live feed not connected after startup", "u", d.u.Name, "waited", readyTimeout)
		e.st.Event(ctx, "WARN", "not_ready", d.u.Name+": live feed not connected after startup", nil)
		e.tg.Ops(ctx, "⚠️ <b>"+notify.Esc(d.u.Name)+" NOT ready</b>: live data feed not connected "+readyTimeout.String()+" after startup. No entries until it connects; a ✅ ready message follows if it recovers.")
	}
	if inSession {
		e.checkHealth(ctx, d, now)
		e.checkVolatilityHalt(ctx, d, now)
	}
	if d.vix0920 == 0 && d.vix > 0 && strategy.MinuteOfDay(now) >= 9*60+21 {
		d.vix0920 = d.vix
	}
	if d.pos != nil {
		e.manage(ctx, d, now)
	}
	// New completed 5-minute candle?
	if ct := d.spot1.CompletedThrough(); !ct.IsZero() && ct.Truncate(5*time.Minute).After(d.lastFive) {
		d.lastFive = ct.Truncate(5 * time.Minute)
		if ct.Equal(d.lastFive) { // exactly on a 5m boundary
			e.onFiveMinute(ctx, d, now)
		}
	}
	if inSession && now.Sub(d.lastRecord) >= time.Minute {
		d.lastRecord = now
		e.recordQuotes(ctx, d, now)
		e.maybeRecenter(d)
	}
	if !d.squaredOff && !now.Before(s.SquareOff.On(now)) {
		d.squaredOff = true
		if d.pos != nil {
			e.manage(ctx, d, now) // time exit fires
		}
	}
	if !d.reported && !now.Before(s.DailyReport.On(now)) {
		d.reported = true
		e.dailyReport(ctx, d, now)
		e.saveSessionCandles(ctx, d, now)
	}
}

func (e *Engine) onTick(d *day, tk models.Tick) {
	recv := time.Now()
	q := marketdata.FromTick(tk, recv)
	d.quotes[tk.InstrumentToken] = q
	ts := tk.Timestamp.Time
	if ts.IsZero() || ts.Year() < 2000 {
		ts = recv
	}
	switch tk.InstrumentToken {
	case d.uni.IndexToken:
		d.spot1.Update(ts, tk.LastPrice, 0)
	case d.uni.Future.Token:
		d.fut1.Update(ts, tk.LastPrice, float64(tk.VolumeTraded))
	case d.uni.VIXToken:
		d.vix = tk.LastPrice
	}
}

func (e *Engine) spot(d *day) float64 {
	if q, ok := d.quotes[d.uni.IndexToken]; ok && q.LTP > 0 {
		return q.LTP
	}
	if n := len(d.spot1.Done); n > 0 {
		return d.spot1.Done[n-1].Close
	}
	return d.ctx.PrevClose
}

// resubscribe sets the stream to index, VIX, futures and chain around `center`,
// always keeping the legs of an open position.
func (e *Engine) resubscribe(d *day, center float64) {
	d.center = center
	toks := []uint32{d.uni.IndexToken, d.uni.VIXToken, d.uni.Future.Token}
	for _, o := range d.uni.Near(d.expiry, center, e.cfg.Market.StrikesAroundATM) {
		toks = append(toks, o.Token)
	}
	if d.pos != nil {
		for _, l := range d.pos.Pos.Legs {
			toks = append(toks, l.Opt.Token)
		}
	}
	d.subs = map[uint32]bool{}
	for _, t := range toks {
		d.subs[t] = true
	}
	// One stream for all indices: subscribe to the union.
	union := map[uint32]bool{}
	var all []uint32
	for _, x := range d.sess.days {
		for t := range x.subs {
			if !union[t] {
				union[t] = true
				all = append(all, t)
			}
		}
	}
	if len(d.sess.days) == 0 || !containsDay(d.sess.days, d) { // during preparation
		for t := range d.subs {
			if !union[t] {
				union[t] = true
				all = append(all, t)
			}
		}
	}
	d.stream.SetTokens(all)
}

func containsDay(ds []*day, d *day) bool {
	for _, x := range ds {
		if x == d {
			return true
		}
	}
	return false
}

func (e *Engine) maybeRecenter(d *day) {
	sp := e.spot(d)
	if math.Abs(sp-d.center) > 5*d.uni.StrikeStep {
		e.log.Info("recentering chain", "u", d.u.Name, "from", d.center, "to", sp)
		e.resubscribe(d, sp)
	}
}

// ---- health & kill switches ----

func (e *Engine) checkHealth(ctx context.Context, d *day, now time.Time) {
	r := e.cfg.Risk
	var why string
	age := func(tok uint32) float64 {
		q, ok := d.quotes[tok]
		if !ok {
			return math.Inf(1)
		}
		return now.Sub(q.RecvTime).Seconds()
	}
	warm := now.Sub(e.cfg.Session.Open.On(now)) > 30*time.Second
	switch {
	case !d.stream.Connected():
		why = "websocket disconnected"
	case warm && age(d.uni.IndexToken) > r.StaleIndexSec:
		why = fmt.Sprintf("%s index tick stale %.0fs", d.u.Name, age(d.uni.IndexToken))
	case warm && age(d.uni.Future.Token) > 2*r.StaleIndexSec:
		why = fmt.Sprintf("%s futures tick stale %.0fs", d.u.Name, age(d.uni.Future.Token))
	case warm && age(d.uni.VIXToken) > r.StaleVIXSec:
		why = fmt.Sprintf("INDIA VIX tick stale %.0fs", age(d.uni.VIXToken))
	case d.stream.Dropped.Load() > d.dropped:
		why = fmt.Sprintf("tick buffer overflow (%d dropped)", d.stream.Dropped.Load())
		d.dropped = d.stream.Dropped.Load()
	}
	if q, ok := d.quotes[d.uni.Future.Token]; ok && q.HasBook() && q.Bid() > q.Ask() {
		why = "crossed futures book"
	}
	if why != "" {
		// Entries are blocked immediately; the alert waits 10s so brief blips
		// (normal WebSocket reconnects) don't spam Telegram.
		if d.healthy {
			d.healthy, d.unhealthyAt = false, now
			d.incidents++
			e.log.Warn("data unhealthy", "u", d.u.Name, "why", why)
			e.st.Event(ctx, "WARN", "data_unhealthy", why, nil)
		}
		d.healthWhy = why
		if !d.alerted && now.Sub(d.unhealthyAt) >= 10*time.Second {
			d.alerted = true
			e.tg.Ops(ctx, "⚠️ <b>"+notify.Esc(d.u.Name)+" data unhealthy</b> for "+now.Sub(d.unhealthyAt).Round(time.Second).String()+": "+notify.Esc(why)+" — no new entries.")
		}
		return
	}
	if !d.healthy {
		down := now.Sub(d.unhealthyAt).Round(time.Second).String()
		e.log.Info("data healthy again", "u", d.u.Name, "after", down)
		e.st.Event(ctx, "INFO", "data_healthy", "recovered after "+down, nil)
		if d.alerted {
			e.tg.Ops(ctx, "✅ "+notify.Esc(d.u.Name)+" data feed healthy again (was down "+down+").")
		}
	}
	d.healthy, d.healthWhy, d.alerted = true, "", false
}

func (e *Engine) checkVolatilityHalt(ctx context.Context, d *day, now time.Time) {
	r := e.cfg.Risk
	if e.risk.Halt.Active(now) {
		return
	}
	var reason string
	if d.vix0920 > 0 && d.vix > 0 && (d.vix/d.vix0920-1)*100 > r.VIXSpikeHaltPct {
		reason = fmt.Sprintf("INDIA VIX up %.1f%% since 09:20 (%.2f → %.2f)", (d.vix/d.vix0920-1)*100, d.vix0920, d.vix)
	}
	if reason == "" {
		cs := d.spot1.Done
		cut := now.Add(-time.Duration(r.SpotMoveWindowMin) * time.Minute)
		sp := e.spot(d)
		for i := len(cs) - 1; i >= 0 && !cs[i].Start.Before(cut); i-- {
			for _, px := range []float64{cs[i].High, cs[i].Low} {
				if mv := math.Abs(sp/px-1) * 100; mv > r.SpotMoveHaltPct {
					reason = fmt.Sprintf("%s moved %.2f%% within %d min", d.u.Name, mv, r.SpotMoveWindowMin)
				}
			}
			if reason != "" {
				break
			}
		}
	}
	if reason != "" {
		h := &risk.Halt{Scope: risk.ScopeDay, Reason: "abnormal volatility: " + reason, Since: now, Until: e.cal.NextTradingDay(now)}
		if e.risk.SetHalt(h, now) {
			e.persistHalt(ctx, h)
		}
	}
}

// ---- chain & greeks ----

func (e *Engine) yearsToExpiry(exp, now time.Time) float64 {
	return exp.Sub(now).Hours() / (24 * 365)
}

func (e *Engine) chain(d *day, now time.Time) []strategy.ChainQuote {
	c, _ := e.chainWithForward(d, now)
	return c
}

// chainWithForward also returns S_eff, the discounted parity-implied forward
// the Greeks were computed from.
func (e *Engine) chainWithForward(d *day, now time.Time) ([]strategy.ChainQuote, float64) {
	spot := e.spot(d)
	t := e.yearsToExpiry(d.expiry, now)
	r := e.cfg.Market.RiskFreeRate
	// Price off the parity-implied forward (discounted back), not raw spot:
	// NIFTY options embed a basis that spot + r alone misses, which skews deltas.
	sEff := spot
	if f, ok := options.ImpliedForward(e.parityPairs(d), spot, t, r); ok {
		sEff = f * math.Exp(-r*t)
	}
	var out []strategy.ChainQuote
	for _, o := range d.uni.Chain(d.expiry) {
		if !d.subs[o.Token] {
			continue
		}
		q, ok := d.quotes[o.Token]
		if !ok {
			continue
		}
		g := options.Greeks{IV: math.NaN(), Delta: math.NaN()}
		if q.HasBook() {
			call := o.Type == instruments.CE
			iv := options.ImpliedVol(call, q.Mid(), sEff, o.Strike, t, r)
			if !math.IsNaN(iv) {
				g = options.Compute(call, sEff, o.Strike, t, r, iv)
			}
		}
		out = append(out, strategy.ChainQuote{Opt: o, Q: q, Greeks: g})
	}
	return out, sEff
}

// parityPairs collects call/put mids per strike for the traded expiry.
func (e *Engine) parityPairs(d *day) []options.ParityPair {
	calls, puts := map[float64]float64{}, map[float64]float64{}
	for _, o := range d.uni.Chain(d.expiry) {
		q, ok := d.quotes[o.Token]
		if !d.subs[o.Token] || !ok || !q.HasBook() {
			continue
		}
		if o.Type == instruments.CE {
			calls[o.Strike] = q.Mid()
		} else {
			puts[o.Strike] = q.Mid()
		}
	}
	var out []options.ParityPair
	for k, c := range calls {
		if p, ok := puts[k]; ok {
			out = append(out, options.ParityPair{Strike: k, Call: c, Put: p})
		}
	}
	return out
}

func (e *Engine) recordQuotes(ctx context.Context, d *day, now time.Time) {
	spot := e.spot(d)
	var rows []store.QuoteRow
	ts := now.Truncate(time.Minute)
	for _, c := range e.chain(d, now) {
		rows = append(rows, store.QuoteRow{
			Underlying: d.u.Name, TS: ts, Token: c.Opt.Token, Symbol: c.Opt.Symbol, Expiry: calendar.Midnight(c.Opt.Expiry), Strike: c.Opt.Strike, Type: string(c.Opt.Type),
			Spot: spot, Bid: c.Q.Bid(), Ask: c.Q.Ask(), BidQty: c.Q.BidQty(), AskQty: c.Q.AskQty(), LTP: c.Q.LTP, Vol: c.Q.Volume, OI: c.Q.OI,
			IV: c.Greeks.IV, Delta: c.Greeks.Delta,
		})
	}
	if err := e.st.InsertQuotes(ctx, rows); err != nil {
		e.log.Warn("record quotes failed", "err", err)
	}
}

// ---- snapshot ----

func (e *Engine) snapshot(d *day, now time.Time) strategy.Snapshot {
	asOf := d.spot1.CompletedThrough()
	today5 := marketdata.Complete(d.spot1.Done, 5*time.Minute, asOf)
	spot5 := append(append([]ind.Candle(nil), d.hist5...), today5...)
	spot15 := marketdata.Complete(spot5, 15*time.Minute, asOf)

	futAsOf := d.fut1.CompletedThrough()
	fut5 := marketdata.Complete(d.fut1.Done, 5*time.Minute, futAsOf)
	vw1 := ind.VWAPSeries(d.fut1.Done)
	fvw5 := make([]float64, len(fut5))
	j := 0
	for i, c := range fut5 {
		end := c.Start.Add(5 * time.Minute)
		fvw5[i] = math.NaN()
		for j < len(d.fut1.Done) && d.fut1.Done[j].Start.Before(end) {
			fvw5[i] = vw1[j]
			j++
		}
	}
	futVWAP := math.NaN()
	if n := len(vw1); n > 0 {
		futVWAP = vw1[n-1]
	}
	futLTP := 0.0
	if q, ok := d.quotes[d.uni.Future.Token]; ok {
		futLTP = q.LTP
	}
	return strategy.Snapshot{
		Now: now, Spot: e.spot(d), Spot1: d.spot1.Done, Spot5: spot5, Spot15: spot15,
		Fut5: fut5, FutVWAP5: fvw5, FutLTP: futLTP, FutVWAP: futVWAP, VIX: d.vix, VIXAt0920: d.vix0920,
	}
}
