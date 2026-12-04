// Command algo runs the paper-trading signal engine and its helpers.
//
//	go run ./cmd/algo run             # long-running engine (paper only)
//	go run ./cmd/algo check           # verify Kite login, instruments, data, DB, Telegram
//	go run ./cmd/algo login           # refresh the Kite access token
//	go run ./cmd/algo telegram-setup  # find the channel id and save it to .env
//	go run ./cmd/algo telegram-test   # send a test message to the channel
//	go run ./cmd/algo status          # halt state, open positions, P&L
//	go run ./cmd/algo resume          # clear a halt after manual review
//	go run ./cmd/algo validate        # offline check: config, calendar, DB + migrations (used by deploys)
//	go run ./cmd/algo backfill [N]    # save the last N trading days of 1-minute index/futures/VIX candles (default 5)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/engine"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/kite"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/netx"
	"github.com/revanthg/algo-options/internal/notify"
	"github.com/revanthg/algo-options/internal/risk"
	"github.com/revanthg/algo-options/internal/store"
)

func main() {
	root := flag.String("root", ".", "project root (contains .env and config/)")
	flag.Parse()
	netx.ForceIPv4()
	cmd := flag.Arg(0)
	if cmd == "" {
		cmd = "help"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(*root)
	if err != nil {
		fail(err)
	}
	log := newLogger(cfg)

	switch cmd {
	case "run":
		err = run(ctx, cfg, log)
	case "check":
		err = check(ctx, cfg, log)
	case "login":
		err = login(ctx, cfg)
	case "telegram-setup":
		err = telegramSetup(ctx, cfg)
	case "telegram-test":
		tg := notify.NewTelegram(cfg.Secrets.TelegramBotToken, cfg.Secrets.TelegramChannelID, cfg.Secrets.TelegramOpsChatID, log)
		tg.Channel(ctx, "✅ algo-options test message. Signals, exits with P&amp;L, and daily reports will appear here. <i>Paper trading only.</i>")
		fmt.Println("sent (check the channel)")
	case "status":
		err = status(ctx, cfg)
	case "resume":
		err = resume(ctx, cfg)
	case "validate":
		err = validate(ctx, cfg, log)
	case "backfill":
		err = backfill(ctx, cfg, log, flag.Arg(1))
	default:
		fmt.Println("usage: algo [-root DIR] run|check|login|telegram-setup|telegram-test|status|resume|validate|backfill [days]")
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

// fanout writes each record to several handlers.
type fanout []slog.Handler

func (f fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}
func (f fanout) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range f {
		if h.Enabled(ctx, r.Level) {
			errs = append(errs, h.Handle(ctx, r.Clone()))
		}
	}
	return errors.Join(errs...)
}
func (f fanout) WithAttrs(a []slog.Attr) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithAttrs(a)
	}
	return out
}
func (f fanout) WithGroup(n string) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithGroup(n)
	}
	return out
}

func newLogger(cfg *config.Config) *slog.Logger {
	var w io.Writer = io.Discard
	if err := os.MkdirAll(cfg.Path("logs"), 0o755); err == nil {
		if f, err := os.OpenFile(cfg.Path("logs/algo.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			w = f
		}
	}
	return slog.New(fanout{
		slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}),
		slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}),
	})
}

func deps(ctx context.Context, cfg *config.Config, log *slog.Logger) (*store.Store, *notify.Telegram, *calendar.Calendar, error) {
	st, err := store.Open(ctx, cfg.DatabaseURL())
	if err != nil {
		return nil, nil, nil, err
	}
	cal, err := calendar.Load(cfg.Path(cfg.Market.HolidaysFile), cfg.Path(cfg.Market.EventsFile))
	if err != nil {
		st.Close()
		return nil, nil, nil, err
	}
	tg := notify.NewTelegram(cfg.Secrets.TelegramBotToken, cfg.Secrets.TelegramChannelID, cfg.Secrets.TelegramOpsChatID, log)
	return st, tg, cal, nil
}

func run(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	st, tg, cal, err := deps(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer st.Close()
	if cfg.Secrets.TelegramChannelID == "" {
		log.Warn("TELEGRAM_CHANNEL_ID not set: channel messages go to the ops chat. Run `algo telegram-setup`.")
	}
	return engine.New(cfg, log, st, tg, cal).Run(ctx)
}

// validate checks everything a deploy can break without touching Kite or
// Telegram: config parses and validates (done by Load), calendar files load,
// the database is reachable and migrations apply.
func validate(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	st, _, _, err := deps(ctx, cfg, log)
	if err != nil {
		return err
	}
	st.Close()
	fmt.Println("valid: config, calendar, database")
	return nil
}

// backfill saves official 1-minute candles (index spot, current futures with
// OI, INDIA VIX) for the last N trading days. Idempotent. Futures history is
// only available from Kite until the contract expires.
func backfill(ctx context.Context, cfg *config.Config, log *slog.Logger, arg string) error {
	days := 5
	if arg != "" {
		n, err := strconv.Atoi(arg)
		if err != nil || n < 1 || n > 365 {
			return fmt.Errorf("backfill: days must be 1-365, got %q", arg)
		}
		days = n
	}
	st, _, cal, err := deps(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer st.Close()
	s, err := kite.EnsureSession(ctx, creds(cfg), cfg.Path("data/kite-session.json"))
	if err != nil {
		return err
	}
	kc := kite.NewClient(cfg.Secrets.KiteAPIKey, s.AccessToken)
	now := time.Now().In(calendar.IST)
	first := calendar.Midnight(now)
	if !cal.IsTradingDay(now) || now.Before(cfg.Session.Open.On(now)) {
		first = cal.PrevTradingDay(now)
	}
	for i := 1; i < days; i++ {
		first = cal.PrevTradingDay(first)
	}
	from := cfg.Session.Open.On(first)
	fmt.Printf("backfilling %d trading day(s): %s → now\n", days, calendar.Day(from))
	vixDone := false
	for _, und := range cfg.Market.Underlyings {
		u, err := instruments.Load(ctx, kc, und.Name, und.IndexSymbol, cfg.Market.VIXSymbol, now)
		if err != nil {
			return fmt.Errorf("%s instruments: %w", und.Name, err)
		}
		counts, err := engine.SaveMinuteCandles(ctx, kc, st, u, und.Name, und.IndexSymbol, cfg.Market.VIXSymbol, from, now, !vixDone)
		if err != nil {
			return err
		}
		vixDone = true
		fmt.Printf("  %-9s spot %d, futures %s %d (OI included), vix %d rows\n", und.Name, counts["SPOT"], u.Future.Symbol, counts["FUT"], counts["VIX"])
	}
	fmt.Println("note: futures rows cover only the current contract (Kite drops expired contracts).")
	return nil
}

func creds(cfg *config.Config) kite.Credentials {
	s := cfg.Secrets
	return kite.Credentials{APIKey: s.KiteAPIKey, APISecret: s.KiteAPISecret, UserID: s.KiteUserID, Password: s.KitePassword, TOTPSecret: s.KiteTOTPSecret}
}

func login(ctx context.Context, cfg *config.Config) error {
	path := cfg.Path("data/kite-session.json")
	s, err := kite.EnsureSession(ctx, creds(cfg), path)
	if err != nil {
		return err
	}
	fmt.Printf("Kite session OK (saved %s)\n", s.SavedAt.In(calendar.IST).Format("02 Jan 15:04"))
	return nil
}

func check(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	ok := func(name string, err error) bool {
		if err != nil {
			fmt.Printf("✗ %-12s %v\n", name, err)
			return false
		}
		fmt.Printf("✓ %s\n", name)
		return true
	}
	st, _, cal, err := deps(ctx, cfg, log)
	if !ok("postgres", err) {
		return err
	}
	defer st.Close()

	s, err := kite.EnsureSession(ctx, creds(cfg), cfg.Path("data/kite-session.json"))
	if !ok("kite login", err) {
		return err
	}
	kc := kite.NewClient(cfg.Secrets.KiteAPIKey, s.AccessToken)
	_, err = kc.Profile(ctx)
	ok("kite profile", err)

	now := time.Now().In(calendar.IST)
	var wsTokens []uint32
	for _, und := range cfg.Market.Underlyings {
		fmt.Printf("— %s —\n", und.Name)
		u, err := instruments.Load(ctx, kc, und.Name, und.IndexSymbol, cfg.Market.VIXSymbol, now)
		if !ok(und.Name+" instruments", err) {
			continue
		}
		fmt.Printf("  index token %d, VIX token %d, future %s (lot %d), strike step %.0f\n",
			u.IndexToken, u.VIXToken, u.Future.Symbol, u.Future.LotSize, u.StrikeStep)
		for i, e := range u.Expiries {
			if i >= 4 {
				break
			}
			fmt.Printf("  expiry %s: %d contracts, DTE %d\n", calendar.Day(e), len(u.Chain(e)), cal.TradingSessionsUntil(now, e))
		}
		q, err := kc.OHLC(ctx, "NSE:"+und.IndexSymbol)
		if ok(und.Name+" quote/ohlc", err) {
			for k, v := range q {
				fmt.Printf("  %s LTP %.2f, prev close %.2f\n", k, v.LastPrice, v.OHLC.Close)
			}
		}
		h, err := kc.Historical(ctx, int(u.IndexToken), "day", now.AddDate(0, 0, -10), now, false)
		if ok(und.Name+" historical", err) && len(h) > 0 {
			last := h[len(h)-1]
			fmt.Printf("  last daily close %.2f on %s\n", last.Close, last.Date.Format("02 Jan"))
		}
		wsTokens = append(wsTokens, u.IndexToken)
	}
	if len(wsTokens) > 0 {
		ticks, err := probeWebSocket(ctx, cfg.Secrets.KiteAPIKey, s.AccessToken, wsTokens)
		if ok("websocket", err) {
			fmt.Printf("  %d index ticks in 20s\n", ticks)
		}
	}
	if cfg.Secrets.TelegramChannelID == "" {
		fmt.Println("! telegram     TELEGRAM_CHANNEL_ID not set (run telegram-setup); messages will go to the ops chat")
	} else {
		fmt.Println("✓ telegram channel configured")
	}
	fmt.Printf("  trading day today: %v\n", cal.IsTradingDay(now))
	return nil
}

// probeWebSocket subscribes to the indices for a few seconds.
func probeWebSocket(ctx context.Context, apiKey, token string, indices []uint32) (int, error) {
	st := marketdata.NewStream(apiKey, token)
	st.SetTokens(indices)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	go st.Serve(ctx)
	n, lastStatus, refused := 0, "", false
	for {
		select {
		case <-ctx.Done():
			if n == 0 {
				if refused {
					return 0, errors.New("handshake refused: this API key has no market-data (WebSocket) access")
				}
				return 0, fmt.Errorf("no ticks (last status %q; market closed?)", lastStatus)
			}
			return n, nil
		case m := <-st.Status:
			lastStatus = m
			refused = refused || strings.Contains(m, "bad handshake")
		case <-st.C:
			n++
		}
	}
}

var channelLine = regexp.MustCompile(`(?m)^TELEGRAM_CHANNEL_ID=.*$`)

func telegramSetup(ctx context.Context, cfg *config.Config) error {
	if cfg.Secrets.TelegramBotToken == "" {
		return errors.New("TELEGRAM_BOT_TOKEN not set in .env")
	}
	chats, err := notify.DiscoverChats(ctx, cfg.Secrets.TelegramBotToken)
	if err != nil {
		return err
	}
	var channels []notify.ChatInfo
	for _, c := range chats {
		fmt.Printf("  %-12s %-25q id=%d\n", c.Type, c.Title, c.ID)
		if c.Type == "channel" {
			channels = append(channels, c)
		}
	}
	if len(channels) != 1 {
		fmt.Println(`
Found`, len(channels), `channels. To set one up:
  1. Create a Telegram channel (private is fine).
  2. Channel settings → Administrators → add your bot (it needs "Post messages").
  3. Post any message in the channel.
  4. Re-run: go run ./cmd/algo telegram-setup
(If several channels are listed, put the right id in .env as TELEGRAM_CHANNEL_ID yourself.)`)
		return nil
	}
	envPath := filepath.Join(cfg.Root, ".env")
	raw, err := os.ReadFile(envPath)
	if err != nil {
		return err
	}
	line := "TELEGRAM_CHANNEL_ID=" + strconv.FormatInt(channels[0].ID, 10)
	var out string
	if channelLine.Match(raw) {
		out = channelLine.ReplaceAllString(string(raw), line)
	} else {
		out = strings.TrimRight(string(raw), "\n") + "\n" + line + "\n"
	}
	if err := os.WriteFile(envPath, []byte(out), 0o600); err != nil {
		return err
	}
	fmt.Printf("Saved channel %q to .env. Test it: go run ./cmd/algo telegram-test\n", channels[0].Title)
	return nil
}

func status(ctx context.Context, cfg *config.Config) error {
	st, err := store.Open(ctx, cfg.DatabaseURL())
	if err != nil {
		return err
	}
	defer st.Close()
	var h risk.Halt
	found, err := st.GetState(ctx, "halt", &h)
	if err != nil {
		return err
	}
	now := time.Now()
	if found && h.Active(now) {
		fmt.Printf("HALTED (%s): %s since %s\n", h.Scope, h.Reason, h.Since.In(calendar.IST).Format("02 Jan 15:04"))
	} else {
		fmt.Println("Not halted")
	}
	open, err := st.OpenTrades(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Open paper positions: %d\n", len(open))
	for _, t := range open {
		fmt.Printf("  #%d %s opened %s credit %.2f max loss ₹%.0f\n", t.ID, t.Setup, t.OpenedAt.In(calendar.IST).Format("15:04"), t.EntryCredit, t.MaxLoss)
	}
	for _, p := range []struct {
		name string
		from time.Time
	}{{"Today", calendar.Midnight(now)}, {"Week", calendar.WeekStart(now)}, {"Month", calendar.MonthStart(now)}} {
		cs, err := st.ClosedSince(ctx, p.from)
		if err != nil {
			return err
		}
		sum := 0.0
		for _, c := range cs {
			sum += c.NetPnL
		}
		fmt.Printf("%-6s %3d closed trades, net ₹%.0f\n", p.name, len(cs), sum)
	}
	return nil
}

func resume(ctx context.Context, cfg *config.Config) error {
	st, err := store.Open(ctx, cfg.DatabaseURL())
	if err != nil {
		return err
	}
	defer st.Close()
	var h risk.Halt
	found, err := st.GetState(ctx, "halt", &h)
	if err != nil {
		return err
	}
	if !found {
		fmt.Println("No halt recorded.")
		return nil
	}
	fmt.Printf("Clearing %s halt: %s\n", h.Scope, h.Reason)
	if err := st.DeleteState(ctx, "halt"); err != nil {
		return err
	}
	st.Event(ctx, "INFO", "resume", "halt cleared manually", h)
	fmt.Println("Cleared. A running engine picks this up at its next session start; restart it to apply now.")
	return nil
}
