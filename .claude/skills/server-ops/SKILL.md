---
name: server-ops
description: Procedures for running algo-options on the AWS server (ssh alias `algo-trading`) with docker compose and GHCR images. Use for server setup, starting, updating or rolling back the engine, changing .env, health checks, backups, and troubleshooting. Every step that changes the server needs the user's explicit OK first; the user prefers to do the server moves themselves.
---

# algo-options server operations

**Before any step that changes the server, tell the user exactly what will change and wait for a yes.** A yes covers only that action. The user said they'll move things to the server themselves, so by default give them the commands rather than running them. Read-only checks are fine; say what you're checking.

## Model
- **Build:** GitHub Actions (`.github/workflows/build.yml`), on push to `main`.
  1. Runs `make test`.
  2. Builds linux/amd64.
  3. Pushes `ghcr.io/revanthgovindan/algo-trading:<sha>` and `:latest`.
- **The GHCR package is public** (the user's choice), so the server pulls without `docker login`. The image holds only the binary and `config/`; never put secrets in `config/` or the Dockerfile.
- **The server never builds.** It needs only `~/algo-options/docker-compose.yml` and `~/algo-options/.env`.
- **Secrets:** compose reads `.env` and passes each value through `environment:`. Nothing is mounted or baked into the image. The engine reads the environment first and uses a `.env` file only for local `go run`.
- **Containers:**
  - `algo-options-pg`: Postgres 16 on `127.0.0.1:5433`, volume `algo-options_algo-pg`.
  - `algo-options-engine`: profile `engine`, volume `algo-options_algo-data` (Kite session).
  - The structured log is at `/home/ec2-user/logs/algo.jsonl` (bind mount via `ALGO_LOG_DIR` in the server `.env`). The dir is owned by `65532:65532`, and files are world-readable, so `tail` works without sudo.
  - Console logs: `docker compose logs algo`.
  - The engine runs as uid 65532 in a distroless image, so it has no shell. Use `docker compose run --rm algo <cmd>`.

## Auto-deploy
- The `deploy` job in `build.yml` runs after the build, or alone at 15:45 IST on weekdays. It skips Mon–Fri 09:00–15:40 IST unless `force_deploy` is set.
- It SSHes as `ec2-user` with `~/workspace/aws-keys/algo-trading-github-deploy` (GitHub secret `DEPLOY_SSH_KEY`).
- The job streams `docker-compose.yml` from the repo on stdin, so **the server's compose file is managed by CI**. Don't hand-edit it on the server; it's overwritten on the next deploy, with the previous copy kept as `docker-compose.prev.yml`.
- On the server, `~/.ssh/authorized_keys` restricts that key to:
  ```
  command="cd ~/algo-options && cat > docker-compose.next.yml && docker compose -f docker-compose.next.yml config --quiet && { cp docker-compose.yml docker-compose.prev.yml 2>/dev/null || true; } && mv docker-compose.next.yml docker-compose.yml && docker compose pull -q algo && docker compose run --rm algo validate && docker compose --profile engine up -d && sleep 20 && docker compose ps --status running --quiet algo | grep -q . && echo deployed",restrict ssh-ed25519 AAAA… algo-trading-github-deploy
  ```
- **What each step guarantees:**
  - An invalid compose file stops the deploy before anything changes.
  - A failed `validate` stops the deploy before the engine is replaced.
  - `--profile engine up -d` recreates only the services whose image or config changed, so Postgres restarts only if its own section changed.
- Changing the deploy steps means changing that line on the server (needs OK). Keep the line free of inner double quotes.
- **A validate failure leaves the old container running,** but `:latest` now points to the bad image locally, so pin `ALGO_TAG=<last good sha>` in `.env` until it's fixed.

## Server facts
- **Host:** ssh alias `algo-trading`, user `ec2-user`. Amazon Linux 2023, x86_64, 1 GB RAM, ap-south-1.
- **Compose:** v5.x installed by the user.
- **History:** the old systemd/receiver layout was removed by the user on 2026-12-03. A stopped container from that era named `algo-options-pg`, or the old volume `algo-pg`, may still exist. If compose reports a name conflict, `docker rm algo-options-pg` (ask first). Never delete volumes without an explicit request.

## One-time setup (user runs, or ask first)
```bash
mkdir -p ~/algo-options && cd ~/algo-options    # docker-compose.yml + .env (chmod 600) here
echo COMPOSE_PROFILES=engine >> .env            # engine starts with plain `up`
sudo systemctl enable docker
docker compose pull && docker compose up -d
```

## Read-only health check
```bash
ssh algo-trading 'cd ~/algo-options && docker compose ps && docker compose images && docker compose logs --tail 30 algo; free -m | head -2; df -h / | tail -1'
ssh algo-trading 'cd ~/algo-options && docker compose run --rm algo status'
```
In the logs, check for:
- `sleeping until next session`, or `session prepared` after 08:45 IST on trading days
- `msg=evaluation` every 5 minutes from 09:45 to 14:00
- no `level=ERROR`

## Update / rollback (needs OK)
- **Update:**
  ```
  docker compose pull && docker compose up -d
  ```
  Only containers whose image changed are recreated.
- **Pin or roll back:** set `ALGO_TAG=<sha>` in `.env`, then `docker compose up -d`. To return to latest, remove the line.
- **Before switching:**
  ```
  ALGO_TAG=<sha> docker compose run --rm algo validate
  ```
  This checks config and DB only, with no Kite or Telegram.
- **After changing `.env`:** run `docker compose up -d`. Compose recreates the engine when its environment changes.

## Backtest data
- `minute_candles` is filled after each 15:35 report; check it with `select underlying, kind, count(*), max(ts) from minute_candles group by 1,2;`.
- **If a day was missed** (engine down or an ops alert "minute candles not saved"), run `docker compose run --rm algo backfill <days>` on the server (needs OK). It reuses the saved Kite session.
- Futures history is only available while the contract is live, so backfill before expiry.

## Backups (proposed, not set up)
- Daily `docker exec algo-options-pg pg_dump -U algo algo | gzip > ~/algo-options/backups/algo-$(date +%F).sql.gz`, keeping 14.
- Ask before adding a cron or timer.

## Troubleshooting
- **`pull access denied` / `unauthorized`:** the package visibility isn't public (new packages from a private repo start private). Fix it in GitHub → Packages → algo-trading → Package settings → Change visibility.
- **`manifest unknown`:** the CI build hasn't pushed that tag yet; check the Actions run.
- **Kite login `HTTP 502`:** the IPv6 path; `netx.ForceIPv4` must stay in `main`. Compare `curl -4` vs `curl -6` against `https://api.kite.trade/`.
- **`no request_token`:** the Kite app needs a one-time browser authorisation at `https://kite.zerodha.com/connect/login?v=3&api_key=<key>`.
- **No ticks or stale data:** `docker compose run --rm algo check`. It does a real Kite login and rotates the session, so ask first.
- **No `algo.jsonl` or it stops growing:** the engine can't write the log dir, and it silently drops the file log (console logs still work). Fix with `sudo chown 65532:65532 /home/ec2-user/logs` and `docker compose up -d algo`.
- **Compose error `X is required`:** that variable is missing from the server `.env`. Compare names only: `cut -d= -f1 .env`.
- **Duplicate Telegram posts:** a second engine is running (the Mac). Stop it.
