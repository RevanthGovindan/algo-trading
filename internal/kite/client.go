package kite

import (
	"context"
	"time"

	kiteconnect "github.com/zerodha/gokiteconnect/v4"
	"golang.org/x/time/rate"
)

// Client is a READ-ONLY, rate-limited view of Kite Connect. It deliberately
// exposes no order, GTT or modification methods: this build cannot trade.
type Client struct {
	kc   *kiteconnect.Client
	hist *rate.Limiter // historical: 3 req/s
	gen  *rate.Limiter // other endpoints: stay well under 10 req/s
	key  string
	tok  string
}

func NewClient(apiKey, accessToken string) *Client {
	kc := kiteconnect.New(apiKey)
	kc.SetAccessToken(accessToken)
	return &Client{
		kc:   kc,
		hist: rate.NewLimiter(rate.Limit(2.5), 1),
		gen:  rate.NewLimiter(rate.Limit(1), 1),
		key:  apiKey,
		tok:  accessToken,
	}
}

func (c *Client) APIKey() string      { return c.key }
func (c *Client) AccessToken() string { return c.tok }

func (c *Client) Profile(ctx context.Context) (kiteconnect.UserProfile, error) {
	if err := c.gen.Wait(ctx); err != nil {
		return kiteconnect.UserProfile{}, err
	}
	return c.kc.GetUserProfile()
}

func (c *Client) Instruments(ctx context.Context, exchange string) (kiteconnect.Instruments, error) {
	if err := c.gen.Wait(ctx); err != nil {
		return nil, err
	}
	return c.kc.GetInstrumentsByExchange(exchange)
}

// Historical fetches candles, splitting the range to respect Kite's per-request
// day limits for intraday intervals.
func (c *Client) Historical(ctx context.Context, token int, interval string, from, to time.Time, continuous bool) ([]kiteconnect.HistoricalData, error) {
	return c.historical(ctx, token, interval, from, to, continuous, false)
}

// HistoricalOI is Historical with open interest (futures and options).
func (c *Client) HistoricalOI(ctx context.Context, token int, interval string, from, to time.Time) ([]kiteconnect.HistoricalData, error) {
	return c.historical(ctx, token, interval, from, to, false, true)
}

func (c *Client) historical(ctx context.Context, token int, interval string, from, to time.Time, continuous, oi bool) ([]kiteconnect.HistoricalData, error) {
	maxSpan := map[string]time.Duration{
		"minute": 60 * 24 * time.Hour, "3minute": 100 * 24 * time.Hour, "5minute": 100 * 24 * time.Hour,
		"15minute": 200 * 24 * time.Hour, "day": 2000 * 24 * time.Hour,
	}[interval]
	if maxSpan == 0 {
		maxSpan = 60 * 24 * time.Hour
	}
	var out []kiteconnect.HistoricalData
	for start := from; start.Before(to); start = start.Add(maxSpan) {
		end := start.Add(maxSpan)
		if end.After(to) {
			end = to
		}
		if err := c.hist.Wait(ctx); err != nil {
			return nil, err
		}
		chunk, err := c.kc.GetHistoricalData(token, interval, start, end, continuous, oi)
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
	}
	return out, nil
}

// OHLC returns today's OHLC (close = previous session close) for e.g. "NSE:NIFTY 50".
func (c *Client) OHLC(ctx context.Context, instruments ...string) (kiteconnect.QuoteOHLC, error) {
	if err := c.gen.Wait(ctx); err != nil {
		return nil, err
	}
	return c.kc.GetOHLC(instruments...)
}
