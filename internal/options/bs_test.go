package options

import (
	"math"
	"testing"
)

func TestPutCallParity(t *testing.T) {
	s, k, tt, r, v := 26000.0, 25800.0, 3.0/365, 0.065, 0.13
	c := Price(true, s, k, tt, r, v)
	p := Price(false, s, k, tt, r, v)
	if d := c - p - (s - k*math.Exp(-r*tt)); math.Abs(d) > 1e-6 {
		t.Fatalf("parity off by %v", d)
	}
}

func TestIVRoundTrip(t *testing.T) {
	for _, call := range []bool{true, false} {
		for _, k := range []float64{25500, 26000, 26400} {
			p := Price(call, 26000, k, 2.0/365, 0.065, 0.14)
			iv := ImpliedVol(call, p, 26000, k, 2.0/365, 0.065)
			if math.Abs(iv-0.14) > 1e-4 {
				t.Fatalf("call=%v k=%v iv=%v", call, k, iv)
			}
		}
	}
}

func TestGreeksSigns(t *testing.T) {
	c := Compute(true, 26000, 26200, 2.0/365, 0.065, 0.13)
	p := Compute(false, 26000, 25800, 2.0/365, 0.065, 0.13)
	if !(c.Delta > 0 && c.Delta < 0.5 && p.Delta < 0 && p.Delta > -0.5) {
		t.Fatalf("deltas %v %v", c.Delta, p.Delta)
	}
	if c.Theta >= 0 || p.Theta >= 0 || c.Gamma <= 0 || c.Vega <= 0 {
		t.Fatal("bad greek signs")
	}
}

func TestImpliedForwardMakesPutCallIVsAgree(t *testing.T) {
	// Market built off a forward 70 pts above spot (basis beyond r).
	spot, tt, r, v := 25499.0, 5.0/365, 0.065, 0.15
	fwd := 25569.0
	sEff := fwd * math.Exp(-r*tt)
	var pairs []ParityPair
	for _, k := range []float64{25400, 25450, 25500, 25550, 25600} {
		pairs = append(pairs, ParityPair{k, Price(true, sEff, k, tt, r, v), Price(false, sEff, k, tt, r, v)})
	}
	f, ok := ImpliedForward(pairs, spot, tt, r)
	if !ok || math.Abs(f-fwd) > 0.01 {
		t.Fatalf("forward %v", f)
	}
	s := f * math.Exp(-r*tt)
	c := ImpliedVol(true, pairs[2].Call, s, 25500, tt, r)
	p := ImpliedVol(false, pairs[2].Put, s, 25500, tt, r)
	if math.Abs(c-p) > 1e-4 || math.Abs(c-v) > 1e-4 {
		t.Fatalf("call iv %v put iv %v", c, p)
	}
	// Using raw spot reproduces the bug: IVs diverge.
	if math.Abs(ImpliedVol(true, pairs[2].Call, spot, 25500, tt, r)-ImpliedVol(false, pairs[2].Put, spot, 25500, tt, r)) < 0.01 {
		t.Fatal("expected divergence with raw spot")
	}
}
