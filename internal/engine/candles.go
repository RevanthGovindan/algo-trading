package engine

import (
	"context"
	"fmt"
	"time"

	kiteconnect "github.com/zerodha/gokiteconnect/v4"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/kite"
	"github.com/revanthg/algo-options/internal/store"
)

// CandleSink is where minute candles are written (the store).
type CandleSink interface {
	UpsertMinuteCandles(ctx context.Context, rows []store.MinuteCandle) error
}

// SaveMinuteCandles fetches Kite's official 1-minute candles for [from, to)
// for one index: its spot, its current futures contract (with OI) and,
// if withVIX, INDIA VIX. Returns the number of rows written per kind.
func SaveMinuteCandles(ctx context.Context, kc *kite.Client, sink CandleSink, u *instruments.Universe,
	underlying, indexSymbol, vixSymbol string, from, to time.Time, withVIX bool) (map[string]int, error) {
	type src struct {
		token            uint32
		under, kind, sym string
		expiry           *time.Time
		oi               bool
	}
	srcs := []src{{u.IndexToken, underlying, "SPOT", indexSymbol, nil, false}}
	if u.Future.Token != 0 {
		exp := calendar.Midnight(u.Future.Expiry)
		srcs = append(srcs, src{u.Future.Token, underlying, "FUT", u.Future.Symbol, &exp, true})
	}
	if withVIX && u.VIXToken != 0 {
		srcs = append(srcs, src{u.VIXToken, "VIX", "VIX", vixSymbol, nil, false})
	}
	counts := map[string]int{}
	for _, s := range srcs {
		var hs []kiteconnect.HistoricalData
		var err error
		if s.oi {
			hs, err = kc.HistoricalOI(ctx, int(s.token), "minute", from, to)
		} else {
			hs, err = kc.Historical(ctx, int(s.token), "minute", from, to, false)
		}
		if err != nil {
			return counts, fmt.Errorf("%s %s minute history: %w", underlying, s.kind, err)
		}
		rows := make([]store.MinuteCandle, 0, len(hs))
		for _, h := range hs {
			r := store.MinuteCandle{Token: s.token, TS: h.Date.Time.In(calendar.IST), Underlying: s.under, Kind: s.kind,
				Symbol: s.sym, Expiry: s.expiry, Open: h.Open, High: h.High, Low: h.Low, Close: h.Close, Volume: int64(h.Volume)}
			if s.oi {
				oi := int64(h.OI)
				r.OI = &oi
			}
			rows = append(rows, r)
		}
		if err := sink.UpsertMinuteCandles(ctx, rows); err != nil {
			return counts, fmt.Errorf("%s %s save: %w", underlying, s.kind, err)
		}
		counts[s.kind] += len(rows)
	}
	return counts, nil
}

// saveSessionCandles runs after an index's daily report: today's candles,
// INDIA VIX only once per session.
func (e *Engine) saveSessionCandles(ctx context.Context, d *day, now time.Time) {
	withVIX := !d.sess.vixSaved
	open, closeAt := e.cfg.Session.Open.On(now), e.cfg.Session.Close.On(now)
	counts, err := SaveMinuteCandles(ctx, d.kc, e.st, d.uni, d.u.Name, d.u.IndexSymbol, e.cfg.Market.VIXSymbol, open, closeAt, withVIX)
	if err != nil {
		e.log.Error("minute candles not saved", "u", d.u.Name, "err", err)
		e.st.Event(ctx, "ERROR", "minute_candles", d.u.Name+": "+err.Error(), nil)
		e.tg.Ops(ctx, fmt.Sprintf("⚠️ %s minute candles not saved today: %s\nRun <code>algo backfill 1</code> before the futures contract expires.", d.u.Name, err))
		return
	}
	if withVIX {
		d.sess.vixSaved = true
	}
	e.log.Info("minute candles saved", "u", d.u.Name, "spot", counts["SPOT"], "fut", counts["FUT"], "vix", counts["VIX"])
}
