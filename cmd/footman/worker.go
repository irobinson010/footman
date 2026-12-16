package main

import (
	"path/filepath"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/jobs/claudecode"
)

// liveCfg returns a function giving the config as it is now: live after
// reloads when the daemon watches its file, else cfg.
func liveCfg(cfg *config.Config, live func() *config.Config) func() *config.Config {
	if live == nil {
		return func() *config.Config { return cfg }
	}
	return live
}

// newClaudeCodeWorker builds the claude-code worker (ADR-0089). Its worktrees
// go under the data directory, and jobs.code_edits.* are read as each job
// starts.
func newClaudeCodeWorker(cfg *config.Config, live func() *config.Config, dataDir string) *claudecode.Worker {
	now := liveCfg(cfg, live)
	return claudecode.New(claudecode.Options{
		WorktreeDir: filepath.Join(dataDir, "worktrees"),
		CodeEdits: func() claudecode.CodeEdits {
			c := now()
			return claudecode.CodeEdits{
				NewBranch: c.Bool("jobs.code_edits.new_branch"),
				ShowDiff:  c.Bool("jobs.code_edits.show_diff"),
			}
		},
	})
}
