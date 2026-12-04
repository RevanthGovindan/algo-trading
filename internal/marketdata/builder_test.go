package marketdata

import (
	"testing"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
)

func at(hm string) time.Time {
	t, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-12-04 "+hm, calendar.IST)
	return t
}

// Reproduces 2026-12-04: the engine connects at 08:45 and sees yesterday's
// close as a snapshot, then pre-open auction prints at 09:00-09:08. None of
// that may become a candle; the first candle must be 09:15.
func TestBuilderIgnoresPreOpenTicks(t *testing.T) {
	b := NewBuilder(time.Minute)
	b.Session(at("09:15:00"), at("15:30:00"))

	b.Update(at("08:45:03"), 25648.5, 0) // connect snapshot = prev close
	b.Update(at("09:03:10"), 25457.4, 0) // pre-open auction low
	b.Update(at("09:07:59"), 25702.0, 0)
	b.Update(at("09:15:01"), 25600.0, 0)
	b.Update(at("09:15:40"), 25610.0, 0)
	b.Update(at("09:16:02"), 25605.0, 0) // closes the 09:15 candle

	if len(b.Done) != 1 {
		t.Fatalf("want 1 completed candle, got %d: %+v", len(b.Done), b.Done)
	}
	c := b.Done[0]
	if !c.Start.Equal(at("09:15:00")) || c.Open != 25600 || c.Low != 25600 || c.High != 25610 {
		t.Fatalf("first candle polluted by pre-open ticks: %+v", c)
	}
}

func TestBuilderVolumeBaselineFromPreOpen(t *testing.T) {
	b := NewBuilder(time.Minute)
	b.Session(at("09:15:00"), at("15:30:00"))
	b.Update(at("09:07:00"), 25700, 120000) // pre-open cumulative volume
	b.Update(at("09:15:05"), 25701, 125000) // +5000 in session
	b.Update(at("09:15:30"), 25702, 128000) // +3000
	b.Update(at("09:16:00"), 25703, 130000)
	if got := b.Done[0].Volume; got != 8000 {
		t.Fatalf("09:15 volume = %v, want 8000 (pre-open volume excluded, baseline kept)", got)
	}
}

func TestBuilderIgnoresPostClose(t *testing.T) {
	b := NewBuilder(time.Minute)
	b.Session(at("09:15:00"), at("15:30:00"))
	b.Update(at("15:29:10"), 25800, 0)
	b.Update(at("15:30:05"), 25900, 0) // post-close: must not extend the day
	b.Update(at("15:45:00"), 25950, 0)
	if b.cur == nil || b.cur.High != 25800 || len(b.Done) != 0 {
		t.Fatalf("post-close ticks leaked: cur=%+v done=%+v", b.cur, b.Done)
	}
}

func TestBuilderWithoutSessionUnchanged(t *testing.T) {
	b := NewBuilder(time.Minute)
	b.Update(at("08:45:00"), 100, 0)
	b.Update(at("08:46:00"), 101, 0)
	if len(b.Done) != 1 {
		t.Fatalf("no-session builder should accept all ticks, got %d", len(b.Done))
	}
}
