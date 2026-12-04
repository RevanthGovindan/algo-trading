# algo-options

**How trades are decided:** see [docs/trading-logic.md](docs/trading-logic.md) for every rule, parameter, exit and risk limit.

A paper-trading signal engine for NIFTY and BANKNIFTY intraday option trades (credit spreads and option buys). It uses Kite Connect for data and Telegram for alerts. Code is Go; storage is Postgres.

**This build cannot place orders.** The Kite client is read-only, and `mode` must be `paper` or the program refuses to start. Every trade is simulated against the live order book and posted to Telegram.

## Layout

```
.env                      secrets (gitignored): Kite, Telegram, Postgres password
config/config.yaml        all strategy, risk and cost parameters
config/market-holidays.json   NSE holidays (keep current)
config/events.yaml        high-impact event days (no trading); fill this in
docker-compose.yml        Postgres 16 on 127.0.0.1:5433
data/kite-session.json    daily Kite access token (gitignored)
logs/algo.jsonl           structured logs
cmd/algo                  CLI entry point
internal/
  kite          TOTP login (HTTP, no browser), read-only rate-limited client
  instruments   index/VIX/futures/option-chain resolution from the instrument dump
  marketdata    WebSocket stream, quotes with depth, 1m candle builder
  indicators    EMA, RSI, ATR, VWAP: pure functions on completed candles
  options       Black-Scholes IV and Greeks
  strategy      regime classifier, NO-TRADE gates, strike selection, exit rules
  confidence    bucket statistics (Wilson / bootstrap), HIGH…UNVALIDATED
  risk          sizing, daily/weekly/monthly limits, streaks, halts (has veto)
  costs         Zerodha F&O charges per order
  paper         fills by walking 5-level depth plus slippage ticks
  store         Postgres schema and queries (migrations embedded)
  notify        Telegram channel (signals, exits, reports) and ops chat (alerts)
  engine        day lifecycle, event loop, health checks, kill switches
```

## Setup

```sh
docker compose up -d                 # Postgres
go run ./cmd/algo check              # login, instruments, quotes, historical, websocket, DB
go run ./cmd/algo telegram-setup     # after adding the bot as an admin of your channel
go run ./cmd/algo telegram-test
caffeinate -i go run ./cmd/algo run  # long-running; prepares at 08:45 IST each trading day
```

On a laptop, `caffeinate -i` stops macOS idle sleep while the engine runs. Start it while the Mac is awake: once the Mac has slept, it only "dark-wakes" briefly and `-i` can't keep it up. Closing the lid still sleeps it; plug in power for unattended days. If the machine sleeps, the price feed freezes: the engine blocks new entries and reconnects on wake, but an open paper position goes unmanaged until then.

Other commands:

- `go run ./cmd/algo status` shows the halt state, open paper positions and P&L.
- `go run ./cmd/algo resume` clears a halt after you've reviewed it.

### Market data access (required)

`check` must show ✓ for **quote/ohlc**, **historical** and **websocket**. The free Kite Connect *Personal* plan allows only orders and the instrument list. The engine needs live ticks with depth, plus historical candles for warmup.

## What happens each day

1. **08:45:** log in with TOTP, load instruments, and pick the nearest NIFTY weekly. Expiry day itself is skipped by default.
2. **Warmup:** load daily, 5m and 1m history (prior close, daily ATR, time-of-day ATR and volume baselines). Then subscribe to the index, VIX, the near-month future and ATM ±15 strikes, in full depth mode.
3. **Every completed 5-minute candle from 09:45 to 14:00:**
   - Run the hard gates: VIX, gap, event day, DTE, data health, and every risk limit.
   - Classify the day as TREND_UP, TREND_DOWN, RANGE or NONE.
   - Select strikes, rate confidence, and paper-fill.
   - Every decision is stored in `evaluations` with all checks, including NO_TRADE.
4. **Every second while a position is open:** check stop on spread value, stop on spot (5m close), setup invalidation, target, and time exit at 15:10. If data stays unhealthy for 30 seconds, the position is closed (emergency).
5. **Every minute:** record a snapshot of the subscribed chain to `option_quotes`. This builds our own bid/ask history, which Kite doesn't provide.
6. **15:35:** send the daily report to the channel.

## Confidence

Confidence comes from **out-of-sample trade outcomes** in the same bucket (setup × DTE × VIX band × time band), not from indicator scores.

- **UNVALIDATED:** fewer than 60 outcomes. This is every bucket today.
- **HIGH:** the 95% bootstrap lower bound of mean net P&L is > 0, and profit factor ≥ 1.3.

During testing, `paper.trade_unvalidated: true` lets UNVALIDATED setups be paper-traded so evidence accumulates. Once a bucket has enough outcomes and comes out MODERATE or LOW, it stops trading. Telegram messages state plainly that the confidence label is not a probability of profit.

## Before trusting anything

- Fill in `config/events.yaml` and next year's NSE holidays.
- Verify the cost rates in `config.yaml` against Zerodha's current charges page.
- The backtester (walk-forward over vendor option data) is not built yet. Paper results alone are a small sample.

## Deployment (AWS, Docker)

**Build:** the GHCR package is **public** (no registry login on the server). Every push to `main` runs `.github/workflows/build.yml`: `make test`, then builds the
linux/amd64 image and pushes `ghcr.io/revanthgovindan/algo-trading:<sha>` and `:latest`.

**Run:** the server needs only `docker-compose.yml` and a `.env` next to it. Compose reads `.env`
and passes each setting to the containers as environment variables (nothing is mounted or baked
into the image). The engine reads the environment first and falls back to a `.env` file only for
local `go run`.

```bash
# one time on the server
mkdir -p ~/algo-options && cd ~/algo-options     # put docker-compose.yml + .env here (chmod 600 .env)
echo COMPOSE_PROFILES=engine >> .env             # make the engine part of plain `up`
mkdir -p ~/logs && sudo chown 65532:65532 ~/logs  # structured log dir (engine runs as uid 65532)
echo ALGO_LOG_DIR=/home/ec2-user/logs >> .env
sudo systemctl enable docker                     # containers come back after reboot

# start / update
docker compose pull && docker compose up -d
docker compose run --rm algo validate            # config + DB (no Kite/Telegram)
docker compose logs -f algo
docker compose run --rm algo status              # halts, positions, P&L
docker compose run --rm algo backfill 30         # save 30 days of 1-minute index/futures/VIX candles
```

**Auto-deploy:** after the build, the `deploy` job SSHes to the server and sends `docker-compose.yml` on stdin
(so the server's compose file always matches the repo). There, the deploy key is restricted in
`~/.ssh/authorized_keys` to a single forced command: check and install the compose file
(previous copy kept as `docker-compose.prev.yml`) → `pull algo` → `run --rm algo validate` → `up -d` →
check that it's running. Deploys are
skipped Mon–Fri 09:00–15:40 IST (no mid-session restarts) unless the workflow is run manually with
`force_deploy`; a 15:45 IST weekday run deploys anything pushed during the session.
GitHub secrets: `DEPLOY_HOST`, `DEPLOY_SSH_KEY`, `DEPLOY_KNOWN_HOSTS`.

Pin a release with `ALGO_TAG=<sha>` in `.env`; rolling back is the same with an older sha.

Notes: the engine forces IPv4 (`internal/netx`) because Kite's IPv6 edge returns 502 from AWS.
Only one engine may run per Kite key: don't `make up` locally while the server engine is live.
