package textedit

import (
	"strings"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
)

// Tier says how a hit was matched. Lower is stricter; Find stops at the first
// tier that has any hit.
type Tier int

const (
	// TierExact is an exact whole-word match after normalizing case,
	// whitespace, punctuation, quotes and hyphens.
	TierExact Tier = 1
	// TierSpeech is the speech-tolerant match: number words equal digits,
	// accents fold, and words with the same phonetic key are equal.
	TierSpeech Tier = 2
	// TierFuzzy is an edit distance of up to one per five characters of the
	// query (minimum query length four). A mutating command must not apply a
	// TierFuzzy hit without a spoken yes.
	TierFuzzy Tier = 3
)

// Opts configures Find. The zero value is the default: whole-word matching,
// all three tiers.
type Opts struct {
	// Substring allows a TierExact hit inside a word ("cat" in "category").
	// Off by default; the speech and fuzzy tiers are always whole-word.
	Substring bool
	// MaxTier stops the search after this tier; 0 means TierFuzzy. A caller
	// that must never see a fuzzy hit passes TierSpeech.
	MaxTier Tier
	// Limit stops after this many hits; 0 means no limit.
	Limit int
}

// Hit is one match.
type Hit struct {
	// Range is the matched text in buffer offsets.
	Range platform.TextRange
	// Tier is the tier that matched.
	Tier Tier
	// Distance is the edit distance for TierFuzzy hits, else 0.
	Distance int
	// Text is the matched text as written in the buffer.
	Text string
}

// Result is the outcome of Find.
type Result struct {
	// Tier is the tier all Hits came from; 0 when there are none.
	Tier Tier
	// Hits are in document order.
	Hits []Hit
}

// Find searches buf for query in tiers (ADR-0046 section 3) and returns the
// hits of the first tier that has any, in document order. Matches never start
// or end inside a word unless Opts.Substring is set. A query with no letters
// or digits finds nothing.
func Find(buf *Buffer, query string, opts Opts) Result {
	qtoks := Tokenize(query)
	if len(qtoks) == 0 || buf.Len() == 0 {
		return Result{}
	}
	maxTier := opts.MaxTier
	if maxTier == 0 || maxTier > TierFuzzy {
		maxTier = TierFuzzy
	}
	toks := buf.tokens()
	for tier := TierExact; tier <= maxTier; tier++ {
		var hits []Hit
		switch tier {
		case TierExact:
			hits = findExact(buf, toks, qtoks, opts)
		case TierSpeech:
			hits = findSpeech(buf, toks, qtoks, opts)
		default:
			hits = findFuzzy(buf, toks, qtoks, opts)
		}
		if len(hits) > 0 {
			return Result{Tier: tier, Hits: hits}
		}
	}
	return Result{}
}

func (b *Buffer) hit(start, end int, tier Tier, dist int) Hit {
	return Hit{Range: platform.TextRange{Start: start, End: end}, Tier: tier, Distance: dist,
		Text: string(b.runes[start:end])}
}

func findExact(buf *Buffer, toks, q []Token, opts Opts) []Hit {
	var hits []Hit
	if opts.Substring {
		nb, nq := normalizeRunes(buf.runes), Normalize(joinTokens(q))
		for from := 0; from <= len(nb.runes)-len(nq.runes); from++ {
			if !runesHavePrefix(nb.runes[from:], nq.runes) {
				continue
			}
			if s, e, ok := nb.Source(from, from+len(nq.runes)); ok {
				hits = append(hits, buf.hit(s, e, TierExact, 0))
				if opts.Limit > 0 && len(hits) >= opts.Limit {
					break
				}
				from += len(nq.runes) - 1
			}
		}
		return hits
	}
	return scan(buf, toks, len(q), TierExact, opts.Limit, func(i int) bool {
		for j := range q {
			if toks[i+j].Text != q[j].Text {
				return false
			}
		}
		return true
	})
}

func runesHavePrefix(a, p []rune) bool {
	if len(a) < len(p) {
		return false
	}
	for i := range p {
		if a[i] != p[i] {
			return false
		}
	}
	return true
}

func joinTokens(t []Token) string {
	parts := make([]string, len(t))
	for i := range t {
		parts[i] = t[i].Text
	}
	return strings.Join(parts, " ")
}

// scan slides a window of n tokens over toks, skipping overlaps with an
// earlier hit. match(i) tests the window starting at token i.
func scan(buf *Buffer, toks []Token, n int, tier Tier, limit int, match func(i int) bool) []Hit {
	var hits []Hit
	for i := 0; i+n <= len(toks); i++ {
		if match(i) {
			hits = append(hits, buf.hit(toks[i].Start, toks[i+n-1].End, tier, 0))
			if limit > 0 && len(hits) >= limit {
				break
			}
			i += n - 1
		}
	}
	return hits
}

// ptok is a token prepared for the second and third tier.
type ptok struct {
	Token
	fold, key string
}

func prepare(toks []Token) []ptok {
	merged := mergeNumbers(toks)
	out := make([]ptok, len(merged))
	for i, t := range merged {
		p := ptok{Token: t, fold: fold(t.Text)}
		if isAlpha(p.fold) && len(p.fold) >= 3 {
			p.key = PhoneticKey(p.fold)
		}
		out[i] = p
	}
	return out
}

func isAlpha(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return s != ""
}

func findSpeech(buf *Buffer, toks, q []Token, opts Opts) []Hit {
	pt, pq := prepare(toks), prepare(q)
	flat := make([]Token, len(pt))
	for i := range pt {
		flat[i] = pt[i].Token
	}
	return scan(buf, flat, len(pq), TierSpeech, opts.Limit, func(i int) bool {
		for j := range pq {
			a, b := pt[i+j], pq[j]
			if a.fold != b.fold && (a.key == "" || a.key != b.key) {
				return false
			}
		}
		return true
	})
}

func findFuzzy(buf *Buffer, toks, q []Token, opts Opts) []Hit {
	pt, pq := prepare(toks), prepare(q)
	qs := make([]string, len(pq))
	for i := range pq {
		qs[i] = pq[i].fold
	}
	query := strings.Join(qs, " ")
	qlen := len([]rune(query))
	if qlen < 4 {
		return nil
	}
	maxDist := max(1, qlen/5)
	n := len(pq)
	var hits []Hit
	words := make([]string, n)
	for i := 0; i+n <= len(pt); i++ {
		for j := 0; j < n; j++ {
			words[j] = pt[i+j].fold
		}
		cand := strings.Join(words, " ")
		if d := len([]rune(cand)) - qlen; d > maxDist || -d > maxDist {
			continue
		}
		if d := editDistance([]rune(query), []rune(cand)); d > 0 && d <= maxDist {
			hits = append(hits, buf.hit(pt[i].Start, pt[i+n-1].End, TierFuzzy, d))
			if opts.Limit > 0 && len(hits) >= opts.Limit {
				break
			}
			i += n - 1
		}
	}
	return hits
}

// editDistance is the optimal-string-alignment distance (Levenshtein plus
// adjacent transposition, so "recieve" is one edit from "receive"). //nolint:misspell // deliberate typo
func editDistance(a, b []rune) int {
	prev2 := make([]int, len(b)+1)
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			v := min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				v = min(v, prev2[j-2]+1)
			}
			cur[j] = v
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}
