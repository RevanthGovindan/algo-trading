# Trading logic: when and how a paper trade is taken

This document describes exactly how the engine decides to take, size, manage and exit a trade. Every rule and number here comes from the code (`internal/strategy`, `internal/risk`, `internal/confidence`, `internal/engine`) and from `config/config.yaml`. If you change a value in `config.yaml`, the number in this document changes with it.

> **Paper only.** The engine never places orders. A "trade" is a simulated fill against the live order book, recorded in Postgres and posted to Telegram.

---

## 1. The idea in one paragraph

The engine trades **NIFTY** (weekly expiry) and **BANKNIFTY** (monthly expiry only; NSE dropped its weekly in Nov 2024) options, each index evaluated independently. It trades only when an index's intraday market has a clear character:
- In a **steady uptrend**, it sells a put spread below the market (bull put).
- In a **steady downtrend**, it sells a call spread above the market (bear call).
- In a **quiet range**, it sells both (iron condor).
- On a trend day where the opening-range breakout is **fresh** (≤ 15 minutes old) with strong momentum, it **buys a near-ATM option** in the trend's direction (long call / long put).

For spreads, the short strikes sit beyond both the expected move for the rest of the day and the day's key price levels. The trade makes money if the index simply stays away from them until the exit. An option buy needs the index to keep moving, so it has tighter stops and a "no follow-through" exit.

Most days don't qualify. **NO TRADE is the normal outcome**, and every NO TRADE is logged with its reason.

---

## 1b. Indices, expiries and shared risk

| | NIFTY | BANKNIFTY |
|---|---|---|
| Index (spot) | `NIFTY 50` | `NIFTY BANK` |
| Expiries | Weekly (Tuesday) | **Monthly only** (last Tuesday) |
| Lot size | 65 | 30 (from Kite's instrument list each morning) |
| Strike step | 50 | 100 |
| Spread widths | 50 / 100 / 150 | **100 / 200 / 300** (`market.underlyings[].widths`) |
| Option-buy delta | 0.40–0.60 (near ATM) | **0.30–0.45** (slightly OTM; an ATM monthly premium × lot exceeds the premium cap) |

**Which expiry:** every expiry is eligible. Each morning the engine takes the **nearest expiry that isn't today** (`filters.min_dte: 1`, `max_dte: 30`):
- NIFTY: always the coming weekly, 1–4 sessions away.
- BANKNIFTY: the current monthly, 1–~22 sessions away depending on the day of the month.

**Expiry day itself (0DTE) is never traded** (`allow_expiry_day: false`). On that day the next expiry is used.

> **What longer DTE means for spreads.** An intraday credit spread earns that day's time decay. With 15–20 sessions left (BANKNIFTY early in the month), one day's decay is a small share of the premium, so the 50% target is rarely hit and most spreads end at the 15:10 time exit near breakeven after costs. Spreads stay enabled at every DTE by choice. The confidence buckets split results by DTE band (§4 Step 5), so the evidence will show which DTEs actually work. Option buys suffer less from a far expiry, because they pay less decay per day.

**Shared vs per-index:**

| Shared across indices | Per index |
|---|---|
| Capital (₹5,00,000) and the 1% risk budget per trade | Decisions, regime, strikes, the 5-minute evaluation |
| Day / week / month loss limits, drawdown, consecutive losses | Open position: **at most 1 per index** |
| Every halt, including the volatility halt (a 1.2% / 15-minute spike in either index halts **both**) | Trades per day: **2 per index** |
| Total open positions: **`risk.max_open_positions: 2`** (set it to 1 for one position across both) | Re-entry cooldown after a stop |
| One Kite login, one live-data connection | Confidence buckets, daily report, data-health alerts |

## 2. Daily timeline (IST)

| Time | What happens |
|---|---|
| 08:45 | Logs in to Kite (TOTP) once. For **each index**, it downloads instruments, picks the expiry and loads history (90 days daily, 20 days of 5m). It connects one live feed carrying every index's instruments and sends **"☀️ NIFTY ready"** and **"☀️ BANKNIFTY ready"** to the ops chat. If one index fails to prepare, it's skipped for the day with an alert, and the other still runs. |
| 09:00–09:15 | Ticks arrive but are **ignored for candles** (pre-open auction and connect snapshot). |
| 09:15 | Session opens. Candles are built from live ticks. Health checks begin, every second. |
| 09:15–09:45 | **Opening range (OR)** forms: the high and low of 09:15–09:44. No decisions yet. |
| 09:21 | The "09:20 VIX" reference value is captured (the first VIX after 09:21). |
| **09:45–13:55** | **A decision every 5 minutes for each index**, on each completed 5-minute candle. The last one that can enter is 13:55. The 14:00 run is outside the entry window. |
| Every second | If a position is open, its exit rules are checked. |
| Every minute | Bid/ask of about 62 option contracts **per index** are saved to `option_quotes` (column `underlying`). |
| 15:10 | Any open position is closed (time exit). |
| 15:35 | A daily report **per index** is posted to the channel (with combined P&L). Then the day's official **1-minute candles** are saved to `minute_candles`: index spot, current futures with open interest, and INDIA VIX. The engine then sleeps until the next trading day. |

---

## 3. Market data the decision uses

Per index (NIFTY shown; BANKNIFTY uses `NIFTY BANK` spot and BANKNIFTY futures). INDIA VIX is shared.

| Input | Source | Used for |
|---|---|---|
| Index spot, 1m candles | Index ticks (session only) plus Kite history | Opening range, day high/low, RSI, ATR, EMAs, spot stops |
| Index spot, 5m and 15m candles | Built from 1m, plus 20 days of history | RSI(14) on 5m, ATR(14) on 5m, EMA(20/50) on 15m |
| Index futures (current month), 1m and 5m candles | Futures ticks (volume from cumulative volume) | **VWAP** (the index has no volume), breakout volume |
| INDIA VIX | Ticks | VIX range and rise gates, volatility halt, confidence bucket |
| Daily ATR(14) | 90 days of daily candles | Day-range exhaustion, OR width |
| ATR(5m) median per time slot | Last 20 days of 5m candles | "Quieter than usual for this time of day" |
| Futures volume average per time slot | Last 20 days of futures 5m candles | Breakout volume check |
| Option chain (ATM ± 15 strikes, CE and PE) | Ticks with 5-level depth | Strikes, credit, liquidity, Greeks |
| IV and Greeks | Black-Scholes on the mid price, using the **put-call-parity implied forward** (not spot), r = 6.5% | Delta filter, ATM IV, expected move |

---

## 4. The decision, step by step

Every 5 minutes the engine runs these steps in order. **The first failure ends the decision with NO TRADE**, and that check's name is stored as the reason. All checks, passed or failed, are saved in `evaluations.checks`.

### Step 1: Hard gates (no regime involved)

These must all pass before any setup is considered.

| Check | Rule | Parameter |
|---|---|---|
| `entry_window` | Time is ≥ 09:45 and < 14:00 | `session.entry_start`, `entry_end` |
| `no_event_day` | Today isn't listed in `config/events.yaml` (RBI, Budget, FOMC and so on) | `market.events_file` |
| `vix_range` | 10 ≤ VIX ≤ 22 | `filters.vix_min`, `vix_max` |
| `vix_not_rising` | VIX is up no more than 8% vs the 09:20 value | `filters.vix_max_rise_pct` |
| `gap` | \|today's open ÷ prev close − 1\| ≤ 1.0%. A bigger gap is allowed only if the opening range traded back into yesterday's range (gap-up: OR low ≤ yesterday's high; gap-down: OR high ≥ yesterday's low). | `filters.gap_max_pct` |
| `dte` | 1 ≤ trading sessions to expiry ≤ 30, so **any expiry** except expiry day itself (0DTE disabled; the next expiry is used that day) | `filters.min_dte`, `max_dte`, `allow_expiry_day` |
| `data_healthy` | Feed connected and fresh (see §8) | `risk.stale_*` |
| `risk:*` | All risk limits are OK (see §7) | `risk.*` |

### Step 2: Market regime

Three setups are tested in this order. **The first one whose checks all pass wins.**

#### TREND_UP leads to a BULL PUT spread. All 6 must pass.

| # | Check | Rule | Parameter |
|---|---|---|---|
| 1 | `vwap_side` | At least 5 of the last 6 futures 5m closes are **above** futures VWAP | `regime.vwap_window` = 6, `vwap_min_count` = 5 |
| 2 | `ema_15m` | On 15m spot, EMA20 > EMA50 **and** EMA20 is rising (above its previous value) | `regime.ema_fast` = 20, `ema_slow` = 50 |
| 3 | `or_breakout_held` | A 5m spot candle closed **above the OR high**, and every 5m close since then stayed above it | (opening range 09:15–09:45) |
| 4 | `day_range_vs_atr` | Day high − day low < **0.8 × daily ATR(14)**. The move isn't exhausted yet. | `regime.max_day_range_atr` = 0.8 |
| 5 | `rsi_band` | 55 ≤ RSI(14, 5m spot) ≤ 75. Momentum is there, but not overbought. | `regime.rsi_trend_min`, `rsi_trend_max` |
| 6 | `breakout_volume` | Futures volume of the breakout candle ≥ **1.2 ×** the 20-day average for that same 5-minute slot | `regime.breakout_vol_mult`, `lookback_days` = 20 |

#### TREND_DOWN leads to a BEAR CALL spread

This is the mirror image: closes **below** VWAP, EMA20 < EMA50 and falling, a breakout **below the OR low** that held, the same exhaustion and volume rules, and 25 ≤ RSI ≤ 45 (the RSI band mirrored around 50).

#### RANGE leads to an IRON CONDOR. All 5 must pass (only if `enable_iron_condor: true`).

| # | Check | Rule | Parameter |
|---|---|---|---|
| 1 | `vwap_crosses` | Futures 5m closes crossed VWAP at least 4 times today | `regime.range_min_vwap_crosses` = 4 |
| 2 | `or_width` | OR high − OR low < **0.4 × daily ATR** | `regime.range_max_or_width_atr` = 0.4 |
| 3 | `atr5_below_median` | Current ATR(5m) < the 20-day median ATR(5m) for this time slot (quieter than usual) | `regime.atr_period`, `lookback_days` |
| 4 | `rsi_neutral` | 40 ≤ RSI(14, 5m) ≤ 60 | `regime.range_rsi_min`, `range_rsi_max` |
| 5 | `inside_or` | The last 5m close is inside the opening range | — |

If none of the three passes, the result is **NO TRADE (`regime:none`)**, the most common outcome.

#### Option buy or spread? (trend days only)

When TREND_UP or TREND_DOWN qualifies and `buy.enabled: true`, these extra checks decide whether to **buy an option first** (stored in `evaluations.checks.buy`):

| Check | Rule | Parameter |
|---|---|---|
| `fresh_breakout` | The held opening-range breakout candle closed ≤ **15 min** ago. Older breakouts are an established trend, left to the spread. | `buy.max_breakout_age_min` |
| `rsi_momentum` | Calls: RSI(5m) ≥ **60**; puts: RSI ≤ **40** (the trend check already caps the other side at 75/25) | `buy.rsi_min` |
| `buy_dte` | DTE ≥ **2**. No buying in the last sessions before expiry, where time decay is fastest. | `buy.min_dte` |
| `buy_time` | Time < **13:00**. A buy needs time to work. | `buy.last_entry` |
| `risk:*` | The same risk checks, with the re-entry cooldown tracked per setup (LONG_CALL / LONG_PUT) | `risk.*` |

If all pass, the engine tries **LONG_CALL / LONG_PUT first, then falls back to the spread** if the buy can't be selected, sized, rated or filled. Each attempt is stored in `evaluations.checks.plans`, with its own result, selection checks, confidence and probability.

### Step 3: Strike selection

**Expected move (EM)** for the rest of the session:

```
EM = spot × ATM_IV × √(minutes until 15:30 ÷ (252 × 375))
```
`ATM_IV` is the average IV of the ATM call and put.

**Price levels** the short strike must lie beyond:

| Setup | Short put must be ≤ | Short call must be ≥ |
|---|---|---|
| Bull put | min(spot VWAP − 0.5 × ATR(5m), day low) | — |
| Bear call | — | max(spot VWAP + 0.5 × ATR(5m), day high) |
| Iron condor | min(day low, OR low) | max(day high, OR high) |

Spot VWAP is futures VWAP minus the futures basis. The 0.5 is `strikes.level_atr_buffer`.

**A short strike is eligible only if all of these hold:**
- |delta| is between **0.15 and 0.30** (`strikes.short_delta_min/max`).
- Its distance from spot is ≥ **1.25 × EM** (`strikes.em_multiple`).
- It's out of the money and beyond the level above.

Among eligible strikes, the one **closest to the money** (largest |delta|) is tried first.

**Long (hedge) strike:** the short strike ∓ width, trying widths of **50, 100 and 150** points for NIFTY and **100, 200 and 300** for BANKNIFTY (`strikes.widths`, overridable per index).

**Liquidity, checked on every leg** (any failure means the next candidate is tried):

| Check | Rule |
|---|---|
| `book` | A two-sided book exists |
| `spread` | Bid-ask ≤ max(₹0.50, 3% of mid) |
| `volume` | Day volume ≥ 1,000 lots |
| `oi` | Open interest ≥ 5,000 lots |
| `fresh` | Quote is no more than 10 seconds old |

**The structure must also pass:**
- **Credit ≥ 20% of the width**, using executable prices: short at bid, long at ask (`min_credit_pct_width`).
- **The sum of all leg spreads ≤ 10% of the credit** (`max_combined_spread_pct_credit`).

**Choosing the width:** among the widths that pass, the engine picks the best credit ÷ max loss, that is, credit ÷ (width − credit). An iron condor uses the same width on both sides, and its credit is the sum of both sides.

### Step 3b: Option selection (LONG_CALL / LONG_PUT)

- **Call** for an uptrend, **put** for a downtrend, from the same expiry.
- **|delta| 0.40–0.60** (`buy.delta_min/max`). The strike with |delta| nearest **0.50** (ATM) is tried first.
- The **same five liquidity checks** as spread legs (book, spread, volume, OI, freshness).
- **Premium** = the option's ask.

### Step 4: Position size

```
risk budget     = 1% × capital                 = ₹5,000   (risk.risk_per_trade_pct)
max loss / lot  = (width − credit) × lot size   (NIFTY lot 65, BANKNIFTY lot 30)
lots            = floor(budget ÷ max loss per lot)
```
Lots are then reduced further if needed:
- **Depth:** each leg's top-5 order book depth must be ≥ **3 ×** the order quantity (`min_depth_multiple`).
- **Margin cap:** lots ≤ (35% of capital) ÷ (1.5 × max loss per lot) (`risk.max_margin_pct`).

If lots < 1, the result is NO TRADE (`position_size` or `risk:margin_cap`).

| Width | Credit | Max loss per lot | Lots at ₹5,000 |
|---|---|---|---|
| 50 | 12 | (50 − 12) × 65 = ₹2,470 | 2 |
| 100 | 25 | (100 − 25) × 65 = ₹4,875 | 1 |
| 150 | 35 | (150 − 35) × 65 = ₹7,475 | **0, no trade** |

**Option buys** are sized on the loss **at the stop**, not the whole premium, and the premium itself is capped:

```
loss at stop / lot = premium × 30% × lot            (exits.long_stop_pct)
lots = min( floor(₹5,000 ÷ loss at stop per lot),
            floor(3% of capital ÷ (premium × lot)),  (buy.max_premium_pct_capital = ₹15,000)
            depth: ask-side top-5 ≥ 3 × qty )
```
| Premium | Paid per lot | Loss at −30% per lot | Lots |
|---|---|---|---|
| 80 | ₹5,200 | ₹1,560 | 2 (cap ₹15,000 → 2) |
| 143 | ₹9,295 | ₹2,789 | 1 |
| 240 | ₹15,600 | ₹4,680 | **0 (over the premium cap)** |

The premium cap exists because an option can gap straight through the stop: the true worst case is the **whole premium**, which the signal shows as "Max risk".

> **Known limitation:** the width is chosen before sizing. If the best-ratio width can't fit even one lot, the engine doesn't fall back to a narrower width; it reports NO TRADE. At ₹5,00,000 capital, 150-point spreads are effectively never tradable.

### Step 5: Confidence

Each trade belongs to a **bucket**:

```
index | setup | DTE band | VIX band | time band
e.g.  BANKNIFTY | BULL_PUT | DTE15+ | VIX12-16 | T0945-1100
```
- **DTE bands:** DTE1, DTE2-3, DTE4-7, DTE8-14, DTE15+
- **VIX bands:** <12, 12–16, 16–22, >22
- **Time bands:** 09:45–11:00, 11:00–12:30, 12:30–14:00

The bucket's category is computed from its **closed out-of-sample trade outcomes** (net P&L after costs), never from indicator scores:

| Category | Rule | Action |
|---|---|---|
| **UNVALIDATED** | Fewer than 60 trades in the bucket | **Paper-traded** while `paper.trade_unvalidated: true` (testing phase) |
| **HIGH** | ≥ 60 trades, bootstrap 95% lower bound of mean P&L > 0, **and** profit factor ≥ 1.3 | Traded |
| **MODERATE** | Mean > 0, but the lower bound ≤ 0 or profit factor < 1.3 | NO TRADE |
| **LOW** | Mean ≤ 0 | NO TRADE |

Win-rate lower bounds use the Wilson interval. The bootstrap uses 2,000 resamples with a fixed seed.

### Step 6: Simulated fill (paper)

1. **Buy the hedge legs first, then sell the shorts**, so the position is never naked. An option buy has just one leg.
2. Each leg **walks the 5-level order book** for the full quantity, plus **1 tick of slippage** against us (`paper.slippage_ticks`).
3. **Rejected** if the filled premium (credit or debit) is more than **5% worse** than top of book (`risk.max_slippage_pct_credit`).
4. **Rejected** if, after the fill, the spread's max loss (or, for a buy, the loss at the stop) exceeds **1.02 × the risk budget**, or a buy's total premium exceeds **1.02 × the premium cap**.
5. Costs follow Zerodha's charges: ₹20 per order, STT 0.1% on the sell side, exchange 0.03503%, SEBI ₹10 per crore, stamp duty 0.003% on the buy side, GST 18%.
6. The **probability estimate** is computed (§5b).
7. The trade is saved (`signals` and `paper_trades`; the probability goes in `signals.conditions.probability`), and the **signal is posted to the Telegram channel**. It includes legs, premium, size, stop, target, max risk, expected reward, costs, Greeks, **model probability**, **track record** and the reasons it qualified.

---

## 5. Exits

Checked **every second** while a position is open. **The first rule that fires closes the trade**, in this priority order:

| Priority | Exit | Rule | Parameter |
|---|---|---|---|
| 1 | `TIME_EXIT` | It's 15:10 | `session.square_off` |
| 2 | `STOP_SPREAD_VALUE` | Cost to close (buy shorts at ask, sell longs at bid) ≥ **2 × entry credit**. Uses live quotes only while data is healthy. | `exits.stop_credit_multiple` = 2.0 |
| 3 | `STOP_SPOT_LEVEL` | A completed 5m index spot close, after entry, beyond: **put side** short put + 0.25 × EM; **call side** short call − 0.25 × EM | `exits.spot_stop_em_fraction` = 0.25 |
| 4 | `SETUP_INVALIDATED` | **Spreads:** 2 consecutive futures 5m closes on the wrong side of VWAP (below for a bull put, above for a bear call). **Iron condor:** 2 consecutive spot 5m closes outside the opening range. | `exits.invalidation_closes` = 2 |
| 5 | `TARGET` | Cost to close ≤ **50% of entry credit** | `exits.target_capture_pct` = 0.50 |
| 6 | `EMERGENCY` | Data has been unhealthy for ≥ **30 s** | `risk.stale_flatten_sec` |

The spot stop fires **before** the short strike is reached: it sits a quarter of the expected move inside it.

**Option buys** (LONG_CALL / LONG_PUT) use the option's **bid**, first rule wins:

| Priority | Exit | Rule | Parameter |
|---|---|---|---|
| 1 | `TIME_EXIT` | 15:10 | `session.square_off` |
| 2 | `STOP_SPREAD_VALUE` | Bid ≤ **70%** of the entry premium (−30%) | `exits.long_stop_pct` = 0.30 |
| 3 | `SETUP_INVALIDATED` | A completed 5m spot close after entry back **inside the opening range** (breakout failed), or 2 consecutive futures 5m closes on the wrong side of VWAP | `exits.invalidation_closes` |
| 4 | `TARGET` | Bid ≥ **160%** of the entry premium (+60%, 2:1 vs the stop) | `exits.long_target_pct` = 0.60 |
| 5 | `NO_FOLLOW_THROUGH` | **45 min** after entry, the bid is still below **+10%** | `exits.long_time_stop_min`, `long_time_stop_min_gain_pct` |
| 6 | `EMERGENCY` | Data unhealthy ≥ 30 s | `risk.stale_flatten_sec` |

## 5b. Probability shown on every signal

Each signal carries a **model probability of profit**, computed by Monte Carlo when the paper trade opens (`internal/prob`):

- **2,000 index paths** (`probability.paths`), minute by minute from now to the 15:10 square-off. Each is a driftless lognormal walk at the ATM implied volatility.
- Each leg is revalued every minute (Black-Scholes, constant IV, implied-forward basis), and the **same exit rules** are applied: stop, target, spot stops (spreads), breakout failure and no-follow-through (buys), and the time exit. Estimated round-trip **costs** are deducted.
- The output is `P(net P&L > 0)`, plus how often the trade ends at the target, at a stop, or at the time / no-follow-through exit.
- **One variance clock:** 75% of each trading day's variance accrues during the 375 market minutes and 25% overnight. Spot moves and option values both use this clock. Mixing a trading-minute clock for moves with a calendar clock for time decay would hand option buyers a fictitious edge. A test checks that the model's expected P&L before costs is about zero.

**What the probability is not:** it assumes **no edge**. Under it, expected P&L is about −costs for every trade. It describes the *shape* of the bet: a credit spread usually wins small, while a long option usually loses a little and occasionally wins big. **It is not a forecast and does not gate entries.** Whether a setup actually has an edge comes only from the **track record** (§4 Step 5), which the signal shows alongside it. VWAP-based invalidation exits, slippage on exit and IV changes aren't simulated.

**Exit fills:** shorts are bought back first, then hedges are sold, walking the book plus slippage. If a leg has no usable book, a worst-case price is assumed so P&L isn't flattered.

**P&L:** `(entry credit − exit debit) × qty − entry costs − exit costs`. It's saved to `paper_trades` and `outcomes`, which feeds §4 Step 5, and **posted to the channel** with day, week and month P&L.

---

## 6. Example: a NIFTY bull put from start to finish

(A long call example, rendered as a Telegram signal, is in `internal/engine/format_test.go` → `TestFormatLongSignalShowsProbability`.)


These are illustrative numbers. Suppose at 10:40, all 6 TREND_UP checks pass with spot 25,780, ATM IV 13% and 290 minutes left.

```
EM          = 25780 × 0.13 × √(290 / 94500) ≈ 186 pts
min distance= 1.25 × EM ≈ 232 pts            → short put ≤ 25548
level       = min(spot VWAP − 0.5×ATR5, day low) = min(25700 − 21, 25560) = 25560
eligible    = PE strikes ≤ 25548 with |delta| 0.15–0.30   → say 25500 PE (delta −0.22)
width 100   → buy 25400 PE, sell 25500 PE
credit      = bid(25500) − ask(25400) = 42.10 − 17.60 = 24.50  (≥ 20 = 20% of 100 ✓)
max loss    = (100 − 24.5) × 65 = ₹4,908 per lot → 1 lot (budget ₹5,000)
stop        = close cost ≥ 49.00   or NIFTY 5m close ≤ 25500 + 0.25×186 ≈ 25546
target      = close cost ≤ 12.25   (keep half the credit)
```
If nothing else fires first, it's closed at 15:10.

---

## 7. Risk limits and halts

**Before every entry** (`risk:*` checks in Step 1). Capital = ₹5,00,000, **shared by both indices**. Loss limits count trades on either index.

| Check | Limit | Value |
|---|---|---|
| `no_halt` | No active halt (any halt stops both indices) | — |
| `one_position` | Max 1 open position **on this index** | — |
| `open_positions` | Max open positions **across indices** | `max_open_positions` = 2 |
| `trades_per_day` | Max 2 entries per day **per index** | `max_trades_per_day` |
| `losses_per_day` | Max 2 losing trades per day | `max_losses_per_day` |
| `daily_loss` | Day P&L > −1.5% | −₹7,500 |
| `weekly_loss` | Week P&L > −3% | −₹15,000 |
| `monthly_loss` | Month P&L > −6% | −₹30,000 |
| `drawdown` | Drawdown from the equity peak < 10% | ₹50,000 |
| `consecutive_losses` | Fewer than 4 losses in a row | — |
| `reentry_cooldown` | 30 min since the last stop-loss on the same setup **on the same index** | `reentry_cooldown_min` |

**Halts set after a trade closes** (strongest first):

| Trigger | Halt | Cleared |
|---|---|---|
| Drawdown ≥ 10% | MANUAL | Only by `algo resume` after review |
| Month loss ≥ 6% | MANUAL | `algo resume` |
| 4 consecutive losses | MANUAL | `algo resume` |
| Week loss ≥ 3% | WEEK | Next week |
| Day loss ≥ 1.5% | DAY | Next trading day |
| 2 losses today | DAY | Next trading day |

**Volatility halt** (checked every second in session): **no new entries for the rest of the day** if either:
- INDIA VIX is up more than **10%** vs its 09:20 value (`vix_spike_halt_pct`), or
- **Either index** has moved more than **1.2%** from any 1-minute high or low in the last **15 minutes** (`spot_move_halt_pct`, `spot_move_window_min`). The halt applies to both.

Halts are posted to both the ops chat and the channel.

---

## 8. Data health (protects entries and exits)

Checked every second from 09:15 to 15:30:

| Problem | Threshold |
|---|---|
| Live feed disconnected | Immediately |
| Index tick stale | > 5 s (`stale_index_sec`) |
| Index futures tick stale | > 10 s |
| INDIA VIX tick stale | > 60 s (`stale_vix_sec`) |
| Tick buffer overflow | Any dropped ticks |
| Crossed futures book | Bid > ask |

- Entries are blocked **immediately**.
- An **ops alert goes out after 10 s**, followed by a recovery message.
- An open position is **closed after 30 s** (`EMERGENCY`).
- Pre-market: if the feed isn't connected **2 minutes** after the 08:45 start, an "Algo NOT ready" alert is sent.

---

## 9. Why a decision was NO TRADE: where to look

Every decision is in `evaluations`, one row per index per 5 minutes (filter by `underlying`):
- `decision` and `reason`: the first failing check.
- `checks.gates`: Step 1.
- `checks.regimes.{TREND_UP,TREND_DOWN,RANGE}`: Step 2, with each check's value.
- `checks.select`: Steps 3–4.
- `checks.confidence`: Step 5.
- `checks.derived`: OR, day high/low, RSI, ATR, EMAs.

Count which checks blocked each regime today:

```sql
select e.underlying, r.key as regime, c->>'name' as check,
       sum(case when (c->>'pass')::bool then 0 else 1 end) as failed, count(*) as evaluations
from evaluations e, jsonb_each(e.checks->'regimes') r, jsonb_array_elements(r.value) c
where e.ts >= current_date
group by 1, 2, 3 order by 1, 2, 4 desc;
```

On the server: `docker compose exec -T postgres psql -U algo -d algo` and paste the query.

The 15:35 daily report also lists the top NO TRADE reasons.

---

## 10. Changing the rules

- All thresholds live in `config/config.yaml`. Per-index overrides (`widths`, `min_volume_lots`, `min_oi_lots`, `buy_delta_min/max`) go under `market.underlyings`. To add or remove an index, edit that list. They're baked into the image, so changes go through git and deploy like code.
- Change a rule only on **evidence across many trades** (bucket statistics, replay of `option_quotes`), never after a single loss. A losing trade that followed the rules is the strategy's normal cost, not a bug.
- `paper.trade_unvalidated: true` exists only for the testing phase. With it set to `false`, the engine takes only HIGH-confidence buckets.
