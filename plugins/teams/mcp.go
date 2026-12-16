package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
)

// version is the plugin's version, also in footman.toml.
const version = "0.1.0"

// supportedProtocols are the MCP protocol versions this server can speak,
// newest first.
var supportedProtocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// errNotOffered is a footman/* method the core did not offer.
var errNotOffered = errors.New("not offered by this Footman")

// core is what the plugin asks of Footman over its own stdio: the footman/*
// extensions (ADR-0058, ADR-0087).
type core interface {
	// has reports whether the core's handshake offered method.
	has(method string) bool
	// call sends a request and decodes its answer into out.
	call(ctx context.Context, method string, params, out any) error
	// notify shows (and, with speak, may say) a notice.
	notify(text string, speak bool)
}

// server is a minimal MCP server over line-delimited JSON-RPC that can also
// send requests to the core.
type server struct {
	app *app
	out io.Writer

	wmu sync.Mutex

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	exts    []string
	seq     int
	waiting map[string]chan rpcMessage
}

// rpcMessage is any JSON-RPC message: a request, a notification or an answer.
type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (s *server) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, _ = s.out.Write(append(b, '\n')) // a closed pipe means the host is gone
}

func (s *server) reply(id json.RawMessage, result any) {
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *server) fail(id json.RawMessage, code int, msg string) {
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}

func (s *server) has(method string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.exts, method)
}

// call sends a request to the core and waits for its answer.
func (s *server) call(ctx context.Context, method string, params, out any) error {
	if !s.has(method) {
		return errNotOffered
	}
	s.mu.Lock()
	s.seq++
	id := "teams-" + strconv.Itoa(s.seq)
	ch := make(chan rpcMessage, 1)
	if s.waiting == nil {
		s.waiting = map[string]chan rpcMessage{}
	}
	s.waiting[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiting, id)
		s.mu.Unlock()
	}()
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case m := <-ch:
		if m.Error != nil {
			return fmt.Errorf("%s: %s (%d)", method, m.Error.Message, m.Error.Code)
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(m.Result, out)
	}
}

// notify sends footman/notify as a notification: shown, and spoken when
// asked and Footman finds a good moment.
func (s *server) notify(text string, speak bool) {
	if !s.has(methodNotify) {
		return
	}
	s.send(map[string]any{"jsonrpc": "2.0", "method": methodNotify, "params": map[string]any{"text": text, "title": "Teams", "speak": speak}})
}

// serve reads messages until in ends.
func (s *server) serve(ctx context.Context, in io.Reader) error {
	r := bufio.NewReaderSize(in, 64<<10)
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel() // runs first: calls still in flight when stdin closes are cancelled
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var m rpcMessage
			if json.Unmarshal(line, &m) == nil {
				s.dispatch(ctx, &wg, m)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *server) dispatch(ctx context.Context, wg *sync.WaitGroup, req rpcMessage) {
	isCall := len(req.ID) > 0 && string(req.ID) != "null"
	if req.Method == "" {
		// An answer to one of our requests.
		var id string
		if isCall && json.Unmarshal(req.ID, &id) == nil {
			s.mu.Lock()
			ch := s.waiting[id]
			s.mu.Unlock()
			if ch != nil {
				// A second answer to the same id is dropped rather than
				// blocking the read loop.
				select {
				case ch <- req:
				default:
				}
			}
		}
		return
	}
	switch req.Method {
	case "initialize":
		s.initialize(req)
	case "notifications/initialized":
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(req.Params, &p) == nil {
			s.mu.Lock()
			cancel := s.cancels[string(p.RequestID)]
			s.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		}
	case "ping":
		if isCall {
			s.reply(req.ID, map[string]any{})
		}
	case "tools/list":
		if isCall {
			s.reply(req.ID, map[string]any{"tools": listTools()})
		}
	case "tools/call":
		if !isCall {
			return
		}
		// A call can take seconds (Microsoft may be slow, or ask to wait),
		// and may wait for the core, so it runs apart from the read loop.
		cctx, cancel := context.WithCancel(ctx)
		key := string(req.ID)
		s.mu.Lock()
		if s.cancels == nil {
			s.cancels = map[string]context.CancelFunc{}
		}
		s.cancels[key] = cancel
		s.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				cancel()
				s.mu.Lock()
				delete(s.cancels, key)
				s.mu.Unlock()
			}()
			s.callTool(cctx, req)
		}()
	default:
		if isCall {
			s.fail(req.ID, -32601, "method not found: "+req.Method)
		}
	}
}

func (s *server) initialize(req rpcMessage) {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Experimental struct {
				Footman struct {
					Extensions []string `json:"extensions"`
				} `json:"footman"`
			} `json:"experimental"`
		} `json:"capabilities"`
	}
	_ = json.Unmarshal(req.Params, &p) // a bad handshake falls back to defaults
	proto := supportedProtocols[0]
	if slices.Contains(supportedProtocols, p.ProtocolVersion) {
		proto = p.ProtocolVersion
	}
	s.mu.Lock()
	s.exts = slices.Clone(p.Capabilities.Experimental.Footman.Extensions)
	s.mu.Unlock()
	s.reply(req.ID, map[string]any{
		"protocolVersion": proto,
		"capabilities": map[string]any{
			"tools":        map[string]any{},
			"experimental": map[string]any{"footman": map[string]any{"version": 1}},
		},
		"serverInfo": map[string]any{"name": "teams", "version": version},
	})
}

func listTools() []map[string]any {
	var out []map[string]any
	for _, t := range toolDefs {
		ann := map[string]any{"readOnlyHint": t.Level == "read", "openWorldHint": t.Level == "outward"}
		out = append(out, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema, "annotations": ann})
	}
	return out
}

func (s *server) callTool(ctx context.Context, req rpcMessage) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.fail(req.ID, -32602, "invalid params")
		return
	}
	if !slices.ContainsFunc(toolDefs, func(t toolDef) bool { return t.Name == p.Name }) {
		s.fail(req.ID, -32602, "unknown tool: "+p.Name)
		return
	}
	res := s.app.call(ctx, p.Name, p.Arguments)
	s.reply(req.ID, map[string]any{
		"content": []map[string]any{{"type": "text", "text": res.Text}},
		"isError": res.Err,
	})
}
