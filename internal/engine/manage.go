package engine

import (
	"context"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/paper"
	"github.com/revanthg/algo-options/internal/risk"
	"github.com/revanthg/algo-options/internal/store"
	"github.com/revanthg/algo-options/internal/strategy"
)

func (e *Engine) manage(ctx context.Context, d *day, now time.Time) {
	p := d.pos
	cost, ok := strategy.CloseCost(p.Pos.Legs, d.quotes)
	snap := e.snapshot(d, now)
	in := strategy.ExitInput{
		Now: now, CloseCost: cost, CostOK: ok && d.healthy,
		Spot5: snap.Today5(), Fut5: snap.Fut5, FutVWAP5: snap.FutVWAP5, SquareOff: e.cfg.Session.SquareOff,
	}
	reason, detail := strategy.CheckExit(p.Pos, in, e.cfg.Exits)
	if reason == strategy.ExitNone && !d.healthy && now.Sub(d.unhealthyAt).Seconds() >= e.cfg.Risk.StaleFlattenSec {
		reason, detail = strategy.ExitEmergency, "data unhealthy for "+now.Sub(d.unhealthyAt).Round(time.Second).String()+": "+d.healthWhy
	}
	if reason == strategy.ExitNone {
		return
	}
	e.closePaper(ctx, d, now, reason, detail)
}

func (e *Engine) closePaper(ctx context.Context, d *day, now time.Time, reason strategy.ExitReason, detail string) {
	p := d.pos
	qty := p.Qty()
	legs, debit, mid, exitCosts, _ := paper.Close(p.Pos.Legs, d.quotes, qty, e.cfg.Paper.SlippageTicks, e.costFn)
	gross := (p.Pos.EntryCredit - debit) * float64(qty)
	totalCosts := p.EntryCosts + exitCosts.Total
	net := gross - totalCosts
	if err := e.st.CloseTrade(ctx, store.TradeClose{
		ID: p.TradeID, ClosedAt: now, ExitDebit: debit, ExitMid: mid, GrossPnL: gross, Costs: totalCosts, NetPnL: net,
		Reason: string(reason), Detail: detail, Legs: legs, Bucket: p.Bucket, MaxLoss: p.MaxLoss,
	}); err != nil {
		// Keep the position in memory and retry next second rather than lose it.
		e.log.Error("close trade db", "err", err)
		return
	}
	d.pos = nil
	halt := e.risk.OnClosed(risk.ClosedTrade{Underlying: d.u.Name, Setup: p.Pos.Setup, ClosedAt: now, NetPnL: net, Reason: reason}, e.cal)

	e.tg.Channel(ctx, formatExit(exitView{
		P: p, Now: now, Reason: reason, Detail: detail, Debit: debit, MidDebit: mid, Gross: gross, Costs: totalCosts, Net: net,
		DayPnL: e.risk.DayPnL(now), WeekPnL: e.risk.WeekPnL(now), MonthPnL: e.risk.MonthPnL(now),
		Equity: e.risk.Equity(), Drawdown: e.risk.Drawdown(), Legs: legs, Quotes: d.quotes, Underlying: d.u.Name,
	}))
	e.log.Info("paper position closed", "trade", p.TradeID, "reason", reason, "net", net)
	e.persistHalt(ctx, halt)
}

type exitView struct {
	P                         *livePos
	Now                       time.Time
	Reason                    strategy.ExitReason
	Detail                    string
	Debit, MidDebit           float64
	Gross, Costs, Net         float64
	DayPnL, WeekPnL, MonthPnL float64
	Equity, Drawdown          float64
	Legs                      []strategy.Leg
	Quotes                    map[uint32]marketdata.Quote
	Underlying                string
}

func (e *Engine) dailyReport(ctx context.Context, d *day, now time.Time) {
	from := calendar.Midnight(now)
	trades, err := e.st.TradesOpenedSince(ctx, d.u.Name, from)
	if err != nil {
		e.log.Warn("report trades", "err", err)
	}
	stats, err := e.st.DayStats(ctx, d.u.Name, from, from.AddDate(0, 0, 1))
	if err != nil {
		e.log.Warn("report stats", "err", err)
	}
	r := reportView{
		Underlying: d.u.Name, Date: now, Trades: trades, Stats: stats,
		DayPnL: e.risk.DayPnL(now), WeekPnL: e.risk.WeekPnL(now), MonthPnL: e.risk.MonthPnL(now),
		Equity: e.risk.Equity(), Drawdown: e.risk.Drawdown(), Capital: e.cfg.Capital,
		Incidents: d.incidents, Halt: e.risk.Halt, Expiry: d.expiry, DTE: d.dte,
	}
	_ = e.st.SaveDailyReport(ctx, d.u.Name, from, r)
	e.tg.Channel(ctx, formatReport(r))
}

type reportView struct {
	Underlying                string
	Date                      time.Time
	Trades                    []store.TradeSummary
	Stats                     store.DayStats
	DayPnL, WeekPnL, MonthPnL float64
	Equity, Drawdown, Capital float64
	Incidents                 int
	Halt                      *risk.Halt
	Expiry                    time.Time
	DTE                       int
}
