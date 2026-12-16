// Package jobs defines the Worker and Job interfaces for long-running
// background work, and the by-name worker registry. Limit queues jobs so that
// only so many run at once (jobs.max_concurrent), and Go runs a function as a
// Job, for workers to build on. Workers live in subpackages: claudecode
// drives the Claude Code CLI (ADR-0089) and is built by the daemon, and fake,
// a scriptable worker for tests, registers itself.
package jobs
