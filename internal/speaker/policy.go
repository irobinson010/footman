package speaker

import "github.com/irobinson010/footman/internal/plugins"

// Verdict is what a voice may do with one request.
type Verdict int

// Verdicts.
const (
	// Allow: go on, through the usual permission gate.
	Allow Verdict = iota
	// Refuse: say no, with a short line.
	Refuse
	// Ignore: do nothing and say nothing (owner-only mode).
	Ignore
)

// Decide says what who may do in mode with a request at level; sensitive
// marks requests that change security or hand work on (settings changes,
// running commands, a worker task, unapproved plugin tools). Stop, cancel
// and quiet are the caller's to let through first: they always work.
//
//   - Every voice with mode off, and the owner: Allow.
//   - A guest, and an unverified voice (too short to tell): Read and
//     non-sensitive Act; the rest is refused.
//   - An unknown voice, and one that could not be checked (Failed): Read
//     only in limit mode; ignored in owner-only.
func Decide(mode Mode, who Who, level plugins.Permission, sensitive bool) Verdict {
	if mode == ModeOff || mode == "" {
		return Allow
	}
	switch who {
	case Owner:
		return Allow
	case Guest, Unverified:
		if level == plugins.Read || (level == plugins.Act && !sensitive) {
			return Allow
		}
		return Refuse
	}
	// Unknown, Failed, and anything else: fail closed.
	if mode == ModeOwnerOnly {
		return Ignore
	}
	if level == plugins.Read && !sensitive {
		return Allow
	}
	return Refuse
}
