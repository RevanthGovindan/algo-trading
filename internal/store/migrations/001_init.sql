CREATE TABLE IF NOT EXISTS system_state (
    key        TEXT PRIMARY KEY,
    value      JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Every 5-minute decision, including NO TRADE, with all checks.
CREATE TABLE IF NOT EXISTS evaluations (
    id         BIGSERIAL PRIMARY KEY,
    ts         TIMESTAMPTZ NOT NULL,
    regime     TEXT NOT NULL,
    decision   TEXT NOT NULL,            -- SIGNAL | NO_TRADE
    reason     TEXT NOT NULL,
    spot       DOUBLE PRECISION,
    vix        DOUBLE PRECISION,
    checks     JSONB NOT NULL
);
CREATE INDEX IF NOT EXISTS evaluations_ts ON evaluations (ts);

CREATE TABLE IF NOT EXISTS signals (
    id           BIGSERIAL PRIMARY KEY,
    ts           TIMESTAMPTZ NOT NULL,
    setup        TEXT NOT NULL,
    bucket       TEXT NOT NULL,
    expiry       DATE NOT NULL,
    candidate    JSONB NOT NULL,
    confidence   JSONB NOT NULL,
    conditions   JSONB NOT NULL,
    valid_until  TIMESTAMPTZ NOT NULL,
    status       TEXT NOT NULL            -- PAPER_OPENED | REJECTED_FILL | INFO_ONLY
);

CREATE TABLE IF NOT EXISTS paper_trades (
    id            BIGSERIAL PRIMARY KEY,
    signal_id     BIGINT REFERENCES signals(id),
    setup         TEXT NOT NULL,
    bucket        TEXT NOT NULL,
    expiry        DATE NOT NULL,
    lots          INT NOT NULL,
    lot_size      INT NOT NULL,
    legs          JSONB NOT NULL,
    opened_at     TIMESTAMPTZ NOT NULL,
    entry_credit  DOUBLE PRECISION NOT NULL,  -- per unit, paper fills
    mid_credit    DOUBLE PRECISION NOT NULL,  -- per unit, theoretical
    max_loss      DOUBLE PRECISION NOT NULL,  -- rupees, structural
    state         JSONB NOT NULL,             -- OpenPosition for restart
    closed_at     TIMESTAMPTZ,
    exit_debit    DOUBLE PRECISION,
    exit_mid      DOUBLE PRECISION,
    gross_pnl     DOUBLE PRECISION,
    costs         DOUBLE PRECISION,
    net_pnl       DOUBLE PRECISION,
    exit_reason   TEXT,
    exit_detail   TEXT
);
CREATE INDEX IF NOT EXISTS paper_trades_open ON paper_trades (closed_at) WHERE closed_at IS NULL;

-- Trade outcomes used for confidence stats. source: paper | backtest
CREATE TABLE IF NOT EXISTS outcomes (
    id        BIGSERIAL PRIMARY KEY,
    source    TEXT NOT NULL,
    bucket    TEXT NOT NULL,
    ts        TIMESTAMPTZ NOT NULL,
    net_pnl   DOUBLE PRECISION NOT NULL,
    max_loss  DOUBLE PRECISION NOT NULL,
    oos       BOOLEAN NOT NULL DEFAULT true
);
CREATE INDEX IF NOT EXISTS outcomes_bucket ON outcomes (bucket);

-- Minute snapshots of the subscribed chain: builds our own bid/ask history.
CREATE TABLE IF NOT EXISTS option_quotes (
    ts       TIMESTAMPTZ NOT NULL,
    token    BIGINT NOT NULL,
    symbol   TEXT NOT NULL,
    expiry   DATE NOT NULL,
    strike   DOUBLE PRECISION NOT NULL,
    opt_type TEXT NOT NULL,
    spot     DOUBLE PRECISION,
    bid      DOUBLE PRECISION,
    ask      DOUBLE PRECISION,
    bid_qty  DOUBLE PRECISION,
    ask_qty  DOUBLE PRECISION,
    ltp      DOUBLE PRECISION,
    volume   DOUBLE PRECISION,
    oi       DOUBLE PRECISION,
    iv       DOUBLE PRECISION,
    delta    DOUBLE PRECISION,
    PRIMARY KEY (ts, token)
);

CREATE TABLE IF NOT EXISTS system_events (
    id      BIGSERIAL PRIMARY KEY,
    ts      TIMESTAMPTZ NOT NULL DEFAULT now(),
    level   TEXT NOT NULL,
    kind    TEXT NOT NULL,
    message TEXT NOT NULL,
    data    JSONB
);

CREATE TABLE IF NOT EXISTS daily_reports (
    day   DATE PRIMARY KEY,
    data  JSONB NOT NULL
);
