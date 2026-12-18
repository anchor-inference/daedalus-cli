// Package engine starts dae-engine, the program that runs the agent loop, and speaks its protocol:
// JSON-RPC 2.0, one message per line over the child's stdin and stdout, requests going both ways.
// docs/engine-protocol.md is the contract; protocol.go is its Go side.
package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// maxLine is the longest message either side sends: a prompt with several images.
const maxLine = 64 << 20

// ErrClosed is what a call gets when the connection ended before its answer came.
var ErrClosed = errors.New("the engine has stopped")

// Reasons an Error carries, beside the code JSON-RPC wants.
const (
	ReasonUnauthorized   = "unauthorized"
	ReasonRateLimited    = "rate_limited"
	ReasonOverloaded     = "overloaded"
	ReasonContextTooLong = "context_too_long"
	ReasonUnreachable    = "unreachable"
	ReasonUnknownModel   = "unknown_model"
	ReasonUnknownSession = "unknown_session"
	ReasonBusy           = "busy"
	ReasonNotRunning     = "not_running"
	ReasonCancelled      = "cancelled"
	ReasonInvalid        = "invalid"
	ReasonInternal       = "internal"
)

// Error is an error answer. Message is written for a person.
type Error struct {
	Code    int       `json:"code"`
	Message string    `json:"message"`
	Data    ErrorData `json:"data"`
}

// ErrorData tells a program what went wrong.
type ErrorData struct {
	Reason       string `json:"reason"`
	Provider     string `json:"provider,omitempty"`
	RetryAfterMs int64  `json:"retry_after_ms,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// Reason is the protocol's word for err, or empty.
func Reason(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Data.Reason
	}
	return ""
}

// Handler answers what the other side sends.
type Handler interface {
	// Notify is called in the order the messages came, and the next message waits for it: it must
	// not block and must not Call.
	Notify(method string, params json.RawMessage)
	// Request runs in a goroutine of its own. ctx ends when the other side cancels the request or
	// the connection closes. An *Error is sent as it is, any other error as an internal one.
	Request(ctx context.Context, method string, params json.RawMessage) (any, error)
}

// Filter is a Handler that has a last look at what goes to the other side: the arguments of a call or a
// notification, and the answer to a request, under the name of its method. It returns what to send.
type Filter interface {
	Outgoing(method string, v any) any
}

func (c *Conn) outgoing(method string, v any) any {
	if f, ok := c.handler.(Filter); ok {
		return f.Outgoing(method, v)
	}
	return v
}

// Conn is one end of the connection.
type Conn struct {
	handler Handler

	writing sync.Mutex
	w       io.Writer

	mu      sync.Mutex
	next    int64
	calls   map[int64]chan answer
	serving map[string]context.CancelFunc
	err     error
	done    chan struct{}
}

type answer struct {
	result json.RawMessage
	err    error
}

type message struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// NewConn starts reading r.
func NewConn(r io.Reader, w io.Writer, handler Handler) *Conn {
	c := &Conn{handler: handler, w: w, calls: map[int64]chan answer{}, serving: map[string]context.CancelFunc{}, done: make(chan struct{})}
	go c.read(r)
	return c
}

// Done is closed when the other side has gone.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Call sends a request and waits for its answer, which is decoded into result unless that is nil.
// When ctx ends the request is cancelled on the other side as well, and its answer is not waited for.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	wait := make(chan answer, 1)
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.err
	}
	c.next++
	id := c.next
	c.calls[id] = wait
	c.mu.Unlock()
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": orEmpty(c.outgoing(method, params))}); err != nil {
		c.forget(id)
		return err
	}
	select {
	case a := <-wait:
		if a.err != nil {
			return a.err
		}
		if result == nil {
			return nil
		}
		if err := json.Unmarshal(a.result, result); err != nil {
			return fmt.Errorf("the engine's answer to %s: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		_ = c.Notify("$/cancel", map[string]any{"id": id})
		return ctx.Err()
	}
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": orEmpty(c.outgoing(method, params))})
}

func orEmpty(params any) any {
	if params == nil {
		return struct{}{}
	}
	return params
}

func (c *Conn) forget(id int64) {
	c.mu.Lock()
	delete(c.calls, id)
	c.mu.Unlock()
}

func (c *Conn) send(m any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b) // ends the line
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return err
	}
	if b.Len() > maxLine {
		return fmt.Errorf("a message of %d MiB is more than the engine takes", b.Len()>>20)
	}
	c.writing.Lock()
	defer c.writing.Unlock()
	if _, err := c.w.Write(b.Bytes()); err != nil {
		return ErrClosed
	}
	return nil
}

func (c *Conn) read(r io.Reader) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readLine(in)
		if err != nil {
			c.close()
			return
		}
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		var m message
		if json.Unmarshal(line, &m) != nil {
			// Only messages belong here. One stray print must not end a conversation.
			continue
		}
		switch {
		case m.Method == "$/cancel":
			var p struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(m.Params, &p)
			c.mu.Lock()
			if stop := c.serving[string(p.ID)]; stop != nil {
				stop()
			}
			c.mu.Unlock()
		case m.Method != "" && len(m.ID) > 0:
			c.serve(ctx, m)
		case m.Method != "":
			c.handler.Notify(m.Method, m.Params)
		default:
			var id int64
			if json.Unmarshal(m.ID, &id) != nil {
				continue
			}
			c.mu.Lock()
			wait := c.calls[id]
			delete(c.calls, id)
			c.mu.Unlock()
			if wait == nil {
				continue
			}
			if m.Error != nil {
				wait <- answer{err: m.Error}
			} else {
				wait <- answer{result: m.Result}
			}
		}
	}
}

// readLine is a whole line, however long up to maxLine.
func readLine(in *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		line = append(line, part...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
		if len(line) > maxLine {
			return nil, fmt.Errorf("a line of more than %d bytes", maxLine)
		}
	}
}

func (c *Conn) serve(ctx context.Context, m message) {
	ctx, cancel := context.WithCancel(ctx)
	key := string(m.ID)
	c.mu.Lock()
	c.serving[key] = cancel
	c.mu.Unlock()
	go func() {
		result, err := c.handler.Request(ctx, m.Method, m.Params)
		c.mu.Lock()
		delete(c.serving, key)
		c.mu.Unlock()
		cancelled := ctx.Err() != nil
		cancel()
		if err == nil {
			err = c.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": orEmpty(c.outgoing(m.Method, result))})
			if err == nil || errors.Is(err, ErrClosed) {
				return
			}
		}
		var e *Error
		if !errors.As(err, &e) {
			e = &Error{Code: -32603, Message: err.Error(), Data: ErrorData{Reason: ReasonInternal}}
			if cancelled {
				e.Code, e.Data.Reason = -32800, ReasonCancelled
			}
		}
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": c.outgoing(m.Method, e)})
	}()
}

func (c *Conn) close() {
	c.mu.Lock()
	c.err = ErrClosed
	calls := c.calls
	c.calls = map[int64]chan answer{}
	c.mu.Unlock()
	for _, wait := range calls {
		wait <- answer{err: ErrClosed}
	}
	close(c.done)
}
