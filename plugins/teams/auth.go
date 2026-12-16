package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Signing in uses the OAuth 2.0 device authorization grant against the
// Microsoft identity platform (v2.0 endpoints): the plugin asks for a code,
// the owner enters it at microsoft.com/devicelogin on any device and signs
// in there, and the plugin polls until it gets tokens. No password ever
// reaches Footman. The access token is kept in memory only; the refresh
// token is kept in the keychain through the core (ADR-0087).

const loginHost = "https://login.microsoftonline.com"

// maxTokenBody caps an answer of the sign-in service.
const maxTokenBody = 1 << 20

// maxPollInterval caps the polling interval the sign-in service asks for,
// in seconds, so a strange answer cannot stall the sign-in past its code.
const maxPollInterval = 60

// errNotSignedIn is a missing or unusable refresh token.
var errNotSignedIn = errors.New("not signed in")

// errNoClient is a Graph call with no client ID set.
var errNoClient = errors.New("no client_id")

// oauthError is an error answer of the sign-in service.
type oauthError struct {
	Code   string `json:"error"`
	Desc   string `json:"error_description"`
	Codes  []int  `json:"error_codes"`
	Status int    `json:"-"`
}

func (e *oauthError) Error() string {
	if n := e.aadsts(); n != 0 {
		return fmt.Sprintf("%s (AADSTS%d)", e.Code, n)
	}
	return e.Code
}

var aadstsRe = regexp.MustCompile(`AADSTS(\d+)`)

// aadsts is the Microsoft error number, such as 53003 for a sign-in that
// Conditional Access blocked.
func (e *oauthError) aadsts() int {
	if len(e.Codes) > 0 {
		return e.Codes[0]
	}
	if m := aadstsRe.FindStringSubmatch(e.Desc); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// deviceCode is the answer to a sign-in request.
type deviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// page is where the owner enters the code, as said aloud: the service's own
// address when it is one of Microsoft's, else the usual one.
func (d deviceCode) page() string {
	u, err := url.Parse(d.VerificationURI)
	if err == nil && u.Scheme == "https" && u.User == nil {
		h := strings.ToLower(u.Hostname())
		for _, ok := range []string{"microsoft.com", "microsoftonline.com", "live.com"} {
			if h == ok || strings.HasSuffix(h, "."+ok) {
				return strings.TrimPrefix(strings.TrimSuffix(h+u.EscapedPath(), "/"), "www.")
			}
		}
	}
	return "microsoft.com/devicelogin"
}

// tokenAnswer is a successful token answer.
type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	Scope        string `json:"scope"`
	ExpiresIn    int    `json:"expires_in"`
}

// identity is who signed in, from the ID token.
type identity struct {
	ID   string `json:"oid"`
	Name string `json:"name"`
}

// access is one access token in memory.
type access struct {
	token  string
	expiry time.Time
	scopes string
}

// auth holds the sign-in. It is safe for concurrent use.
type auth struct {
	base     string // the sign-in service, loginHost outside tests
	tenant   string
	clientID string
	hc       *http.Client
	now      func() time.Time
	// keep stores a new refresh token (footman/secrets.set); nil keeps it in
	// memory only.
	keep func(ctx context.Context, refresh string) error
	logf func(string, ...any)

	mu      sync.Mutex
	refresh string
	me      identity
	tokens  map[string]access // by the scopes asked for
}

func newAuth(base string, s Settings, hc *http.Client, now func() time.Time, logf func(string, ...any)) *auth {
	return &auth{base: base, tenant: s.Tenant, clientID: s.ClientID, hc: hc, now: now, logf: logf,
		refresh: s.RefreshToken, tokens: map[string]access{}}
}

func (a *auth) endpoint(name string) string {
	return a.base + "/" + url.PathEscape(a.tenant) + "/oauth2/v2.0/" + name
}

// signedIn reports whether a refresh token is held.
func (a *auth) signedIn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refresh != ""
}

// who is the signed-in person, once a token has been redeemed.
func (a *auth) who() identity {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.me
}

// post sends a form to the sign-in service and decodes the answer.
func (a *auth) post(ctx context.Context, endpoint string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenBody))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		e := &oauthError{Status: resp.StatusCode}
		if json.Unmarshal(body, e) != nil || e.Code == "" {
			e.Code = fmt.Sprintf("http_%d", resp.StatusCode)
		}
		return e
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("the sign-in service sent an answer that is not JSON: %w", err)
	}
	return nil
}

// startDeviceCode asks for a sign-in code for scopes.
func (a *auth) startDeviceCode(ctx context.Context, scopes string) (deviceCode, error) {
	if a.clientID == "" {
		return deviceCode{}, errNoClient
	}
	var dc deviceCode
	err := a.post(ctx, a.endpoint("devicecode"), url.Values{"client_id": {a.clientID}, "scope": {scopes}}, &dc)
	if err != nil {
		return deviceCode{}, err
	}
	if dc.DeviceCode == "" || dc.UserCode == "" {
		return deviceCode{}, errors.New("the sign-in service sent no code")
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	if dc.Interval > maxPollInterval {
		dc.Interval = maxPollInterval
	}
	if dc.ExpiresIn <= 0 || dc.ExpiresIn > 1800 {
		dc.ExpiresIn = 900
	}
	return dc, nil
}

// errExpired is a sign-in code nobody entered in time.
var errExpired = errors.New("the sign-in code expired before it was used")

// errDeclined is a sign-in the owner said no to.
var errDeclined = errors.New("the sign-in was declined")

// waitDeviceCode polls until the owner has signed in with dc, then keeps the
// tokens. sleep waits between polls (tests make it instant).
func (a *auth) waitDeviceCode(ctx context.Context, dc deviceCode, scopes string, sleep func(context.Context, time.Duration) error) error {
	interval := time.Duration(dc.Interval) * time.Second
	deadline := a.now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	form := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {a.clientID},
		"device_code": {dc.DeviceCode},
	}
	for {
		if err := sleep(ctx, interval); err != nil {
			return err
		}
		var tok tokenAnswer
		err := a.post(ctx, a.endpoint("token"), form, &tok)
		var oe *oauthError
		switch {
		case err == nil:
			return a.take(ctx, tok, scopes)
		case errors.As(err, &oe) && oe.Code == "authorization_pending":
		case errors.As(err, &oe) && oe.Code == "slow_down":
			interval = min(interval+5*time.Second, maxPollInterval*time.Second)
		case errors.As(err, &oe) && (oe.Code == "expired_token" || oe.Code == "code_expired"):
			return errExpired
		case errors.As(err, &oe) && (oe.Code == "authorization_declined" || oe.Code == "access_denied" && oe.aadsts() == 0):
			return errDeclined
		default:
			return err
		}
		if !a.now().Before(deadline) {
			return errExpired
		}
	}
}

// take keeps a token answer: the access token in memory, the refresh token
// in memory and, when it changed, through keep.
func (a *auth) take(ctx context.Context, tok tokenAnswer, scopes string) error {
	if tok.AccessToken == "" {
		return errors.New("the sign-in service sent no access token")
	}
	exp := time.Duration(tok.ExpiresIn) * time.Second
	if exp <= 0 {
		exp = time.Hour
	}
	a.mu.Lock()
	a.tokens[scopes] = access{token: tok.AccessToken, expiry: a.now().Add(exp - time.Minute), scopes: tok.Scope}
	if me, ok := parseIDToken(tok.IDToken); ok {
		a.me = me
	}
	changed := tok.RefreshToken != "" && tok.RefreshToken != a.refresh
	if changed {
		a.refresh = tok.RefreshToken
	}
	keep := a.keep
	a.mu.Unlock()
	if changed && keep != nil {
		if err := keep(ctx, tok.RefreshToken); err != nil {
			// Still signed in for this run; the next start may ask again.
			a.logf("the sign-in was not stored in the keychain: %v", err)
		}
	}
	return nil
}

// token returns an access token for scopes, redeeming the refresh token
// when none is held or it is about to expire.
func (a *auth) token(ctx context.Context, scopes string) (string, error) {
	if a.clientID == "" {
		return "", errNoClient
	}
	a.mu.Lock()
	if t, ok := a.tokens[scopes]; ok && a.now().Before(t.expiry) {
		a.mu.Unlock()
		return t.token, nil
	}
	refresh := a.refresh
	a.mu.Unlock()
	if refresh == "" {
		return "", errNotSignedIn
	}
	var tok tokenAnswer
	err := a.post(ctx, a.endpoint("token"), url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {a.clientID},
		"refresh_token": {refresh},
		"scope":         {scopes},
	}, &tok)
	if err != nil {
		return "", err
	}
	if err := a.take(ctx, tok, scopes); err != nil {
		return "", err
	}
	return tok.AccessToken, nil
}

// forget drops the access token for scopes, after Graph refused it.
func (a *auth) forget(scopes string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.tokens, scopes)
}

// parseIDToken reads who signed in from an ID token. Its signature is not
// checked: it came straight from the sign-in service over TLS, and only
// tells the plugin which messages are the owner's own.
func parseIDToken(tok string) (identity, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return identity{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return identity{}, false
	}
	var id identity
	if json.Unmarshal(b, &id) != nil || id.ID == "" {
		return identity{}, false
	}
	return id, true
}

// sleepCtx waits d, or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
