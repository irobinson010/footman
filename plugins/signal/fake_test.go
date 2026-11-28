package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests use the test binary itself as signal-cli: when SIGNAL_FAKE_CLI
// names a scenario file, TestMain plays a scripted signal-cli in JSON-RPC
// mode instead of running tests. No Signal account, no network, no real
// signal-cli.
const (
	fakeEnv  = "SIGNAL_FAKE_CLI"
	childArg = "--signal-plugin-child"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == childArg {
		// The plugin itself, started by the host test. Its own signal-cli
		// is this binary again, with the scenario in the environment.
		if err := run(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "signal plugin:", err)
			os.Exit(1)
		}
		return
	}
	if p := os.Getenv(fakeEnv); p != "" {
		runFakeCLI(p)
		return
	}
	os.Exit(m.Run())
}

// scenario scripts the fake signal-cli.
type scenario struct {
	Contacts []map[string]any `json:"contacts"`
	// Backlog is envelopes delivered as soon as it starts.
	Backlog []map[string]any `json:"backlog"`
	// PushOn maps a method to envelopes delivered just before it is answered.
	PushOn map[string][]map[string]any `json:"push_on"`
	// SendType is the result type of every send (default SUCCESS).
	SendType string `json:"send_type"`
	// CrashOn exits without answering the first time this method arrives.
	CrashOn string `json:"crash_on"`
	// ExitAtStart exits at once with this code, after StderrAtStart.
	ExitAtStart   int    `json:"exit_at_start"`
	StderrAtStart string `json:"stderr_at_start"`
	// Log is a file that gets one JSON line per start and per request.
	Log string `json:"log"`
}

func notification(env map[string]any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "receive", "params": map[string]any{"envelope": env}})
	return string(b)
}

func runFakeCLI(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake signal-cli:", err)
		os.Exit(2)
	}
	var sc scenario
	if err := json.Unmarshal(raw, &sc); err != nil {
		fmt.Fprintln(os.Stderr, "fake signal-cli:", err)
		os.Exit(2)
	}
	logf := func(v any) {
		if sc.Log == "" {
			return
		}
		f, err := os.OpenFile(sc.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		b, _ := json.Marshal(v)
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()
	}
	logf(map[string]any{"start": os.Args[1:]})
	if sc.ExitAtStart != 0 {
		fmt.Fprintln(os.Stderr, sc.StderrAtStart)
		os.Exit(sc.ExitAtStart)
	}
	out := bufio.NewWriter(os.Stdout)
	emit := func(s string) {
		_, _ = out.WriteString(s + "\n")
		_ = out.Flush()
	}
	for _, e := range sc.Backlog {
		emit(notification(e))
	}
	marker := path + ".crashed"
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	for in.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &req) != nil {
			continue
		}
		logf(map[string]any{"method": req.Method, "params": req.Params})
		if sc.CrashOn == req.Method {
			if _, err := os.Stat(marker); err != nil {
				_ = os.WriteFile(marker, nil, 0o600)
				os.Exit(3)
			}
		}
		for _, e := range sc.PushOn[req.Method] {
			emit(notification(e))
		}
		reply := func(result any) {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
			emit(string(b))
		}
		switch req.Method {
		case "listContacts":
			reply(sc.Contacts)
		case "send":
			typ := sc.SendType
			if typ == "" {
				typ = "SUCCESS"
			}
			reply(map[string]any{"timestamp": 1700000000000, "results": []map[string]any{{"type": typ}}})
		default:
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "Method not implemented: " + req.Method}})
			emit(string(b))
		}
	}
}

// Fixture people. Names and numbers are made up.
var (
	sam  = map[string]any{"number": "+15550101", "uuid": "11111111-1111-4111-8111-111111111101", "name": "Sam Lee", "givenName": "Sam", "familyName": "Lee"}
	kate = map[string]any{"number": "+15550102", "uuid": "11111111-1111-4111-8111-111111111102", "name": "Kate Park", "givenName": "Kate", "familyName": "Park"}
	ellW = map[string]any{"number": "+15550103", "uuid": "11111111-1111-4111-8111-111111111103", "name": "Kate Wong", "givenName": "Kate", "familyName": "Wong"}
	noah = map[string]any{"number": "+15550104", "uuid": "11111111-1111-4111-8111-111111111104", "name": "", "profile": map[string]any{"givenName": "Noah", "familyName": "Ng"}}
	blkd = map[string]any{"number": "+15550105", "uuid": "11111111-1111-4111-8111-111111111105", "name": "Blocked Bob", "isBlocked": true}
)

// incoming is an envelope for a text from a number.
func incoming(number, uuid, profileName, text string, ts int64) map[string]any {
	return map[string]any{
		"sourceNumber": number, "sourceUuid": uuid, "sourceName": profileName, "timestamp": ts,
		"dataMessage": map[string]any{"timestamp": ts, "message": text},
	}
}

// rig runs the app against the fake signal-cli.
type rig struct {
	t     *testing.T
	app   *app
	log   string
	srv   *server
	notes syncBuf
}

func newRig(t *testing.T, sc scenario) *rig {
	t.Helper()
	dir := t.TempDir()
	sc.Log = filepath.Join(dir, "log")
	spath := writeScenario(t, dir, sc)
	t.Setenv(fakeEnv, spath)
	t.Setenv("GORACE", "atexit_sleep_ms=0") // the race detector otherwise delays every child exit by a second
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, log: sc.Log}
	st := &store{}
	r.srv = &server{notifyOn: true, hasNotify: true, out: &r.notes}
	c := newCLI(cliConfig{Path: exe, DataDir: filepath.Join(dir, "data"), Account: "+15550100", CallTimeout: 10 * time.Second}, func(p json.RawMessage) {
		if from, in := st.ingest(p); in {
			r.srv.announce(from)
		}
	})
	t.Cleanup(c.Close)
	r.app = &app{cli: c, st: st, self: "+15550100", now: time.Now}
	return r
}

// syncBuf collects what the server writes.

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(b)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func writeScenario(t *testing.T, dir string, sc scenario) string {
	t.Helper()
	b, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "scenario.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// tool calls a tool with args given as a JSON string.
func (r *rig) tool(name, args string) toolResult {
	r.t.Helper()
	return r.app.call(context.Background(), name, json.RawMessage(args))
}

// requests returns the logged requests of the given method.
func (r *rig) requests(method string) []map[string]any {
	r.t.Helper()
	f, err := os.Open(r.log)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Method == method {
			out = append(out, e.Params)
		}
	}
	return out
}

func (r *rig) starts() [][]string {
	r.t.Helper()
	f, err := os.Open(r.log)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out [][]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e struct {
			Start []string `json:"start"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Start != nil {
			out = append(out, e.Start)
		}
	}
	return out
}

func mustExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func mustContain(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%q does not contain %q", got, w)
		}
	}
}
