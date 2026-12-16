package main

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"time"
)

// Followed teams: the owner names teams (and channels) in the follow
// setting, and the plugin reads their channels' newest messages. This needs
// ChannelMessage.Read.All, which only an administrator can allow, so it is
// asked for only when follow is set.

const (
	// channelsFor is how long the followed channels are remembered.
	channelsFor = time.Hour
	// maxChannels caps the channels one followed team brings.
	maxChannels = 10
	// maxChannelMessages is the most messages read from one channel.
	maxChannelMessages = 20
)

type team struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

func (t team) displayName() string { return t.DisplayName }

// channel is one followed channel.
type channel struct {
	TeamID, TeamName string
	ID               string `json:"id"`
	DisplayName      string `json:"displayName"`
}

func (c *channel) displayName() string { return c.TeamName + " " + c.DisplayName }

// followed finds the channels the follow setting names. A name that fits no
// team or channel is reported in missing, and the others still count.
func (t *teams) followed(ctx context.Context) (chans []*channel, missing []string, err error) {
	t.mu.Lock()
	if t.channels != nil && t.now().Sub(t.chansAt) < channelsFor {
		out := t.channels
		t.mu.Unlock()
		return out, nil, nil
	}
	t.mu.Unlock()
	var joined []team
	err = t.g.list(ctx, "/me/joinedTeams?$select=id,displayName", t.s.readScopes(), nil, 200, func(raw json.RawMessage) bool {
		var tm team
		if json.Unmarshal(raw, &tm) == nil && tm.ID != "" {
			joined = append(joined, tm)
		}
		return true
	})
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, f := range t.s.Follow {
		tm, _, perr := pick(f.Team, joined, tierWords, "team")
		if perr != nil {
			missing = append(missing, f.String())
			continue
		}
		var list []*channel
		err = t.g.list(ctx, "/teams/"+url.PathEscape(tm.ID)+"/channels?$select=id,displayName", t.s.readScopes(), nil, 200, func(raw json.RawMessage) bool {
			c := &channel{TeamID: tm.ID, TeamName: clean(tm.DisplayName, 60)}
			if json.Unmarshal(raw, c) == nil && c.ID != "" {
				c.DisplayName = clean(c.DisplayName, 60)
				list = append(list, c)
			}
			return true
		})
		if err != nil {
			return nil, nil, err
		}
		if f.Channel != "" {
			byName := make([]plainName, 0, len(list))
			for _, c := range list {
				byName = append(byName, plainName(c.DisplayName))
			}
			picked, _, perr := pick(f.Channel, byName, tierWords, "channel")
			if perr != nil {
				missing = append(missing, f.String())
				continue
			}
			list = filterChannels(list, func(c *channel) bool { return c.DisplayName == string(picked) })
		}
		for _, c := range list[:min(len(list), maxChannels)] {
			if !seen[c.TeamID+"/"+c.ID] {
				seen[c.TeamID+"/"+c.ID] = true
				chans = append(chans, c)
			}
		}
	}
	t.mu.Lock()
	t.channels, t.chansAt = chans, t.now()
	t.mu.Unlock()
	return chans, missing, nil
}

type plainName string

func (p plainName) displayName() string { return string(p) }

func filterChannels(list []*channel, keep func(*channel) bool) []*channel {
	var out []*channel
	for _, c := range list {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

// channelMessages reads a channel's newest n top-level messages, newest
// first.
func (t *teams) channelMessages(ctx context.Context, c *channel, n int) ([]message, error) {
	path := "/teams/" + url.PathEscape(c.TeamID) + "/channels/" + url.PathEscape(c.ID) + "/messages?$top=" + "20"
	var out []message
	err := t.g.list(ctx, path, t.s.readScopes(), nil, 100, func(raw json.RawMessage) bool {
		var m message
		if json.Unmarshal(raw, &m) == nil && m.shown() {
			out = append(out, m)
		}
		return len(out) < n
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedDateTime.After(out[j].CreatedDateTime) })
	return out, nil
}
