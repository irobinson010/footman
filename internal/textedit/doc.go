// Package textedit is the pure-Go text core behind hands-free editing
// (ADR-0046 section 3): "replace brown with red", "the second one", "delete
// this sentence". It does no I/O and knows nothing about AT-SPI; the
// handsfree tools read text through platform.Accessibility, hand it here, and
// turn the answers back into selections and edits.
//
// All offsets are Unicode code points (runes) counted from 0 and ranges are
// half open, exactly as in internal/platform. Callers whose backend counts in
// other units convert with the helpers in platform/offsets.go.
//
// The flow for a command is:
//
//	buf := textedit.NewBuffer(elementTexts, textedit.BufferOpts{})
//	res := textedit.Find(buf, "brown", textedit.Opts{})   // tiered search
//	c   := textedit.NewCandidates(res.Hits, caret)        // nearest first
//	hit, _ := c.Nth(2)                                    // "the second one"
//	p, err := textedit.Plan(buf, textedit.Intent{Op: textedit.OpReplace,
//	        Target: hit.Range, Text: "red"}, textedit.PlanOpts{})
//
// and "this sentence" is buf.Segment(textedit.Sentence, caret).
//
// Sentence segmentation is implemented here (golang.org/x/text has none): the
// Unicode terminators plus an abbreviation list, see segment.go. The phonetic
// key is classic Metaphone, see phonetic.go. A single Buffer is not safe for
// concurrent use (segment results are cached lazily); a Buffer is built for
// one command and dropped.
package textedit
