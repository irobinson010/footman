package install

import (
	"bufio"
	"context"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/plugins/manifest"
)

// The real web search plugin's manifest goes through the install flow: it asks
// which service first (SearXNG unless the owner says otherwise), then offers
// the Brave key and the SearXNG address, and the key lands in the keychain
// (ADR-0078).
func TestRealWebSearchManifestInstallsThroughTheSettingsFlow(t *testing.T) {
	man, _, err := manifest.Load("../../../plugins/websearch")
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Setup.Command) != 2 || man.Setup.Command[1] != "setup" {
		t.Fatalf("setup = %v", man.Setup.Command)
	}
	if programPath(man) != "bin/websearch-plugin" {
		t.Errorf("program = %q", programPath(man))
	}
	text := strings.Join(Describe(man, "linux", "amd64"), "\n")
	mustContain(t, text, "any address on the internet", "Which search service", "Brave Search API key", "kept in your OS keychain", "setup step")
	if got := man.AskedKeys(); strings.Join(got, ",") != "backend,brave_api_key,searxng_url" {
		t.Errorf("asked keys = %v", got)
	}

	for _, tc := range []struct {
		name, in string
		want     map[string]string
		stored   int
	}{
		{"searxng", "\n\nhttp://localhost:8888\n", map[string]string{"FOOTMAN_CONFIG_BACKEND": "searxng", "FOOTMAN_CONFIG_SEARXNG_URL": "http://localhost:8888"}, 0},
		{"brave", "brave\nbrave-key-1234\n\n", map[string]string{"FOOTMAN_CONFIG_BACKEND": "brave", "FOOTMAN_CONFIG_BRAVE_API_KEY": "brave-key-1234"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newStore(t)
			var out strings.Builder
			a := &Asker{In: bufio.NewReader(strings.NewReader(tc.in)), Out: &out}
			stored, err := a.AskSettings(context.Background(), man, st)
			if err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if len(stored) != tc.stored || strings.Contains(out.String(), "brave-key-1234") {
				t.Errorf("stored %v; output:\n%s", stored, out.String())
			}
			cfg, err := config.Load(st.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			env, err := ConfigEnv(context.Background(), man, cfg.Plugin("websearch"), st.Secrets)
			if err != nil {
				t.Fatal(err)
			}
			got := envMap(env)
			// The settings not asked for arrive with their defaults.
			tc.want["FOOTMAN_CONFIG_SAFE_SEARCH"] = "moderate"
			tc.want["FOOTMAN_CONFIG_FETCH_PAGES"] = "true"
			if len(got) != len(tc.want) {
				t.Errorf("env = %v", got)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}
