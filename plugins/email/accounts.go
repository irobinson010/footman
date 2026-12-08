package main

import (
	"fmt"
	"net/mail"
	"strings"
	"sync"
	"time"
)

// account is one mailbox at run time: its settings, its one lazily opened
// IMAP connection, its sender and its own list of correspondents. A name
// known in one account says nothing about another (ADR-0074).
type account struct {
	name string
	slug string
	cfg  Config
	mb   *mailbox
	send sender
	// err is why the account cannot be used; the others still work.
	err error

	mu     sync.Mutex
	pool   []person
	poolAt time.Time
}

// newAccount wires an Account to its servers. The mailbox connects on first
// use, so an account nobody asks about never opens a connection.
func newAccount(a Account, det *detector, logf func(string, ...any)) *account {
	src := &serverSource{cfg: a.Config, det: det}
	return &account{
		name: a.Name, slug: a.Slug, cfg: a.Config, err: a.Err,
		mb:   newMailbox(a.Config, src, logf),
		send: &smtpSender{cfg: a.Config, src: src, logf: logf},
	}
}

func (c *account) from() mail.Address {
	return mail.Address{Name: c.cfg.DisplayName, Address: c.cfg.Address}
}

// usable says why the account cannot be used, in words for the AI.
func (c *account) usable() error {
	if c.err != nil {
		return fmt.Errorf("the email account %q is not set up: %v", c.name, c.err)
	}
	return nil
}

func (a *app) multi() bool { return len(a.accounts) > 1 }

func (a *app) mainAccount() *account { return a.accounts[0] }

func (a *app) accountNames() string {
	var names []string
	for _, c := range a.accounts {
		names = append(names, c.name)
	}
	return strings.Join(names, ", ")
}

// idFor is the id shown to the AI. With one account it is the plain id (so
// nothing changes for an owner who has only one); with several it starts
// with the account's slug and "~", so an id says which mailbox it is in.
func (a *app) idFor(c *account, id string) string {
	if !a.multi() {
		return id
	}
	return c.slug + "~" + id
}

// splitID finds the account an id belongs to. An id with no known prefix is
// returned as it is, with a nil account.
func (a *app) splitID(id string) (*account, string) {
	if pre, rest, ok := strings.Cut(id, "~"); ok {
		for _, c := range a.accounts {
			if c.slug == pre {
				return c, rest
			}
		}
	}
	return nil, id
}

// genericAccountWords are what people add after the account's name.
var genericAccountWords = map[string]bool{"email": true, "emails": true, "mail": true, "account": true, "inbox": true, "my": true, "the": true}

// pickAccount finds the account the owner named. An empty name is the main
// account. Reading accepts a near match when only one account fits;
// sending (strict) needs the name as it was set, so the name read back in
// the confirmation is one the owner said. Nothing is guessed: no match, two
// matches and a near miss come back as errors for the AI to turn into a
// question.
func (a *app) pickAccount(spoken string, strict bool) (*account, error) {
	spoken = strings.TrimSpace(spoken)
	var words []string
	for _, w := range strings.Fields(normalize(spoken)) {
		if !genericAccountWords[w] {
			words = append(words, w)
		}
	}
	if len(words) == 0 && !strings.Contains(spoken, "@") {
		return a.mainAccount(), nil
	}
	if strings.Contains(spoken, "@") {
		for _, c := range a.accounts {
			if strings.EqualFold(c.cfg.Address, spoken) {
				return c, nil
			}
		}
	}
	say := strings.Join(words, " ")
	var pool []person
	byName := map[string]*account{}
	for i, c := range a.accounts {
		p := person{Display: c.name, Names: []string{c.name}}
		if i == 0 {
			p.Names = append(p.Names, mainAccountName)
		}
		pool = append(pool, p)
		byName[c.name] = c
	}
	best, tier := candidates(say, pool, false)
	switch {
	case len(best) == 0:
		return nil, fmt.Errorf("there is no email account called %q. The accounts are: %s. Ask the user which one they mean, then call again. Nothing was done", clean(spoken, 60), a.accountNames())
	case len(best) > 1:
		var names []string
		for _, p := range best {
			names = append(names, p.Display)
		}
		return nil, fmt.Errorf("more than one email account fits %q: %s. Ask the user which one they mean, then call again with its exact name. Nothing was done", clean(spoken, 60), strings.Join(names, ", "))
	case strict && tier > tierWords:
		return nil, fmt.Errorf("no email account is called %q exactly; the closest is %q. Ask the user whether they mean %s, then call again with %q. Nothing was sent", clean(spoken, 60), best[0].Display, best[0].Display, best[0].Display)
	}
	return byName[best[0].Display], nil
}

// accountNote is added to the tool descriptions when there is more than one
// account, so the AI knows the names and that a send must name its account.
func (a *app) accountNote() string {
	if !a.multi() {
		return ""
	}
	return fmt.Sprintf(" The user has %d email accounts: %s (%s is the main one, used when none is named). Pass account with the name the user said.",
		len(a.accounts), a.accountNames(), a.mainAccount().name)
}
