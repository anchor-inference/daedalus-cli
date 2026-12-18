package local

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser"
	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// A whole conversation with the browser, in which the person is asked once about a site. It is skipped
// where there is no browser.
func TestTheAgentUsesAPage(t *testing.T) {
	found := chromium.Find()
	if len(found) == 0 {
		t.Skip("no Chromium here")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><title>Counter</title><h1>Count</h1><button onclick="this.textContent = 'Count ' + (window.n = (window.n || 0) + 1)">Count 0</button>`)
	}))
	defer site.Close()
	o := equipped(t)
	if err := (feature.Config{Dir: o.ConfigDir}).Set(browser.ID, "browser", found[0].ID); err != nil {
		t.Fatal(err)
	}
	o.Mode = mode(permission.Ask)
	click := aside("BrowserAct", m{"steps": []m{{"action": "click", "ref": "e1"}}})
	p, _ := start(t, o, m{"replies": m{"main": []m{
		says("", aside("BrowserOpen", m{"url": site.URL})),
		says("", click), says("", click),
		says("", aside("BrowserRead", m{"what": "picture"})),
		says("It counts."),
	}}}, tui.StartRequest{})
	// A browser that starts for the first time on a busy machine may take as long as it is given.
	p.patience = 2 * time.Minute
	p.send("Try the counter")
	r := until[tui.PermissionRequested](p, nil).Request
	if r.Tool != "BrowserAct" || !strings.Contains(r.Text, "click button “Count 0”\non 127.0.0.1") || r.Similar == "" {
		t.Errorf("the question: %+v", r)
	}
	if err := p.Decide(p.ctx(), r.ID, tui.Decision{Kind: tui.Allow}); err != nil {
		t.Fatal(err)
	}
	p.ended()
	for _, e := range p.events {
		if again, ok := e.(tui.PermissionRequested); ok && again.Request.ID != r.ID {
			t.Errorf("asked again: %+v", again.Request)
		}
	}
	main := p.asked("main")
	contains(t, "the first request", text(main[0]), true, "- BrowserOpen(go?, new_tab?, tab?, url?, window?): Open a web page in a real browser", "- BrowserAct(steps, tab?): Act on the page")
	contains(t, "the first request", text(main[0]), false, "double_click")
	contains(t, "the last request", text(main[len(main)-1]), true, `button "Count 0" [ref=e1]`, "Clicked button “Count 1”", "A picture of it, 1280x800", `image/jpeg`)

	p.Close()
	if left, _ := os.ReadDir(filepath.Join(o.DataDir, "browser", "temp")); len(left) > 0 {
		t.Errorf("a profile was left: %v", left)
	}
}
