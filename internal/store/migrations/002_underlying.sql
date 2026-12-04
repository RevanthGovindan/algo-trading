-- Multiple indices (NIFTY, BANKNIFTY): tag every per-index row.
-- Rows written before this migration were NIFTY-only.
ALTER TABLE evaluations   ADD COLUMN IF NOT EXISTS underlying TEXT NOT NULL DEFAULT 'NIFTY';
ALTER TABLE signals       ADD COLUMN IF NOT EXISTS underlying TEXT NOT NULL DEFAULT 'NIFTY';
ALTER TABLE paper_trades  ADD COLUMN IF NOT EXISTS underlying TEXT NOT NULL DEFAULT 'NIFTY';
ALTER TABLE option_quotes ADD COLUMN IF NOT EXISTS underlying TEXT NOT NULL DEFAULT 'NIFTY';
ALTER TABLE daily_reports ADD COLUMN IF NOT EXISTS underlying TEXT NOT NULL DEFAULT 'NIFTY';
ALTER TABLE daily_reports DROP CONSTRAINT IF EXISTS daily_reports_pkey;
ALTER TABLE daily_reports ADD PRIMARY KEY (day, underlying);
CREATE INDEX IF NOT EXISTS evaluations_underlying_ts ON evaluations (underlying, ts);
CREATE INDEX IF NOT EXISTS paper_trades_underlying_opened ON paper_trades (underlying, opened_at);
