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
	"github.com/revanthg/algo-options/internal/prob"
	"github.com/revanthg/algo-options/internal/store"
	"github.com/revanthg/algo-options/internal/strategy"
)

type evalRecord struct {
	Regime  strategy.Regime                      `json:"regime"`
	Gates   []strategy.Check                     `json:"gates"`
	Regimes map[strategy.Regime][]strategy.Check `json:"regimes,omitempty"`
	Buy     []strategy.Check                     `json:"buy,omitempty"`   // option-buying extra checks (trend days)
	Plans   []planRecord                         `json:"plans,omitempty"` // each setup tried, in order
	Derived *strategy.Derived                    `json:"derived,omitempty"`
}

// planRecord is one attempted setup: why it was or wasn't traded.
type planRecord struct {
	Setup  strategy.Setup     `json:"setup"`
	Result string             `json:"result"` // SIGNAL or the NO_TRADE reason
	Select []strategy.Check   `json:"select,omitempty"`
	Conf   *confidence.Result `json:"confidence,omitempty"`
	Prob   *prob.Result       `json:"probability,omitempty"`
}

func (e *Engine) onFiveMinute(ctx context.Context, d *day, now time.Time) {
	m := strategy.MinuteOfDay(now)
	s := e.cfg.Session
	// Only evaluate inside the entry window (a little slack for the grace period).
	if m < s.EntryStart.Minutes() || m > s.EntryEnd.Minutes() {
		return
	}
	rec, decision, reason := e.evaluate(ctx, d, now)
	if err := e.st.SaveEvaluation(ctx, d.u.Name, now, string(rec.Regime), decision, reason, e.spot(d), d.vix, rec); err != nil {
		e.log.Warn("save evaluation", "u", d.u.Name, "err", err)
	}
	e.log.Info("evaluation", "u", d.u.Name, "decision", decision, "regime", rec.Regime, "reason", reason)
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
		gates = append(gates, e.risk.CanOpen(now, d.u.Name, setup, boolInt(d.pos != nil), d.sess.openPositions())...)
	} else {
		gates = append(gates, e.risk.CanOpen(now, d.u.Name, strategy.BullPut, boolInt(d.pos != nil), d.sess.openPositions())...)
	}
	rec.Gates = gates
	if f := firstFail(gates); f != "" {
		return rec, "NO_TRADE", f
	}
	if !ok {
		return rec, "NO_TRADE", "regime:none"
	}

	// On a trend day with a fresh breakout, try buying the option first;
	// otherwise (or if the buy can't be done) sell the credit spread.
	plans := []strategy.Setup{setup}
	if long, isTrend := strategy.LongSetupFor(regime); isTrend && d.buy.Enabled {
		rec.Buy = strategy.BuyChecks(snap, der, d.buy, regime == strategy.TrendUp, d.dte)
		rec.Buy = append(rec.Buy, e.risk.CanOpen(now, d.u.Name, long, boolInt(d.pos != nil), d.sess.openPositions())...)
		if strategy.AllPass(rec.Buy) {
			plans = []strategy.Setup{long, setup}
		}
	}
	reason := ""
	for _, plan := range plans {
		pr := e.tryPlan(ctx, d, now, plan, snap, der, gates, regChecks[regime])
		rec.Plans = append(rec.Plans, pr)
		if pr.Result == "SIGNAL" {
			return rec, "SIGNAL", string(plan)
		}
		if reason != "" {
			reason += "; "
		}
		reason += strings.ToLower(string(plan)) + ":" + pr.Result
	}
	return rec, "NO_TRADE", reason
}

// tryPlan selects strikes, sizes, rates confidence, estimates probability
// and paper-fills one setup.
func (e *Engine) tryPlan(ctx context.Context, d *day, now time.Time, setup strategy.Setup, snap strategy.Snapshot,
	der strategy.Derived, gates, regime []strategy.Check) planRecord {
	pr := planRecord{Setup: setup}
	chain, sEff := e.chainWithForward(d, now)
	spot := snap.Spot
	atmIV := strategy.ATMIV(chain, spot)
	if math.IsNaN(atmIV) {
		pr.Result = "atm_iv_unavailable"
		return pr
	}
	minsLeft := e.cfg.Session.Close.On(now).Sub(now).Minutes()
	em := strategy.ExpectedMove(spot, atmIV, minsLeft)
	budget := e.risk.RiskBudget()
	in := strategy.SelectInput{Setup: setup, Chain: chain, Spot: spot, EM: em, ATMIV: atmIV, Now: now,
		Expiry: d.expiry, DTE: d.dte, RiskBudget: budget}

	var cand *strategy.Candidate
	if setup.IsLong() {
		cand, pr.Select = strategy.SelectLong(strategy.LongInput{SelectInput: in, StopPct: e.cfg.Exits.LongStopPct,
			PremiumCap: e.cfg.Capital * d.buy.MaxPremiumPctCapital / 100}, d.buy, d.strikes)
	} else {
		basis := snap.FutLTP - spot
		spotVWAP := snap.FutVWAP - basis
		buf := d.strikes.LevelATRBuffer * der.ATR5
		in.Levels = strategy.Levels{PutMax: math.Inf(-1), CallMin: math.Inf(1)}
		switch setup {
		case strategy.BullPut:
			in.Levels.PutMax = math.Min(spotVWAP-buf, der.DayLow)
		case strategy.BearCall:
			in.Levels.CallMin = math.Max(spotVWAP+buf, der.DayHigh)
		case strategy.IronCondor:
			in.Levels.PutMax = math.Min(der.DayLow, der.ORLow)
			in.Levels.CallMin = math.Max(der.DayHigh, der.ORHigh)
		}
		cand, pr.Select = strategy.Select(in, d.strikes)
	}
	if cand == nil {
		pr.Result = "select:" + firstFail(pr.Select)
		return pr
	}
	if !setup.IsLong() { // a long option's margin is its premium, already capped
		if ml := e.risk.MaxLotsByMargin(cand.MaxLossPerUnit * float64(cand.LotSize)); ml < cand.Lots {
			cand.Lots = ml
			if ml < 1 {
				pr.Result = "risk:margin_cap"
				return pr
			}
		}
	}

	bucket := confidence.Bucket(d.u.Name, string(setup), d.dte, d.vix, now)
	outs, err := e.st.Outcomes(ctx, bucket)
	if err != nil {
		pr.Result = "confidence:db_error"
		return pr
	}
	pnls := make([]float64, len(outs))
	for i, o := range outs {
		pnls[i] = o.NetPnL
	}
	conf := confidence.Evaluate(bucket, pnls, e.cfg.Confidence)
	pr.Conf = &conf
	actionable := conf.Category == confidence.High ||
		(conf.Category == confidence.Unvalidated && e.cfg.Paper.TradeUnvalidated)
	if !actionable {
		pr.Result = "confidence:" + string(conf.Category)
		return pr
	}

	if err := e.openPaper(ctx, d, now, cand, conf, gates, regime, der, budget, spot, sEff, atmIV, &pr); err != nil {
		pr.Result = "fill:" + err.Error()
		return pr
	}
	pr.Result = "SIGNAL"
	return pr
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (e *Engine) openPaper(ctx context.Context, d *day, now time.Time, c *strategy.Candidate, conf confidence.Result,
	gates, regime []strategy.Check, der strategy.Derived, budget, spot, sEff, atmIV float64, pr *planRecord) error {
	qty := c.Qty()
	res, err := paper.Open(c.Legs, d.quotes, qty, e.cfg.Paper.SlippageTicks, e.costFn)
	if err != nil {
		return err
	}
	// Slippage vs top of book, as a share of the premium (credit or debit).
	slipPct := (c.Credit - res.Credit) / math.Abs(c.Credit) * 100
	if slipPct > e.cfg.Risk.MaxSlippagePctCredit {
		return fmt.Errorf("simulated slippage %.1f%% of premium > %.1f%%", slipPct, e.cfg.Risk.MaxSlippagePctCredit)
	}
	var maxLoss float64
	if c.Setup.IsLong() {
		premium := -res.Credit
		maxLoss = premium * float64(qty) // structural: the whole premium
		atStop := premium * e.cfg.Exits.LongStopPct * float64(qty)
		cap := e.cfg.Capital * d.buy.MaxPremiumPctCapital / 100
		if premium <= 0 || atStop > budget*1.02 || maxLoss > cap*1.02 {
			return fmt.Errorf("post-fill loss at stop ₹%.0f (budget ₹%.0f) or premium ₹%.0f (cap ₹%.0f) too large", atStop, budget, maxLoss, cap)
		}
	} else {
		maxLoss = (c.Width - res.Credit) * float64(qty)
		if res.Credit <= 0 || maxLoss > budget*1.02 {
			return fmt.Errorf("post-fill max loss ₹%.0f exceeds budget ₹%.0f", maxLoss, budget)
		}
	}

	pos := strategy.OpenPosition{
		Setup: c.Setup, Legs: res.Legs, EntryCredit: res.Credit, ShortPut: c.ShortPut, ShortCall: c.ShortCall,
		EM: c.EM, OpenedAt: now, ORHigh: der.ORHigh, ORLow: der.ORLow,
	}
	lp := &livePos{Pos: pos, Lots: c.Lots, LotSize: c.LotSize, EntryCosts: res.Costs.Total, MaxLoss: maxLoss,
		MidCredit: res.Mid, Bucket: conf.Bucket, Expiry: c.Expiry, Width: c.Width}

	var exitCosts costs.Breakdown
	if c.Setup.IsLong() {
		exitCosts = costs.Orders(e.cfg.Costs, []costs.Fill{{Side: costs.Sell, Price: pos.LongTargetValue(e.cfg.Exits), Qty: qty}})
	} else {
		exitCosts = costs.Orders(e.cfg.Costs, exitFills(res.Legs, qty, pos.TargetCost(e.cfg.Exits)))
	}
	pb := e.probability(d, now, pos, spot, sEff, atmIV, (res.Costs.Total+exitCosts.Total)/float64(qty))
	pr.Prob = &pb
	sig := e.signalView(d, now, c, lp, conf, gates, regime, exitCosts.Total)
	sig.Prob = pb

	sigID, err := e.st.InsertSignal(ctx, store.SignalRow{
		Underlying: d.u.Name, TS: now, Setup: string(c.Setup), Bucket: conf.Bucket, Expiry: calendar.Midnight(c.Expiry),
		Candidate: c, Confidence: conf, Conditions: map[string]any{"gates": gates, "regime": regime, "probability": pb},
		ValidUntil: sig.ValidUntil, Status: "PAPER_OPENED",
	})
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	lp.SignalID = sigID
	state, _ := json.Marshal(lp)
	legs, _ := json.Marshal(res.Legs)
	id, err := e.st.InsertTrade(ctx, store.Trade{
		Underlying: d.u.Name, SignalID: sigID, Setup: string(c.Setup), Bucket: conf.Bucket, Expiry: calendar.Midnight(c.Expiry),
		Lots: c.Lots, LotSize: c.LotSize, Legs: legs, OpenedAt: now, EntryCredit: res.Credit, MidCredit: res.Mid,
		MaxLoss: maxLoss, State: state,
	})
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	lp.TradeID = id
	d.pos = lp
	e.risk.OnOpened(d.u.Name)
	e.resubscribe(d, d.center) // keep legs subscribed even if chain recenters
	sig.TradeID = id
	e.tg.Channel(ctx, formatSignal(sig))
	e.log.Info("paper position opened", "u", d.u.Name, "trade", id, "setup", c.Setup, "credit", res.Credit, "lots", c.Lots)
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
	Prob        prob.Result

	// Long options (bid thresholds per unit).
	StopValue, TargetValue, TimeStopValue float64
	TimeStopMin                           int
	EntryMax                              float64 // worst acceptable premium
}

func (e *Engine) signalView(d *day, now time.Time, c *strategy.Candidate, lp *livePos, conf confidence.Result, gates, regime []strategy.Check, exitCosts float64) signalView {
	ex := e.cfg.Exits
	qty := float64(lp.Qty())
	ps, cs := lp.Pos.SpotStops(ex)
	v := signalView{
		Now: now, ValidUntil: now.Add(5 * time.Minute), Underlying: d.u.Name, C: c, P: lp, Conf: conf,
		StopCost: lp.Pos.StopCost(ex), TargetCost: lp.Pos.TargetCost(ex), PutStop: ps, CallStop: cs,
		Gates: gates, Regime: regime, Spot: e.spot(d), VIX: d.vix,
		EntryMin:  c.Credit * (1 - e.cfg.Risk.MaxSlippagePctCredit/100),
		SquareOff: e.cfg.Session.SquareOff.String(),
	}
	v.StopLoss = (v.StopCost - lp.Pos.EntryCredit) * qty
	v.TargetGross = (lp.Pos.EntryCredit - v.TargetCost) * qty
	if c.Setup.IsLong() {
		prem := lp.Pos.Premium()
		v.StopValue, v.TargetValue = lp.Pos.LongStopValue(ex), lp.Pos.LongTargetValue(ex)
		v.TimeStopValue, v.TimeStopMin = lp.Pos.LongTimeStopValue(ex), ex.LongTimeStopMin
		v.EntryMax = -c.Credit * (1 + e.cfg.Risk.MaxSlippagePctCredit/100)
		v.StopLoss = (prem - v.StopValue) * qty
		v.TargetGross = (v.TargetValue - prem) * qty
	}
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
