// Package store persists evaluations, signals, paper trades, outcomes and
// quote snapshots in Postgres.
package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct{ db *pgxpool.Pool }

func Open(ctx context.Context, url string) (*Store, error) {
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("postgres not reachable (is `docker compose up -d` running?): %w", err)
	}
	s := &Store{db: db}
	return s, s.migrate(ctx)
}

func (s *Store) Close() { s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, n := range names {
		var done bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, n).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		sql, _ := migrations.ReadFile("migrations/" + n)
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", n, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES ($1)`, n); err != nil {
			tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func js(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func (s *Store) Event(ctx context.Context, level, kind, msg string, data any) {
	_, _ = s.db.Exec(ctx, `INSERT INTO system_events(level,kind,message,data) VALUES ($1,$2,$3,$4)`, level, kind, msg, js(data))
}

func (s *Store) GetState(ctx context.Context, key string, out any) (bool, error) {
	var raw []byte
	err := s.db.QueryRow(ctx, `SELECT value FROM system_state WHERE key=$1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

func (s *Store) SetState(ctx context.Context, key string, v any) error {
	_, err := s.db.Exec(ctx, `INSERT INTO system_state(key,value,updated_at) VALUES ($1,$2,now())
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, key, js(v))
	return err
}

func (s *Store) DeleteState(ctx context.Context, key string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM system_state WHERE key=$1`, key)
	return err
}

func (s *Store) SaveEvaluation(ctx context.Context, underlying string, ts time.Time, regime, decision, reason string, spot, vix float64, checks any) error {
	_, err := s.db.Exec(ctx, `INSERT INTO evaluations(underlying,ts,regime,decision,reason,spot,vix,checks) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		underlying, ts, regime, decision, reason, spot, vix, js(checks))
	return err
}

type SignalRow struct {
	Underlying string
	TS         time.Time
	Setup      string
	Bucket     string
	Expiry     time.Time
	Candidate  any
	Confidence any
	Conditions any
	ValidUntil time.Time
	Status     string
}

func (s *Store) InsertSignal(ctx context.Context, r SignalRow) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `INSERT INTO signals(ts,setup,bucket,expiry,candidate,confidence,conditions,valid_until,status,underlying)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		r.TS, r.Setup, r.Bucket, r.Expiry, js(r.Candidate), js(r.Confidence), js(r.Conditions), r.ValidUntil, r.Status, r.Underlying).Scan(&id)
	return id, err
}

type Trade struct {
	ID          int64
	Underlying  string
	SignalID    int64
	Setup       string
	Bucket      string
	Expiry      time.Time
	Lots        int
	LotSize     int
	Legs        json.RawMessage
	OpenedAt    time.Time
	EntryCredit float64
	MidCredit   float64
	MaxLoss     float64
	State       json.RawMessage
	ClosedAt    *time.Time
	NetPnL      *float64
	ExitReason  *string
}

func (s *Store) InsertTrade(ctx context.Context, t Trade) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `INSERT INTO paper_trades(signal_id,setup,bucket,expiry,lots,lot_size,legs,opened_at,entry_credit,mid_credit,max_loss,state,underlying)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id`,
		t.SignalID, t.Setup, t.Bucket, t.Expiry, t.Lots, t.LotSize, []byte(t.Legs), t.OpenedAt, t.EntryCredit, t.MidCredit, t.MaxLoss, []byte(t.State), t.Underlying).Scan(&id)
	return id, err
}

type TradeClose struct {
	ID        int64
	ClosedAt  time.Time
	ExitDebit float64
	ExitMid   float64
	GrossPnL  float64
	Costs     float64
	NetPnL    float64
	Reason    string
	Detail    string
	Legs      any
	Bucket    string
	MaxLoss   float64
}

// CloseTrade records the exit and the outcome row in one transaction.
func (s *Store) CloseTrade(ctx context.Context, c TradeClose) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE paper_trades SET closed_at=$2, exit_debit=$3, exit_mid=$4, gross_pnl=$5, costs=$6, net_pnl=$7,
		exit_reason=$8, exit_detail=$9, legs=$10 WHERE id=$1 AND closed_at IS NULL`,
		c.ID, c.ClosedAt, c.ExitDebit, c.ExitMid, c.GrossPnL, c.Costs, c.NetPnL, c.Reason, c.Detail, js(c.Legs)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO outcomes(source,bucket,ts,net_pnl,max_loss,oos) VALUES ('paper',$1,$2,$3,$4,true)`,
		c.Bucket, c.ClosedAt, c.NetPnL, c.MaxLoss); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) OpenTrades(ctx context.Context) ([]Trade, error) {
	rows, err := s.db.Query(ctx, `SELECT id,underlying,COALESCE(signal_id,0),setup,bucket,expiry,lots,lot_size,legs,opened_at,entry_credit,mid_credit,max_loss,state
		FROM paper_trades WHERE closed_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Trade
	for rows.Next() {
		var t Trade
		if err := rows.Scan(&t.ID, &t.Underlying, &t.SignalID, &t.Setup, &t.Bucket, &t.Expiry, &t.Lots, &t.LotSize, &t.Legs, &t.OpenedAt, &t.EntryCredit, &t.MidCredit, &t.MaxLoss, &t.State); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type Closed struct {
	ID         int64
	Underlying string
	Setup      string
	OpenedAt   time.Time
	ClosedAt   time.Time
	NetPnL     float64
	Reason     string
}

// ClosedSince returns closed paper trades ordered by close time.
func (s *Store) ClosedSince(ctx context.Context, since time.Time) ([]Closed, error) {
	rows, err := s.db.Query(ctx, `SELECT id,underlying,setup,opened_at,closed_at,net_pnl,exit_reason FROM paper_trades
		WHERE closed_at IS NOT NULL AND closed_at >= $1 ORDER BY closed_at`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Closed
	for rows.Next() {
		var c Closed
		if err := rows.Scan(&c.ID, &c.Underlying, &c.Setup, &c.OpenedAt, &c.ClosedAt, &c.NetPnL, &c.Reason); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type Outcome struct {
	NetPnL  float64
	MaxLoss float64
}

func (s *Store) Outcomes(ctx context.Context, bucket string) ([]Outcome, error) {
	rows, err := s.db.Query(ctx, `SELECT net_pnl,max_loss FROM outcomes WHERE bucket=$1 AND oos ORDER BY ts`, bucket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Outcome
	for rows.Next() {
		var o Outcome
		if err := rows.Scan(&o.NetPnL, &o.MaxLoss); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

type QuoteRow struct {
	Underlying                                   string
	TS                                           time.Time
	Token                                        uint32
	Symbol                                       string
	Expiry                                       time.Time
	Strike                                       float64
	Type                                         string
	Spot, Bid, Ask, BidQty, AskQty, LTP, Vol, OI float64
	IV, Delta                                    float64
}

func nullable(f float64) any {
	if f != f { // NaN
		return nil
	}
	return f
}

func (s *Store) InsertQuotes(ctx context.Context, rows []QuoteRow) error {
	if len(rows) == 0 {
		return nil
	}
	// A batch (not COPY) so a restart within an already-recorded minute
	// skips duplicates instead of failing the whole snapshot.
	b := &pgx.Batch{}
	for _, r := range rows {
		b.Queue(`INSERT INTO option_quotes(ts,token,symbol,expiry,strike,opt_type,spot,bid,ask,bid_qty,ask_qty,ltp,volume,oi,iv,delta,underlying)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) ON CONFLICT (ts,token) DO NOTHING`,
			r.TS, int64(r.Token), r.Symbol, r.Expiry, r.Strike, r.Type, nullable(r.Spot), nullable(r.Bid), nullable(r.Ask),
			nullable(r.BidQty), nullable(r.AskQty), nullable(r.LTP), nullable(r.Vol), nullable(r.OI), nullable(r.IV), nullable(r.Delta), r.Underlying)
	}
	return s.db.SendBatch(ctx, b).Close()
}

type DayStats struct {
	Evaluations int            `json:"evaluations"`
	Signals     int            `json:"signals"`
	Rejections  map[string]int `json:"top_rejections"`
}

func (s *Store) DayStats(ctx context.Context, underlying string, from, to time.Time) (DayStats, error) {
	d := DayStats{Rejections: map[string]int{}}
	if err := s.db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE decision='SIGNAL') FROM evaluations WHERE ts>=$1 AND ts<$2 AND underlying=$3`, from, to, underlying).
		Scan(&d.Evaluations, &d.Signals); err != nil {
		return d, err
	}
	rows, err := s.db.Query(ctx, `SELECT reason, count(*) FROM evaluations WHERE ts>=$1 AND ts<$2 AND underlying=$3 AND decision<>'SIGNAL' GROUP BY reason ORDER BY 2 DESC LIMIT 5`, from, to, underlying)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var r string
		var n int
		if err := rows.Scan(&r, &n); err != nil {
			return d, err
		}
		d.Rejections[r] = n
	}
	return d, rows.Err()
}

func (s *Store) SaveDailyReport(ctx context.Context, underlying string, day time.Time, data any) error {
	_, err := s.db.Exec(ctx, `INSERT INTO daily_reports(day,underlying,data) VALUES ($1,$2,$3)
		ON CONFLICT (day,underlying) DO UPDATE SET data=EXCLUDED.data`, day, underlying, js(data))
	return err
}

// AllClosedPnL returns every closed trade's net P&L in order (for equity peak / drawdown).
func (s *Store) AllClosedPnL(ctx context.Context) ([]float64, error) {
	rows, err := s.db.Query(ctx, `SELECT net_pnl FROM paper_trades WHERE closed_at IS NOT NULL ORDER BY closed_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var f float64
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// OpenedSinceByUnderlying counts trades opened since a time, per index.
func (s *Store) OpenedSinceByUnderlying(ctx context.Context, since time.Time) (map[string]int, error) {
	rows, err := s.db.Query(ctx, `SELECT underlying, count(*) FROM paper_trades WHERE opened_at >= $1 GROUP BY underlying`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var u string
		var n int
		if err := rows.Scan(&u, &n); err != nil {
			return nil, err
		}
		out[u] = n
	}
	return out, rows.Err()
}

// ForceClose marks a trade closed without market prices (e.g. found open on a
// later day after a crash). P&L is recorded as the structural worst case.
func (s *Store) ForceClose(ctx context.Context, id int64, at time.Time, bucket string, maxLoss float64, detail string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE paper_trades SET closed_at=$2, gross_pnl=$3, costs=0, net_pnl=$3, exit_reason='EMERGENCY', exit_detail=$4
		WHERE id=$1 AND closed_at IS NULL`, id, at, -maxLoss, detail); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO outcomes(source,bucket,ts,net_pnl,max_loss,oos) VALUES ('paper',$1,$2,$3,$4,false)`, bucket, at, -maxLoss, maxLoss); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type TradeSummary struct {
	ID       int64      `json:"id"`
	Setup    string     `json:"setup"`
	OpenedAt time.Time  `json:"opened_at"`
	ClosedAt *time.Time `json:"closed_at"`
	NetPnL   *float64   `json:"net_pnl"`
	Reason   *string    `json:"exit_reason"`
}

func (s *Store) TradesOpenedSince(ctx context.Context, underlying string, since time.Time) ([]TradeSummary, error) {
	rows, err := s.db.Query(ctx, `SELECT id,setup,opened_at,closed_at,net_pnl,exit_reason FROM paper_trades
		WHERE opened_at >= $1 AND underlying=$2 ORDER BY id`, since, underlying)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TradeSummary
	for rows.Next() {
		var t TradeSummary
		if err := rows.Scan(&t.ID, &t.Setup, &t.OpenedAt, &t.ClosedAt, &t.NetPnL, &t.Reason); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// MinuteCandle is one official 1-minute candle (see migration 003).
type MinuteCandle struct {
	Token      uint32
	TS         time.Time
	Underlying string
	Kind       string // SPOT | FUT | VIX
	Symbol     string
	Expiry     *time.Time
	Open       float64
	High       float64
	Low        float64
	Close      float64
	Volume     int64
	OI         *int64
}

// UpsertMinuteCandles writes candles idempotently (re-running a day replaces
// it with the latest official values).
func (s *Store) UpsertMinuteCandles(ctx context.Context, rows []MinuteCandle) error {
	if len(rows) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, r := range rows {
		b.Queue(`INSERT INTO minute_candles(token,ts,underlying,kind,symbol,expiry,open,high,low,close,volume,oi)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			ON CONFLICT (token,ts) DO UPDATE SET open=EXCLUDED.open, high=EXCLUDED.high, low=EXCLUDED.low,
				close=EXCLUDED.close, volume=EXCLUDED.volume, oi=EXCLUDED.oi`,
			int64(r.Token), r.TS, r.Underlying, r.Kind, r.Symbol, r.Expiry, r.Open, r.High, r.Low, r.Close, r.Volume, r.OI)
	}
	return s.db.SendBatch(ctx, b).Close()
}
