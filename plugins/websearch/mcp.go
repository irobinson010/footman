package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
)

// version is the plugin's version, also in footman.toml.
const version = "0.1.0"

// supportedProtocols are the MCP protocol versions this server can speak,
// newest first.
var supportedProtocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// server is a minimal MCP server over line-delimited JSON-RPC.
type server struct {
	app *app
	out io.Writer

	wmu sync.Mutex

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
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

// serve reads requests until in ends.
func (s *server) serve(ctx context.Context, in io.Reader) error {
	r := bufio.NewReaderSize(in, 64<<10)
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel() // runs first: calls still in flight when stdin closes are cancelled
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var req request
			if json.Unmarshal(line, &req) == nil && req.Method != "" {
				s.dispatch(ctx, &wg, req)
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

func (s *server) dispatch(ctx context.Context, wg *sync.WaitGroup, req request) {
	isCall := len(req.ID) > 0 && string(req.ID) != "null"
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
			s.reply(req.ID, map[string]any{"tools": s.listTools()})
		}
	case "tools/call":
		if !isCall {
			return
		}
		// A call can take seconds (the search service or the page may be
		// slow), and the host may cancel it, so it runs apart from the read
		// loop.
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

func (s *server) initialize(req request) {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(req.Params, &p) // a bad handshake falls back to defaults
	proto := supportedProtocols[0]
	if slices.Contains(supportedProtocols, p.ProtocolVersion) {
		proto = p.ProtocolVersion
	}
	s.reply(req.ID, map[string]any{
		"protocolVersion": proto,
		"capabilities": map[string]any{
			"tools":        map[string]any{},
			"experimental": map[string]any{"footman": map[string]any{"version": 1}},
		},
		"serverInfo": map[string]any{"name": "websearch", "version": version},
	})
}

func (s *server) listTools() []map[string]any {
	var out []map[string]any
	for _, t := range s.app.tools() {
		// Both tools only read, but they reach the open web.
		ann := map[string]any{"readOnlyHint": true, "openWorldHint": true}
		out = append(out, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema, "annotations": ann})
	}
	return out
}

func (s *server) callTool(ctx context.Context, req request) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.fail(req.ID, -32602, "invalid params")
		return
	}
	if p.Name != searchTool.Name && p.Name != fetchTool.Name {
		s.fail(req.ID, -32602, "unknown tool: "+p.Name)
		return
	}
	res := s.app.call(ctx, p.Name, p.Arguments)
	out := map[string]any{
		"content": []map[string]any{{"type": "text", "text": res.Text}},
		"isError": res.Err,
	}
	if res.Data != nil {
		out["structuredContent"] = res.Data
	}
	s.reply(req.ID, out)
}
