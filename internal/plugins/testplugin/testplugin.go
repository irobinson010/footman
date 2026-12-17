// Package testplugin is a tiny MCP server over stdio that the plugin host
// tests launch as a child process. It is a test fixture, not a Footman
// feature: nothing outside tests imports it.
//
// A test binary becomes the plugin when it is started with ChildFlag as its
// first argument, so the test needs no go build step. Call RunIfChild first
// thing in TestMain:
//
//	func TestMain(m *testing.M) {
//		testplugin.RunIfChild()
//		os.Exit(m.Run())
//	}
//
// and put Command(...) in a manifest's [run].command. The fixture's tools
// are listed in Tools.
//
// With Options.Footman it also calls each footman/* extension the core
// announced: the ask, tell, tell_note, job, subscribe, events and extensions
// tools make the call and report what came back.
package testplugin

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// ChildFlag is the first argument that turns a test binary into the plugin.
const ChildFlag = "--testplugin"

// Options changes how the fixture behaves. They map to flags after ChildFlag
// (see Command).
type Options struct {
	// Footman announces capabilities.experimental.footman.
	Footman bool
	// Log is a file that gets a line per start ("start <pid>"), per sleep
	// call as it begins ("sleeping") and per cancelled call ("cancelled
	// <tool>").
	Log string
	// CrashOnStart exits at once, before the handshake.
	CrashOnStart bool
	// InitDelay waits this long before answering initialize.
	InitDelay time.Duration
	// Protocol overrides the protocol version in the initialize result.
	Protocol string
	// StderrLines writes this many lines to stderr at start.
	StderrLines int
	// Paginate returns tools/list in pages of one tool.
	Paginate bool
	// NoTools makes the server answer tools/list with a method error.
	NoTools bool
}

// Command returns the [run].command that starts the fixture from the running
// test binary, with the given options as flags.
func Command(flags ...string) []string {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	return append([]string{exe, ChildFlag}, flags...)
}

// RunIfChild serves the plugin and exits when the process was started with
// ChildFlag. Otherwise it returns at once.
func RunIfChild() {
	if len(os.Args) < 2 || os.Args[1] != ChildFlag {
		return
	}
	var o Options
	fs := flag.NewFlagSet("testplugin", flag.ExitOnError)
	fs.BoolVar(&o.Footman, "footman", false, "announce the footman extension")
	fs.StringVar(&o.Log, "log", "", "log file")
	fs.BoolVar(&o.CrashOnStart, "crash-on-start", false, "exit before the handshake")
	fs.DurationVar(&o.InitDelay, "init-delay", 0, "delay before answering initialize")
	fs.StringVar(&o.Protocol, "protocol", "", "protocol version to answer with")
	fs.IntVar(&o.StderrLines, "stderr-lines", 0, "lines to write to stderr at start")
	fs.BoolVar(&o.Paginate, "paginate", false, "page tools/list")
	fs.BoolVar(&o.NoTools, "no-tools", false, "fail tools/list")
	_ = fs.Parse(os.Args[2:])
	Serve(os.Stdin, os.Stdout, os.Stderr, o)
	os.Exit(0)
}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations,omitempty"`
}

// Tools is what the fixture lists, in order.
var Tools = []ToolDef{
	{"echo", "Echo the text back.", schema(`"text":{"type":"string"}`), map[string]any{"readOnlyHint": true}},
	{"sleep", "Wait ms milliseconds, or until cancelled.", schema(`"ms":{"type":"integer"}`), nil},
	{"hang", "Never answers.", schema(``), nil},
	{"crash", "Exits the process in the middle of the call.", schema(``), map[string]any{"destructiveHint": true}},
	{"fail", "Returns a tool error.", schema(``), nil},
	{"rpcerror", "Returns a JSON-RPC error.", schema(``), nil},
	{"env", "Lists the names of the environment variables, or with name returns that variable's value.", schema(`"name":{"type":"string"}`), nil},
	{"pid", "Returns the process id.", schema(``), nil},
	{"big", "Returns n bytes of text.", schema(`"n":{"type":"integer"}`), nil},
	{"mixed", "Returns text, an image and structured content.", schema(``), nil},
	{"cwd", "Returns the working directory.", schema(``), nil},
	{"ask", "Calls footman/confirm with question (and destructive) and reports the answer.", schema(`"question":{"type":"string"},"destructive":{"type":"boolean"}`), nil},
	{"tell", "Calls footman/notify as a request with text, title and speak and reports the reply.", schema(`"text":{"type":"string"},"title":{"type":"string"},"speak":{"type":"boolean"}`), nil},
	{"tell_note", "Sends footman/notify as a notification with text and speak.", schema(`"text":{"type":"string"},"speak":{"type":"boolean"}`), nil},
	{"job", "Calls footman/job and reports the answer.", schema(``), nil},
	{"subscribe", "Calls footman/events.subscribe with events and reports the answer.", schema(`"events":{"type":"array","items":{"type":"string"}}`), nil},
	{"events", "Lists the footman/event notifications received so far.", schema(``), nil},
	{"extensions", "Lists the footman extensions the core announced in initialize.", schema(``), nil},
	{"core", "Calls the footman/* method named method with params and reports the answer.", schema(`"method":{"type":"string"},"params":{"type":"object"}`), nil},
}

func schema(props string) json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` + props + `}}`)
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
	// Result and Error make a response to a request this server sent.
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type server struct {
	o   Options
	wmu sync.Mutex
	out io.Writer

	// Requests to the core and their answers.
	callSeq    int
	waiting    map[string]chan request
	extensions []string
	events     []string

	mu      sync.Mutex
	running map[string]context.CancelFunc // request id -> cancel
	// early holds cancellations that arrived before their request was
	// registered (the request is handled on its own goroutine, so a
	// notification can overtake it); the request is cancelled on arrival.
	early map[string]bool
}

// Serve answers MCP requests on in and out until in closes.
func Serve(in io.Reader, out, errw io.Writer, o Options) {
	if o.CrashOnStart {
		os.Exit(3)
	}
	s := &server{o: o, out: out, running: map[string]context.CancelFunc{}, early: map[string]bool{}, waiting: map[string]chan request{}}
	s.logLine(fmt.Sprintf("start %d", os.Getpid()))
	for i := range o.StderrLines {
		_, _ = fmt.Fprintf(errw, "fixture says line %d\n", i+1)
	}
	var wg sync.WaitGroup
	r := bufio.NewReaderSize(in, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var req request
			if json.Unmarshal(line, &req) == nil {
				if req.Method == "tools/call" {
					wg.Add(1)
					go func() { defer wg.Done(); s.handle(req) }()
				} else {
					s.handle(req)
				}
			}
		}
		if err != nil {
			break
		}
	}
	wg.Wait()
}

func (s *server) logLine(l string) {
	if s.o.Log == "" {
		return
	}
	// Retry: a transient open failure (descriptor pressure on a loaded
	// runner) must not lose a line a test is waiting for.
	for i := 0; i < 50; i++ {
		f, err := os.OpenFile(s.o.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		_, werr := fmt.Fprintln(f, l)
		cerr := f.Close()
		if werr == nil && cerr == nil {
			return
		}
	}
}

func (s *server) send(v any) {
	b, _ := json.Marshal(v)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}

func (s *server) reply(id json.RawMessage, result any) {
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *server) fail(id json.RawMessage, code int, msg string) {
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}

// toCore sends a request to the core and waits for its answer.
func (s *server) toCore(method string, params any) request {
	s.mu.Lock()
	s.callSeq++
	id := fmt.Sprintf("core-%d", s.callSeq)
	ch := make(chan request, 1)
	s.waiting[id] = ch
	s.mu.Unlock()
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		return request{Error: &struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: -1, Message: "no answer from the core"}}
	}
}

// describe turns an answer from the core into the text a tool reports.
func describe(r request) string {
	if r.Error != nil {
		return fmt.Sprintf("error %d: %s", r.Error.Code, r.Error.Message)
	}
	return string(r.Result)
}

func (s *server) handle(req request) {
	if req.Method == "" && len(req.ID) > 0 {
		var id string
		_ = json.Unmarshal(req.ID, &id)
		s.mu.Lock()
		ch := s.waiting[id]
		delete(s.waiting, id)
		s.mu.Unlock()
		if ch != nil {
			ch <- req
		}
		return
	}
	switch req.Method {
	case "initialize":
		if s.o.InitDelay > 0 {
			time.Sleep(s.o.InitDelay)
		}
		proto := s.o.Protocol
		if proto == "" {
			proto = "2025-06-18"
		}
		var ip struct {
			Capabilities struct {
				Experimental struct {
					Footman struct {
						Extensions []string `json:"extensions"`
					} `json:"footman"`
				} `json:"experimental"`
			} `json:"capabilities"`
		}
		_ = json.Unmarshal(req.Params, &ip)
		s.mu.Lock()
		s.extensions = ip.Capabilities.Experimental.Footman.Extensions
		s.mu.Unlock()
		caps := map[string]any{"tools": map[string]any{"listChanged": false}}
		if s.o.Footman {
			caps["experimental"] = map[string]any{"footman": map[string]any{"version": 1}}
		}
		s.reply(req.ID, map[string]any{
			"protocolVersion": proto,
			"capabilities":    caps,
			"serverInfo":      map[string]any{"name": "testplugin", "version": "0.0.1"},
		})
	case "ping":
		s.reply(req.ID, map[string]any{})
	case "footman/event":
		s.mu.Lock()
		s.events = append(s.events, string(req.Params))
		s.mu.Unlock()
	case "tools/list":
		s.list(req)
	case "tools/call":
		s.call(req)
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		_ = json.Unmarshal(req.Params, &p)
		s.mu.Lock()
		cancel := s.running[string(p.RequestID)]
		if cancel == nil {
			s.early[string(p.RequestID)] = true
		}
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	default:
		if len(req.ID) > 0 {
			s.fail(req.ID, -32601, "method not found: "+req.Method)
		}
	}
}

func (s *server) list(req request) {
	if s.o.NoTools {
		s.fail(req.ID, -32601, "tools not supported")
		return
	}
	if !s.o.Paginate {
		s.reply(req.ID, map[string]any{"tools": Tools})
		return
	}
	var p struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(req.Params, &p)
	i := 0
	if p.Cursor != "" {
		_, _ = fmt.Sscanf(p.Cursor, "page-%d", &i)
	}
	res := map[string]any{"tools": Tools[i : i+1]}
	if i+1 < len(Tools) {
		res["nextCursor"] = fmt.Sprintf("page-%d", i+1)
	}
	s.reply(req.ID, res)
}

func text(t string) map[string]any { return map[string]any{"type": "text", "text": t} }

func (s *server) call(req request) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.fail(req.ID, -32602, "bad params")
		return
	}
	var args struct {
		Text string `json:"text"`
		MS   int    `json:"ms"`
		N    int    `json:"n"`
		Name string `json:"name"`

		Question    string   `json:"question"`
		Destructive bool     `json:"destructive"`
		Title       string   `json:"title"`
		Speak       bool     `json:"speak"`
		Events      []string `json:"events"`

		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	_ = json.Unmarshal(p.Arguments, &args)
	ctx, cancel := context.WithCancel(context.Background())
	key := string(req.ID)
	s.mu.Lock()
	s.running[key] = cancel
	if s.early[key] {
		delete(s.early, key)
		cancel()
	}
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.running, key)
		s.mu.Unlock()
	}()
	ok := func(parts ...map[string]any) {
		c := make([]any, len(parts))
		for i, x := range parts {
			c[i] = x
		}
		s.reply(req.ID, map[string]any{"content": c})
	}
	switch p.Name {
	case "echo":
		ok(text("echo: " + args.Text))
	case "sleep":
		s.logLine("sleeping") // the call has reached the plugin
		select {
		case <-time.After(time.Duration(args.MS) * time.Millisecond):
			ok(text("slept"))
		case <-ctx.Done():
			s.logLine("cancelled sleep")
		}
	case "hang":
		<-ctx.Done()
		s.logLine("cancelled hang")
	case "crash":
		os.Exit(7)
	case "fail":
		s.reply(req.ID, map[string]any{"content": []any{text("something went wrong")}, "isError": true})
	case "rpcerror":
		s.fail(req.ID, -32000, "the tool blew up")
	case "env":
		if args.Name != "" {
			ok(text(os.Getenv(args.Name)))
			break
		}
		var names []string
		for _, e := range os.Environ() {
			names = append(names, strings.SplitN(e, "=", 2)[0])
		}
		sort.Strings(names)
		ok(text(strings.Join(names, ",")))
	case "pid":
		ok(text(fmt.Sprint(os.Getpid())))
	case "big":
		ok(text(strings.Repeat("x", args.N)))
	case "mixed":
		s.reply(req.ID, map[string]any{
			"content":           []any{text("line one"), map[string]any{"type": "image", "data": "AAAA", "mimeType": "image/png"}, text("line two")},
			"structuredContent": map[string]any{"count": 2},
		})
	case "cwd":
		wd, _ := os.Getwd()
		ok(text(wd))
	case "ask":
		ok(text(describe(s.toCore("footman/confirm", map[string]any{"question": args.Question, "destructive": args.Destructive}))))
	case "tell":
		ok(text(describe(s.toCore("footman/notify", map[string]any{"text": args.Text, "title": args.Title, "speak": args.Speak}))))
	case "tell_note":
		s.send(map[string]any{"jsonrpc": "2.0", "method": "footman/notify", "params": map[string]any{"text": args.Text, "speak": args.Speak}})
		ok(text("sent"))
	case "job":
		ok(text(describe(s.toCore("footman/job", map[string]any{"name": "x"}))))
	case "subscribe":
		ok(text(describe(s.toCore("footman/events.subscribe", map[string]any{"events": args.Events}))))
	case "events":
		s.mu.Lock()
		ev := strings.Join(s.events, ";")
		s.mu.Unlock()
		ok(text(ev))
	case "core":
		ok(text(describe(s.toCore(args.Method, args.Params))))
	case "extensions":
		s.mu.Lock()
		ex := strings.Join(s.extensions, ",")
		s.mu.Unlock()
		ok(text(ex))
	default:
		s.fail(req.ID, -32602, "unknown tool: "+p.Name)
	}
}
