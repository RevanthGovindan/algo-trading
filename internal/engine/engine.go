// Package engine runs the trading day: prepare, stream, evaluate every 5m,
// manage paper positions, report. It owns all mutable state in one goroutine.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/costs"
	ind "github.com/revanthg/algo-options/internal/indicators"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/kite"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/notify"
	"github.com/revanthg/algo-options/internal/risk"
	"github.com/revanthg/algo-options/internal/store"
	"github.com/revanthg/algo-options/internal/strategy"
)

const haltKey = "halt"

type Engine struct {
	cfg  *config.Config
	log  *slog.Logger
	st   *store.Store
	tg   *notify.Telegram
	cal  *calendar.Calendar
	risk *risk.Manager
}

func New(cfg *config.Config, log *slog.Logger, st *store.Store, tg *notify.Telegram, cal *calendar.Calendar) *Engine {
	return &Engine{cfg: cfg, log: log, st: st, tg: tg, cal: cal, risk: risk.New(cfg.Risk, cfg.Capital)}
}

func (e *Engine) creds() kite.Credentials {
	s := e.cfg.Secrets
	return kite.Credentials{APIKey: s.KiteAPIKey, APISecret: s.KiteAPISecret, UserID: s.KiteUserID, Password: s.KitePassword, TOTPSecret: s.KiteTOTPSecret}
}

func (e *Engine) SessionPath() string { return e.cfg.Path("data/kite-session.json") }

func (e *Engine) costFn(fs []costs.Fill) costs.Breakdown { return costs.Orders(e.cfg.Costs, fs) }

// Run loops over trading days until ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	e.log.Info("engine starting", "mode", e.cfg.Mode, "capital", e.cfg.Capital)
	for {
		now := time.Now().In(calendar.IST)
		if e.cal.IsTradingDay(now) && now.Before(e.cfg.Session.DailyReport.On(now)) {
			if err := e.runDay(ctx, now); err != nil {
				if errors.Is(err, context.Canceled) {
					return nil
				}
				e.log.Error("day aborted", "err", err)
				e.st.Event(ctx, "ERROR", "day_aborted", err.Error(), nil)
				e.tg.Ops(ctx, "⚠️ <b>Algo day aborted</b>\n"+notify.Esc(err.Error()))
				// Back off and retry the same day unless it's over.
				if !sleepUntil(ctx, time.Now().Add(5*time.Minute)) {
					return nil
				}
				continue
			}
		}
		next := e.cal.NextTradingDay(now)
		wake := e.cfg.Session.PrepareAt.On(next)
		e.log.Info("sleeping until next session", "wake", wake.Format(time.RFC3339))
		if !sleepUntil(ctx, wake) {
			return nil
		}
	}
}

func sleepUntil(ctx context.Context, t time.Time) bool {
	d := time.Until(t)
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// day holds everything for one session. Only the engine goroutine touches it.
type day struct {
	date     time.Time
	kc       *kite.Client
	uni      *instruments.Universe
	expiry   time.Time
	dte      int
	isExpiry bool
	ctx      strategy.DayContext

	hist5    []ind.Candle // prior days, 5m spot
	spot1    *marketdata.Builder
	fut1     *marketdata.Builder
	quotes   map[uint32]marketdata.Quote
	vix      float64
	vix0920  float64
	stream   *marketdata.Stream
	center   float64
	subs     map[uint32]bool
	lastFive time.Time

	pos         *livePos
	healthy     bool
	unhealthyAt time.Time
	healthWhy   string
	alerted     bool
	dropped     int64
	incidents   int
	reported    bool
	squaredOff  bool

	preparedAt   time.Time // when the stream was started
	readySent    bool      // "ready" ops message sent (first connect)
	readyAlerted bool      // "not connected" ops alert sent
}

type livePos struct {
	TradeID    int64                 `json:"trade_id"`
	SignalID   int64                 `json:"signal_id"`
	Pos        strategy.OpenPosition `json:"pos"`
	Lots       int                   `json:"lots"`
	LotSize    int                   `json:"lot_size"`
	EntryCosts float64               `json:"entry_costs"`
	MaxLoss    float64               `json:"max_loss"`
	MidCredit  float64               `json:"mid_credit"`
	Bucket     string                `json:"bucket"`
	Expiry     time.Time             `json:"expiry"`
	Width      float64               `json:"width"`
}

func (p *livePos) Qty() int { return p.Lots * p.LotSize }

func (e *Engine) runDay(ctx context.Context, now time.Time) error {
	if !sleepUntil(ctx, e.cfg.Session.PrepareAt.On(now)) {
		return context.Canceled
	}
	d := &day{date: calendar.Midnight(now), quotes: map[uint32]marketdata.Quote{}, subs: map[uint32]bool{}, healthy: true}
	e.risk.ResetDay()
	if err := e.loadRiskState(ctx, now); err != nil {
		return fmt.Errorf("risk state: %w", err)
	}

	sess, err := e.ensureSession(ctx)
	if err != nil {
		return err
	}
	d.kc = kite.NewClient(e.cfg.Secrets.KiteAPIKey, sess.AccessToken)

	d.uni, err = instruments.Load(ctx, d.kc, e.cfg.Market.Underlying, e.cfg.Market.IndexSymbol, e.cfg.Market.VIXSymbol, now)
	if err != nil {
		return err
	}
	e.pickExpiry(d, now)
	if err := e.warmup(ctx, d, time.Now()); err != nil {
		return fmt.Errorf("warmup: %w", err)
	}
	if err := e.recoverPositions(ctx, d); err != nil {
		return fmt.Errorf("recover positions: %w", err)
	}

	e.log.Info("session prepared", "expiry", calendar.Day(d.expiry), "dte", d.dte, "lot", d.uni.Future.LotSize,
		"prev_close", d.ctx.PrevClose, "daily_atr", math.Round(d.ctx.DailyATR))
	e.st.Event(ctx, "INFO", "session_prepared", "ready", map[string]any{"expiry": calendar.Day(d.expiry), "dte": d.dte})

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.stream = marketdata.NewStream(e.cfg.Secrets.KiteAPIKey, sess.AccessToken)
	d.preparedAt = time.Now().In(calendar.IST)
	e.resubscribe(d, d.ctx.PrevClose)
	go d.stream.Serve(streamCtx)

	return e.loop(ctx, d)
}

func (e *Engine) ensureSession(ctx context.Context) (kite.Session, error) {
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		s, err := kite.EnsureSession(ctx, e.creds(), e.SessionPath())
		if err == nil {
			return s, nil
		}
		lastErr = err
		e.log.Warn("kite login failed", "err", err, "attempt", attempt)
		if attempt == 0 {
			e.tg.Ops(ctx, "⚠️ <b>Kite login failed</b>, retrying: "+notify.Esc(err.Error()))
		}
		if !sleepUntil(ctx, time.Now().Add(time.Minute)) {
			return kite.Session{}, context.Canceled
		}
	}
	return kite.Session{}, fmt.Errorf("kite login: %w", lastErr)
}

func (e *Engine) pickExpiry(d *day, now time.Time) {
	for _, ex := range d.uni.Expiries {
		if calendar.Day(ex) == calendar.Day(now) && !e.cfg.Filters.AllowExpiryDay {
			d.isExpiry = true
			continue
		}
		if ex.After(now) {
			d.expiry = ex
			break
		}
	}
	d.dte = e.cal.TradingSessionsUntil(now, d.expiry)
}

func (e *Engine) loadRiskState(ctx context.Context, now time.Time) error {
	month, err := e.st.ClosedSince(ctx, calendar.MonthStart(now))
	if err != nil {
		return err
	}
	var mc []risk.ClosedTrade
	for _, c := range month {
		mc = append(mc, risk.ClosedTrade{Setup: strategy.Setup(c.Setup), ClosedAt: c.ClosedAt, NetPnL: c.NetPnL, Reason: strategy.ExitReason(c.Reason)})
	}
	all, err := e.st.AllClosedPnL(ctx)
	if err != nil {
		return err
	}
	opened, err := e.st.CountOpenedSince(ctx, calendar.Midnight(now))
	if err != nil {
		return err
	}
	var h risk.Halt
	found, err := e.st.GetState(ctx, haltKey, &h)
	if err != nil {
		return err
	}
	var hp *risk.Halt
	if found && h.Active(now) {
		hp = &h
	} else if found {
		_ = e.st.DeleteState(ctx, haltKey)
	}
	e.risk.Load(mc, all, opened, hp)
	return nil
}

func (e *Engine) recoverPositions(ctx context.Context, d *day) error {
	open, err := e.st.OpenTrades(ctx)
	if err != nil {
		return err
	}
	for _, t := range open {
		var lp livePos
		if err := json.Unmarshal(t.State, &lp); err != nil {
			return err
		}
		lp.TradeID = t.ID
		if calendar.Day(t.OpenedAt) != calendar.Day(d.date) {
			// An intraday paper trade survived past its day (process was down at
			// square-off). We have no reliable exit price: book the worst case.
			now := time.Now()
			if err := e.st.ForceClose(ctx, t.ID, now, t.Bucket, t.MaxLoss, "found open on a later day; booked at structural max loss"); err != nil {
				return err
			}
			e.risk.OnClosed(risk.ClosedTrade{Setup: strategy.Setup(t.Setup), ClosedAt: now, NetPnL: -t.MaxLoss, Reason: strategy.ExitEmergency}, e.cal)
			e.tg.Ops(ctx, fmt.Sprintf("⚠️ Paper trade #%d from %s was still open; booked at max loss ₹%.0f.", t.ID, calendar.Day(t.OpenedAt), t.MaxLoss))
			continue
		}
		cp := lp
		d.pos = &cp
		e.log.Info("resumed open paper position", "trade", t.ID)
	}
	return nil
}

// persistHalt stores a halt and alerts.
func (e *Engine) persistHalt(ctx context.Context, h *risk.Halt) {
	if h == nil {
		return
	}
	_ = e.st.SetState(ctx, haltKey, h)
	e.st.Event(ctx, "WARN", "halt", h.Reason, h)
	msg := fmt.Sprintf("🛑 <b>TRADING HALTED (%s)</b>\n%s", h.Scope, notify.Esc(h.Reason))
	if h.Scope == risk.ScopeManual {
		msg += "\nRequires manual review: <code>go run ./cmd/algo resume</code>"
	} else {
		msg += "\nClears at " + h.Until.In(calendar.IST).Format("Mon 02 Jan 15:04")
	}
	e.tg.Ops(ctx, msg)
	e.tg.Channel(ctx, msg)
}
