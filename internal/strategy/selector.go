package strategy

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/revanthg/algo-options/internal/config"
	"github.com/revanthg/algo-options/internal/costs"
	"github.com/revanthg/algo-options/internal/instruments"
	"github.com/revanthg/algo-options/internal/marketdata"
	"github.com/revanthg/algo-options/internal/options"
)

// ChainQuote is one option with its live quote and Greeks (from mid price).
type ChainQuote struct {
	Opt    instruments.Option
	Q      marketdata.Quote
	Greeks options.Greeks
}

type Leg struct {
	Opt   instruments.Option `json:"opt"`
	Side  costs.Side         `json:"side"`
	Bid   float64            `json:"bid"`
	Ask   float64            `json:"ask"`
	Mid   float64            `json:"mid"`
	Delta float64            `json:"delta"`
	IV    float64            `json:"iv"`
	Theta float64            `json:"theta"`
	Gamma float64            `json:"gamma"`
	Vega  float64            `json:"vega"`
	Fill  float64            `json:"fill,omitempty"`      // paper entry fill
	Exit  float64            `json:"exit_fill,omitempty"` // paper exit fill
}

// Executable is the price we'd get at top of book: sell at bid, buy at ask.
func (l Leg) Executable() float64 {
	if l.Side == costs.Sell {
		return l.Bid
	}
	return l.Ask
}

type Levels struct {
	PutMax  float64 // short put strike must be <= this
	CallMin float64 // short call strike must be >= this
}

type Candidate struct {
	Setup          Setup     `json:"setup"`
	Expiry         time.Time `json:"expiry"`
	DTE            int       `json:"dte"`
	Legs           []Leg     `json:"legs"`
	Width          float64   `json:"width"`
	Credit         float64   `json:"credit"`     // executable, per unit
	MidCredit      float64   `json:"mid_credit"` // theoretical, per unit
	MaxLossPerUnit float64   `json:"max_loss_per_unit"`
	LotSize        int       `json:"lot_size"`
	Lots           int       `json:"lots"`
	EM             float64   `json:"em"`
	ATMIV          float64   `json:"atm_iv"`
	ShortPut       float64   `json:"short_put,omitempty"`
	ShortCall      float64   `json:"short_call,omitempty"`
	NetDelta       float64   `json:"net_delta"`
	NetTheta       float64   `json:"net_theta"`
	NetGamma       float64   `json:"net_gamma"`
	NetVega        float64   `json:"net_vega"`
}

func (c Candidate) Qty() int { return c.Lots * c.LotSize }

// ExpectedMove is spot x IV x sqrt(remaining trading minutes / minutes per year).
func ExpectedMove(spot, iv float64, minutesLeft float64) float64 {
	if minutesLeft <= 0 || iv <= 0 {
		return 0
	}
	return spot * iv * math.Sqrt(minutesLeft/(252*375))
}

// ATMIV averages the IV of the ATM call and put.
func ATMIV(chain []ChainQuote, spot float64) float64 {
	best := math.Inf(1)
	var strike float64
	for _, c := range chain {
		if d := math.Abs(c.Opt.Strike - spot); d < best {
			best, strike = d, c.Opt.Strike
		}
	}
	var sum float64
	n := 0
	for _, c := range chain {
		if c.Opt.Strike == strike && !math.IsNaN(c.Greeks.IV) && c.Greeks.IV > 0 {
			sum += c.Greeks.IV
			n++
		}
	}
	if n == 0 {
		return math.NaN()
	}
	return sum / float64(n)
}

type SelectInput struct {
	Setup      Setup
	Chain      []ChainQuote
	Spot       float64
	EM         float64
	ATMIV      float64
	Levels     Levels
	Now        time.Time
	Expiry     time.Time
	DTE        int
	RiskBudget float64 // rupees: max structural loss allowed for this trade
	MaxLots    int     // from margin cap; 0 = no cap
}

type sideCand struct {
	short, long ChainQuote
	credit      float64
	midCredit   float64
	spreadSum   float64
}

// Select picks strikes and size. Returns nil with the failing checks if no
// structure satisfies every rule.
func Select(in SelectInput, p config.Strikes) (*Candidate, []Check) {
	var checks []Check
	byKey := map[string]ChainQuote{}
	for _, c := range in.Chain {
		byKey[key(c.Opt.Type, c.Opt.Strike)] = c
	}
	needPut := in.Setup == BullPut || in.Setup == IronCondor
	needCall := in.Setup == BearCall || in.Setup == IronCondor

	type widthResult struct {
		width     float64
		put, call *sideCand
		credit    float64
		ratio     float64
	}
	var best *widthResult
	var lastFail []Check

	for _, w := range p.Widths {
		var put, call *sideCand
		var fails []Check
		if needPut {
			put, fails = pickSide(in, p, byKey, instruments.PE, w)
			if put == nil {
				lastFail = fails
				continue
			}
		}
		if needCall {
			call, fails = pickSide(in, p, byKey, instruments.CE, w)
			if call == nil {
				lastFail = fails
				continue
			}
		}
		credit, mid, spreadSum := 0.0, 0.0, 0.0
		for _, s := range []*sideCand{put, call} {
			if s != nil {
				credit += s.credit
				mid += s.midCredit
				spreadSum += s.spreadSum
			}
		}
		if credit < p.MinCreditPctWidth*w {
			lastFail = []Check{{"min_credit", false, fmt.Sprintf("width %.0f: credit %.2f < %.0f%% of width", w, credit, p.MinCreditPctWidth*100)}}
			continue
		}
		if spreadSum > p.MaxCombinedSpreadPctCredit*credit {
			lastFail = []Check{{"combined_spread", false, fmt.Sprintf("width %.0f: sum of leg spreads %.2f > %.0f%% of credit %.2f", w, spreadSum, p.MaxCombinedSpreadPctCredit*100, credit)}}
			continue
		}
		ratio := credit / (w - credit)
		if best == nil || ratio > best.ratio {
			best = &widthResult{w, put, call, credit, ratio}
		}
	}
	if best == nil {
		if lastFail == nil {
			lastFail = []Check{{"strike_selection", false, "no width produced a valid structure"}}
		}
		return nil, lastFail
	}

	lot := 0
	var legs []Leg
	c := &Candidate{Setup: in.Setup, Expiry: in.Expiry, DTE: in.DTE, Width: best.width, EM: in.EM, ATMIV: in.ATMIV}
	for _, s := range []*sideCand{best.put, best.call} {
		if s == nil {
			continue
		}
		legs = append(legs, mkLeg(s.long, costs.Buy), mkLeg(s.short, costs.Sell))
		c.MidCredit += s.midCredit
		lot = s.short.Opt.LotSize
		if s.short.Opt.Type == instruments.PE {
			c.ShortPut = s.short.Opt.Strike
		} else {
			c.ShortCall = s.short.Opt.Strike
		}
	}
	c.Legs, c.Credit, c.LotSize = legs, best.credit, lot
	c.MaxLossPerUnit = best.width - best.credit
	for _, l := range legs {
		sign := 1.0
		if l.Side == costs.Sell {
			sign = -1
		}
		c.NetDelta += sign * l.Delta
		c.NetTheta += sign * l.Theta
		c.NetGamma += sign * l.Gamma
		c.NetVega += sign * l.Vega
	}

	// Size: structural max loss within budget, and enough depth.
	lots := int(math.Floor(in.RiskBudget / (c.MaxLossPerUnit * float64(lot))))
	if in.MaxLots > 0 && lots > in.MaxLots {
		lots = in.MaxLots
	}
	for _, l := range legs {
		q := byKey[key(l.Opt.Type, l.Opt.Strike)].Q
		depth := q.DepthQty(l.Side == costs.Sell) // sells hit bids
		maxByDepth := int(math.Floor(depth / (p.MinDepthMultiple * float64(lot))))
		if maxByDepth < lots {
			lots = maxByDepth
		}
	}
	checks = append(checks, Check{"position_size", lots >= 1,
		fmt.Sprintf("max loss/lot ₹%.0f, budget ₹%.0f, lots %d", c.MaxLossPerUnit*float64(lot), in.RiskBudget, lots)})
	if lots < 1 {
		return nil, checks
	}
	c.Lots = lots
	return c, checks
}

func key(t instruments.OptType, k float64) string { return fmt.Sprintf("%s%.2f", t, k) }

func mkLeg(c ChainQuote, side costs.Side) Leg {
	return Leg{Opt: c.Opt, Side: side, Bid: c.Q.Bid(), Ask: c.Q.Ask(), Mid: c.Q.Mid(),
		Delta: c.Greeks.Delta, IV: c.Greeks.IV, Theta: c.Greeks.Theta, Gamma: c.Greeks.Gamma, Vega: c.Greeks.Vega}
}

// LiquidityChecks for one leg.
func LiquidityChecks(c ChainQuote, p config.Strikes, now time.Time) []Check {
	q := c.Q
	lot := float64(c.Opt.LotSize)
	name := c.Opt.Symbol
	var cs []Check
	cs = append(cs, Check{name + ":book", q.HasBook(), fmt.Sprintf("bid %.2f ask %.2f", q.Bid(), q.Ask())})
	if !q.HasBook() {
		return cs
	}
	maxSpread := math.Max(p.MaxLegSpreadAbs, p.MaxLegSpreadPct*q.Mid())
	cs = append(cs,
		Check{name + ":spread", q.Spread() <= maxSpread+1e-9, fmt.Sprintf("spread %.2f <= %.2f", q.Spread(), maxSpread)},
		Check{name + ":volume", q.Volume >= p.MinVolumeLots*lot, fmt.Sprintf("volume %.0f lots", q.Volume/lot)},
		Check{name + ":oi", q.OI >= p.MinOILots*lot, fmt.Sprintf("OI %.0f lots", q.OI/lot)},
		Check{name + ":fresh", now.Sub(q.RecvTime).Seconds() <= p.MaxQuoteAgeSec, fmt.Sprintf("quote age %.0fs", now.Sub(q.RecvTime).Seconds())},
	)
	return cs
}

// pickSide chooses the short strike closest to the money that satisfies the
// delta, expected-move and price-level rules, plus a long strike `w` further out.
func pickSide(in SelectInput, p config.Strikes, byKey map[string]ChainQuote, t instruments.OptType, w float64) (*sideCand, []Check) {
	var shorts []ChainQuote
	for _, c := range in.Chain {
		if c.Opt.Type != t || math.IsNaN(c.Greeks.Delta) {
			continue
		}
		ad := math.Abs(c.Greeks.Delta)
		if ad < p.ShortDeltaMin || ad > p.ShortDeltaMax {
			continue
		}
		dist := math.Abs(in.Spot - c.Opt.Strike)
		if dist < p.EMMultiple*in.EM {
			continue
		}
		if t == instruments.PE && (c.Opt.Strike >= in.Spot || c.Opt.Strike > in.Levels.PutMax) {
			continue
		}
		if t == instruments.CE && (c.Opt.Strike <= in.Spot || c.Opt.Strike < in.Levels.CallMin) {
			continue
		}
		shorts = append(shorts, c)
	}
	if len(shorts) == 0 {
		return nil, []Check{{string(t) + ":short_strike", false, fmt.Sprintf(
			"no %s with |delta| %.2f-%.2f, >= %.2f x EM (%.0f pts) from spot, beyond level (put<=%.0f, call>=%.0f)",
			t, p.ShortDeltaMin, p.ShortDeltaMax, p.EMMultiple, in.EM, in.Levels.PutMax, in.Levels.CallMin)}}
	}
	// closest to the money first (largest |delta|)
	sort.Slice(shorts, func(i, j int) bool { return math.Abs(shorts[i].Greeks.Delta) > math.Abs(shorts[j].Greeks.Delta) })

	var lastFail []Check
	for _, s := range shorts {
		longK := s.Opt.Strike - w
		if t == instruments.CE {
			longK = s.Opt.Strike + w
		}
		l, ok := byKey[key(t, longK)]
		if !ok {
			lastFail = []Check{{string(t) + ":long_strike", false, fmt.Sprintf("no %s %.0f in subscribed chain", t, longK)}}
			continue
		}
		liq := append(LiquidityChecks(s, p, in.Now), LiquidityChecks(l, p, in.Now)...)
		if !AllPass(liq) {
			lastFail = Failed(liq)
			continue
		}
		return &sideCand{
			short: s, long: l,
			credit:    s.Q.Bid() - l.Q.Ask(),
			midCredit: s.Q.Mid() - l.Q.Mid(),
			spreadSum: s.Q.Spread() + l.Q.Spread(),
		}, nil
	}
	return nil, lastFail
}
