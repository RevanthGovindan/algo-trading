package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/risk"
)

func readyFixture(at string) readyView {
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, calendar.IST)
	hm := func(s string) time.Time {
		t, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-04 "+s, calendar.IST)
		return t
	}
	return readyView{
		Now: hm(at), Mode: "paper", Expiry: day.AddDate(0, 0, 4), DTE: 2, Lot: 65,
		PrevClose: 25648.5, DailyATR: 357, Equity: 500000,
		SessionOpen: hm("09:15"), EntryStart: hm("09:45"), EntryEnd: hm("14:00"),
	}
}

func TestFormatReadyPreMarket(t *testing.T) {
	msg := formatReady(readyFixture("08:45"))
	t.Log("\n" + msg)
	for _, want := range []string{"Algo ready</b>", "Fri 04 Dec 08:45", "live data connected", "Tue 08 Dec (DTE 2)", "lot 65", "not halted", "Entries 09:45–14:00"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "mid-session") {
		t.Error("pre-market start labelled mid-session")
	}
}

func TestFormatReadyMidSessionAndHalt(t *testing.T) {
	v := readyFixture("11:20")
	v.Halt = &risk.Halt{Scope: risk.ScopeManual, Reason: "4 consecutive losses"}
	msg := formatReady(v)
	if !strings.Contains(msg, "started mid-session") || !strings.Contains(msg, "HALTED") || !strings.Contains(msg, "4 consecutive losses") {
		t.Fatalf("got:\n%s", msg)
	}
}
