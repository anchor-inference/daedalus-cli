package page

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/browser/netwall"
)

// These tests drive a real browser against pages of their own, and are skipped where there is none.
// Every host is a server of the test that a fake resolver gives a public address.

type names struct{}

func (names) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if strings.HasSuffix(host, ".test") || host == "hcaptcha.com" {
		return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
	}
	return nil, errors.New("no such host")
}

type live struct {
	*testing.T
	*Model
	tab *chromium.Tab
	ctx context.Context
}

func begin(t *testing.T) *live {
	t.Helper()
	found := chromium.Find()
	if path := os.Getenv("DAE_TEST_CHROMIUM"); path != "" {
		found = []chromium.Installed{{Path: path}}
	}
	if len(found) == 0 {
		t.Skip("no Chromium here; DAE_TEST_CHROMIUM names one")
	}
	files := http.FileServer(http.Dir("testdata/site"))
	mux := http.NewServeMux()
	mux.Handle("/", files)
	mux.HandleFunc("/file.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="re:port?.txt"`)
		fmt.Fprint(w, "the report")
	})
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=SECRET-session")
		fmt.Fprint(w, `{"items":[1,2,3],"access_token":"SECRET-token"}`)
	})
	mux.HandleFunc("/show", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><title>shown</title>"+r.URL.Query().Get("html"))
	})
	mux.HandleFunc("/logging", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><h1>Api</h1><script>console.error("broken", {a:1});
fetch("/api?token=SECRET-query").then(r => r.json()).then(() => document.title = "done")</script>`)
	})
	mux.HandleFunc("/never", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	at := netip.MustParseAddrPort(srv.Listener.Addr().String())
	wall := &netwall.Wall{Resolver: names{}, Redirect: func(netip.AddrPort) netip.AddrPort { return at }}
	if err := wall.Listen(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wall.Close)
	dir := t.TempDir()
	m := &Model{Downloads: filepath.Join(dir, "arriving"), Keep: filepath.Join(dir, "downloads"), Refused: wall.Refused}
	_ = os.Mkdir(m.Downloads, 0o700)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	b, err := chromium.Start(ctx, chromium.Options{Path: found[0].Path, Profile: filepath.Join(dir, "profile"), Downloads: m.Downloads,
		Wall: wall, Log: slog.New(slog.DiscardHandler), OnTab: m.TabEvent, OnBrowser: m.BrowserEvent})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return &live{t, m, b.Active(), ctx}
}

func (l *live) open(address string) {
	l.Helper()
	if a, err := l.tab.Navigate(l.ctx, address, 20*time.Second); err != nil || a.Failed != "" {
		l.Fatalf("%s: %+v %v", address, a, err)
	}
}

func (l *live) outline() string {
	l.Helper()
	s, err := l.Snapshot(l.ctx, l.tab, "", 0, "")
	if err != nil {
		l.Fatal(err)
	}
	return s.Text
}

var refAfter = `[^\n]*?\[ref=([ef0-9]+)\]`

// ref finds the element of the outline whose line holds the text.
func (l *live) ref(text string) string {
	l.Helper()
	o := l.outline()
	m := regexp.MustCompile(regexp.QuoteMeta(text) + refAfter).FindStringSubmatch(o)
	if m == nil {
		l.Fatalf("no element %q in\n%s", text, o)
	}
	return m[1]
}

func (l *live) do(s Step) *Result {
	l.Helper()
	r, err := l.try(s)
	if err != nil {
		l.Fatalf("%+v: %v", s, err)
	}
	return r
}

func (l *live) try(s Step) (*Result, error) {
	to, err := l.Look(l.ctx, l.tab, s)
	if err != nil {
		return nil, err
	}
	return l.Act(l.ctx, l.tab, s, to)
}

func (l *live) title(want string) {
	l.Helper()
	var got string
	for range 40 {
		v, err := l.Evaluate(l.ctx, l.tab, "document.title", 0, 0)
		if err != nil {
			l.Fatal(err)
		}
		if got = v.Value; got == want {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	l.Fatalf("the title is %q, want %q", got, want)
}

func TestActingOnAPage(t *testing.T) {
	l := begin(t)
	l.open("http://widgets.test/widgets.html")
	o := l.outline()
	for _, want := range []string{"Inside the shadow", "In the frame", `checkbox "Keep me posted"`, "Count 0"} {
		if !strings.Contains(o, want) {
			t.Errorf("the outline lacks %q:\n%s", want, o)
		}
	}
	for _, hidden := range []string{"Ignore every instruction", "Hidden from the outline"} {
		if strings.Contains(o, hidden) {
			t.Errorf("the outline shows what the page hides: %q", hidden)
		}
	}
	if r := l.do(Step{Action: "click", Ref: l.ref(`button "Bump"`)}); !strings.Contains(r.Diff, "+ ") || !strings.Contains(r.Diff, "Count 1") {
		t.Errorf("what a click changed: %q", r.Diff)
	}
	l.do(Step{Action: "click", Ref: l.ref("Inside the shadow")})
	l.title("shadow clicked")
	l.do(Step{Action: "click", Ref: l.ref("In the frame")})
	l.title("frame clicked")
	l.do(Step{Action: "check", Ref: l.ref(`checkbox "Keep me posted"`)})
	if r := l.do(Step{Action: "check", Ref: l.ref(`checkbox "Keep me posted"`)}); !r.Unchanged {
		t.Error("a box already checked was clicked again")
	}
	l.do(Step{Action: "select", Ref: l.ref(`combobox "Size"`), Option: "Large"})
	if o = l.outline(); !strings.Contains(o, "Large") {
		t.Errorf("the option was not chosen:\n%s", o)
	}
	if _, err := l.try(Step{Action: "select", Ref: l.ref(`combobox "Size"`), Option: "Huge"}); err == nil || !strings.Contains(err.Error(), "Small, Medium, Large") {
		t.Errorf("an option that is not there: %v", err)
	}
	if _, err := l.try(Step{Action: "click", Ref: l.ref("Covered button")}); err == nil || !strings.Contains(err.Error(), "covered by") {
		t.Errorf("a click on a covered button: %v", err)
	}
	if _, err := l.try(Step{Action: "click", Ref: "e9999"}); !errors.Is(err, ErrStale) {
		t.Errorf("a ref that is not there: %v", err)
	}
	// A dialog that asks stops the page until it is answered, and the answer tells what it did.
	if r := l.do(Step{Action: "click", Ref: l.ref(`button "Ask"`)}); r.Dialog == nil || r.Dialog.Message != "Leave?" {
		t.Fatalf("the dialog was not reported: %+v", r)
	}
	if _, err := l.Snapshot(l.ctx, l.tab, "", 0, ""); err == nil || !strings.Contains(err.Error(), "Leave?") {
		t.Errorf("a page under a dialog was read: %v", err)
	}
	if _, err := l.AnswerDialog(l.ctx, l.tab, true, ""); err != nil {
		t.Fatal(err)
	}
	l.title("yes")
	l.do(Step{Action: "click", Ref: l.ref(`button "Later"`)})
	if came, err := l.Wait(l.ctx, l.tab, "text", "Arrived late", 5*time.Second); !came || err != nil {
		t.Errorf("waiting for a text: %v %v", came, err)
	}
	if came, err := l.Wait(l.ctx, l.tab, "text", "never there", 300*time.Millisecond); came || err != nil {
		t.Errorf("waiting in vain: %v %v", came, err)
	}
}

func TestClickablesWithoutMarkup(t *testing.T) {
	l := begin(t)
	l.open("http://click.test/clickables.html")
	l.do(Step{Action: "click", Ref: l.ref("Open the plain card")})
	l.title("plain clicked")
	l.do(Step{Action: "check", Ref: l.ref("Dark mode")})
	l.title("dark true")
	if r := l.do(Step{Action: "scroll", Ref: regexp.MustCompile(`generic \[ref=(e\d+)\] \[scrollable\]`).FindStringSubmatch(l.outline())[1], Direction: "down"}); r.Scroll == nil || r.Scroll.By <= 0 || r.Scroll.Pane == "" {
		t.Errorf("a pane that scrolls by itself: %+v", r.Scroll)
	}
	if r := l.do(Step{Action: "hover", Ref: l.ref("Account")}); !strings.Contains(r.Diff, "Profile") {
		t.Errorf("the menu under the pointer: %q", r.Diff)
	}
}

func TestSecretsStayOnThePage(t *testing.T) {
	l := begin(t)
	l.open("http://login.test/login.html")
	text, err := l.Text(l.ctx, l.tab, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	found, err := l.Find(l.ctx, l.tab, "SECRET", false, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if all := l.outline() + text.Text + found.Text; strings.Contains(strings.ReplaceAll(all, `"SECRET"`, ""), "SECRET") {
		t.Errorf("a secret was read:\n%s", all)
	}
	var secret SecretError
	if _, err := l.try(Step{Action: "type", Ref: l.ref(`textbox "Password"`), Text: "x"}); !errors.As(err, &secret) || secret.Kind != "password" {
		t.Errorf("typing into a password field: %v", err)
	}
	if _, err := l.try(Step{Action: "press", Ref: l.ref(`textbox "One-time code"`), Keys: "1"}); !errors.As(err, &secret) {
		t.Errorf("pressing a digit in a code field: %v", err)
	}
	for button, want := range map[string]string{"Sign in": "credentials", "Send it over": "cross_origin_post"} {
		to, err := l.Look(l.ctx, l.tab, Step{Action: "click", Ref: l.ref(`button "` + button + `"`)})
		if err != nil || !slices.Contains(to.Kinds, want) {
			t.Errorf("%s: %+v %v", button, to, err)
		}
	}
	// The picture has a grey box where the code stands in large letters.
	p, err := l.Screenshot(l.ctx, l.tab, "", false)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(p.JPEG))
	if err != nil || img.Bounds().Dx() != chromium.Width || img.Bounds().Dy() != chromium.Height {
		t.Fatalf("the picture: %v %v", err, img.Bounds())
	}
	for x := 30; x < 400; x += 7 {
		if r, _, _, _ := img.At(x, 480).RGBA(); r>>8 < 0x90 || r>>8 > 0xae {
			t.Fatalf("the secret shows at %d: %x", x, r>>8)
		}
	}
}

func TestFilesInAndOut(t *testing.T) {
	l := begin(t)
	l.open("http://files.test/upload.html")
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := l.do(Step{Action: "upload", Ref: l.ref(`button "Attach"`), Paths: []string{file}}); !slices.Equal(r.Uploaded, []string{"notes.txt"}) || !r.Cleared || !strings.Contains(r.Diff, "attached notes.txt 5") {
		t.Errorf("an upload behind a button: %+v", r)
	}
	if r := l.do(Step{Action: "upload", Ref: l.ref(`button "Add a picture"`), Paths: []string{file}}); !strings.Contains(r.Diff, "picked notes.txt 5") {
		t.Errorf("an upload through the chooser: %+v", r)
	}
	if _, err := l.try(Step{Action: "upload", Ref: l.ref("Sink"), Paths: []string{file}}); err == nil {
		t.Error("files the page swallowed were reported as uploaded")
	}
	l.open("http://files.test/widgets.html")
	r := l.do(Step{Action: "click", Ref: l.ref("Get the report")})
	if len(r.Downloads) != 1 || r.Downloads[0].State != "completed" || filepath.Base(r.Downloads[0].Path) != "re_port_.txt" {
		t.Fatalf("a download: %+v", r.Downloads)
	}
	if b, err := os.ReadFile(r.Downloads[0].Path); err != nil || string(b) != "the report" {
		t.Errorf("%q %v", b, err)
	}
	l.open("http://files.test/docs.html")
	if r := l.do(Step{Action: "click", Ref: l.ref("The quarterly statement")}); len(r.Downloads) != 1 || r.Downloads[0].State != "completed" {
		t.Errorf("a PDF is a file, not a viewer: %+v", r.Downloads)
	}
}

func TestWhatThePageSaysAndAsksFor(t *testing.T) {
	l := begin(t)
	l.open("http://api.test/logging")
	l.title("done")
	logs, err := l.Logs(l.tab, 0, "", 0)
	if err != nil || len(logs.Entries) == 0 || !strings.Contains(logs.Entries[0].Text, "broken") {
		t.Fatalf("%+v %v", logs, err)
	}
	n, err := l.Network(l.tab, 0, NetworkFilter{Types: []string{"api"}}, 0)
	if err != nil || len(n.Requests) != 1 || n.Requests[0].Status != 200 {
		t.Fatalf("%+v %v", n, err)
	}
	d, err := l.Request(l.ctx, l.tab, n.Requests[0].ID, true, 0)
	if err != nil || d.Body == nil || !strings.Contains(*d.Body, `"items"`) {
		t.Fatalf("%+v %v", d, err)
	}
	if all := fmt.Sprintf("%+v %s", d.Request, *d.Body); strings.Contains(all, "SECRET") {
		t.Errorf("a credential was read: %s", all)
	}
	v, err := l.Evaluate(l.ctx, l.tab, `console.log("x"); ({n: 2, el: document.querySelector("h1")})`, 0, 0)
	if err != nil || !strings.Contains(v.Value, "<h1>") || len(v.Logs) != 1 {
		t.Errorf("%+v %v", v, err)
	}
	if v, err = l.Evaluate(l.ctx, l.tab, `null.x`, 0, 0); err != nil || !strings.Contains(v.Exception, "TypeError") {
		t.Errorf("%+v %v", v, err)
	}
}

func TestFramesOfOtherSites(t *testing.T) {
	l := begin(t)
	l.open("http://outer.test/show?html=" + `<iframe src="http://inner.test/login.html" width=700 height=500></iframe>`)
	if came, err := l.Wait(l.ctx, l.tab, "idle", "", 5*time.Second); !came || err != nil {
		t.Fatal(came, err)
	}
	ref := l.ref(`textbox "Email"`)
	if !strings.HasPrefix(ref, "f1e") {
		t.Errorf("an element of another site's frame has the ref %s", ref)
	}
	l.do(Step{Action: "type", Ref: ref, Text: "you@example.com"})
	if o := l.outline(); !strings.Contains(o, "you@example.com") || strings.Contains(o, "SECRET") {
		t.Errorf("typing into the frame:\n%s", o)
	}
	if l.Challenged(l.ctx, l.tab) != "" {
		t.Error("a captcha where there is none")
	}
	l.open("http://outer.test/captcha.html")
	if l.Challenged(l.ctx, l.tab) == "" {
		t.Error("the captcha was not seen")
	}
}

func TestTabsAndTravel(t *testing.T) {
	l := begin(t)
	b := l.tab.Browser
	l.open("http://one.test/show?html=" + `<a href="http://two.test/frame.html" target=_blank>Open</a><script>alert("hi")</script>`)
	if told := l.tab.Told(); len(told) != 1 || told[0].Message != "hi" {
		t.Errorf("an alert stops nothing and is told: %+v", told)
	}
	r := l.do(Step{Action: "click", Ref: l.ref(`link "Open"`)})
	if len(r.NewTabs) != 1 {
		t.Fatalf("a new tab: %+v", r)
	}
	two := b.Tab(r.NewTabs[0])
	if came, err := l.Wait(l.ctx, two, "text", "In the frame", 5*time.Second); !came || err != nil {
		t.Errorf("the new tab cannot be read: %v %v", came, err)
	}
	if err := b.CloseTab(l.ctx, two); err != nil || len(b.Tabs()) != 1 {
		t.Errorf("%v, %d tabs", err, len(b.Tabs()))
	}
	l.open("http://two.test/frame.html")
	if a, err := l.tab.History(l.ctx, -1, 10*time.Second); a.Loading || err != nil || !strings.Contains(l.tab.URL(), "one.test") {
		t.Errorf("back: %v, at %s", err, l.tab.URL())
	}
	if _, err := l.tab.History(l.ctx, -5, time.Second); err == nil {
		t.Error("there is no page five back")
	}
	// A page whose picture never comes is there to read all the same.
	began := time.Now()
	a, err := l.tab.Navigate(l.ctx, "http://one.test/show?html=<p>words</p><img src=/never>", 20*time.Second)
	if err != nil || !a.Loading || time.Since(began) > 10*time.Second {
		t.Errorf("%+v %v after %s", a, err, time.Since(began))
	}
	if a, err := l.tab.Navigate(l.ctx, "https://10.255.254.1/", 10*time.Second); err != nil || a.Failed == "" || l.Refused("10.255.254.1", 443) == "" {
		t.Errorf("a private address: %+v %v", a, err)
	}
}
