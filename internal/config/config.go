// Package config loads secrets from the environment (falling back to a .env
// file in the project root, for local runs) and parameters from
// config/config.yaml.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Mode       string     `yaml:"mode"`
	Capital    float64    `yaml:"capital"`
	Database   Database   `yaml:"database"`
	Market     Market     `yaml:"market"`
	Session    Session    `yaml:"session"`
	Filters    Filters    `yaml:"filters"`
	Regime     Regime     `yaml:"regime"`
	Strikes    Strikes    `yaml:"strikes"`
	Exits      Exits      `yaml:"exits"`
	Risk       Risk       `yaml:"risk"`
	Costs      Costs      `yaml:"costs"`
	Paper      Paper      `yaml:"paper"`
	Confidence Confidence `yaml:"confidence"`

	Secrets Secrets `yaml:"-"`
	Root    string  `yaml:"-"`
}

type Database struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	User string `yaml:"user"`
	Name string `yaml:"name"`
}

type Market struct {
	Underlying       string  `yaml:"underlying"`
	IndexSymbol      string  `yaml:"index_symbol"`
	VIXSymbol        string  `yaml:"vix_symbol"`
	StrikesAroundATM int     `yaml:"strikes_around_atm"`
	RiskFreeRate     float64 `yaml:"risk_free_rate"`
	HolidaysFile     string  `yaml:"holidays_file"`
	EventsFile       string  `yaml:"events_file"`
}

type Session struct {
	Open        Clock `yaml:"open"`
	OREnd       Clock `yaml:"or_end"`
	EntryStart  Clock `yaml:"entry_start"`
	EntryEnd    Clock `yaml:"entry_end"`
	SquareOff   Clock `yaml:"square_off"`
	Close       Clock `yaml:"close"`
	DailyReport Clock `yaml:"daily_report"`
	PrepareAt   Clock `yaml:"prepare_at"`
}

type Filters struct {
	VIXMin         float64 `yaml:"vix_min"`
	VIXMax         float64 `yaml:"vix_max"`
	VIXMaxRisePct  float64 `yaml:"vix_max_rise_pct"`
	GapMaxPct      float64 `yaml:"gap_max_pct"`
	MinDTE         int     `yaml:"min_dte"`
	MaxDTE         int     `yaml:"max_dte"`
	AllowExpiryDay bool    `yaml:"allow_expiry_day"`
}

type Regime struct {
	VWAPWindow          int     `yaml:"vwap_window"`
	VWAPMinCount        int     `yaml:"vwap_min_count"`
	EMAFast             int     `yaml:"ema_fast"`
	EMASlow             int     `yaml:"ema_slow"`
	MaxDayRangeATR      float64 `yaml:"max_day_range_atr"`
	RSIPeriod           int     `yaml:"rsi_period"`
	RSITrendMin         float64 `yaml:"rsi_trend_min"`
	RSITrendMax         float64 `yaml:"rsi_trend_max"`
	BreakoutVolMult     float64 `yaml:"breakout_vol_mult"`
	LookbackDays        int     `yaml:"lookback_days"`
	ATRPeriod           int     `yaml:"atr_period"`
	RangeMinVWAPCrosses int     `yaml:"range_min_vwap_crosses"`
	RangeMaxORWidthATR  float64 `yaml:"range_max_or_width_atr"`
	RangeRSIMin         float64 `yaml:"range_rsi_min"`
	RangeRSIMax         float64 `yaml:"range_rsi_max"`
	EnableIronCondor    bool    `yaml:"enable_iron_condor"`
}

type Strikes struct {
	ShortDeltaMin              float64   `yaml:"short_delta_min"`
	ShortDeltaMax              float64   `yaml:"short_delta_max"`
	EMMultiple                 float64   `yaml:"em_multiple"`
	LevelATRBuffer             float64   `yaml:"level_atr_buffer"`
	Widths                     []float64 `yaml:"widths"`
	MinCreditPctWidth          float64   `yaml:"min_credit_pct_width"`
	MaxLegSpreadAbs            float64   `yaml:"max_leg_spread_abs"`
	MaxLegSpreadPct            float64   `yaml:"max_leg_spread_pct"`
	MaxCombinedSpreadPctCredit float64   `yaml:"max_combined_spread_pct_credit"`
	MinDepthMultiple           float64   `yaml:"min_depth_multiple"`
	MinVolumeLots              float64   `yaml:"min_volume_lots"`
	MinOILots                  float64   `yaml:"min_oi_lots"`
	MaxQuoteAgeSec             float64   `yaml:"max_quote_age_sec"`
}

type Exits struct {
	StopCreditMultiple float64 `yaml:"stop_credit_multiple"`
	TargetCapturePct   float64 `yaml:"target_capture_pct"`
	SpotStopEMFraction float64 `yaml:"spot_stop_em_fraction"`
	InvalidationCloses int     `yaml:"invalidation_closes"`
}

type Risk struct {
	RiskPerTradePct      float64 `yaml:"risk_per_trade_pct"`
	MaxMarginPct         float64 `yaml:"max_margin_pct"`
	DailyLossPct         float64 `yaml:"daily_loss_pct"`
	WeeklyLossPct        float64 `yaml:"weekly_loss_pct"`
	MonthlyLossPct       float64 `yaml:"monthly_loss_pct"`
	MaxDrawdownPct       float64 `yaml:"max_drawdown_pct"`
	MaxLossesPerDay      int     `yaml:"max_losses_per_day"`
	MaxConsecutiveLosses int     `yaml:"max_consecutive_losses"`
	MaxTradesPerDay      int     `yaml:"max_trades_per_day"`
	ReentryCooldownMin   int     `yaml:"reentry_cooldown_min"`
	VIXSpikeHaltPct      float64 `yaml:"vix_spike_halt_pct"`
	SpotMoveHaltPct      float64 `yaml:"spot_move_halt_pct"`
	SpotMoveWindowMin    int     `yaml:"spot_move_window_min"`
	StaleIndexSec        float64 `yaml:"stale_index_sec"`
	StaleVIXSec          float64 `yaml:"stale_vix_sec"`
	StaleFlattenSec      float64 `yaml:"stale_flatten_sec"`
	MaxSlippagePctCredit float64 `yaml:"max_slippage_pct_credit"`
}

type Costs struct {
	BrokeragePerOrder float64 `yaml:"brokerage_per_order"`
	STTSellPct        float64 `yaml:"stt_sell_pct"`
	ExchangeTxnPct    float64 `yaml:"exchange_txn_pct"`
	SEBIPerCrore      float64 `yaml:"sebi_per_crore"`
	StampBuyPct       float64 `yaml:"stamp_buy_pct"`
	GSTPct            float64 `yaml:"gst_pct"`
}

type Paper struct {
	SlippageTicks    int  `yaml:"slippage_ticks"`
	TradeUnvalidated bool `yaml:"trade_unvalidated"`
}

type Confidence struct {
	MinTrades        int     `yaml:"min_trades"`
	MinProfitFactor  float64 `yaml:"min_profit_factor"`
	BootstrapSamples int     `yaml:"bootstrap_samples"`
}

type Secrets struct {
	KiteAPIKey        string
	KiteAPISecret     string
	KiteUserID        string
	KitePassword      string
	KiteTOTPSecret    string
	TelegramBotToken  string
	TelegramChannelID string
	TelegramOpsChatID string
	PostgresPassword  string
}

// Clock is a time of day ("HH:MM") in IST.
type Clock struct{ H, M int }

func (c *Clock) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	p, err := ParseClock(s)
	if err != nil {
		return err
	}
	*c = p
	return nil
}

func ParseClock(s string) (Clock, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return Clock{}, fmt.Errorf("bad clock %q, want HH:MM", s)
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return Clock{}, fmt.Errorf("bad clock %q", s)
	}
	return Clock{h, m}, nil
}

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", c.H, c.M) }

// On returns this clock time on the calendar day of t, in t's location.
func (c Clock) On(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), c.H, c.M, 0, 0, t.Location())
}

func (c Clock) Minutes() int { return c.H*60 + c.M }

// Load reads <root>/.env and <root>/config/config.yaml.
func Load(root string) (*Config, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	// Secrets: process environment first (docker compose passes them in),
	// then .env if present (local `go run`).
	envPath := filepath.Join(root, ".env")
	file, err := godotenv.Read(envPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", envPath, err)
	}
	env := func(k string) string {
		if v, ok := os.LookupEnv(k); ok {
			return v
		}
		return file[k]
	}
	raw, err := os.ReadFile(filepath.Join(root, "config", "config.yaml"))
	if err != nil {
		return nil, err
	}
	cfg := &Config{Root: root}
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("config.yaml: %w", err)
	}
	cfg.Secrets = Secrets{
		KiteAPIKey:        env("KITE_API_KEY"),
		KiteAPISecret:     env("KITE_API_SECRET"),
		KiteUserID:        env("KITE_USER_ID"),
		KitePassword:      env("KITE_PASSWORD"),
		KiteTOTPSecret:    env("KITE_TOTP_SECRET"),
		TelegramBotToken:  env("TELEGRAM_BOT_TOKEN"),
		TelegramChannelID: env("TELEGRAM_CHANNEL_ID"),
		TelegramOpsChatID: env("TELEGRAM_OPS_CHAT_ID"),
		PostgresPassword:  env("POSTGRES_PASSWORD"),
	}
	// Inside docker compose the database is the "postgres" service, not
	// 127.0.0.1:5433; compose sets these to point the engine at it.
	if h := env("ALGO_DB_HOST"); h != "" {
		cfg.Database.Host = h
	}
	if p := env("ALGO_DB_PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("ALGO_DB_PORT: %w", err)
		}
		cfg.Database.Port = n
	}
	return cfg, cfg.validate()
}

func (c *Config) validate() error {
	var errs []error
	if c.Mode != "paper" {
		errs = append(errs, fmt.Errorf("mode must be \"paper\": this build cannot place orders"))
	}
	if c.Capital <= 0 {
		errs = append(errs, errors.New("capital must be > 0"))
	}
	if c.Secrets.KiteAPIKey == "" || c.Secrets.KiteAPISecret == "" {
		errs = append(errs, errors.New("KITE_API_KEY / KITE_API_SECRET not set (environment or .env)"))
	}
	if c.Secrets.PostgresPassword == "" {
		errs = append(errs, errors.New("POSTGRES_PASSWORD not set (environment or .env)"))
	}
	if c.Strikes.ShortDeltaMin <= 0 || c.Strikes.ShortDeltaMax <= c.Strikes.ShortDeltaMin || c.Strikes.ShortDeltaMax >= 0.5 {
		errs = append(errs, errors.New("strikes.short_delta_min/max must satisfy 0 < min < max < 0.5"))
	}
	if len(c.Strikes.Widths) == 0 {
		errs = append(errs, errors.New("strikes.widths empty"))
	}
	if c.Risk.RiskPerTradePct <= 0 || c.Risk.RiskPerTradePct > 2 {
		errs = append(errs, errors.New("risk.risk_per_trade_pct must be in (0, 2]"))
	}
	if c.Exits.StopCreditMultiple <= 1 {
		errs = append(errs, errors.New("exits.stop_credit_multiple must be > 1"))
	}
	if c.Exits.TargetCapturePct <= 0 || c.Exits.TargetCapturePct >= 1 {
		errs = append(errs, errors.New("exits.target_capture_pct must be in (0,1)"))
	}
	return errors.Join(errs...)
}

func (c *Config) DatabaseURL() string {
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(c.Database.User, c.Secrets.PostgresPassword),
		Host:   fmt.Sprintf("%s:%d", c.Database.Host, c.Database.Port),
		Path:   c.Database.Name,
	}
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *Config) Path(rel string) string {
	if filepath.IsAbs(rel) {
		return rel
	}
	return filepath.Join(c.Root, rel)
}
