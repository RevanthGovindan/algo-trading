// Package instruments resolves index, VIX, futures and option contracts from
// Kite's daily instrument dump.
package instruments

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	kiteconnect "github.com/zerodha/gokiteconnect/v4"

	"github.com/revanthg/algo-options/internal/calendar"
)

type OptType string

const (
	CE OptType = "CE"
	PE OptType = "PE"
)

type Option struct {
	Token    uint32
	Symbol   string
	Strike   float64
	Type     OptType
	Expiry   time.Time // 15:30 IST on expiry day
	LotSize  int
	TickSize float64
}

type Future struct {
	Token   uint32
	Symbol  string
	Expiry  time.Time
	LotSize int
}

type Universe struct {
	IndexToken uint32
	VIXToken   uint32
	Future     Future
	Expiries   []time.Time         // ascending, 15:30 IST
	Chains     map[string][]Option // key: expiry date; sorted by strike, CE+PE
	ByToken    map[uint32]Option
	StrikeStep float64
}

type Source interface {
	Instruments(ctx context.Context, exchange string) (kiteconnect.Instruments, error)
}

func expiryClose(t time.Time) time.Time {
	d := t.In(calendar.IST)
	return time.Date(d.Year(), d.Month(), d.Day(), 15, 30, 0, 0, calendar.IST)
}

func Load(ctx context.Context, src Source, underlying, indexSymbol, vixSymbol string, now time.Time) (*Universe, error) {
	nse, err := src.Instruments(ctx, "NSE")
	if err != nil {
		return nil, fmt.Errorf("NSE instruments: %w", err)
	}
	nfo, err := src.Instruments(ctx, "NFO")
	if err != nil {
		return nil, fmt.Errorf("NFO instruments: %w", err)
	}
	return Build(nse, nfo, underlying, indexSymbol, vixSymbol, now)
}

func Build(nse, nfo kiteconnect.Instruments, underlying, indexSymbol, vixSymbol string, now time.Time) (*Universe, error) {
	u := &Universe{Chains: map[string][]Option{}, ByToken: map[uint32]Option{}}
	for _, in := range nse {
		if in.Segment != "INDICES" {
			continue
		}
		switch in.Tradingsymbol {
		case indexSymbol:
			u.IndexToken = uint32(in.InstrumentToken)
		case vixSymbol:
			u.VIXToken = uint32(in.InstrumentToken)
		}
	}
	if u.IndexToken == 0 || u.VIXToken == 0 {
		return nil, fmt.Errorf("could not find %q / %q in NSE INDICES", indexSymbol, vixSymbol)
	}
	today := calendar.Midnight(now)
	expSet := map[string]time.Time{}
	for _, in := range nfo {
		if in.Name != underlying {
			continue
		}
		exp := expiryClose(in.Expiry.Time)
		if exp.Before(today) {
			continue
		}
		switch in.Segment {
		case "NFO-FUT":
			if u.Future.Token == 0 || exp.Before(u.Future.Expiry) {
				u.Future = Future{Token: uint32(in.InstrumentToken), Symbol: in.Tradingsymbol, Expiry: exp, LotSize: int(in.LotSize)}
			}
		case "NFO-OPT":
			o := Option{
				Token: uint32(in.InstrumentToken), Symbol: in.Tradingsymbol, Strike: in.StrikePrice,
				Type: OptType(in.InstrumentType), Expiry: exp, LotSize: int(in.LotSize), TickSize: in.TickSize,
			}
			k := calendar.Day(exp)
			u.Chains[k] = append(u.Chains[k], o)
			u.ByToken[o.Token] = o
			expSet[k] = exp
		}
	}
	if u.Future.Token == 0 || len(u.Chains) == 0 {
		return nil, fmt.Errorf("no %s futures/options found in NFO", underlying)
	}
	for _, e := range expSet {
		u.Expiries = append(u.Expiries, e)
	}
	sort.Slice(u.Expiries, func(i, j int) bool { return u.Expiries[i].Before(u.Expiries[j]) })
	for k := range u.Chains {
		c := u.Chains[k]
		sort.Slice(c, func(i, j int) bool {
			if c[i].Strike != c[j].Strike {
				return c[i].Strike < c[j].Strike
			}
			return c[i].Type < c[j].Type
		})
	}
	u.StrikeStep = strikeStep(u.Chains[calendar.Day(u.Expiries[0])])
	return u, nil
}

// strikeStep is the most common gap between consecutive strikes.
func strikeStep(chain []Option) float64 {
	counts := map[float64]int{}
	prev := math.NaN()
	for _, o := range chain {
		if o.Type != CE {
			continue
		}
		if !math.IsNaN(prev) {
			counts[o.Strike-prev]++
		}
		prev = o.Strike
	}
	best, n := 50.0, 0
	for g, c := range counts {
		if c > n && g > 0 {
			best, n = g, c
		}
	}
	return best
}

func (u *Universe) Chain(expiry time.Time) []Option { return u.Chains[calendar.Day(expiry)] }

// Near returns options of one expiry within +/- n strikes of spot.
func (u *Universe) Near(expiry time.Time, spot float64, n int) []Option {
	atm := math.Round(spot/u.StrikeStep) * u.StrikeStep
	lo, hi := atm-float64(n)*u.StrikeStep, atm+float64(n)*u.StrikeStep
	var out []Option
	for _, o := range u.Chain(expiry) {
		if o.Strike >= lo && o.Strike <= hi {
			out = append(out, o)
		}
	}
	return out
}

func (u *Universe) Find(expiry time.Time, strike float64, t OptType) (Option, bool) {
	for _, o := range u.Chain(expiry) {
		if o.Strike == strike && o.Type == t {
			return o, true
		}
	}
	return Option{}, false
}
