package remote

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// app is the server's side of a mirror as docs/contract.md describes it, small enough to look into: it
// takes records in order, keeps segments by their keys, and asks the terminal what a test tells it to.
type app struct {
	*httptest.Server
	t *testing.T

	mu   sync.Mutex
	conn *websocket.Conn
	// tokens are the devices' that may connect; approve answers a pairing at once.
	tokens   map[string]bool
	contract int
	session  string
	client   string
	stream   string
	taken    int
	segments []held
	lines    []string
	fresh    bool
	live     string
	state    state
	states   int
	past     int
	files    map[string][]byte
	opens    []map[string]any
	closed   []string
	waiting  map[string]chan reply
	made     int
	next     int
	// deaf makes it take records without saying so.
	deaf bool
}

type held struct {
	key   string
	lines int
}

type reply struct {
	Result map[string]any `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func newApp(t *testing.T) *app {
	a := &app{t: t, tokens: map[string]bool{"dcl_test": true}, contract: 2, files: map[string][]byte{}, waiting: map[string]chan reply{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/relay", a.relay)
	mux.HandleFunc("GET /api/cli/hello", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"service":"daedalus","contract":2}`)
	})
	mux.HandleFunc("GET /api/cli/me", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"server":{"public_url":"https://app.example","contract":2}}`)
	})
	mux.HandleFunc("POST /api/cli/pair/start", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"device_code":"d","user_code":"ABCD-EFGH","verification_uri_complete":"https://app.example/app/?pair-device=ABCD-EFGH","expires_in":600,"interval":1}`)
	})
	mux.HandleFunc("POST /api/cli/pair/poll", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"approved","token":"dcl_test","device":{"id":"dev","name":"laptop"}}`)
	})
	mux.HandleFunc("/api/cli/mirrors/{session}/files/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.Method == http.MethodPut {
			a.files[r.PathValue("id")], _ = io.ReadAll(r.Body)
			return
		}
		_, _ = w.Write(a.files[r.PathValue("id")])
	})
	a.Server = httptest.NewServer(mux)
	t.Cleanup(a.Close)
	return a
}

func (a *app) relay(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	ok := a.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Device ")]
	a.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)
	write := func(v any) {
		raw, _ := json.Marshal(v)
		_ = conn.Write(r.Context(), websocket.MessageText, raw)
	}
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			a.mu.Lock()
			if a.conn == conn {
				a.conn = nil
			}
			a.mu.Unlock()
			return
		}
		var m struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			reply
		}
		if err := json.Unmarshal(data, &m); err != nil {
			a.t.Errorf("unreadable: %v", err)
			return
		}
		a.mu.Lock()
		switch m.Method {
		case "device.hello":
			if !strings.Contains(string(m.Params), `"exec":false`) || !strings.Contains(string(m.Params), `"mirror":true`) {
				a.t.Errorf("the hello of a mirror offers no tools: %s", m.Params)
			}
			write(map[string]any{"jsonrpc": "2.0", "method": "device.welcome", "params": map[string]any{"device_id": "dev", "contract": a.contract}})
		case "mirror.open":
			a.conn = conn
			result, refused := a.open(m.Params)
			if refused != "" {
				write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": 1001, "message": refused}})
			} else {
				write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
			}
		case "mirror.close":
			a.closed = append(a.closed, a.client)
			a.stream = ""
			write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{}})
		case "mirror.records":
			if seq := a.take(m.Params); seq > 0 && !a.deaf {
				write(map[string]any{"jsonrpc": "2.0", "method": "mirror.ack", "params": map[string]any{"session_id": a.session, "stream": a.stream, "seq": seq}})
			}
		case "mirror.live":
			var p struct {
				Offset int    `json:"offset"`
				Text   string `json:"text"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if have := []rune(a.live); p.Offset <= len(have) {
				a.live = string(have[:p.Offset]) + p.Text
			}
		case "mirror.state":
			a.state = state{}
			_ = json.Unmarshal(m.Params, &a.state)
			a.states++
		case "":
			if ch := a.waiting[m.ID]; ch != nil {
				ch <- m.reply
			}
		}
		a.mu.Unlock()
	}
}

func (a *app) open(raw json.RawMessage) (map[string]any, string) {
	var p struct {
		Client   string   `json:"client_session"`
		Stream   string   `json:"stream"`
		Session  string   `json:"session_id"`
		Segments []string `json:"segments"`
	}
	_ = json.Unmarshal(raw, &p)
	var asked map[string]any
	_ = json.Unmarshal(raw, &asked)
	a.opens = append(a.opens, asked)
	if p.Session != "" && p.Session != a.session {
		return nil, "deleted"
	}
	if a.session == "" || a.client != p.Client {
		a.made++
		a.session, a.client, a.segments, a.lines, a.stream = fmt.Sprintf("app-%d", a.made), p.Client, nil, nil, ""
	}
	out := map[string]any{"session_id": a.session, "path": "/app/agents/" + a.session}
	if a.stream == p.Stream {
		out["after"] = a.taken
		return out, ""
	}
	keep := 0
	for keep < min(len(p.Segments), len(a.segments)) && p.Segments[keep] == a.segments[keep].key {
		keep++
	}
	a.segments = a.segments[:keep]
	at := 0
	if keep > 0 {
		at = a.segments[keep-1].lines
	}
	a.lines = a.lines[:at]
	a.stream, a.taken, a.fresh = p.Stream, 0, true
	out["keep"] = keep
	return out, ""
}

func (a *app) take(raw json.RawMessage) int {
	var p struct {
		Stream  string   `json:"stream"`
		First   int      `json:"first"`
		Past    bool     `json:"past"`
		Records []record `json:"records"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.Stream != a.stream {
		return 0
	}
	if p.First > a.taken+1 {
		a.t.Errorf("records from %d after %d", p.First, a.taken)
	}
	for i, r := range p.Records {
		if p.First+i <= a.taken {
			continue
		}
		a.taken = p.First + i
		if p.Past {
			a.past++
		}
		line := r.Kind
		switch r.Kind {
		case "user":
			a.fresh = true
			line = r.Origin + ": " + r.Text
			if len(r.Files) > 0 {
				line += " [" + strings.Join(r.Files, " ") + "]"
			}
		case "text":
			line = "text: " + r.Text
			if r.Thinking {
				line = "thinking"
			}
			a.live = ""
		case "tool":
			line = "tool: " + r.Name
		case "result":
			line = fmt.Sprintf("result: %t %t", r.IsError, r.Diff != "")
		case "turn":
			line = "turn: " + r.State + r.Outcome
		case "mark":
			if a.fresh || len(a.segments) == 0 {
				a.segments = append(a.segments, held{})
			}
			a.segments[len(a.segments)-1] = held{r.Key, len(a.lines)}
			a.fresh = false
			continue
		}
		a.lines = append(a.lines, line)
	}
	return a.taken
}

// ask is one of the app's requests to the terminal.
func (a *app) ask(method string, params map[string]any) reply {
	a.t.Helper()
	a.mu.Lock()
	a.next++
	id, ch, conn := fmt.Sprintf("s%d", a.next), make(chan reply, 1), a.conn
	a.waiting[id] = ch
	params["session_id"] = a.session
	a.mu.Unlock()
	if conn == nil {
		a.t.Fatal("no terminal is connected")
	}
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	_ = conn.Write(a.t.Context(), websocket.MessageText, raw)
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		a.t.Fatal(method + " was not answered")
		return reply{}
	}
}

func (a *app) tell(method string, params map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	params["session_id"] = a.session
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	_ = a.conn.Write(a.t.Context(), websocket.MessageText, raw)
}

// drop ends the connection as a network does. restart also forgets the stream, as a new process has.
func (a *app) drop(restart bool) {
	a.mu.Lock()
	conn := a.conn
	if restart {
		a.stream = ""
	}
	a.mu.Unlock()
	if conn != nil {
		_ = conn.CloseNow()
	}
}

// until waits for something to be true of the app.
func (a *app) until(what string, ok func() bool) {
	a.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		done := ok()
		a.mu.Unlock()
		if done {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.t.Fatalf("waited for %s; the app has\n%s\npending %+v queue %+v", what, strings.Join(a.lines, "\n"), a.state.Pending, a.state.Queue)
}

func (a *app) last() string {
	if len(a.lines) == 0 {
		return ""
	}
	return a.lines[len(a.lines)-1]
}
