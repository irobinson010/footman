package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// maxMessage caps one JSON-RPC line from a plugin, so a runaway plugin cannot
// make the host buffer without limit.
const maxMessage = 8 << 20

// JSON-RPC 2.0 error codes the host uses.
const (
	codeMethodNotFound = -32601
	codeInvalidRequest = -32600
)

// rpcError is a JSON-RPC error object. It is also the Go error a failed call
// returns.
type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("plugin error %d: %s", e.Code, e.Message) }

// message is any JSON-RPC 2.0 message: a request (ID and Method), a
// notification (Method only) or a response (ID and Result or Error).
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// handlers receive what the plugin sends on its own initiative. Both run on
// the read loop, so they must not block.
type handlers struct {
	// notify gets a notification (progress, log messages, list changes).
	notify func(method string, params json.RawMessage)
	// request answers a request from the plugin (ping, and later the
	// footman/* extensions). Return an *rpcError to refuse it.
	request func(method string, params json.RawMessage) (any, error)
}

// conn is a JSON-RPC 2.0 connection over a plugin's stdio, one message per
// line (MCP's stdio transport). Calls may overlap.
type conn struct {
	w io.Writer
	h handlers

	wmu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan message
	dead    error // set once the read loop has ended
}

func newConn(w io.Writer, h handlers) *conn {
	return &conn{w: w, h: h, pending: map[int64]chan message{}}
}

// errClosed is returned by calls on a connection whose plugin has gone away.
var errClosed = errors.New("plugin connection closed")

// readLoop reads messages until r ends or sends garbage the host cannot
// recover from, then fails every call still waiting. It returns the reason.
func (c *conn) readLoop(r io.Reader) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var loopErr error
	for {
		line, err := readLine(br)
		if len(line) > 0 {
			var m message
			if jerr := json.Unmarshal(line, &m); jerr != nil {
				// MCP stdio servers must not print anything but messages to
				// stdout, but a stray line should not kill the plugin.
				continue
			}
			c.dispatch(m)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				loopErr = err
			}
			break
		}
	}
	c.mu.Lock()
	if loopErr != nil {
		c.dead = loopErr
	} else {
		c.dead = errClosed
	}
	pending := c.pending
	c.pending = map[int64]chan message{}
	c.mu.Unlock()
	for _, ch := range pending {
		close(ch)
	}
	return c.dead
}

// readLine reads up to the next newline, failing when the line is longer than
// maxMessage.
func readLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		part, err := br.ReadSlice('\n')
		buf = append(buf, part...)
		if len(buf) > maxMessage {
			return nil, fmt.Errorf("plugin sent a message over %d bytes", maxMessage)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

func (c *conn) dispatch(m message) {
	switch {
	case m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null":
		// A request from the plugin. Answer on a new goroutine so a slow
		// handler cannot stall responses to our own calls.
		go c.answer(m)
	case m.Method != "":
		if c.h.notify != nil {
			c.h.notify(m.Method, m.Params)
		}
	case len(m.ID) > 0:
		var id int64
		if err := json.Unmarshal(m.ID, &id); err != nil {
			return // we only send integer ids
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

func (c *conn) answer(m message) {
	if c.h.request == nil {
		c.respond(m.ID, nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + m.Method})
		return
	}
	res, err := c.h.request(m.Method, m.Params)
	var re *rpcError
	if err != nil && !errors.As(err, &re) {
		re = &rpcError{Code: codeInvalidRequest, Message: err.Error()}
	}
	c.respond(m.ID, res, re)
}

func (c *conn) respond(id json.RawMessage, result any, e *rpcError) {
	out := map[string]any{"jsonrpc": "2.0", "id": id}
	if e != nil {
		out["error"] = e
	} else {
		if result == nil {
			result = struct{}{}
		}
		out["result"] = result
	}
	_ = c.write(out)
}

func (c *conn) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(append(b, '\n'))
	return err
}

// notifyPlugin sends a notification.
func (c *conn) notifyPlugin(method string, params any) error {
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// call sends a request and waits for its response, filling result (when not
// nil). When ctx ends first, the plugin is told the request is cancelled and
// ctx's error is returned; the late response, if any, is dropped.
func (c *conn) call(ctx context.Context, method string, params, result any) error {
	c.mu.Lock()
	if c.dead != nil {
		err := c.dead
		c.mu.Unlock()
		return err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan message, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		c.forget(id)
		return fmt.Errorf("%w: %w", errClosed, err)
	}
	select {
	case m, ok := <-ch:
		if !ok {
			return errClosed
		}
		if m.Error != nil {
			return m.Error
		}
		if result != nil && len(m.Result) > 0 {
			if err := json.Unmarshal(m.Result, result); err != nil {
				return fmt.Errorf("plugin sent a malformed %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		// MCP cancellation: tell the plugin to stop work on the request.
		_ = c.notifyPlugin("notifications/cancelled", map[string]any{"requestId": id, "reason": ctx.Err().Error()})
		return context.Cause(ctx)
	}
}

func (c *conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}
