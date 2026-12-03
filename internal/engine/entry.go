package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/revanthg/algo-options/internal/calendar"
	"github.com/revanthg/algo-options/internal/confidence"
	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/paper"
	"github.com/revanthg/algo-options/internal/store"
	"github.com/revanthg/algo-options/internal/strategy"
)

type evalRecord struct {
	Regime  strategy.Regime                      `json:"regime"`
	Gates   []strategy.Check                     `json:"gates"`
	Regimes map[strategy.Regime][]strategy.Check `json:"regimes,omitempty"`
	Select  []strategy.Check                     `json:"select,omitempty"`
	Conf    *confidence.Result                   `json:"confidence,omitempty"`
	Derived *strategy.Derived                    `json:"derived,omitempty"`
}

func (e *Engine) onFiveMinute(ctx context.Context, d *day, now time.Time) {
	m := strategy.MinuteOfDay(now)
	s := e.cfg.Session
	// Only evaluate inside the entry window (a little slack for the grace period).
	if m < s.EntryStart.Minutes() || m > s.EntryEnd.Minutes() {
		return
	}
	rec, decision, reason := e.evaluate(ctx, d, now)
	if err := e.st.SaveEvaluation(ctx, now, string(rec.Regime), decision, reason, e.spot(d), d.vix, rec); err != nil {
		e.log.Warn("save evaluation", "err", err)
	}
	e.log.Info("evaluation", "decision", decision, "regime", rec.Regime, "reason", reason)
}

func firstFail(cs []strategy.Check) string {
	for _, c := range cs {
		if !c.Pass {
			return c.Name
		}
	}
	return ""
}

func (e *Engine) evaluate(ctx context.Context, d *day, now time.Time) (evalRecord, string, string) {
	rec := evalRecord{Regime: strategy.NoRegime}
	snap := e.snapshot(d, now)
	der, err := strategy.Derive(snap, e.cfg.Session, e.cfg.Regime)
	if err != nil {
		return rec, "NO_TRADE", "data:" + err.Error()
	}
	rec.Derived = &der

	gates := strategy.Gates(snap, der, d.ctx, e.cfg.Filters, e.cfg.Session, e.cal, d.dte, d.isExpiry)
	gates = append(gates, strategy.Check{Name: "data_healthy", Pass: d.healthy, Detail: d.healthWhy})
	regime, regChecks := strategy.Classify(d.ctx, snap, der, e.cfg.Regime)
	rec.Regime, rec.Regimes = regime, regChecks
	setup, ok := strategy.SetupFor(regime)
	if ok {
		gates = append(gates, e.risk.CanOpen(now, setup, boolInt(d.pos != nil))...)
	} else {
		gates = append(gates, e.risk.CanOpen(now, strategy.BullPut, boolInt(d.pos != nil))...)
	}
	rec.Gates = gates
	if f := firstFail(gates); f != "" {
		return rec, "NO_TRADE", f
	}
	if !ok {
		return rec, "NO_TRADE", "regime:none"
	}

	chain := e.chain(d, now)
	spot := snap.Spot
	atmIV := strategy.ATMIV(chain, spot)
	if math.IsNaN(atmIV) {
		return rec, "NO_TRADE", "atm_iv_unavailable"
	}
	minsLeft := e.cfg.Session.Close.On(now).Sub(now).Minutes()
	em := strategy.ExpectedMove(spot, atmIV, minsLeft)
	basis := snap.FutLTP - spot
	spotVWAP := snap.FutVWAP - basis
	buf := e.cfg.Strikes.LevelATRBuffer * der.ATR5
	lv := strategy.Levels{PutMax: math.Inf(-1), CallMin: math.Inf(1)}
	switch setup {
	case strategy.BullPut:
		lv.PutMax = math.Min(spotVWAP-buf, der.DayLow)
	case strategy.BearCall:
		lv.CallMin = math.Max(spotVWAP+buf, der.DayHigh)
	case strategy.IronCondor:
		lv.PutMax = math.Min(der.DayLow, der.ORLow)
		lv.CallMin = math.Max(der.DayHigh, der.ORHigh)
	}
	budget := e.risk.RiskBudget()
	cand, sel := strategy.Select(strategy.SelectInput{
		Setup: setup, Chain: chain, Spot: spot, EM: em, ATMIV: atmIV, Levels: lv, Now: now,
		Expiry: d.expiry, DTE: d.dte, RiskBudget: budget,
	}, e.cfg.Strikes)
	rec.Select = sel
	if cand == nil {
		return rec, "NO_TRADE", "select:" + firstFail(sel)
	}
	if ml := e.risk.MaxLotsByMargin(cand.MaxLossPerUnit * float64(cand.LotSize)); ml < cand.Lots {
		cand.Lots = ml
		if ml < 1 {
			return rec, "NO_TRADE", "risk:margin_cap"
		}
	}

	bucket := confidence.Bucket(string(setup), d.dte, d.vix, now)
	outs, err := e.st.Outcomes(ctx, bucket)
	if err != nil {
		return rec, "NO_TRADE", "confidence:db_error"
	}
	pnls := make([]float64, len(outs))
	for i, o := range outs {
		pnls[i] = o.NetPnL
	}
	conf := confidence.Evaluate(bucket, pnls, e.cfg.Confidence)
	rec.Conf = &conf
	actionable := conf.Category == confidence.High ||
		(conf.Category == confidence.Unvalidated && e.cfg.Paper.TradeUnvalidated)
	if !actionable {
		return rec, "NO_TRADE", "confidence:" + string(conf.Category)
	}

	if err := e.openPaper(ctx, d, now, cand, conf, gates, regChecks[regime], der, budget); err != nil {
		return rec, "NO_TRADE", "fill:" + err.Error()
	}
	return rec, "SIGNAL", string(setup)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (e *Engine) openPaper(ctx context.Context, d *day, now time.Time, c *strategy.Candidate, conf confidence.Result,
	gates, regime []strategy.Check, der strategy.Derived, budget float64) error {
	qty := c.Qty()
	res, err := paper.Open(c.Legs, d.quotes, qty, e.cfg.Paper.SlippageTicks, e.costFn)
	if err != nil {
		return err
	}
	slipPct := (c.Credit - res.Credit) / c.Credit * 100
	if slipPct > e.cfg.Risk.MaxSlippagePctCredit {
		return fmt.Errorf("simulated slippage %.1f%% of credit > %.1f%%", slipPct, e.cfg.Risk.MaxSlippagePctCredit)
	}
	maxLoss := (c.Width - res.Credit) * float64(qty)
	if res.Credit <= 0 || maxLoss > budget*1.02 {
		return fmt.Errorf("post-fill max loss ₹%.0f exceeds budget ₹%.0f", maxLoss, budget)
	}

	pos := strategy.OpenPosition{
		Setup: c.Setup, Legs: res.Legs, EntryCredit: res.Credit, ShortPut: c.ShortPut, ShortCall: c.ShortCall,
		EM: c.EM, OpenedAt: now, ORHigh: der.ORHigh, ORLow: der.ORLow,
	}
	lp := &livePos{Pos: pos, Lots: c.Lots, LotSize: c.LotSize, EntryCosts: res.Costs.Total, MaxLoss: maxLoss,
		MidCredit: res.Mid, Bucket: conf.Bucket, Expiry: c.Expiry, Width: c.Width}

	exitCosts := costs.Orders(e.cfg.Costs, exitFills(res.Legs, qty, pos.TargetCost(e.cfg.Exits)))
	sig := e.signalView(d, now, c, lp, conf, gates, regime, exitCosts.Total)

	sigID, err := e.st.InsertSignal(ctx, store.SignalRow{
		TS: now, Setup: string(c.Setup), Bucket: conf.Bucket, Expiry: calendar.Midnight(c.Expiry),
		Candidate: c, Confidence: conf, Conditions: map[string]any{"gates": gates, "regime": regime},
		ValidUntil: sig.ValidUntil, Status: "PAPER_OPENED",
	})
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	lp.SignalID = sigID
	state, _ := json.Marshal(lp)
	legs, _ := json.Marshal(res.Legs)
	id, err := e.st.InsertTrade(ctx, store.Trade{
		SignalID: sigID, Setup: string(c.Setup), Bucket: conf.Bucket, Expiry: calendar.Midnight(c.Expiry),
		Lots: c.Lots, LotSize: c.LotSize, Legs: legs, OpenedAt: now, EntryCredit: res.Credit, MidCredit: res.Mid,
		MaxLoss: maxLoss, State: state,
	})
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	lp.TradeID = id
	d.pos = lp
	e.risk.OnOpened()
	e.resubscribe(d, d.center) // keep legs subscribed even if chain recenters
	sig.TradeID = id
	e.tg.Channel(ctx, formatSignal(sig))
	e.log.Info("paper position opened", "trade", id, "setup", c.Setup, "credit", res.Credit, "lots", c.Lots)
	return nil
}

// exitFills estimates exit orders at a given per-unit close cost split evenly (for cost estimates only).
func exitFills(legs []strategy.Leg, qty int, closeCost float64) []costs.Fill {
	var fs []costs.Fill
	for _, l := range legs {
		side := costs.Buy
		px := math.Max(closeCost, 0.05)
		if l.Side == costs.Buy {
			side, px = costs.Sell, math.Max(l.Fill*0.5, 0.05)
		}
		fs = append(fs, costs.Fill{Side: side, Price: px, Qty: qty})
	}
	return fs
}

type signalView struct {
	TradeID     int64
	Now         time.Time
	ValidUntil  time.Time
	Underlying  string
	C           *strategy.Candidate
	P           *livePos
	Conf        confidence.Result
	StopCost    float64
	TargetCost  float64
	PutStop     float64
	CallStop    float64
	StopLoss    float64 // rupees if stop at spread value is hit (excl. costs)
	TargetGross float64
	TargetNet   float64
	RoundTrip   float64
	Gates       []strategy.Check
	Regime      []strategy.Check
	Spot        float64
	VIX         float64
	EntryMin    float64
	SquareOff   string
}

func (e *Engine) signalView(d *day, now time.Time, c *strategy.Candidate, lp *livePos, conf confidence.Result, gates, regime []strategy.Check, exitCosts float64) signalView {
	ex := e.cfg.Exits
	qty := float64(lp.Qty())
	ps, cs := lp.Pos.SpotStops(ex)
	v := signalView{
		Now: now, ValidUntil: now.Add(5 * time.Minute), Underlying: e.cfg.Market.Underlying, C: c, P: lp, Conf: conf,
		StopCost: lp.Pos.StopCost(ex), TargetCost: lp.Pos.TargetCost(ex), PutStop: ps, CallStop: cs,
		Gates: gates, Regime: regime, Spot: e.spot(d), VIX: d.vix,
		EntryMin:  c.Credit * (1 - e.cfg.Risk.MaxSlippagePctCredit/100),
		SquareOff: e.cfg.Session.SquareOff.String(),
	}
	v.StopLoss = (v.StopCost - lp.Pos.EntryCredit) * qty
	v.TargetGross = (lp.Pos.EntryCredit - v.TargetCost) * qty
	v.RoundTrip = lp.EntryCosts + exitCosts
	v.TargetNet = v.TargetGross - v.RoundTrip
	return v
}

func passedNames(cs []strategy.Check) string {
	var out []string
	for _, c := range cs {
		if c.Pass && !strings.HasPrefix(c.Name, "risk:") {
			out = append(out, c.Detail)
		}
	}
	return strings.Join(out, "\n• ")
}
