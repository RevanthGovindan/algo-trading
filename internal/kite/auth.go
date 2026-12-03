package kite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	kiteconnect "github.com/zerodha/gokiteconnect/v4"

	"github.com/revanthg/algo-options/internal/calendar"
)

const kiteWeb = "https://kite.zerodha.com"

type Credentials struct {
	APIKey, APISecret, UserID, Password, TOTPSecret string
}

// Session is the persisted Kite Connect access token.
type Session struct {
	AccessToken string    `json:"access_token"`
	UserID      string    `json:"user_id"`
	SavedAt     time.Time `json:"saved_at"`
}

// Expired reports whether the token predates the most recent 06:00 IST
// (Kite access tokens are invalidated daily around then).
func (s Session) Expired(now time.Time) bool {
	if s.AccessToken == "" {
		return true
	}
	n := now.In(calendar.IST)
	cutoff := time.Date(n.Year(), n.Month(), n.Day(), 6, 0, 0, 0, calendar.IST)
	if n.Before(cutoff) {
		cutoff = cutoff.AddDate(0, 0, -1)
	}
	return s.SavedAt.Before(cutoff)
}

func LoadSession(path string) (Session, error) {
	var s Session
	raw, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(raw, &s)
}

func SaveSession(path string, s Session) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, _ := json.Marshal(s)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Login performs Zerodha's web login (user id + password + TOTP), follows the
// Kite Connect redirect to capture request_token, and exchanges it for an
// access token. The app must already have been authorised once (the consent
// screen is not automated).
func Login(ctx context.Context, c Credentials) (Session, error) {
	if c.UserID == "" || c.Password == "" || c.TOTPSecret == "" {
		return Session{}, errors.New("KITE_USER_ID, KITE_PASSWORD and KITE_TOTP_SECRET are required for automated login")
	}
	jar, _ := cookiejar.New(nil)
	var requestToken string
	hc := &http.Client{
		Jar:     jar,
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if rt := req.URL.Query().Get("request_token"); rt != "" {
				requestToken = rt
				return http.ErrUseLastResponse // don't hit the redirect URL itself
			}
			if len(via) > 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}

	var login struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Data    struct {
			RequestID string `json:"request_id"`
			TwofaType string `json:"twofa_type"`
		} `json:"data"`
	}
	if err := postForm(ctx, hc, kiteWeb+"/api/login", url.Values{
		"user_id": {c.UserID}, "password": {c.Password},
	}, &login); err != nil {
		return Session{}, fmt.Errorf("kite login: %w", err)
	}
	if login.Status != "success" || login.Data.RequestID == "" {
		return Session{}, fmt.Errorf("kite login rejected: %s", login.Message)
	}

	code, err := TOTP(c.TOTPSecret, time.Now(), 6)
	if err != nil {
		return Session{}, err
	}
	var twofa struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := postForm(ctx, hc, kiteWeb+"/api/twofa", url.Values{
		"user_id": {c.UserID}, "request_id": {login.Data.RequestID},
		"twofa_value": {code}, "twofa_type": {"totp"},
	}, &twofa); err != nil {
		return Session{}, fmt.Errorf("kite 2fa: %w", err)
	}
	if twofa.Status != "success" {
		return Session{}, fmt.Errorf("kite 2fa rejected: %s", twofa.Message)
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		kiteWeb+"/connect/login?v=3&api_key="+url.QueryEscape(c.APIKey), nil)
	setHeaders(req)
	resp, err := hc.Do(req)
	if err != nil && requestToken == "" {
		return Session{}, fmt.Errorf("kite connect redirect: %w", err)
	}
	if resp != nil {
		resp.Body.Close()
	}
	if requestToken == "" {
		return Session{}, errors.New("no request_token in Kite redirect: authorise the app once by logging in through the Kite Connect login URL in a browser, then retry")
	}

	kc := kiteconnect.New(c.APIKey)
	us, err := kc.GenerateSession(requestToken, c.APISecret)
	if err != nil {
		return Session{}, fmt.Errorf("generate session: %w", err)
	}
	return Session{AccessToken: us.AccessToken, UserID: us.UserID, SavedAt: time.Now()}, nil
}

func setHeaders(r *http.Request) {
	r.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36")
	r.Header.Set("X-Kite-Version", "3")
}

func postForm(ctx context.Context, hc *http.Client, u string, form url.Values, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setHeaders(req)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("HTTP %d, unexpected body", resp.StatusCode)
	}
	return nil
}

// EnsureSession returns a valid session: the saved one if Kite still accepts
// it, otherwise a fresh automated login (persisted to path).
func EnsureSession(ctx context.Context, c Credentials, path string) (Session, error) {
	if s, err := LoadSession(path); err == nil && !s.Expired(time.Now()) {
		kc := kiteconnect.New(c.APIKey)
		kc.SetAccessToken(s.AccessToken)
		if _, err := kc.GetUserProfile(); err == nil {
			return s, nil
		}
	}
	s, err := Login(ctx, c)
	if err != nil {
		return Session{}, err
	}
	return s, SaveSession(path, s)
}
