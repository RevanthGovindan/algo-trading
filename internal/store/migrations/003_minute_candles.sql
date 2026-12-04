-- Official 1-minute candles per index for backtesting: index spot, the current
-- futures contract (with open interest) and INDIA VIX. Saved after each
-- session from Kite's historical API (and by `algo backfill`). Expired futures
-- disappear from Kite, so this table is the only long-term copy of them.
CREATE TABLE IF NOT EXISTS minute_candles (
    token      BIGINT           NOT NULL,
    ts         TIMESTAMPTZ      NOT NULL,          -- candle start
    underlying TEXT             NOT NULL,          -- NIFTY | BANKNIFTY | VIX
    kind       TEXT             NOT NULL,          -- SPOT | FUT | VIX
    symbol     TEXT             NOT NULL,          -- e.g. NIFTY 50, NIFTY26DECFUT, INDIA VIX
    expiry     DATE,                               -- futures only
    open       DOUBLE PRECISION NOT NULL,
    high       DOUBLE PRECISION NOT NULL,
    low        DOUBLE PRECISION NOT NULL,
    close      DOUBLE PRECISION NOT NULL,
    volume     BIGINT           NOT NULL DEFAULT 0, -- futures only (indices have none)
    oi         BIGINT,                             -- futures only
    PRIMARY KEY (token, ts)
);
CREATE INDEX IF NOT EXISTS minute_candles_lookup ON minute_candles (underlying, kind, ts);
