# algo-options: working rules

Paper-trading signal engine for NIFTY and BANKNIFTY options on Zerodha Kite. Written in Go, stores data in Postgres, and posts to a Telegram channel. Everything runs in Docker (`docker-compose.yml`).

## Hard rules
- **No real orders, ever.** The Kite client is read-only by design and `config.validate()` requires `mode: paper`. Never add order placement, modification or cancellation code, or a non-paper mode, unless the user explicitly asks.
- **Capital preservation over activity.** When evidence is weak, the right output is NO TRADE. Don't loosen filters or risk limits to "get trades". Change rules only on evidence, never after a single bad day.
- **Secrets:** never print, log, commit or send `.env` values, the Kite session, or Telegram tokens. Read them with `cut -d= -f1` (names only) or compare with `cmp`. `.env`, `data/` and `logs/` are gitignored and dockerignored and must stay that way.
- **All config lives in this directory** (`config/`, `.env`). Don't put config anywhere else.
- **AWS server: nothing moves there without the user's explicit OK for that specific action.** This covers scp, compose pull/up, restarts, package installs, deleting containers or volumes, and `git push` to `main` (it publishes a new image and auto-deploys it outside market hours). Read-only inspection (logs, status) is fine; say what you're checking. Before asking, list exactly what will change.
- **Only one engine per Kite key.** The live engine runs on the server. Never `make up` or `go run ./cmd/algo run` locally while it's live: that means a second Kite login and duplicate Telegram posts.
- Commit or push only when asked.

## Layout
- `cmd/algo`: CLI with `run | check | login | telegram-setup | telegram-test | status | resume | validate | backfill [N]`.
  - `check` does a real Kite login, so it rotates the session; don't run it casually on the server.
  - `validate` is offline: config, calendar and DB only.
- `internal/`:
  - `config`: secrets come from the environment first, then a `.env` file (local only); parameters from `config/config.yaml`; `ALGO_DB_HOST` and `ALGO_DB_PORT` override the DB address.
  - `calendar`: IST time, holidays, events.
  - `kite`: TOTP login, read-only client.
  - `instruments`, `marketdata` (ticker, 1m candles), `indicators`, `options` (Black-Scholes, IV, implied forward), `strategy` (regime, spread selector, option-buy selector `long.go`, exits), `confidence`, `risk`, `paper` (book-walk fills), `costs`.
  - `store`: Postgres, with migrations embedded from `internal/store/migrations`.
  - `prob`: Monte Carlo probability of profit under the engine's own exits. It's a no-edge model on one variance clock: shown on signals, never used to gate entries.
  - `notify`: Telegram.
  - `netx`: forces IPv4.
  - `engine`: the day loop. One `session` per trading day: one Kite login, one live-data stream (the union of all indices' tokens), and one `day` per index, all stepped by a single goroutine. Risk is shared, positions are per index.
- `config/`:
  - `config.yaml`: all strategy and risk parameters.
  - `market-holidays.json`, `events.yaml`: the user maintains these.
- `Dockerfile`: multi-stage build, distroless and non-root (uid 65532). Contains the binary plus `config/`; never secrets. **The GHCR image is public**, so anything in `config/` or the binary is world-readable.
- `docker-compose.yml`: `postgres` plus `algo` (the latter behind the `engine` profile). Image `ghcr.io/revanthgovindan/algo-trading:${ALGO_TAG:-latest}`. Every secret is passed as `environment:` from the `.env` next to the compose file. Named volumes: `algo-pg` and `algo-data`. The structured log `algo.jsonl` goes to the host folder `${ALGO_LOG_DIR:-./logs}` (on the server `ALGO_LOG_DIR=/home/ec2-user/logs`, owned by uid 65532).
- `.github/workflows/build.yml`: on push to `main`, runs `make test`, then builds the linux/amd64 image and pushes it to GHCR (`:<sha>` and `:latest`). The `deploy` job then SSHes to the server with a key locked by a forced command to: pull the image, validate it, recreate the engine, and check that it's running. It skips Mon–Fri 09:00–15:40 IST unless run with `force_deploy`, and a 15:45 IST weekday schedule catches up. Secrets: `DEPLOY_HOST`, `DEPLOY_SSH_KEY`, `DEPLOY_KNOWN_HOSTS`. Images are built only in CI; the server never builds.
- `Makefile`: `make help`. All targets are local dev: test, image, db, up, down, logs, status, clean.

- Indices are configured in `config.yaml` → `market.underlyings`, with per-index overrides. Every per-index table has an `underlying` column (migration 002). BANKNIFTY has a monthly expiry only.
- **Backtest data:**
  - `option_quotes`: per-minute bid/ask/IV/delta of about 62 options per index, recorded live.
  - `minute_candles`: Kite's official 1-minute candles (index SPOT, current FUT with OI, VIX). Saved after the 15:35 report, and by `algo backfill [N]` (idempotent).
  - Kite drops expired futures and options history, so these tables are the only long-term copy. Never delete them without an explicit request.
- `docs/trading-logic.md`: the human-readable spec of every entry, sizing, exit and risk rule. **Update it in the same change whenever strategy, risk, exit or confidence logic or `config.yaml` values change.**

## Verify changes
- `make test` (go vet plus unit tests) after any Go change.
- `make image` then `make status` (or `ALGO_IMAGE=algo-options ALGO_TAG=local docker compose run --rm algo validate`) to check the image locally without touching Kite or Telegram.
- Live behaviour shows only during market hours (09:15–15:30 IST). The engine evaluates every 5 minutes; every decision, including NO_TRADE and its reasons, is stored in the `evaluations` table.

## Known gotchas
- Kite's IPv6 edge returns 502 from AWS. `netx.ForceIPv4()` in `main` handles it; keep it.
- A new Kite app or API key needs a one-time browser authorisation, otherwise login fails with "no request_token".
- NIFTY options price off the forward, not spot. IV and Greeks use the put-call-parity implied forward (`options.ImpliedForward`).
- The engine connects at 08:45, so ticks arrive before the 09:15 open: the connect snapshot shows the previous close, and 09:00–09:08 is the pre-open auction. Candle builders only accept ticks inside the session window (`Builder.Session`). Before that fix (found 2026-12-04), pre-open prints set DayOpen to the previous close, making the gap read 0%. They also widened the day range and created fake breakout candles with no historical volume average.
- The macOS make is GNU Make 3.81 (no `--eval`); CI uses a newer make. Keep the Makefile 3.81-compatible.

For server and deploy procedures, use the `server-ops` skill (`.claude/skills/server-ops/SKILL.md`).
