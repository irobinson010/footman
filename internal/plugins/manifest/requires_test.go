package manifest

import (
	"strings"
	"testing"
)

const sum = "db9297789c5bbc6131df505d2f37abe43efa0b54200585f5e56b478e1cd93916"

const reqHead = "[plugin]\nid = \"a\"\nversion = \"1\"\n[run]\ncommand = [\"x\"]\n"

const reqGood = reqHead + `
[config]
host = { type = "string", required = true, prompt = "Your mail server" }

[[requires]]
name = "tool"
description = "A helper"
check = { command = ["tool", "--version"], version_regex = 'tool (\d+\.\d+\.\d+)', min_version = "1.2.0" }

[[requires.install]]
os = "linux"
arch = "amd64"
url = "https://example.com/tool-1.2.3.tar.gz"
sha256 = "` + sum + `"
binary = "bin/tool"

[[requires.install]]
os = "windows"
arch = "amd64"
url = "https://example.com/tool.exe"
sha256 = "` + sum + `"

[setup]
command = ["./bin/a", "setup"]
description = "Links your account"
`

func TestParseRequiresAndSetup(t *testing.T) {
	m, err := Parse([]byte(reqGood))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Requires) != 1 {
		t.Fatalf("requires = %+v", m.Requires)
	}
	r := m.Requires[0]
	if r.Name != "tool" || r.Check.MinVersion != "1.2.0" || len(r.Install) != 2 {
		t.Errorf("requirement = %+v", r)
	}
	s, ok := r.SourceFor("linux", "amd64")
	if !ok || s.ResolvedFormat() != "tar.gz" || s.Binary != "bin/tool" {
		t.Errorf("linux source = %+v %v", s, ok)
	}
	if w, _ := r.SourceFor("windows", "amd64"); w.ResolvedFormat() != "binary" {
		t.Errorf("windows format = %q", w.ResolvedFormat())
	}
	if _, ok := r.SourceFor("darwin", "arm64"); ok {
		t.Error("found a source for a platform that has none")
	}
	if m.Setup.Command[1] != "setup" || m.Setup.Description == "" {
		t.Errorf("setup = %+v", m.Setup)
	}
	if m.Config["host"].Prompt != "Your mail server" {
		t.Errorf("prompt = %q", m.Config["host"].Prompt)
	}
}

func TestRequiresErrors(t *testing.T) {
	src := func(req, inst string) string {
		return reqHead + "[[requires]]\n" + req + "\n[[requires.install]]\n" + inst
	}
	const okReq = `name = "tool"` + "\n" + `check = { command = ["tool", "-v"] }`
	okInst := "os = \"linux\"\narch = \"amd64\"\nurl = \"https://e.com/t.tgz\"\nsha256 = \"" + sum + "\"\nbinary = \"t\"\n"
	tests := []struct {
		name, src, want string
	}{
		{"fine", src(okReq, okInst), ""},
		{"bad name", src("name = \"a b\"\ncheck = { command = [\"a b\"] }", okInst), "program file name"},
		{"no check", src("name = \"tool\"", okInst), "check.command is required"},
		{"check names another program", src("name = \"tool\"\ncheck = { command = [\"other\"] }", okInst), "must start with"},
		{"regex without group", src(okReq[:len(okReq)-2]+`, version_regex = "x" }`, okInst), "one capture group"},
		{"bad regex", src(okReq[:len(okReq)-2]+`, version_regex = "(" }`, okInst), "version_regex"},
		{"min without regex", src(okReq[:len(okReq)-2]+`, min_version = "1.0" }`, okInst), "needs check.version_regex"},
		{"bad min", src(okReq[:len(okReq)-2]+`, version_regex = "(.*)", min_version = "new" }`, okInst), "not a version"},
		{"http url", src(okReq, strings.Replace(okInst, "https://", "http://", 1)), "must start with https://"},
		{"short hash", src(okReq, strings.Replace(okInst, sum, "abc", 1)), "64 lowercase hex"},
		{"upper hash", src(okReq, strings.Replace(okInst, sum, strings.ToUpper(sum), 1)), "64 lowercase hex"},
		{"bad os", src(okReq, strings.Replace(okInst, "linux", "plan9", 1)), "unknown os"},
		{"bad arch", src(okReq, strings.Replace(okInst, "amd64", "mips", 1)), "unknown arch"},
		{"archive without binary", src(okReq, strings.Replace(okInst, "binary = \"t\"\n", "", 1)), "path inside the archive"},
		{"binary escapes", src(okReq, strings.Replace(okInst, `"t"`, `"../t"`, 1)), "path inside the archive"},
		{"binary absolute", src(okReq, strings.Replace(okInst, `"t"`, `"/bin/t"`, 1)), "path inside the archive"},
		{"bad format", src(okReq, okInst+"format = \"rar\"\n"), "unknown format"},
		{"same platform twice", src(okReq, okInst) + "[[requires.install]]\n" + okInst, "two install sources"},
		{"unknown key", src(okReq, okInst+"mirror = \"x\"\n"), "unknown key"},
		{"duplicate requirement", src(okReq, okInst) + "[[requires]]\n" + okReq + "\n", "listed twice"},
		{"setup escapes", reqHead + "[setup]\ncommand = [\"../x\"]\n", "leaves the plugin folder"},
		{"setup empty", reqHead + "[setup]\ncommand = [\" \"]\n", "empty"},
		{"setup description alone", reqHead + "[setup]\ndescription = \"x\"\n", "needs [setup].command"},
		{"setup unknown key", reqHead + "[setup]\ncommand = [\"x\"]\ninteractive = true\n", "unknown key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestEnvName(t *testing.T) {
	for in, want := range map[string]string{
		"host":         "FOOTMAN_CONFIG_HOST",
		"api_token":    "FOOTMAN_CONFIG_API_TOKEN",
		"smtp.host":    "FOOTMAN_CONFIG_SMTP_HOST",
		"imap-server":  "FOOTMAN_CONFIG_IMAP_SERVER",
		"a.b-c_d9":     "FOOTMAN_CONFIG_A_B_C_D9",
		"mixedCaseKey": "FOOTMAN_CONFIG_MIXEDCASEKEY",
	} {
		if got := EnvName(in); got != want {
			t.Errorf("EnvName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		v, floor string
		want     bool
	}{
		{"0.14.10", "0.13.0", true},
		{"0.13.0", "0.13.0", true},
		{"0.9.9", "0.13.0", false},
		{"1.0", "0.13.5", true},
		{"junk", "1.0", false},
	} {
		if got := VersionAtLeast(tc.v, tc.floor); got != tc.want {
			t.Errorf("VersionAtLeast(%q, %q) = %v", tc.v, tc.floor, got)
		}
	}
}
