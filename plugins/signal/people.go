package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Limits on the in-memory cache. Nothing here is ever written to disk.
const (
	maxPerPerson   = 50   // messages kept per person
	maxStrangers   = 100  // people who are not contacts, kept while they have messages
	maxMessageText = 2000 // characters kept of one message
)

// message is one cached line of a conversation.
type message struct {
	Out  bool // sent by the owner (from the phone or this plugin)
	Text string
	At   time.Time
}

// person is someone the plugin knows: a saved contact, or a stranger who
// has messaged.
type person struct {
	UUID, Number string
	Display      string
	Names        []string // every name the person could be called, as set by the owner or the person
	Contact      bool     // saved in the owner's contacts
	Blocked      bool
	msgs         []message
	lastAt       time.Time
}

// who is a copy of a person's identity, safe to use without the lock.
type who struct {
	UUID, Number string
	Display      string
	Names        []string
	Contact      bool
}

func (p *person) who() who {
	return who{UUID: p.UUID, Number: p.Number, Display: p.Display, Names: p.Names, Contact: p.Contact}
}

// recipient is what signal-cli's send takes: the number, or the account id
// of someone with no number.
func (w who) recipient() string {
	if w.Number != "" {
		return w.Number
	}
	return w.UUID
}

// store holds who is known and the recent messages, in memory only.
type store struct {
	mu     sync.Mutex
	people []*person
	last   *person // who messaged most recently
	lastAt time.Time
}

func (s *store) find(number, uuid string) *person {
	for _, p := range s.people {
		if uuid != "" && p.UUID == uuid || number != "" && p.Number == number {
			return p
		}
	}
	return nil
}

// upsert returns the person with this identity, creating one. s.mu is held.
func (s *store) upsert(number, uuid string) *person {
	p := s.find(number, uuid)
	if p == nil {
		p = &person{}
		s.people = append(s.people, p)
	}
	if p.Number == "" {
		p.Number = number
	}
	if p.UUID == "" {
		p.UUID = uuid
	}
	return p
}

// contactInfo is one entry of signal-cli's listContacts.
type contactInfo struct {
	Number       string `json:"number"`
	UUID         string `json:"uuid"`
	Name         string `json:"name"`
	GivenName    string `json:"givenName"`
	FamilyName   string `json:"familyName"`
	NickName     string `json:"nickName"`
	NickGiven    string `json:"nickGivenName"`
	NickFamily   string `json:"nickFamilyName"`
	IsBlocked    bool   `json:"isBlocked"`
	IsHidden     bool   `json:"isHidden"`
	Unregistered bool   `json:"unregistered"`
	Profile      *struct {
		GivenName  string `json:"givenName"`
		FamilyName string `json:"familyName"`
	} `json:"profile"`
}

func join(a, b string) string {
	return strings.TrimSpace(strings.TrimSpace(a) + " " + strings.TrimSpace(b))
}

// names lists the names to match, best first: the nickname, then the
// contact name, then the profile name.
func (c contactInfo) names() []string {
	var out []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	add(c.NickName)
	add(join(c.NickGiven, c.NickFamily))
	add(c.Name)
	add(join(c.GivenName, c.FamilyName))
	if c.Profile != nil {
		add(join(c.Profile.GivenName, c.Profile.FamilyName))
	}
	return out
}

func displayOf(names []string, number string) string {
	if len(names) > 0 {
		return names[0]
	}
	return number
}

// setContacts replaces the saved-contact list. Messages already cached are
// kept. Blocked, hidden and unregistered contacts are not offered.
func (s *store) setContacts(list []contactInfo, self string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.people {
		p.Contact = false
	}
	for _, c := range list {
		if c.Number == "" && c.UUID == "" || self != "" && c.Number == self {
			continue
		}
		p := s.upsert(c.Number, c.UUID)
		p.Blocked = c.IsBlocked
		if c.IsBlocked || c.IsHidden || c.Unregistered {
			continue
		}
		p.Contact = true
		names := c.names()
		if len(names) > 0 {
			p.Names = dedupe(append(names, p.Names...))
			p.Display = names[0]
		} else if p.Display == "" {
			p.Display = displayOf(nil, c.Number)
		}
	}
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		k := normalize(s)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out
}

// add records a message for the person with this identity. A sender that is
// not a saved contact is remembered under the profile name it announced.
// It returns the person, or nil when the message was dropped.
func (s *store) add(number, uuid, profileName string, m message, in bool, replaces time.Time) *person {
	s.mu.Lock()
	defer s.mu.Unlock()
	if number == "" && uuid == "" {
		return nil
	}
	p := s.upsert(number, uuid)
	if p.Blocked {
		return nil
	}
	if pn := strings.TrimSpace(profileName); pn != "" {
		p.Names = dedupe(append(p.Names, pn))
		if p.Display == "" {
			p.Display = pn
		}
	}
	if p.Display == "" {
		p.Display = number
	}
	r := []rune(m.Text)
	if len(r) > maxMessageText {
		m.Text = string(r[:maxMessageText]) + "..."
	}
	replaced := false
	if !replaces.IsZero() {
		for i := range p.msgs {
			if p.msgs[i].At.Equal(replaces) {
				p.msgs[i].Text = m.Text
				replaced = true
				break
			}
		}
	}
	if !replaced {
		p.msgs = append(p.msgs, m)
		sort.SliceStable(p.msgs, func(i, j int) bool { return p.msgs[i].At.Before(p.msgs[j].At) })
		if len(p.msgs) > maxPerPerson {
			p.msgs = p.msgs[len(p.msgs)-maxPerPerson:]
		}
	}
	if m.At.After(p.lastAt) {
		p.lastAt = m.At
	}
	if in {
		s.last = p
		s.lastAt = m.At
	}
	s.trimStrangers()
	return p
}

// trimStrangers drops the stranger with the oldest message when there are
// too many. s.mu is held.
func (s *store) trimStrangers() {
	for {
		n, oldest := 0, -1
		for i, p := range s.people {
			if p.Contact {
				continue
			}
			n++
			if oldest < 0 || p.lastAt.Before(s.people[oldest].lastAt) {
				oldest = i
			}
		}
		if n <= maxStrangers {
			return
		}
		if s.last == s.people[oldest] {
			s.last = nil
		}
		s.people = append(s.people[:oldest], s.people[oldest+1:]...)
	}
}

// pool returns the people a spoken name may match. Sending only ever uses
// saved contacts, so a stranger cannot take a name such as "Mom" by setting
// it as a profile name.
func (s *store) pool(contactsOnly bool) []who {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []who
	for _, p := range s.people {
		if p.Blocked || contactsOnly && !p.Contact {
			continue
		}
		if !p.Contact && len(p.msgs) == 0 {
			continue
		}
		out = append(out, p.who())
	}
	return disambiguateDisplays(out)
}

// disambiguateDisplays adds the last digits of the number to people who
// share a display name, so a question can tell them apart.
func disambiguateDisplays(in []who) []who {
	count := map[string]int{}
	for _, w := range in {
		count[normalize(w.Display)]++
	}
	for i, w := range in {
		if count[normalize(w.Display)] > 1 && len(w.Number) >= 2 {
			in[i].Display = fmt.Sprintf("%s (number ending %s)", w.Display, w.Number[len(w.Number)-2:])
		}
	}
	return in
}

// messagesWith returns a copy of the recent messages with one person.
func (s *store) messagesWith(w who) []message {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.find(w.Number, w.UUID)
	if p == nil {
		return nil
	}
	return append([]message(nil), p.msgs...)
}

// recent returns the latest messages across everyone, oldest first.
func (s *store) recent(n int) []namedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []namedMessage
	for _, p := range s.people {
		for _, m := range p.msgs {
			all = append(all, namedMessage{Who: p.Display, Contact: p.Contact, message: m})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].At.Before(all[j].At) })
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all
}

type namedMessage struct {
	Who     string
	Contact bool
	message
}

// lastSender is who messaged most recently.
func (s *store) lastSender() (who, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return who{}, false
	}
	return s.last.who(), true
}

// normalize lowercases, folds common accents and keeps only letters,
// digits and single spaces.
func normalize(s string) string {
	var b strings.Builder
	space := true
	for _, r := range strings.ToLower(s) {
		r = fold(r)
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			space = false
		case !space:
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

var accents = map[rune]rune{
	'à': 'a', 'á': 'a', 'â': 'a', 'ã': 'a', 'ä': 'a', 'å': 'a', 'ç': 'c', 'è': 'e', 'é': 'e', 'ê': 'e', 'ë': 'e',
	'ì': 'i', 'í': 'i', 'î': 'i', 'ï': 'i', 'ñ': 'n', 'ò': 'o', 'ó': 'o', 'ô': 'o', 'õ': 'o', 'ö': 'o', 'ø': 'o',
	'ù': 'u', 'ú': 'u', 'û': 'u', 'ü': 'u', 'ý': 'y', 'ÿ': 'y',
}

func fold(r rune) rune {
	if f, ok := accents[r]; ok {
		return f
	}
	return r
}
