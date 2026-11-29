// Package session: one cloudflare turnstile pass buys a signed cookie that holds only an expiry time.
package session

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	Cookie = "poof_s"
	TTL    = 2 * time.Hour
)

const verifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

type Sessions struct {
	secret string // turnstile secret; empty turns the bot check off
	key    []byte
	c      *http.Client
}

func New(secret string, key []byte) *Sessions {
	return &Sessions{secret: secret, key: key, c: &http.Client{Timeout: 6 * time.Second}}
}

func (s *Sessions) Enabled() bool { return s.secret != "" }

func (s *Sessions) sign(exp time.Time) string {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(exp.Unix()))
	mac := hmac.New(sha256.New, s.key)
	mac.Write(b)
	return base64.RawURLEncoding.EncodeToString(append(b, mac.Sum(nil)...))
}

func (s *Sessions) validValue(v string, now time.Time) bool {
	raw, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(raw) != 8+sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(raw[:8])
	if !hmac.Equal(mac.Sum(nil), raw[8:]) {
		return false
	}
	return now.Unix() < int64(binary.BigEndian.Uint64(raw[:8]))
}

// Valid reports whether the request carries an unexpired session cookie.
func (s *Sessions) Valid(r *http.Request) bool {
	ck, err := r.Cookie(Cookie)
	return err == nil && s.validValue(ck.Value, time.Now())
}

// Verify checks a turnstile token with cloudflare.
func (s *Sessions) Verify(ctx context.Context, token, remoteIP string) (bool, error) {
	form := url.Values{"secret": {s.secret}, "response": {token}, "remoteip": {remoteIP}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, verifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.c.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	var out struct {
		Success bool `json:"success"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return false, err
	}
	return out.Success, nil
}

// Issue sets the session cookie, scoped to /api/ and invisible to scripts.
func (s *Sessions) Issue(w http.ResponseWriter, secure bool) {
	exp := time.Now().Add(TTL)
	http.SetCookie(w, &http.Cookie{
		Name: Cookie, Value: s.sign(exp), Path: "/api/", Expires: exp, MaxAge: int(TTL.Seconds()),
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
	})
}
