// Package calendar knows IST, NSE trading days and high-impact event days.
package calendar

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	_ "time/tzdata" // IST available even without system zoneinfo

	"gopkg.in/yaml.v3"
)

var IST = mustLoad("Asia/Kolkata")

func mustLoad(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

type Calendar struct {
	holidays map[string]bool
	events   map[string]string
}

func Load(holidaysFile, eventsFile string) (*Calendar, error) {
	c := &Calendar{holidays: map[string]bool{}, events: map[string]string{}}
	raw, err := os.ReadFile(holidaysFile)
	if err != nil {
		return nil, fmt.Errorf("holidays: %w", err)
	}
	var h struct {
		Holidays []string `json:"holidays"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("holidays: %w", err)
	}
	for _, d := range h.Holidays {
		if _, err := time.Parse("2006-01-02", d); err != nil {
			return nil, fmt.Errorf("holiday %q: %w", d, err)
		}
		c.holidays[d] = true
	}
	raw, err = os.ReadFile(eventsFile)
	if err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	var e struct {
		Events []struct {
			Date string `yaml:"date"`
			Name string `yaml:"name"`
		} `yaml:"events"`
	}
	if err := yaml.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	for _, ev := range e.Events {
		if _, err := time.Parse("2006-01-02", ev.Date); err != nil {
			return nil, fmt.Errorf("event %q: %w", ev.Date, err)
		}
		c.events[ev.Date] = ev.Name
	}
	return c, nil
}

// New builds a calendar directly (tests).
func New(holidays []string, events map[string]string) *Calendar {
	c := &Calendar{holidays: map[string]bool{}, events: map[string]string{}}
	for _, d := range holidays {
		c.holidays[d] = true
	}
	for k, v := range events {
		c.events[k] = v
	}
	return c
}

func Day(t time.Time) string { return t.In(IST).Format("2006-01-02") }

func (c *Calendar) IsTradingDay(t time.Time) bool {
	t = t.In(IST)
	if t.Weekday() == time.Saturday || t.Weekday() == time.Sunday {
		return false
	}
	return !c.holidays[Day(t)]
}

// Event returns the event name if the given day is a configured event day.
func (c *Calendar) Event(t time.Time) (string, bool) {
	n, ok := c.events[Day(t)]
	return n, ok
}

// NextTradingDay returns midnight IST of the first trading day strictly after t.
func (c *Calendar) NextTradingDay(t time.Time) time.Time {
	d := Midnight(t).AddDate(0, 0, 1)
	for !c.IsTradingDay(d) {
		d = d.AddDate(0, 0, 1)
	}
	return d
}

// PrevTradingDay returns midnight IST of the last trading day strictly before t.
func (c *Calendar) PrevTradingDay(t time.Time) time.Time {
	d := Midnight(t).AddDate(0, 0, -1)
	for !c.IsTradingDay(d) {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// TradingSessionsUntil counts trading sessions after `from`'s day up to and
// including `expiry`'s day. On expiry day it returns 0.
func (c *Calendar) TradingSessionsUntil(from, expiry time.Time) int {
	start, end := Midnight(from), Midnight(expiry)
	if !end.After(start) {
		return 0
	}
	n := 0
	for d := start.AddDate(0, 0, 1); !d.After(end); d = d.AddDate(0, 0, 1) {
		if c.IsTradingDay(d) {
			n++
		}
	}
	return n
}

func Midnight(t time.Time) time.Time {
	t = t.In(IST)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, IST)
}

// WeekStart is Monday 00:00 IST of t's week.
func WeekStart(t time.Time) time.Time {
	m := Midnight(t)
	off := (int(m.Weekday()) + 6) % 7
	return m.AddDate(0, 0, -off)
}

func MonthStart(t time.Time) time.Time {
	t = t.In(IST)
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, IST)
}
