package core

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/plugins"
)

// Fast-path phrases from a plugin's [[tools]].phrases (ADR-0058). A phrase
// such as "check my email" or "read my signal messages" runs the tool without
// the AI. The tool still passes the permission gate with its own spec and
// arguments, so an Outward tool still asks and a plugin that nobody approved
// still confirms.

const (
	// maxCapture is the most words a {placeholder} swallows.
	maxCapture = 6
	// maxToolReply caps the text of a plugin result that is spoken as is.
	maxToolReply = 1200
)

var placeholderRe = regexp.MustCompile(`^\{([a-z][a-z0-9_]*)\}$`)

// phraseToken is a literal word or a {placeholder} of a phrase.
type phraseToken struct {
	word string // the normalized word, or "" for a placeholder
	arg  string // the placeholder's name
}

// parsePhrase splits a phrase into tokens. Literal words are normalized the
// way spoken text is.
func parsePhrase(phrase string) []phraseToken {
	var out []phraseToken
	for _, f := range strings.Fields(phrase) {
		if m := placeholderRe.FindStringSubmatch(f); m != nil {
			out = append(out, phraseToken{arg: m[1]})
			continue
		}
		if w := dictation.Norm(f); w != "" {
			out = append(out, phraseToken{word: w})
		}
	}
	return out
}

// matchPhrase matches the spoken words against the tokens and returns what
// each placeholder captured. A placeholder takes between one and maxCapture
// words.
func matchPhrase(tokens []phraseToken, words []string) (map[string]string, bool) {
	args := map[string]string{}
	var rec func(ti, wi int) bool
	rec = func(ti, wi int) bool {
		if ti == len(tokens) {
			return wi == len(words)
		}
		t := tokens[ti]
		if t.arg == "" {
			return wi < len(words) && words[wi] == t.word && rec(ti+1, wi+1)
		}
		for n := 1; n <= maxCapture && wi+n <= len(words); n++ {
			if rec(ti+1, wi+n) {
				args[t.arg] = strings.Join(words[wi:wi+n], " ")
				return true
			}
		}
		return false
	}
	if !rec(0, 0) {
		return nil, false
	}
	return args, true
}

// PhraseRejected says why a plugin's phrase was not registered.
type PhraseRejected struct {
	Tool, Phrase, Reason string
}

func (r PhraseRejected) String() string {
	return fmt.Sprintf("%s: phrase %q ignored: %s", r.Tool, r.Phrase, r.Reason)
}

// reservedPhrases are commands that always mean what they mean; no plugin
// phrase may be one of them or start like one.
func reservedPhrases() [][]string {
	var out [][]string
	add := func(ps ...string) {
		for _, p := range ps {
			out = append(out, dictation.NormWords(p))
		}
	}
	add(DefaultStopPhrases...)
	add(DefaultDictationStopPhrases...)
	add(ForgetPhrases...)
	add(YesPhrases...)
	add(NoPhrases...)
	add(DonePhrases...)
	add("stop", "cancel", "never mind", "start over")
	return out
}

// checkPhrase reports why a phrase may not be registered, or "". builtin are
// the rules a plugin phrase must never shadow.
func checkPhrase(tokens []phraseToken, properties map[string]bool, builtin []FastRule) string {
	if len(tokens) < 2 {
		return "a phrase needs at least two words"
	}
	var lits []string
	sample := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if t.arg != "" {
			if !properties[t.arg] {
				return fmt.Sprintf("{%s} is not an argument of the tool", t.arg)
			}
			sample = append(sample, "zebra")
			continue
		}
		lits = append(lits, t.word)
		sample = append(sample, t.word)
	}
	if len(lits) == 0 {
		return "a phrase needs a word of its own, not only placeholders"
	}
	if slices.Contains(DefaultDictateWords, lits[0]) && tokens[0].arg == "" {
		return "it starts like a dictation command"
	}
	for _, r := range reservedPhrases() {
		if len(r) > 0 && dictation.HasPrefixWords(sample, r) {
			return "it starts like a built-in command (" + strings.Join(r, " ") + ")"
		}
	}
	text := strings.Join(sample, " ")
	for _, rule := range builtin {
		if rule.Match == nil {
			continue
		}
		if _, ok := rule.Match(text); ok {
			return "a built-in command (" + rule.Name + ") already handles it"
		}
	}
	return ""
}

// schemaProperties lists the argument names a tool's schema declares.
func schemaProperties(schema json.RawMessage) map[string]bool {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	out := map[string]bool{}
	if json.Unmarshal(schema, &s) == nil {
		for k := range s.Properties {
			out[k] = true
		}
	}
	return out
}

// ToolPhraseRules makes a fast-path rule for each tool that has phrases. A
// phrase is dropped, and reported, when it is too short, names an argument the
// tool does not have, starts like dictation or a built-in command ("stop",
// "cancel everything", "yes"), or is matched by one of the builtin rules, so
// a plugin can never shadow a built-in. Put the result after the built-in
// rules: they are tried first as well.
func ToolPhraseRules(tools []plugins.Tool, builtin []FastRule) ([]FastRule, []PhraseRejected) {
	var rules []FastRule
	var rejected []PhraseRejected
	for _, tool := range tools {
		spec := tool.Spec()
		props := schemaProperties(spec.Schema)
		var all [][]phraseToken
		for _, ph := range spec.Phrases {
			toks := parsePhrase(ph)
			if why := checkPhrase(toks, props, builtin); why != "" {
				rejected = append(rejected, PhraseRejected{Tool: spec.Name, Phrase: ph, Reason: why})
				continue
			}
			all = append(all, toks)
		}
		if len(all) == 0 {
			continue
		}
		tool := tool
		rules = append(rules, FastRule{
			Name: spec.Name, Permission: spec.Permission, Tool: tool,
			Args: func(text string) (json.RawMessage, bool) {
				words := dropWords(dictation.NormWords(text), "please")
				for _, toks := range all {
					if args, ok := matchPhrase(toks, words); ok {
						b, err := json.Marshal(args)
						return b, err == nil
					}
				}
				return nil, false
			},
		})
	}
	return rules, rejected
}

// toolAction runs a plugin tool for the fast path and says its text. The
// text is someone else's words (a message, a mail), so it is not recorded and
// opens no follow-up window.
func toolAction(t plugins.Tool, args json.RawMessage) FastAction {
	return func(ctx context.Context, _ *Pipeline) (string, error) {
		res, err := t.Run(ctx, args)
		if err != nil {
			return "", err
		}
		quoteReply(ctx)
		text := strings.TrimSpace(res.Text)
		if text == "" {
			return "Done.", nil
		}
		if r := []rune(text); len(r) > maxToolReply {
			text = string(r[:maxToolReply]) + "..."
		}
		return text, nil
	}
}
