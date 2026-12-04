// Package risk enforces loss limits, position sizing and trading halts. It has
// veto power: the engine cannot open a position without CanOpen passing.
package risk

import (
	"fmt"
	"math"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/strategy"
)

type Scope string

const (
	ScopeDay    Scope = "DAY"    // clears next trading day
	ScopeWeek   Scope = "WEEK"   // clears next Monday
	ScopeManual Scope = "MANUAL" // clears only via `algo resume`
)

type Halt struct {
	Scope  Scope     `json:"scope"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until,omitempty"`
}

func (h *Halt) Active(now time.Time) bool {
	if h == nil {
		return false
	}
	return h.Scope == ScopeManual || now.Before(h.Until)
}

type ClosedTrade struct {
	Underlying string
	Setup      strategy.Setup
	ClosedAt   time.Time
	NetPnL     float64
	Reason     strategy.ExitReason
}

type Manager struct {
	cfg     config.Risk
	capital float64

	// Loss limits, halts, drawdown and consecutive losses are shared across
	// all indices; trade counts and re-entry cooldowns are per index.
	closed      []ClosedTrade  // this month, in order
	allPnL      []float64      // all-time closed P&L in order
	openedToday map[string]int // per underlying
	Halt        *Halt
	lastStop    map[string]time.Time // underlying|setup
}

func New(cfg config.Risk, capital float64) *Manager {
	return &Manager{cfg: cfg, capital: capital, openedToday: map[string]int{}, lastStop: map[string]time.Time{}}
}

func stopKey(u string, s strategy.Setup) string { return u + "|" + string(s) }

// Load seeds state after a restart.
func (m *Manager) Load(monthClosed []ClosedTrade, allPnL []float64, openedToday map[string]int, halt *Halt) {
	m.closed, m.allPnL, m.Halt = monthClosed, allPnL, halt
	m.openedToday = map[string]int{}
	for u, n := range openedToday {
		m.openedToday[u] = n
	}
	for _, c := range monthClosed {
		if isStop(c.Reason) {
			m.lastStop[stopKey(c.Underlying, c.Setup)] = c.ClosedAt
		}
	}
}

func isStop(r strategy.ExitReason) bool {
	return r == strategy.ExitStopValue || r == strategy.ExitStopSpot || r == strategy.ExitInvalidation || r == strategy.ExitEmergency
}

func (m *Manager) sumSince(t time.Time) float64 {
	s := 0.0
	for _, c := range m.closed {
		if !c.ClosedAt.Before(t) {
			s += c.NetPnL
		}
	}
	return s
}

func (m *Manager) DayPnL(now time.Time) float64   { return m.sumSince(calendar.Midnight(now)) }
func (m *Manager) WeekPnL(now time.Time) float64  { return m.sumSince(calendar.WeekStart(now)) }
func (m *Manager) MonthPnL(now time.Time) float64 { return m.sumSince(calendar.MonthStart(now)) }

func (m *Manager) lossesToday(now time.Time) int {
	n := 0
	for _, c := range m.closed {
		if !c.ClosedAt.Before(calendar.Midnight(now)) && c.NetPnL < 0 {
			n++
		}
	}
	return n
}

func (m *Manager) ConsecutiveLosses() int {
	n := 0
	for i := len(m.allPnL) - 1; i >= 0 && m.allPnL[i] < 0; i-- {
		n++
	}
	return n
}

// Drawdown from the equity peak, in rupees (>= 0).
func (m *Manager) Drawdown() float64 {
	eq, peak := m.capital, m.capital
	for _, p := range m.allPnL {
		eq += p
		peak = math.Max(peak, eq)
	}
	return peak - eq
}

func (m *Manager) Equity() float64 {
	eq := m.capital
	for _, p := range m.allPnL {
		eq += p
	}
	return eq
}

func (m *Manager) RiskBudget() float64 { return m.capital * m.cfg.RiskPerTradePct / 100 }

// MaxLotsByMargin uses a conservative margin estimate of 1.5x the structural
// max loss per lot (actual SPAN+exposure for a hedged spread is usually lower).
func (m *Manager) MaxLotsByMargin(maxLossPerLot float64) int {
	if maxLossPerLot <= 0 {
		return 0
	}
	return int(math.Floor(m.capital * m.cfg.MaxMarginPct / 100 / (1.5 * maxLossPerLot)))
}

// CanOpen returns the risk checks for a new position on underlying u.
// openHere is u's open positions, openTotal across all indices.
func (m *Manager) CanOpen(now time.Time, u string, setup strategy.Setup, openHere, openTotal int) []strategy.Check {
	c := m.cfg
	cap := m.capital
	var cs []strategy.Check
	add := func(name string, ok bool, f string, a ...any) {
		cs = append(cs, strategy.Check{Name: "risk:" + name, Pass: ok, Detail: fmt.Sprintf(f, a...)})
	}
	add("no_halt", !m.Halt.Active(now), "%s", haltText(m.Halt, now))
	add("one_position", openHere == 0, "%d open on %s", openHere, u)
	add("open_positions", openTotal < c.MaxOpenPositions, "%d open across indices (max %d)", openTotal, c.MaxOpenPositions)
	add("trades_per_day", m.openedToday[u] < c.MaxTradesPerDay, "%d of %d today on %s", m.openedToday[u], c.MaxTradesPerDay, u)
	add("losses_per_day", m.lossesToday(now) < c.MaxLossesPerDay, "%d losses today", m.lossesToday(now))
	add("daily_loss", -m.DayPnL(now) < cap*c.DailyLossPct/100, "day P&L ₹%.0f, limit -₹%.0f", m.DayPnL(now), cap*c.DailyLossPct/100)
	add("weekly_loss", -m.WeekPnL(now) < cap*c.WeeklyLossPct/100, "week P&L ₹%.0f, limit -₹%.0f", m.WeekPnL(now), cap*c.WeeklyLossPct/100)
	add("monthly_loss", -m.MonthPnL(now) < cap*c.MonthlyLossPct/100, "month P&L ₹%.0f, limit -₹%.0f", m.MonthPnL(now), cap*c.MonthlyLossPct/100)
	add("drawdown", m.Drawdown() < cap*c.MaxDrawdownPct/100, "drawdown ₹%.0f, limit ₹%.0f", m.Drawdown(), cap*c.MaxDrawdownPct/100)
	add("consecutive_losses", m.ConsecutiveLosses() < c.MaxConsecutiveLosses, "%d in a row", m.ConsecutiveLosses())
	last, ok := m.lastStop[stopKey(u, setup)]
	cool := !ok || now.Sub(last) >= time.Duration(c.ReentryCooldownMin)*time.Minute
	add("reentry_cooldown", cool, "last stop on %s %s: %s", u, setup, fmtTime(last, ok))
	return cs
}

func haltText(h *Halt, now time.Time) string {
	if !h.Active(now) {
		return "not halted"
	}
	return fmt.Sprintf("%s halt: %s", h.Scope, h.Reason)
}

func fmtTime(t time.Time, ok bool) string {
	if !ok {
		return "none"
	}
	return t.In(calendar.IST).Format("Jan 2 15:04")
}

func (m *Manager) OnOpened(u string) { m.openedToday[u]++ }

// OnClosed records a closed trade and returns a new halt if a limit was hit.
func (m *Manager) OnClosed(t ClosedTrade, cal *calendar.Calendar) *Halt {
	m.closed = append(m.closed, t)
	m.allPnL = append(m.allPnL, t.NetPnL)
	if isStop(t.Reason) {
		m.lastStop[stopKey(t.Underlying, t.Setup)] = t.ClosedAt
	}
	now := t.ClosedAt
	c, cap := m.cfg, m.capital
	var h *Halt
	switch {
	case m.Drawdown() >= cap*c.MaxDrawdownPct/100:
		h = &Halt{Scope: ScopeManual, Reason: fmt.Sprintf("drawdown ₹%.0f ≥ %.1f%% of capital", m.Drawdown(), c.MaxDrawdownPct)}
	case -m.MonthPnL(now) >= cap*c.MonthlyLossPct/100:
		h = &Halt{Scope: ScopeManual, Reason: fmt.Sprintf("monthly loss ₹%.0f ≥ %.1f%%", -m.MonthPnL(now), c.MonthlyLossPct)}
	case m.ConsecutiveLosses() >= c.MaxConsecutiveLosses:
		h = &Halt{Scope: ScopeManual, Reason: fmt.Sprintf("%d consecutive losses", m.ConsecutiveLosses())}
	case -m.WeekPnL(now) >= cap*c.WeeklyLossPct/100:
		h = &Halt{Scope: ScopeWeek, Reason: fmt.Sprintf("weekly loss ₹%.0f ≥ %.1f%%", -m.WeekPnL(now), c.WeeklyLossPct), Until: calendar.WeekStart(now).AddDate(0, 0, 7)}
	case -m.DayPnL(now) >= cap*c.DailyLossPct/100:
		h = &Halt{Scope: ScopeDay, Reason: fmt.Sprintf("daily loss ₹%.0f ≥ %.1f%%", -m.DayPnL(now), c.DailyLossPct), Until: cal.NextTradingDay(now)}
	case m.lossesToday(now) >= c.MaxLossesPerDay:
		h = &Halt{Scope: ScopeDay, Reason: fmt.Sprintf("%d losses today", m.lossesToday(now)), Until: cal.NextTradingDay(now)}
	}
	if h != nil {
		h.Since = now
		if !m.Halt.Active(now) || rank(h.Scope) > rank(m.Halt.Scope) {
			m.Halt = h
			return h
		}
	}
	return nil
}

// SetHalt applies an externally detected halt (volatility, stale data) unless a stronger one is active.
func (m *Manager) SetHalt(h *Halt, now time.Time) bool {
	if m.Halt.Active(now) && rank(m.Halt.Scope) >= rank(h.Scope) {
		return false
	}
	m.Halt = h
	return true
}

func rank(s Scope) int {
	switch s {
	case ScopeManual:
		return 3
	case ScopeWeek:
		return 2
	case ScopeDay:
		return 1
	}
	return 0
}

func (m *Manager) ResetDay() { m.openedToday = map[string]int{} }
