// Package commands runs shell commands for the owner (ADR-0076): the policy
// that decides whether a command may run without asking, with a spoken yes,
// or only with a click, and a runner that executes one command with a
// timeout, no stdin, a scrubbed environment and a capped output, killing its
// whole process group when it is stopped.
//
// It is not a sandbox. The confirmation that shows the exact command line is
// the safety boundary; the classification only decides which commands may
// skip it or be answered by voice, and it errs towards asking.
package commands
