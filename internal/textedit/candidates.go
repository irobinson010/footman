package textedit

import "sort"

// Candidates is a cursor over the hits of one Find, for "next", "previous",
// "the second one", "the last one" and "the first one in the document"
// (ADR-0046 section 3).
//
// Two orders are kept. The announced order is nearest to the caret first (ties
// go forward), and it is what "the second one" counts in. The document order
// is what "next" and "previous" walk. The cursor starts on the nearest hit.
type Candidates struct {
	doc   []Hit // document order
	order []int // indexes into doc, nearest first
	rank  []int // rank[docIndex] = position in order
	cur   int   // current document index
}

// NewCandidates orders hits (which must be in document order, as Find returns
// them) by distance from caret. The cursor is on the nearest.
func NewCandidates(hits []Hit, caret int) *Candidates {
	c := &Candidates{doc: hits, order: make([]int, len(hits)), rank: make([]int, len(hits))}
	for i := range hits {
		c.order[i] = i
	}
	dist := func(h Hit) int {
		switch {
		case caret < h.Range.Start:
			return h.Range.Start - caret
		case caret > h.Range.End:
			return caret - h.Range.End
		}
		return 0
	}
	forward := func(h Hit) bool { return h.Range.Start >= caret }
	sort.SliceStable(c.order, func(a, b int) bool {
		ha, hb := hits[c.order[a]], hits[c.order[b]]
		if da, db := dist(ha), dist(hb); da != db {
			return da < db
		}
		return forward(ha) && !forward(hb)
	})
	for r, d := range c.order {
		c.rank[d] = r
	}
	if len(hits) > 0 {
		c.cur = c.order[0]
	}
	return c
}

// Len is the number of candidates.
func (c *Candidates) Len() int { return len(c.doc) }

// Current is the hit under the cursor.
func (c *Candidates) Current() (Hit, bool) {
	if len(c.doc) == 0 {
		return Hit{}, false
	}
	return c.doc[c.cur], true
}

// Position is the 1-based place of the current hit in the announced order.
func (c *Candidates) Position() int {
	if len(c.doc) == 0 {
		return 0
	}
	return c.rank[c.cur] + 1
}

// Announced returns the hits nearest first, the order Footman reads them in.
func (c *Candidates) Announced() []Hit {
	out := make([]Hit, len(c.order))
	for i, d := range c.order {
		out[i] = c.doc[d]
	}
	return out
}

// Document returns the hits in document order.
func (c *Candidates) Document() []Hit { return c.doc }

func (c *Candidates) move(d int) (Hit, bool) {
	if d < 0 || d >= len(c.doc) {
		return Hit{}, false
	}
	c.cur = d
	return c.doc[d], true
}

// Nth moves to the n'th hit of the announced order (1-based): "the second
// one" is Nth(2). It returns false, leaving the cursor, when n is out of range.
func (c *Candidates) Nth(n int) (Hit, bool) {
	if n < 1 || n > len(c.order) {
		return Hit{}, false
	}
	return c.move(c.order[n-1])
}

// Last moves to the last hit of the announced order, the one farthest from the
// caret ("the last one"). Use LastInDocument for "the last one in the
// document".
func (c *Candidates) Last() (Hit, bool) { return c.Nth(len(c.order)) }

// FirstInDocument moves to the first hit in document order.
func (c *Candidates) FirstInDocument() (Hit, bool) { return c.move(0) }

// LastInDocument moves to the last hit in document order.
func (c *Candidates) LastInDocument() (Hit, bool) { return c.move(len(c.doc) - 1) }

// Next moves to the following hit in document order. It does not wrap: after
// the last hit it returns false and stays, so the tool can say "that was the
// last one".
func (c *Candidates) Next() (Hit, bool) {
	if len(c.doc) == 0 {
		return Hit{}, false
	}
	return c.move(c.cur + 1)
}

// Prev moves to the preceding hit in document order, without wrapping.
func (c *Candidates) Prev() (Hit, bool) {
	if len(c.doc) == 0 {
		return Hit{}, false
	}
	return c.move(c.cur - 1)
}
