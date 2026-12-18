package hands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/exec"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/ptyd/sidechan"
)

// awaited is something to wait for.
type awaited struct {
	// what is how it is called: "port 3000".
	what string
	// look says what happened, or "" when it did not yet. An error is something for which waiting on is
	// of no use.
	look func(ctx context.Context) (string, error)
	// missed is what is said when the time is up.
	missed string
	call   permission.Call
}

func (h *Hands) prepareWait(a args) (*Prepared, error) {
	limit := maxCommandTime
	if n := a.num("timeout_seconds", 0); n > 0 {
		limit = min(time.Duration(n)*time.Second, maxWaitTime)
	}
	background := a.yes("background")
	var pattern *regexp.Regexp
	if p := a.str("pattern"); p != "" {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("pattern: %w", err)
		}
		pattern = re
	}
	// The other names of an argument are not looked for here: "path" is a name of its own.
	var named []string
	for _, n := range []string{"log", "pid", "path", "port"} {
		if a[n] != nil && a[n] != "" {
			named = append(named, n)
		}
	}
	if a.str("bash_id") != "" {
		named = append(named, "bash_id")
	}
	if len(named) != 1 {
		return nil, errors.New("name one thing to wait for: bash_id, log with pattern, pid, path, or port")
	}
	var w *awaited
	var err error
	switch named[0] {
	case "bash_id":
		j := h.find(a.str("bash_id"))
		switch {
		case j == nil:
			return nil, errors.New(h.noJob(a.str("bash_id")).Text)
		case pattern != nil:
			w = h.linePrinted(j, pattern)
		case background:
			return nil, fmt.Errorf("you are told of the end of %s without this. Go on with something else, or end your turn", j.ID)
		default:
			until := args{"bash_id": j.ID, "wait": int(min(limit, maxJobWait) / time.Second)}
			return &Prepared{Call: permission.Call{ReadOnly: true}, Text: "the end of " + j.ID, Run: func(ctx context.Context) Result { return h.output(ctx, until) }}, nil
		}
	case "log":
		if pattern == nil {
			return nil, errors.New("pattern is missing: the line to wait for in the log")
		}
		w, err = h.lineWritten(a.str("log"), pattern)
	case "pid":
		w, err = processEnded(a.num("pid", 0))
	case "path":
		w, err = h.fileThere(a.str("path"))
	case "port":
		w, err = portOpen(strings.TrimSpace(a.str("host")), a.num("port", 0))
	}
	if err != nil {
		return nil, err
	}
	return &Prepared{Call: w.call, Text: w.what, Run: func(ctx context.Context) Result { return h.await(ctx, w, limit, background) }}, nil
}

// await waits here, or in the background as a job like any other.
func (h *Hands) await(ctx context.Context, w *awaited, limit time.Duration, background bool) Result {
	j, f, err := h.newJob("wait", Job{Command: "wait for " + w.what})
	if err != nil {
		return fail("%v", err)
	}
	inner, stop := context.WithCancel(context.Background())
	j.end = stop
	h.number(j, "wait")
	go func() {
		defer stop()
		said, came := w.wait(inner, limit)
		_, _ = f.WriteString(said + "\n")
		_ = f.Close()
		code := 1
		if came {
			code = 0
		}
		h.ended(j, sidechan.ExecResult{ExitCode: code})
	}()
	if background || limit > maxCommandTime {
		h.toBackground(j)
		return Result{Text: fmt.Sprintf("Waits for %s in the background as %s, for %s at most. You are told when it ends: go on with something else, or end your turn.", w.what, j.ID, short(limit)), Job: j.ID}
	}
	switch h.wait(ctx, j, 0) {
	case waitedOut:
		return Result{Text: "The wait goes on in the background as " + j.ID + ". You are told when it ends.", Job: j.ID}
	case waitedCancelled:
		h.stop(j)
		h.collect(j)
		return Result{Text: "[interrupted by the person]", IsError: true}
	}
	said, _ := h.collect(j)
	return Result{Text: strings.TrimSpace(said), IsError: j.State != JobExited}
}

// wait looks again and again until it happened or the time is up.
func (w *awaited) wait(ctx context.Context, limit time.Duration) (said string, came bool) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		said, err := w.look(ctx)
		if err != nil {
			return err.Error(), false
		}
		after := time.Since(started)
		if said != "" {
			return said + " (after " + short(after) + ")", true
		}
		// Soon at first, when it is about to happen, and not so often when it takes long.
		select {
		case <-time.After(min(max(after/20, 100*time.Millisecond), 2*time.Second)):
		case <-ctx.Done():
			return fmt.Sprintf("%s within %s.", w.missed, short(limit)), false
		}
	}
}

func processEnded(pid int) (*awaited, error) {
	if pid <= 0 {
		return nil, errors.New("pid is the number of a process")
	}
	id := strconv.Itoa(pid)
	return &awaited{what: "the end of process " + id, missed: "Process " + id + " did not end", call: permission.Call{ReadOnly: true}, look: func(context.Context) (string, error) {
		if exec.ProcessAlive(pid) {
			return "", nil
		}
		return "Process " + id + " is not running any more.", nil
	}}, nil
}

func (h *Hands) fileThere(name string) (*awaited, error) {
	path, err := h.path(name)
	if err != nil {
		return nil, err
	}
	shown := h.show(path)
	return &awaited{what: shown, missed: shown + " did not appear", call: permission.Call{Reads: []string{path}}, look: func(context.Context) (string, error) {
		if _, err := os.Stat(path); err != nil {
			return "", nil // not there yet, or not to be seen yet
		}
		return shown + " is there.", nil
	}}, nil
}

func portOpen(host string, port int) (*awaited, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("port is a number from 1 to 65535")
	}
	if host == "" {
		host = "localhost"
	}
	ip := net.ParseIP(host)
	here := strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
	what := "port " + strconv.Itoa(port)
	if !here {
		what += " of " + host
	}
	var d net.Dialer
	d.Timeout = 2 * time.Second
	address := net.JoinHostPort(host, strconv.Itoa(port))
	// Another machine learns of the call, and its name is asked for outside: that is more than reading.
	return &awaited{what: what, missed: capital(what) + " did not answer", call: permission.Call{ReadOnly: here}, look: func(ctx context.Context) (string, error) {
		c, err := d.DialContext(ctx, "tcp", address)
		if err != nil {
			return "", nil // nobody there yet
		}
		_ = c.Close()
		return capital(what) + " accepts connections.", nil
	}}, nil
}

// lineWritten waits for a line in a file that may not be there yet.
func (h *Hands) lineWritten(name string, pattern *regexp.Regexp) (*awaited, error) {
	path, err := h.path(name)
	if err != nil {
		return nil, err
	}
	shown := h.show(path)
	r := &lineReader{h: h, path: path, pattern: pattern}
	return &awaited{what: "/" + pattern.String() + "/ in " + shown, missed: "No line of " + shown + " matched /" + pattern.String() + "/", call: permission.Call{Reads: []string{path}},
		look: func(context.Context) (string, error) {
			line, err := r.next(false)
			if errors.Is(err, os.ErrNotExist) {
				return "", nil
			}
			if err != nil || line == "" {
				return "", err
			}
			return shown + ": " + line, nil
		}}, nil
}

// linePrinted waits for a line a background command prints. When the command has ended there is nothing
// to wait for any more.
func (h *Hands) linePrinted(j *job, pattern *regexp.Regexp) *awaited {
	r := &lineReader{h: h, path: j.log, pattern: pattern}
	return &awaited{what: "/" + pattern.String() + "/ from " + j.ID, missed: j.ID + " printed no line that matches /" + pattern.String() + "/", call: permission.Call{ReadOnly: true},
		look: func(context.Context) (string, error) {
			over := false
			select {
			case <-j.done:
				over = true
			default:
			}
			line, err := r.next(over)
			if err != nil {
				return "", err
			}
			if line != "" {
				return j.ID + ": " + line, nil
			}
			if over {
				return "", fmt.Errorf("%s ended (%s) and printed no line that matches /%s/", j.ID, j.State, pattern)
			}
			return "", nil
		}}
}

// lineReader goes through a growing file and looks at every line once.
type lineReader struct {
	h       *Hands
	path    string
	pattern *regexp.Regexp
	at      int64
	rest    []byte
}

// next is the first line that matches among those written since the last call. The last line counts
// only when it has ended, or when over says that nothing more will come.
func (r *lineReader) next(over bool) (string, error) {
	f, st, err := openRegular(r.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if st.Size() < r.at { // begun anew
		r.at, r.rest = 0, nil
	}
	buf := make([]byte, 256<<10)
	for {
		n, err := f.ReadAt(buf, r.at)
		r.at += int64(n)
		r.rest = append(r.rest, buf[:n]...)
		for {
			end := bytes.IndexByte(r.rest, '\n')
			if end < 0 && len(r.rest) > 1<<20 {
				end = len(r.rest) - 1 // a line without end is data
			}
			if end < 0 {
				break
			}
			line := r.rest[:end]
			r.rest = r.rest[end+1:]
			if found := r.match(line); found != "" {
				return found, nil
			}
		}
		if err == io.EOF || n == 0 {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if over {
		return r.match(r.rest), nil
	}
	return "", nil
}

func (r *lineReader) match(raw []byte) string {
	line := strings.TrimRight(r.h.plain(raw), "\r")
	if !r.pattern.MatchString(line) {
		return ""
	}
	if line = strings.TrimSpace(line); line == "" {
		return "(an empty line)"
	}
	return clipLine(line, maxGrepLine)
}

func capital(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
