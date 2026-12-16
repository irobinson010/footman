package main

import (
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

func TestSystemContextFollowsPolicy(t *testing.T) {
	facts := platform.SystemFacts{OS: "Linux", Distro: "Ubuntu 24.04 LTS"}
	for _, tc := range []struct {
		name, toml string
		want       bool
	}{
		{"default is on", ``, true},
		{"cloud turned off", "[context]\ncloud = []\n", false},
		{"cloud all", "[context]\ncloud = [\"all\"]\n", true},
		{"cloud other items only", "[context]\ncloud = [\"clipboard\"]\n", false},
		{"local off does not matter to claude", "[context]\nlocal = []\n", true},
		{"local provider follows local", "[ai]\nprovider = \"ollama\"\n[context]\nlocal = []\ncloud = [\"system\"]\n", false},
		{"lm studio on this computer follows local", "[ai]\nprovider = \"lmstudio\"\n[context]\nlocal = []\ncloud = [\"system\"]\n", false},
		{"openai follows cloud", "[ai]\nprovider = \"openai\"\n[context]\nlocal = []\ncloud = [\"system\"]\n", true},
		{"ollama found by name follows cloud", "[ai]\nprovider = \"ollama\"\n[ai.providers.ollama]\nurl = \"http://gpu-box.lan:11434\"\n[context]\nlocal = []\ncloud = [\"system\"]\n", true},
		{"ollama by name is local when offline", "[ai]\nmode = \"offline\"\nprovider = \"ollama\"\n[ai.providers.ollama]\nurl = \"http://gpu-box.lan:11434\"\n[context]\nlocal = []\ncloud = [\"system\"]\n", false},
		{"claude is never local", "[ai]\nmode = \"offline\"\n[context]\nlocal = []\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Parse([]byte(tc.toml))
			if err != nil {
				t.Fatal(err)
			}
			got := systemContext(cfg, facts)
			if (got != "") != tc.want || (tc.want && !strings.Contains(got, "Ubuntu 24.04 LTS")) {
				t.Errorf("systemContext = %q, want on=%v", got, tc.want)
			}
		})
	}
}

// user.location reaches the AI's system block when set, follows the same
// context policy as the rest of it, and is absent when empty.
func TestSystemContextCarriesLocation(t *testing.T) {
	facts := platform.SystemFacts{OS: "Linux", Distro: "Ubuntu 24.04 LTS"}
	for _, tc := range []struct {
		name, toml string
		want       bool
	}{
		{"set", "[user]\nlocation = \"Raleigh\"\n", true},
		{"unset", ``, false},
		{"set but system context off", "[user]\nlocation = \"Raleigh\"\n[context]\ncloud = []\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Parse([]byte(tc.toml))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(systemContext(cfg, facts), "Raleigh"); got != tc.want {
				t.Errorf("location in context = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMachineFacts(t *testing.T) {
	p, err := pfake.New(registry.Map{"root": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	logf := func(string, ...any) {}
	// The fake knows nothing: the portable basics stand in.
	if f := machineFacts(t.Context(), p, logf); f.OS == "" || f.Arch == "" {
		t.Errorf("basic facts = %+v", f)
	}
	p.Sys = platform.SystemFacts{OS: "Linux", Distro: "Test OS 1"}
	if f := machineFacts(t.Context(), p, logf); f.Distro != "Test OS 1" {
		t.Errorf("facts = %+v, want the platform's", f)
	}
}

func TestLateFactsWaitsForTheDesktop(t *testing.T) {
	l := &lateFacts{f: platform.SystemFacts{OS: "Linux"}}
	calls := 0
	collect := func() platform.SystemFacts {
		calls++
		if calls < 3 {
			return platform.SystemFacts{OS: "Linux"}
		}
		return platform.SystemFacts{OS: "Linux", Desktop: "KDE", Session: "wayland"}
	}
	var got []platform.SystemFacts
	l.watch(t.Context(), time.Millisecond, time.Minute, collect, func(f platform.SystemFacts) { got = append(got, f) })
	if calls != 3 || len(got) != 1 || got[0].Desktop != "KDE" || l.get().Session != "wayland" {
		t.Errorf("calls %d, found %+v, kept %+v", calls, got, l.get())
	}
}

func TestLateFactsGivesUp(t *testing.T) {
	l := &lateFacts{}
	found := false
	l.watch(t.Context(), time.Millisecond, 20*time.Millisecond, func() platform.SystemFacts { return platform.SystemFacts{} },
		func(platform.SystemFacts) { found = true })
	if found {
		t.Error("found facts that were never there")
	}
}
