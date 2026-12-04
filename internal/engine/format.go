package engine

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/confidence"
	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/notify"
	"github.com/revanthg/algo-options/internal/prob"
	"github.com/revanthg/algo-options/internal/risk"
	"github.com/revanthg/algo-options/internal/strategy"
)

var setupName = map[strategy.Setup]string{
	strategy.BullPut:    "Bull Put Spread",
	strategy.BearCall:   "Bear Call Spread",
	strategy.IronCondor: "Iron Condor",
	strategy.LongCall:   "Long Call (option buy)",
	strategy.LongPut:    "Long Put (option buy)",
}

func pct(x float64) string { return fmt.Sprintf("%.0f%%", x*100) }

// formatProbability is the model estimate plus the honest caveats; the
// track record (confidence) is shown separately.
func formatProbability(p prob.Result) string {
	if p.Paths == 0 {
		return "<b>Probability</b>: not estimated\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>Probability of profit (model): %s</b>\n", pct(p.PoP))
	fmt.Fprintf(&b, "Exit odds: target %s • stop %s • time/no-follow-through %s\n", pct(p.PTarget), pct(p.PStop), pct(p.PTime))
	fmt.Fprintf(&b, "<i>Monte Carlo, %d paths to square-off (%dm), IV %.1f%% held constant, our stop/target/costs applied. "+
		"A model with no edge assumed — not a track record.</i>\n", p.Paths, p.HorizonMin, p.Sigma*100)
	return b.String()
}

func rs(x float64) string {
	sign := ""
	if x < 0 {
		sign, x = "-", -x
	}
	return sign + "₹" + commas(math.Round(x))
}

func srs(x float64) string {
	if x >= 0 {
		return "+" + rs(x)
	}
	return rs(x)
}

func commas(x float64) string {
	s := fmt.Sprintf("%.0f", x)
	if len(s) <= 3 {
		return s
	}
	// Indian grouping: last 3, then 2s.
	head, tail := s[:len(s)-3], s[len(s)-3:]
	var parts []string
	for len(head) > 2 {
		parts = append([]string{head[len(head)-2:]}, parts...)
		head = head[:len(head)-2]
	}
	if head != "" {
		parts = append([]string{head}, parts...)
	}
	return strings.Join(parts, ",") + "," + tail
}

func legLine(l strategy.Leg, price float64) string {
	return fmt.Sprintf("%s %s %.0f %s @ %.2f  (δ %+.2f, IV %.1f%%)",
		l.Side, l.Opt.Symbol, l.Opt.Strike, l.Opt.Type, price, l.Delta, l.IV*100)
}

func formatSignal(s signalView) string {
	c, p := s.C, s.P
	var b strings.Builder
	fmt.Fprintf(&b, "🟢 <b>PAPER SIGNAL #%d — %s %s</b>\n", s.TradeID, s.Underlying, setupName[c.Setup])
	fmt.Fprintf(&b, "Expiry <b>%s</b> (DTE %d) • Spot %.1f • VIX %.2f\n\n", c.Expiry.In(calendar.IST).Format("02 Jan 2006"), c.DTE, s.Spot, s.VIX)
	// order of execution: hedges first
	for _, side := range []costs.Side{costs.Buy, costs.Sell} {
		for _, l := range p.Pos.Legs {
			if l.Side == side {
				b.WriteString("<code>" + notify.Esc(legLine(l, l.Fill)) + "</code>\n")
			}
		}
	}
	if c.Setup.IsLong() {
		writeLongBody(&b, s)
	} else {
		writeSpreadBody(&b, s)
	}
	fmt.Fprintf(&b, "Greeks (per unit): Δ %+.3f • Θ %+.2f/day • Γ %+.5f • Vega %+.2f\n\n", c.NetDelta, c.NetTheta, c.NetGamma, c.NetVega)

	b.WriteString(formatProbability(s.Prob))
	fmt.Fprintf(&b, "\n<b>Track record: %s</b>\n%s\n", s.Conf.Category, notify.Esc(s.Conf.Basis))
	if s.Conf.Category == confidence.Unvalidated {
		b.WriteString("<i>Paper-traded to collect evidence.</i>\n")
	}
	fmt.Fprintf(&b, "\n<b>Why</b>:\n• %s\n", notify.Esc(passedNames(s.Regime)))
	fmt.Fprintf(&b, "\nSignal valid until %s IST\n", s.ValidUntil.In(calendar.IST).Format("15:04"))
	b.WriteString("⚠️ <i>Paper trade only — no order was placed.</i>")
	return b.String()
}

func writeLongBody(b *strings.Builder, s signalView) {
	c, p := s.C, s.P
	prem := p.Pos.Premium()
	fmt.Fprintf(b, "\n<b>Entry</b>: premium %.2f (paper fill) • ask %.2f • mid %.2f\n", prem, -c.Credit, -p.MidCredit)
	fmt.Fprintf(b, "Entry range: premium ≤ %.2f\n", s.EntryMax)
	fmt.Fprintf(b, "Size: %d lot × %d = %d qty • premium paid %s\n\n", p.Lots, p.LotSize, p.Qty(), rs(prem*float64(p.Qty())))
	fmt.Fprintf(b, "<b>Stop-loss</b>: option bid ≤ %.2f (−%.0f%%) • or breakout fails (5m close back inside opening range) • or 2 closes against VWAP\n",
		s.StopValue, (1-s.StopValue/prem)*100)
	fmt.Fprintf(b, "<b>Target</b>: option bid ≥ %.2f (+%.0f%%) • no follow-through: exit after %dm if bid < %.2f • time exit %s\n\n",
		s.TargetValue, (s.TargetValue/prem-1)*100, s.TimeStopMin, s.TimeStopValue, s.SquareOff)
	fmt.Fprintf(b, "<b>Loss at stop</b> (before costs, can gap through): ~%s\n", rs(s.StopLoss))
	fmt.Fprintf(b, "<b>Max risk</b> (whole premium): %s\n", rs(p.MaxLoss))
	fmt.Fprintf(b, "<b>Expected reward</b> at target: %s gross / %s net\n", rs(s.TargetGross), rs(s.TargetNet))
	fmt.Fprintf(b, "Est. round-trip costs: %s\n", rs(s.RoundTrip))
}

func writeSpreadBody(b *strings.Builder, s signalView) {
	c, p := s.C, s.P
	fmt.Fprintf(b, "\n<b>Entry</b>: net credit %.2f (paper fill) • top-of-book %.2f • mid %.2f\n", p.Pos.EntryCredit, c.Credit, p.MidCredit)
	fmt.Fprintf(b, "Entry range: credit ≥ %.2f\n", s.EntryMin)
	fmt.Fprintf(b, "Size: %d lot × %d = %d qty • width %.0f\n\n", p.Lots, p.LotSize, p.Qty(), p.Width)

	fmt.Fprintf(b, "<b>Stop-loss</b>: cost to close ≥ %.2f", s.StopCost)
	if !math.IsNaN(s.PutStop) {
		fmt.Fprintf(b, " • or %s 5m close ≤ %.0f", s.Underlying, s.PutStop)
	}
	if !math.IsNaN(s.CallStop) {
		fmt.Fprintf(b, " • or %s 5m close ≥ %.0f", s.Underlying, s.CallStop)
	}
	b.WriteString(" • or setup invalidation\n")
	fmt.Fprintf(b, "<b>Target</b>: cost to close ≤ %.2f (%.0f%% of credit) • time exit %s\n\n",
		s.TargetCost, (1-s.TargetCost/p.Pos.EntryCredit)*100, s.SquareOff)

	fmt.Fprintf(b, "<b>Max risk</b> (structural, hedge-capped): %s\n", rs(p.MaxLoss))
	fmt.Fprintf(b, "Loss at stop (before costs, can slip): ~%s\n", rs(s.StopLoss))
	fmt.Fprintf(b, "<b>Expected reward</b> at target: %s gross / %s net\n", rs(s.TargetGross), rs(s.TargetNet))
	fmt.Fprintf(b, "Est. round-trip costs: %s\n", rs(s.RoundTrip))
}

var exitEmoji = map[strategy.ExitReason]string{
	strategy.ExitTarget: "✅", strategy.ExitTime: "⏱", strategy.ExitStopValue: "🔴", strategy.ExitStopSpot: "🔴",
	strategy.ExitInvalidation: "🟠", strategy.ExitEmergency: "🚨", strategy.ExitNoFollow: "⏱",
}

func formatExit(v exitView) string {
	p := v.P
	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>PAPER EXIT #%d — %s %s</b>\n", exitEmoji[v.Reason], p.TradeID, v.Underlying, setupName[p.Pos.Setup])
	fmt.Fprintf(&b, "Reason: <b>%s</b> — %s\n\n", v.Reason, notify.Esc(v.Detail))
	for _, l := range v.Legs {
		exitSide := "BUY"
		if l.Side == costs.Buy {
			exitSide = "SELL"
		}
		fmt.Fprintf(&b, "<code>%s %s @ %.2f (entry %.2f)</code>\n", exitSide, notify.Esc(l.Opt.Symbol), l.Exit, l.Fill)
	}
	held := v.Now.Sub(p.Pos.OpenedAt).Round(60e9)
	if p.Pos.Setup.IsLong() {
		// For a long option the close "debit" is minus the sale price.
		fmt.Fprintf(&b, "\nBought %.2f → sold %.2f (mid %.2f) • qty %d • held %s\n",
			p.Pos.Premium(), -v.Debit, -v.MidDebit, p.Qty(), held)
	} else {
		fmt.Fprintf(&b, "\nCredit %.2f → debit %.2f (mid %.2f) • qty %d • held %s\n",
			p.Pos.EntryCredit, v.Debit, v.MidDebit, p.Qty(), held)
	}
	fmt.Fprintf(&b, "Gross %s • Costs %s • <b>Net %s</b>\n", srs(v.Gross), rs(v.Costs), srs(v.Net))
	fmt.Fprintf(&b, "Net vs max risk: %.0f%%\n\n", v.Net/p.MaxLoss*100)
	fmt.Fprintf(&b, "Day %s • Week %s • Month %s\n", srs(v.DayPnL), srs(v.WeekPnL), srs(v.MonthPnL))
	fmt.Fprintf(&b, "Paper equity %s • Drawdown %s\n", rs(v.Equity), rs(v.Drawdown))
	b.WriteString("<i>Paper trade only.</i>")
	return b.String()
}

func formatReport(r reportView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "📊 <b>%s daily report — %s</b>\n", notify.Esc(r.Underlying), r.Date.In(calendar.IST).Format("Mon 02 Jan 2006"))
	fmt.Fprintf(&b, "Expiry traded: %s (DTE %d)\n\n", r.Expiry.In(calendar.IST).Format("02 Jan"), r.DTE)
	if len(r.Trades) == 0 {
		b.WriteString("Trades: <b>none</b> (NO TRADE day)\n")
	}
	for _, t := range r.Trades {
		res := "open?!"
		if t.NetPnL != nil {
			res = srs(*t.NetPnL) + " (" + deref(t.Reason) + ")"
		}
		fmt.Fprintf(&b, "#%d %s %s → %s\n", t.ID, t.Setup, t.OpenedAt.In(calendar.IST).Format("15:04"), res)
	}
	fmt.Fprintf(&b, "\nAll indices — Day %s • Week %s • Month %s\n", srs(r.DayPnL), srs(r.WeekPnL), srs(r.MonthPnL))
	fmt.Fprintf(&b, "Paper equity %s (start %s) • Drawdown %s\n\n", rs(r.Equity), rs(r.Capital), rs(r.Drawdown))
	fmt.Fprintf(&b, "Evaluations: %d • Signals: %d\n", r.Stats.Evaluations, r.Stats.Signals)
	if len(r.Stats.Rejections) > 0 {
		b.WriteString("Top NO-TRADE reasons:\n")
		type kv struct {
			k string
			v int
		}
		var kvs []kv
		for k, v := range r.Stats.Rejections {
			kvs = append(kvs, kv{k, v})
		}
		sort.Slice(kvs, func(i, j int) bool { return kvs[i].v > kvs[j].v })
		for _, x := range kvs {
			fmt.Fprintf(&b, "• %s × %d\n", notify.Esc(x.k), x.v)
		}
	}
	fmt.Fprintf(&b, "Data incidents: %d\n", r.Incidents)
	if r.Halt != nil && r.Halt.Active(r.Date) {
		fmt.Fprintf(&b, "🛑 Halt active (%s): %s\n", r.Halt.Scope, notify.Esc(r.Halt.Reason))
	}
	return b.String()
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

type readyView struct {
	Underlying                string
	Now                       time.Time
	Mode                      string
	Expiry                    time.Time
	DTE                       int
	IsExpiryDay               bool
	Lot                       int
	PrevClose, DailyATR       float64
	Halt                      *risk.Halt
	DayPnL, WeekPnL, MonthPnL float64
	Equity                    float64
	OpenPositions             int
	SessionOpen               time.Time
	EntryStart, EntryEnd      time.Time
}

func formatReady(v readyView) string {
	var b strings.Builder
	title := "☀️ <b>" + notify.Esc(v.Underlying) + " ready</b>"
	if !v.Now.Before(v.SessionOpen) {
		title = "🔄 <b>" + notify.Esc(v.Underlying) + " ready (started mid-session)</b>"
	}
	fmt.Fprintf(&b, "%s — %s\n", title, v.Now.In(calendar.IST).Format("Mon 02 Jan 15:04"))
	fmt.Fprintf(&b, "Mode: %s • live data connected\n", notify.Esc(v.Mode))
	fmt.Fprintf(&b, "Expiry %s (DTE %d) • lot %d\n", v.Expiry.In(calendar.IST).Format("Mon 02 Jan"), v.DTE, v.Lot)
	if v.IsExpiryDay {
		b.WriteString("Today is an expiry day: trading the next expiry.\n")
	}
	fmt.Fprintf(&b, "Prev close %.1f • daily ATR %.0f\n", v.PrevClose, v.DailyATR)
	if v.Halt.Active(v.Now) {
		fmt.Fprintf(&b, "🛑 <b>HALTED</b> (%s): %s\n", v.Halt.Scope, notify.Esc(v.Halt.Reason))
	} else {
		b.WriteString("Risk: not halted\n")
	}
	fmt.Fprintf(&b, "P&amp;L day %s • week %s • month %s\n", srs(v.DayPnL), srs(v.WeekPnL), srs(v.MonthPnL))
	fmt.Fprintf(&b, "Paper equity %s • open positions %d\n", rs(v.Equity), v.OpenPositions)
	fmt.Fprintf(&b, "Entries %s–%s IST", v.EntryStart.In(calendar.IST).Format("15:04"), v.EntryEnd.In(calendar.IST).Format("15:04"))
	return b.String()
}
