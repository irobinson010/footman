package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Settings are the owner's, from the FOOTMAN_CONFIG_* variables the host
// passes (ADR-0056). Every Microsoft Graph setting is optional: with no
// client ID the plugin offers only the notifications route.
type Settings struct {
	// ClientID is the application (client) ID of the owner's app
	// registration, a public client with device code sign-in.
	ClientID string
	// Tenant is "organizations" (default), "common", "consumers", a tenant
	// ID or a tenant's domain such as contoso.onmicrosoft.com.
	Tenant string
	// Follow names the teams (and channels) whose channel messages the
	// owner wants: "Contoso Team" or "Contoso Team/General". Asking for them
	// needs ChannelMessage.Read.All, which an administrator must allow, so it
	// is asked for only when this is set.
	Follow []follow
	// AllowSending lets the plugin send chat messages, with the
	// ChatMessage.Send permission asked for at sign-in.
	AllowSending bool
	// RefreshToken is the sign-in, kept in the keychain (ADR-0087).
	RefreshToken string
}

// follow is one followed team, and optionally one of its channels.
type follow struct{ Team, Channel string }

func (f follow) String() string {
	if f.Channel == "" {
		return f.Team
	}
	return f.Team + "/" + f.Channel
}

var (
	guidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

// loadSettings reads the settings. An error names what is wrong in words
// for the owner; the notifications route works whatever it says.
func loadSettings(getenv func(string) string) (Settings, error) {
	s := Settings{
		ClientID:     strings.TrimSpace(getenv("FOOTMAN_CONFIG_CLIENT_ID")),
		Tenant:       strings.ToLower(strings.TrimSpace(getenv("FOOTMAN_CONFIG_TENANT"))),
		AllowSending: strings.EqualFold(strings.TrimSpace(getenv("FOOTMAN_CONFIG_ALLOW_SENDING")), "true"),
		RefreshToken: strings.TrimSpace(getenv("FOOTMAN_CONFIG_REFRESH_TOKEN")),
	}
	if s.Tenant == "" {
		s.Tenant = "organizations"
	}
	var errs []error
	if s.ClientID != "" && !guidRe.MatchString(s.ClientID) {
		errs = append(errs, errors.New("client_id is not an application ID (it looks like 00000000-0000-0000-0000-000000000000; see the README)"))
	}
	switch t := s.Tenant; {
	case t == "organizations" || t == "common" || t == "consumers" || guidRe.MatchString(t) || domainRe.MatchString(t):
	default:
		errs = append(errs, fmt.Errorf("tenant %q is not organizations, common, consumers, a tenant ID or a domain such as contoso.onmicrosoft.com", clean(t, 60)))
	}
	if raw := strings.TrimSpace(getenv("FOOTMAN_CONFIG_FOLLOW")); raw != "" {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err != nil {
			errs = append(errs, errors.New("follow is not a list of team names"))
		}
		for _, e := range list {
			switch strings.ToLower(strings.TrimSpace(e)) {
			case "none", "-", "no":
				continue // the install flow's answer for "no teams"
			}
			team, channel, _ := strings.Cut(e, "/")
			team, channel = clean(team, 120), clean(channel, 120)
			if team == "" {
				continue
			}
			s.Follow = append(s.Follow, follow{Team: team, Channel: channel})
		}
	}
	return s, errors.Join(errs...)
}

// graphOn reports whether the owner set up the Microsoft Graph route.
func (s Settings) graphOn() bool { return s.ClientID != "" }

// The permissions asked of Microsoft, as few as each route needs. openid
// brings the ID token that says who signed in; offline_access the refresh
// token.
const (
	scopeBase    = "openid offline_access Chat.Read Calendars.Read"
	scopeFollow  = "Team.ReadBasic.All Channel.ReadBasic.All ChannelMessage.Read.All"
	scopeSending = "ChatMessage.Send"
)

// readScopes are what reading needs: chats and the calendar, and the
// channels of followed teams only when the owner follows some.
func (s Settings) readScopes() string {
	if len(s.Follow) > 0 {
		return scopeBase + " " + scopeFollow
	}
	return scopeBase
}

// signInScopes are asked for at sign-in: reading, and sending when allowed.
func (s Settings) signInScopes() string {
	if s.AllowSending {
		return s.readScopes() + " " + scopeSending
	}
	return s.readScopes()
}

// sendScopes are asked for, separately, when a message is sent.
const sendScopes = "openid offline_access " + scopeSending
