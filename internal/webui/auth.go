package webui

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Lifetimes.
const (
	// codeTTL is how long a one-time login code works.
	codeTTL = time.Minute
	// sessionTTL is how long a login lasts.
	sessionTTL = 12 * time.Hour
	// maxCodes bounds the codes waiting to be used.
	maxCodes = 16
)

// TokenFile is the install token's name in the data folder.
const TokenFile = "web-ui.token"

// auth holds the per-install secret and the one-time login codes. The secret
// signs the session cookie and the CSRF token, so a login survives a restart
// of Footman, and deleting the token file signs everyone out.
type auth struct {
	key []byte
	now func() time.Time

	mu    sync.Mutex
	codes map[string]time.Time // login code -> when it stops working
}

// loadToken reads the install token from path, making it (32 random bytes
// as hex, mode 0600) if it does not exist or is not a token.
func loadToken(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		s := strings.TrimSpace(string(b))
		if raw, derr := hex.DecodeString(s); derr == nil && len(raw) == 32 {
			// A token that was made readable by others is no longer
			// secret, but the file's owner can still tighten it.
			if st, serr := os.Stat(path); serr == nil && st.Mode().Perm()&0o077 != 0 {
				if err := os.Chmod(path, 0o600); err != nil {
					return nil, fmt.Errorf("make %s private: %w", path, err)
				}
			}
			return raw, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".web-ui-token-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if _, err := tmp.WriteString(hex.EncodeToString(raw) + "\n"); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	return raw, nil
}

func newAuth(key []byte, now func() time.Time) *auth {
	if now == nil {
		now = time.Now
	}
	return &auth{key: key, now: now, codes: map[string]time.Time{}}
}

func (a *auth) mac(parts ...string) string {
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(m.Sum(nil))
}

// newCode makes a login code that works once, within codeTTL.
func (a *auth) newCode() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code := hex.EncodeToString(raw)
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for c, exp := range a.codes {
		if !now.Before(exp) {
			delete(a.codes, c)
		}
	}
	if len(a.codes) >= maxCodes {
		// The oldest codes go first; a person opens the page rarely.
		var oldest string
		var oldestExp time.Time
		for c, exp := range a.codes {
			if oldest == "" || exp.Before(oldestExp) {
				oldest, oldestExp = c, exp
			}
		}
		delete(a.codes, oldest)
	}
	a.codes[code] = now.Add(codeTTL)
	return code, nil
}

// useCode spends a login code. A code works once.
func (a *auth) useCode(code string) bool {
	if code == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for c, exp := range a.codes {
		// Compared in constant time against every waiting code, so the
		// time taken says nothing about how close a guess was.
		if subtle.ConstantTimeCompare([]byte(c), []byte(code)) == 1 {
			delete(a.codes, c)
			return a.now().Before(exp)
		}
	}
	return false
}

// newSession makes a session cookie value: an expiry and its signature.
func (a *auth) newSession() string {
	exp := strconv.FormatInt(a.now().Add(sessionTTL).Unix(), 10)
	return "v1." + exp + "." + a.mac("session", exp)
}

// validSession reports whether v is a session cookie value this install made
// that has not expired.
func (a *auth) validSession(v string) bool {
	rest, ok := strings.CutPrefix(v, "v1.")
	if !ok {
		return false
	}
	exp, sig, ok := strings.Cut(rest, ".")
	if !ok {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(sig), []byte(a.mac("session", exp))) != 1 {
		return false
	}
	n, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && a.now().Unix() < n
}

// csrf is the token a page must send in X-CSRF-Token for a request that
// changes something. It is bound to the session cookie, so it is useless to
// anyone who cannot already read the page.
func (a *auth) csrf(session string) string { return a.mac("csrf", session) }

// validCSRF checks a token against the session it was issued for.
func (a *auth) validCSRF(session, token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(a.csrf(session))) == 1
}
