package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const graphHost = "https://graph.microsoft.com/v1.0"

// Limits on talking to Microsoft Graph.
const (
	// maxGraphBody caps one answer.
	maxGraphBody = 8 << 20
	// maxTries is how many times one request is sent when Graph asks to
	// wait (429 Too Many Requests, 503, 504).
	maxTries = 4
	// maxWait is the longest wait Footman accepts inside one question; a
	// longer Retry-After is told to the owner instead.
	maxWait = 30 * time.Second
	// maxPages caps the pages one listing follows.
	maxPages = 10
)

// graphError is an error answer of Microsoft Graph.
type graphError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *graphError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Microsoft Graph %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("Microsoft Graph %d", e.Status)
}

// graph is a small Microsoft Graph client. Every answer it gets is text
// other people wrote or chose (chat messages, names, meeting titles): it is
// untrusted, and is only ever reported.
type graph struct {
	base  string // graphHost outside tests
	hc    *http.Client
	auth  *auth
	sleep func(context.Context, time.Duration) error
}

// get reads path (relative to base, with its query) into out.
func (g *graph) get(ctx context.Context, path, scopes string, out any) error {
	return g.do(ctx, http.MethodGet, g.base+path, scopes, nil, nil, out)
}

// do sends one request, waiting and trying again when Graph asks to, and
// asking for a new access token once when Graph refuses the one it got.
func (g *graph) do(ctx context.Context, method, url, scopes string, header http.Header, body, out any) error {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = b
	}
	renewed := false
	for try := 1; ; try++ {
		tok, err := g.auth.token(ctx, scopes)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range header {
			req.Header[k] = v
		}
		err = g.once(req, out)
		var ge *graphError
		if !errors.As(err, &ge) {
			return err
		}
		switch {
		case ge.Status == http.StatusUnauthorized && !renewed:
			// The access token expired early or was revoked: once more with
			// a new one from the refresh token.
			g.auth.forget(scopes)
			renewed = true
			continue
		case ge.Status == http.StatusTooManyRequests || ge.Status == http.StatusServiceUnavailable || ge.Status == http.StatusGatewayTimeout:
			wait := ge.RetryAfter
			if wait <= 0 {
				wait = time.Duration(1<<(try-1)) * time.Second
			}
			if try >= maxTries || wait > maxWait {
				if ge.RetryAfter <= 0 {
					ge.RetryAfter = wait
				}
				return ge
			}
			if err := g.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		return ge
	}
}

// once sends req and reads the answer.
func (g *graph) once(req *http.Request, out any) error {
	resp, err := g.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphBody+1))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ge := &graphError{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil {
			ge.Code, ge.Message = e.Error.Code, e.Error.Message
		}
		return ge
	}
	if len(b) > maxGraphBody {
		return errors.New("the answer from Microsoft Graph is over 8 MB")
	}
	if out == nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("the answer from Microsoft Graph is not what was asked for: %w", err)
	}
	return nil
}

// retryAfter reads a Retry-After header: seconds, or an HTTP date.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	// A day is far past maxWait already; the cap keeps a huge number from
	// overflowing into a negative wait.
	const most = 24 * time.Hour
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(min(n, int(most/time.Second))) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return min(t.Sub(now), most)
	}
	return 0
}

// list reads a collection, following @odata.nextLink, until max items, a
// stop from each, or maxPages pages. A next link that leaves Graph is not
// followed.
func (g *graph) list(ctx context.Context, path, scopes string, header http.Header, max int, each func(json.RawMessage) bool) error {
	url := g.base + path
	n := 0
	for page := 0; page < maxPages && url != ""; page++ {
		var res struct {
			Value []json.RawMessage `json:"value"`
			Next  string            `json:"@odata.nextLink"`
		}
		if err := g.do(ctx, http.MethodGet, url, scopes, header, nil, &res); err != nil {
			return err
		}
		for _, v := range res.Value {
			if n >= max || !each(v) {
				return nil
			}
			n++
		}
		url = ""
		if res.Next != "" && strings.HasPrefix(res.Next, g.base+"/") {
			url = res.Next
		}
	}
	return nil
}

// explain turns an error of the sign-in or of Graph into words for the
// owner. blocked is true when the organization does not allow what was asked
// (a policy, not something wrong on this computer), so the notifications
// route is the way to go.
func explain(err error, what string) (text string, blocked bool) {
	const notes = ` Footman can still tell you about Teams from its notifications: turn on message announcements, then say "summarize my Teams notifications".`
	var oe *oauthError
	var ge *graphError
	switch {
	case err == nil:
		return "", false
	case errors.Is(err, errNoClient):
		return "Teams through Microsoft Graph is not set up: there is no client_id (see the plugin's README)." + notes, true
	case errors.Is(err, errNotSignedIn):
		return `You are not signed in to Teams. Say "sign in to Teams", or run: footman plugin setup teams.`, false
	case errors.Is(err, errExpired):
		return "The sign-in code expired before it was used. Start the sign-in again.", false
	case errors.Is(err, errDeclined):
		return "The sign-in was declined. Nothing was stored.", false
	case errors.Is(err, context.DeadlineExceeded):
		return "Microsoft took too long to answer. Try again in a moment.", false
	case errors.As(err, &oe):
		return explainSignIn(oe, notes)
	case errors.As(err, &ge):
		switch ge.Status {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			secs := int((ge.RetryAfter + time.Second - 1) / time.Second)
			if secs <= 1 {
				return "Microsoft is busy and asked Footman to slow down. Try again in a moment.", false
			}
			return fmt.Sprintf("Microsoft is busy and asked Footman to wait %d seconds before asking again.", secs), false
		case http.StatusUnauthorized:
			return `Microsoft did not accept the Teams sign-in. Say "sign in to Teams" to sign in again.`, false
		case http.StatusForbidden:
			return fmt.Sprintf("Your organization does not let this app read %s through Microsoft Graph.", what) + notes, true
		case http.StatusNotFound:
			return fmt.Sprintf("Microsoft Graph could not find %s.", what), false
		case http.StatusPaymentRequired, http.StatusNotImplemented:
			return fmt.Sprintf("Microsoft Graph does not offer %s for this account.", what) + notes, true
		}
		return fmt.Sprintf("Microsoft Graph answered with an error (%d) for %s. Try again later.", ge.Status, what), false
	}
	return "Footman could not reach Microsoft. Check that you are online.", false
}

// explainSignIn says what an error of the sign-in service means. The
// numbers are Microsoft's AADSTS codes.
func explainSignIn(oe *oauthError, notes string) (string, bool) {
	switch n := oe.aadsts(); {
	case n == 53003 || n == 53000 || n == 53001 || n == 530003 || n == 530033 || n == 50097:
		return "Your organization's sign-in rules (Conditional Access) do not allow signing in this way, from this device." + notes, true
	case n == 50199 || n == 50105 || n == 7000112:
		return "Your organization has not given you access to this app." + notes, true
	case n == 65001 || n == 90094 || n == 90095 || n == 65004:
		return "The app needs permissions that only your organization's administrator can allow. Ask them to grant consent to the app, or use Teams through its notifications." + notes, true
	case n == 700016:
		return "The client_id is not an app in your organization. Check client_id and tenant (see the README).", false
	case n == 7000218 || n == 700025:
		return `The app registration does not allow device sign-in: in its Authentication settings, turn on "Allow public client flows" (see the README).`, false
	case n == 90002 || n == 900023 || n == 50059:
		return "Microsoft does not know that tenant. Check the tenant setting.", false
	case n == 50020 || n == 500200:
		return "That account is not part of the tenant the plugin signs in to. Check the tenant setting, or sign in with your work account.", false
	case n == 70008 || n == 700082 || n == 50173 || n == 700084 || n == 50132 || n == 50133:
		return `The Teams sign-in has expired or was revoked. Say "sign in to Teams" to sign in again.`, false
	case n == 50076 || n == 50079 || n == 50158:
		return `Your organization now asks for another check at sign-in. Say "sign in to Teams" to sign in again.`, false
	case n == 70011 || oe.Code == "invalid_scope":
		return "The sign-in service did not accept the permissions asked for. Your organization may not allow them." + notes, true
	case oe.Code == "invalid_grant":
		return `The Teams sign-in is no longer valid. Say "sign in to Teams" to sign in again.`, false
	case oe.Code == "unauthorized_client" || oe.Code == "invalid_client":
		return `The app registration does not allow this sign-in. Check client_id, and that "Allow public client flows" is on (see the README).`, false
	case oe.Code == "access_denied":
		return "Microsoft refused the sign-in." + notes, true
	}
	return fmt.Sprintf("The sign-in did not work (%s).", oe.Error()), false
}
