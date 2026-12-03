package kite

import (
	"encoding/base32"
	"testing"
	"time"
)

// RFC 6238 Appendix B, SHA1 vectors (8 digits).
func TestTOTPRFCVectors(t *testing.T) {
	secret := base32.StdEncoding.EncodeToString([]byte("12345678901234567890"))
	cases := map[int64]string{
		59:          "94287082",
		1111111109:  "07081804",
		1111111111:  "14050471",
		1234567890:  "89005924",
		2000000000:  "69279037",
		20000000000: "65353130",
	}
	for ts, want := range cases {
		got, err := TOTP(secret, time.Unix(ts, 0), 8)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("t=%d got %s want %s", ts, got, want)
		}
	}
}

func TestTOTPBadSecret(t *testing.T) {
	if _, err := TOTP("not base32 !!", time.Now(), 6); err == nil {
		t.Fatal("expected error")
	}
}
