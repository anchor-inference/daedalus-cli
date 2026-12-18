package chromium

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
)

// startTime is how long the first answer may take. A browser read from a slow disk for the first time
// needs most of it.
const startTime = 60 * time.Second

// flags are the switches every browser starts with. None of them hides from a page what the browser is
// or that a program drives it.
var flags = []string{
	// The only control channel: no debugging port is ever open, and the browser ends by itself when the
	// other end of the pipe is gone.
	"--remote-debugging-pipe",
	"--no-first-run",
	"--no-default-browser-check",
	// Without these two a Chrome for Testing on a desktop never sends its first request: its cookie
	// store waits for a keyring that does not answer.
	"--password-store=basic",
	"--disable-field-trial-config",
	"--use-mock-keychain",
	// The browser's own calls home: none of them is the page's business.
	"--disable-background-networking",
	"--disable-sync",
	"--disable-breakpad",
	"--metrics-recording-only",
	"--no-service-autorun",
	"--disable-client-side-phishing-detection",
	"--disable-domain-reliability",
	"--mute-audio",
	// A tab that is not in front goes on working.
	"--disable-background-timer-throttling",
	"--disable-backgrounding-occluded-windows",
	"--disable-renderer-backgrounding",
	// Translate and the password manager put bubbles over the page; MediaRouter looks for cast devices on
	// the local network; the other two are calls about the page.
	"--disable-features=Translate,OptimizationHints,MediaRouter,AutofillServerCommunication,PasswordManagerOnboarding",
}

// process is one running browser.
type process struct {
	conn   *cdp.Conn
	pid    int
	cmd    *exec.Cmd
	stderr tail
	done   chan struct{}
	once   sync.Once
}

func (o Options) args() []string {
	a := append([]string{}, flags...)
	if o.Window {
		// The bar that says a program controls the browser is the truth, and takes the place of one that
		// warns the person of the wall's switches.
		a = append(a, "--enable-automation", fmt.Sprintf("--window-size=%d,%d", Width, Height+88))
	} else {
		// The whole browser drawn off screen, not the old shell.
		a = append(a, "--headless=new", fmt.Sprintf("--window-size=%d,%d", Width, Height), fmt.Sprintf("--screen-info={%dx%d}", Width, Height))
	}
	a = append(a, "--user-data-dir="+o.Profile)
	a = append(a, o.Wall.Args()...)
	return append(a, "about:blank")
}

func start(o Options, handler func(cdp.Event)) (*process, error) {
	if err := writePreferences(o.Profile); err != nil {
		return nil, fmt.Errorf("the browser's profile: %w", err)
	}
	p := &process{done: make(chan struct{})}
	p.cmd = exec.Command(o.Path, o.args()...)
	p.cmd.Stderr = &p.stderr
	// A helper of the browser that outlives it may hold its output open.
	p.cmd.WaitDelay = 2 * time.Second
	var err error
	if p.conn, err = startPiped(p.cmd, handler); err != nil {
		return nil, err
	}
	p.pid = p.cmd.Process.Pid
	go func() {
		_ = p.cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// firstAnswer waits until the browser speaks. It ends early when the process exits, so a browser that
// could not start is reported at once and in its own words, not after the whole time as a timeout.
func (p *process) firstAnswer(ctx context.Context, result any) error {
	call, cancel := context.WithTimeout(ctx, startTime)
	defer cancel()
	go func() {
		select {
		case <-p.done:
			cancel()
		case <-call.Done():
		}
	}()
	err := p.conn.Call(call, "", "Browser.getVersion", nil, result)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		// The exit status and the rest of stderr arrive a moment after the pipe closes.
		select {
		case <-p.done:
		case <-time.After(2 * time.Second):
		}
	}
	said := p.stderr.String()
	if why := sandboxProblem(said); why != "" {
		return errors.New(why)
	}
	what := fmt.Sprintf("it said nothing for %s", startTime)
	select {
	case <-p.done:
		what = "it ended at once (" + p.cmd.ProcessState.String() + ")"
	default:
	}
	if said = lastLines(said, 4, 800); said != "" {
		what += ": " + said
	}
	return errors.New(what)
}

// close asks the browser to close and kills what is left after the grace.
func (p *process) close(grace time.Duration) {
	p.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), grace)
		_ = p.conn.Call(ctx, "", "Browser.close", nil, nil)
		cancel()
		select {
		case <-p.done:
		case <-time.After(grace):
		}
		killTree(p.cmd)
		<-p.done
	})
}

// sandboxProblem reads why the browser could not start its sandbox, in words a person can act on. The
// sandbox is never switched off for them: it is what stands between a page and their files.
func sandboxProblem(stderr string) string {
	if !strings.Contains(stderr, "No usable sandbox") && !strings.Contains(stderr, "Failed to move to new namespace") {
		return ""
	}
	return "this system does not let a program build Chromium's sandbox (Ubuntu since 23.10, by AppArmor, and most containers). " +
		"An installed Google Chrome brings the permission with it, and for the Chromium that dae downloads `dae components status browser` names the command that gives it. " +
		"A container has to allow user namespaces"
}

// preferences are written into every profile before its browser starts.
var preferences = map[string]any{
	"credentials_enable_service": false,
	"autofill":                   map[string]any{"profile_enabled": false, "credit_card_enabled": false},
	"download":                   map[string]any{"prompt_for_download": false},
	// A PDF becomes a file the agent can read, not a viewer it cannot.
	"plugins": map[string]any{"always_open_pdf_externally": true},
	// A browser that was killed would otherwise offer to restore its tabs.
	"profile": map[string]any{"exit_type": "Normal", "exited_cleanly": true, "password_manager_enabled": false},
	"webrtc":  map[string]any{"ip_handling_policy": "disable_non_proxied_udp", "multiple_routes_enabled": false, "nonproxied_udp_enabled": false},
}

// writePreferences merges ours into the profile's, keeping everything else Chromium keeps there.
func writePreferences(profile string) error {
	dir := filepath.Join(profile, "Default")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, "Preferences")
	current := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		// A file Chromium left half-written is replaced rather than trusted.
		_ = json.Unmarshal(data, &current)
	}
	merge(current, preferences)
	data, err := json.Marshal(current)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func merge(dst, src map[string]any) {
	for k, v := range src {
		sub, ok := v.(map[string]any)
		if !ok {
			dst[k] = v
			continue
		}
		d, ok := dst[k].(map[string]any)
		if !ok {
			d = map[string]any{}
			dst[k] = d
		}
		merge(d, sub)
	}
}

// lastLines is the end of s: its last n lines, and of those at most size bytes.
func lastLines(s string, n, size int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	s = strings.Join(lines[max(0, len(lines)-n):], "\n")
	if len(s) > size {
		s = strings.ToValidUTF8("…"+s[len(s)-size:], "")
	}
	return s
}

// tail keeps the last 16 KiB written to it: where the browser says why it could not start.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(b []byte) (int, error) {
	const keep = 16 << 10
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if len(t.buf) > keep {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-keep:]...)
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
