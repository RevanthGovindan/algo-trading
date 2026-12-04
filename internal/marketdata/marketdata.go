// Package marketdata turns Kite WebSocket ticks into quotes and candles.
package marketdata

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zerodha/gokiteconnect/v4/models"
	kiteticker "github.com/zerodha/gokiteconnect/v4/ticker"

	ind "github.com/revanthg/algo-options/internal/indicators"
)

// Quote is the latest state of one instrument.
type Quote struct {
	Token    uint32
	LTP      float64
	Depth    models.Depth
	Volume   float64 // cumulative day volume (units)
	OI       float64
	ExchTime time.Time
	RecvTime time.Time
}

func (q Quote) Bid() float64    { return q.Depth.Buy[0].Price }
func (q Quote) Ask() float64    { return q.Depth.Sell[0].Price }
func (q Quote) BidQty() float64 { return float64(q.Depth.Buy[0].Quantity) }
func (q Quote) AskQty() float64 { return float64(q.Depth.Sell[0].Quantity) }
func (q Quote) HasBook() bool {
	return q.Bid() > 0 && q.Ask() > 0 && q.Ask() >= q.Bid()
}
func (q Quote) Mid() float64 {
	if !q.HasBook() {
		return math.NaN()
	}
	return (q.Bid() + q.Ask()) / 2
}
func (q Quote) Spread() float64 { return q.Ask() - q.Bid() }

// DepthQty sums quantity over all 5 levels on one side.
func (q Quote) DepthQty(buySide bool) float64 {
	s := 0.0
	for i := 0; i < 5; i++ {
		if buySide {
			s += float64(q.Depth.Buy[i].Quantity)
		} else {
			s += float64(q.Depth.Sell[i].Quantity)
		}
	}
	return s
}

func FromTick(t models.Tick, recv time.Time) Quote {
	return Quote{
		Token: t.InstrumentToken, LTP: t.LastPrice, Depth: t.Depth,
		Volume: float64(t.VolumeTraded), OI: float64(t.OI),
		ExchTime: t.Timestamp.Time, RecvTime: recv,
	}
}

// Builder makes fixed-interval candles from a price stream with cumulative
// volume. Completed candles are appended to Done.
type Builder struct {
	Interval time.Duration
	Done     []ind.Candle
	cur      *ind.Candle
	lastCum  float64

	// Optional trading-session window [From, Until). Ticks outside it (the
	// 08:45 connect snapshot, the 09:00-09:08 pre-open auction, post-close)
	// never become candles; they only keep the cumulative-volume baseline in
	// sync so the first in-session candle gets the right volume.
	From, Until time.Time
}

func NewBuilder(interval time.Duration) *Builder { return &Builder{Interval: interval} }

// Seed sets completed history (e.g. today's candles from the historical API).
func (b *Builder) Seed(cs []ind.Candle) { b.Done = append([]ind.Candle(nil), cs...) }

// Session limits candle building to [from, until).
func (b *Builder) Session(from, until time.Time) { b.From, b.Until = from, until }

func (b *Builder) Update(t time.Time, price, cumVol float64) {
	if price <= 0 {
		return
	}
	if !b.From.IsZero() && (t.Before(b.From) || !t.Before(b.Until)) {
		if cumVol > 0 {
			b.lastCum = cumVol
		}
		return
	}
	start := t.Truncate(b.Interval)
	if n := len(b.Done); n > 0 && !start.After(b.Done[n-1].Start) {
		return // already have this bucket from history
	}
	vol := 0.0
	if cumVol > 0 {
		if b.lastCum > 0 && cumVol >= b.lastCum {
			vol = cumVol - b.lastCum
		}
		b.lastCum = cumVol
	}
	if b.cur != nil && !start.Equal(b.cur.Start) {
		if start.After(b.cur.Start) {
			b.Done = append(b.Done, *b.cur)
			b.cur = nil
		} else {
			return // out-of-order tick for an older bucket
		}
	}
	if b.cur == nil {
		b.cur = &ind.Candle{Start: start, Open: price, High: price, Low: price, Close: price, Volume: vol}
		return
	}
	b.cur.High = math.Max(b.cur.High, price)
	b.cur.Low = math.Min(b.cur.Low, price)
	b.cur.Close = price
	b.cur.Volume += vol
}

// Flush closes the current candle once its interval (plus grace) has passed.
// Returns true if a candle was completed.
func (b *Builder) Flush(now time.Time, grace time.Duration) bool {
	if b.cur != nil && !now.Before(b.cur.Start.Add(b.Interval+grace)) {
		b.Done = append(b.Done, *b.cur)
		b.cur = nil
		return true
	}
	return false
}

// CompletedThrough is the end time of the last completed candle.
func (b *Builder) CompletedThrough() time.Time {
	if len(b.Done) == 0 {
		return time.Time{}
	}
	return b.Done[len(b.Done)-1].Start.Add(b.Interval)
}

// Complete keeps aggregated buckets that end at or before asOf.
func Complete(cs []ind.Candle, every time.Duration, asOf time.Time) []ind.Candle {
	agg := ind.Aggregate(cs, every, 0, false)
	out := agg[:0:0]
	for _, c := range agg {
		if !c.Start.Add(every).After(asOf) {
			out = append(out, c)
		}
	}
	return out
}

// Stream wraps the Kite ticker. Ticks are delivered on C; the engine owns all
// state, so callbacks never touch engine data directly.
type Stream struct {
	C         chan models.Tick
	Status    chan string
	Dropped   atomic.Int64
	t         *kiteticker.Ticker
	mu        sync.Mutex
	connected bool
	want      map[uint32]bool
}

func NewStream(apiKey, accessToken string) *Stream {
	s := &Stream{
		C:      make(chan models.Tick, 8192),
		Status: make(chan string, 64),
		want:   map[uint32]bool{},
	}
	t := kiteticker.New(apiKey, accessToken)
	t.SetAutoReconnect(true)
	t.SetReconnectMaxRetries(300)
	_ = t.SetReconnectMaxDelay(30 * time.Second)
	t.OnTick(func(tk models.Tick) {
		select {
		case s.C <- tk:
		default:
			s.Dropped.Add(1)
		}
	})
	t.OnConnect(func() {
		s.mu.Lock()
		s.connected = true
		toks := s.tokens()
		s.mu.Unlock()
		if len(toks) > 0 {
			_ = t.Subscribe(toks)
			_ = t.SetMode(kiteticker.ModeFull, toks)
		}
		s.status("connected")
	})
	t.OnClose(func(code int, reason string) { s.setDown(); s.status("closed: " + reason) })
	t.OnError(func(err error) { s.setDown(); s.status("error: " + err.Error()) })
	t.OnReconnect(func(attempt int, d time.Duration) { s.status("reconnecting") })
	t.OnNoReconnect(func(attempt int) { s.status("gave up reconnecting") })
	s.t = t
	return s
}

func (s *Stream) status(m string) {
	select {
	case s.Status <- m:
	default:
	}
}

func (s *Stream) setDown() {
	s.mu.Lock()
	s.connected = false
	s.mu.Unlock()
}

func (s *Stream) tokens() []uint32 {
	out := make([]uint32, 0, len(s.want))
	for k := range s.want {
		out = append(out, k)
	}
	return out
}

func (s *Stream) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected
}

// SetTokens changes the subscription set to exactly `tokens` (full mode).
func (s *Stream) SetTokens(tokens []uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := map[uint32]bool{}
	var add, remove []uint32
	for _, t := range tokens {
		next[t] = true
		if !s.want[t] {
			add = append(add, t)
		}
	}
	for t := range s.want {
		if !next[t] {
			remove = append(remove, t)
		}
	}
	s.want = next
	if !s.connected {
		return // applied in OnConnect
	}
	if len(remove) > 0 {
		_ = s.t.Unsubscribe(remove)
	}
	if len(add) > 0 {
		_ = s.t.Subscribe(add)
		_ = s.t.SetMode(kiteticker.ModeFull, add)
	}
}

// Serve blocks until ctx is cancelled.
func (s *Stream) Serve(ctx context.Context) { s.t.ServeWithContext(ctx) }
