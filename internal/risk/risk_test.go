package risk

import (
	"testing"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/strategy"
)

var rc = config.Risk{
	RiskPerTradePct: 1, MaxMarginPct: 35, DailyLossPct: 1.5, WeeklyLossPct: 3, MonthlyLossPct: 6, MaxDrawdownPct: 10,
	MaxLossesPerDay: 2, MaxConsecutiveLosses: 4, MaxTradesPerDay: 2, ReentryCooldownMin: 30, MaxOpenPositions: 2,
}

var cal = calendar.New(nil, nil)

func at(h, m int) time.Time { return time.Date(2026, 12, 2, h, m, 0, 0, calendar.IST) } // Wednesday

func pass(cs []strategy.Check) bool { return strategy.AllPass(cs) }

func TestBudgetAndMargin(t *testing.T) {
	m := New(rc, 500000)
	if m.RiskBudget() != 5000 {
		t.Fatal(m.RiskBudget())
	}
	if l := m.MaxLotsByMargin(5000); l != 23 { // 175000 / 7500
		t.Fatal(l)
	}
}

func TestTwoLossesHaltDay(t *testing.T) {
	m := New(rc, 500000)
	m.OnOpened("NIFTY")
	if h := m.OnClosed(ClosedTrade{"NIFTY", strategy.BullPut, at(10, 30), -1000, strategy.ExitStopValue}, cal); h != nil {
		t.Fatal("halted too early")
	}
	m.OnOpened("NIFTY")
	h := m.OnClosed(ClosedTrade{"NIFTY", strategy.BearCall, at(12, 0), -1000, strategy.ExitStopSpot}, cal)
	if h == nil || h.Scope != ScopeDay {
		t.Fatalf("want day halt, got %+v", h)
	}
	if pass(m.CanOpen(at(13, 0), "NIFTY", strategy.IronCondor, 0, 0)) {
		t.Fatal("should be blocked")
	}
	if !m.Halt.Active(at(15, 0)) || m.Halt.Active(time.Date(2026, 12, 3, 9, 0, 0, 0, calendar.IST)) {
		t.Fatal("day halt should clear next trading day")
	}
}

func TestDailyLossLimit(t *testing.T) {
	m := New(rc, 500000)
	h := m.OnClosed(ClosedTrade{"NIFTY", strategy.BullPut, at(10, 30), -7600, strategy.ExitStopValue}, cal)
	if h == nil || h.Scope != ScopeDay {
		t.Fatalf("%+v", h)
	}
}

func TestCooldownAfterStop(t *testing.T) {
	m := New(rc, 500000)
	m.OnOpened("NIFTY")
	m.OnClosed(ClosedTrade{"NIFTY", strategy.BullPut, at(10, 0), -500, strategy.ExitStopValue}, cal)
	if pass(m.CanOpen(at(10, 20), "NIFTY", strategy.BullPut, 0, 0)) {
		t.Fatal("cooldown not enforced")
	}
	if !pass(m.CanOpen(at(10, 31), "NIFTY", strategy.BullPut, 0, 0)) {
		t.Fatalf("should pass: %+v", strategy.Failed(m.CanOpen(at(10, 31), "NIFTY", strategy.BullPut, 0, 0)))
	}
}

func TestConsecutiveLossesManualHalt(t *testing.T) {
	m := New(rc, 500000)
	m.Load(nil, []float64{-100, -100, -100}, nil, nil)
	h := m.OnClosed(ClosedTrade{"NIFTY", strategy.BullPut, at(10, 0), -100, strategy.ExitStopValue}, cal)
	if h == nil || h.Scope != ScopeManual {
		t.Fatalf("%+v", h)
	}
	if !m.Halt.Active(at(10, 0).AddDate(1, 0, 0)) {
		t.Fatal("manual halt must persist")
	}
}

func TestMaxTradesAndOnePosition(t *testing.T) {
	m := New(rc, 500000)
	if pass(m.CanOpen(at(10, 0), "NIFTY", strategy.BullPut, 1, 1)) {
		t.Fatal("one position rule")
	}
	m.OnOpened("NIFTY")
	m.OnOpened("NIFTY")
	if pass(m.CanOpen(at(10, 0), "NIFTY", strategy.BullPut, 0, 0)) {
		t.Fatal("max trades rule")
	}
}

func TestPerIndexCountsSharedLossLimits(t *testing.T) {
	m := New(rc, 500000)
	// NIFTY used both trades today; BANKNIFTY still may trade.
	m.OnOpened("NIFTY")
	m.OnOpened("NIFTY")
	if pass(m.CanOpen(at(10, 0), "NIFTY", strategy.BullPut, 0, 0)) {
		t.Fatal("NIFTY trade count should block")
	}
	if !pass(m.CanOpen(at(10, 0), "BANKNIFTY", strategy.BullPut, 0, 1)) {
		t.Fatalf("BANKNIFTY should be free: %+v", strategy.Failed(m.CanOpen(at(10, 0), "BANKNIFTY", strategy.BullPut, 0, 1)))
	}
	// Total open positions across indices.
	if pass(m.CanOpen(at(10, 0), "BANKNIFTY", strategy.BullPut, 0, 2)) {
		t.Fatal("max_open_positions across indices should block")
	}
	// A stop on NIFTY cools down NIFTY's setup, not BANKNIFTY's.
	m.OnClosed(ClosedTrade{"NIFTY", strategy.BullPut, at(10, 5), -500, strategy.ExitStopValue}, cal)
	for _, c := range m.CanOpen(at(10, 10), "BANKNIFTY", strategy.BullPut, 0, 0) {
		if c.Name == "risk:reentry_cooldown" && !c.Pass {
			t.Fatal("cooldown must be per index")
		}
	}
	// Losses on either index count toward the shared daily loss limit.
	h := m.OnClosed(ClosedTrade{"BANKNIFTY", strategy.BearCall, at(11, 0), -7100, strategy.ExitStopValue}, cal)
	if h == nil || h.Scope != ScopeDay {
		t.Fatalf("combined day loss -7600 should halt for the day, got %+v", h)
	}
}
