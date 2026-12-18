package page

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/cdp"
)

// Download is a file a page gave.
type Download struct {
	Name string
	URL  string
	Size int64
	// State is "in progress", "completed", "canceled" or "failed"; Path is where a completed one is.
	State, Path string

	seq int
}

// BrowserEvent follows downloads, which Chromium announces on the browser, not on the page.
func (p *Model) BrowserEvent(e cdp.Event) {
	switch e.Method {
	case "Browser.downloadWillBegin":
		var d struct {
			GUID              string `json:"guid"`
			URL               string `json:"url"`
			SuggestedFilename string `json:"suggestedFilename"`
		}
		if json.Unmarshal(e.Params, &d) != nil {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.files == nil {
			p.files = map[string]*Download{}
		}
		f := &Download{Name: safeName(d.SuggestedFilename), URL: RedactURL(d.URL), State: "in progress", seq: len(p.order) + 1}
		p.files[d.GUID] = f
		p.order = append(p.order, f)
	case "Browser.downloadProgress":
		var d struct {
			GUID          string  `json:"guid"`
			ReceivedBytes float64 `json:"receivedBytes"`
			State         string  `json:"state"`
		}
		if json.Unmarshal(e.Params, &d) != nil {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		f := p.files[d.GUID]
		if f == nil {
			return
		}
		f.Size = int64(d.ReceivedBytes)
		switch d.State {
		case "completed":
			f.Path, f.State = keep(filepath.Join(p.Downloads, d.GUID), p.Keep, f.Name), "completed"
			if f.Path == "" {
				f.State = "failed"
			}
			delete(p.files, d.GUID)
		case "canceled":
			f.State = "canceled"
			delete(p.files, d.GUID)
			_ = os.Remove(filepath.Join(p.Downloads, d.GUID))
		}
	}
}

// keep moves a finished file to its own name in dir, with a number where the name is taken, and
// returns where it is. Nothing the agent downloaded is ever replaced, and nothing is made executable.
func keep(from, dir, name string) string {
	if os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	ext := filepath.Ext(name)
	for i := 1; i < 1000; i++ {
		to := filepath.Join(dir, name)
		if i > 1 {
			to = filepath.Join(dir, strings.TrimSuffix(name, ext)+"-"+strconv.Itoa(i)+ext)
		}
		// The name is taken first: two downloads may end at once.
		f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return ""
		}
		f.Close()
		if os.Rename(from, to) != nil {
			_ = os.Remove(to)
			return ""
		}
		_ = os.Chmod(to, 0o600)
		return to
	}
	return ""
}

func (p *Model) downloads() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.order)
}

// DownloadsSince are the files that began after the first n, waiting a moment for those on their way:
// most are small, and a file that is there is worth more than the word that it is coming.
func (p *Model) DownloadsSince(n int, wait time.Duration) []Download {
	for until := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		p.mu.Lock()
		var out []Download
		pending := false
		for _, f := range p.order[min(n, len(p.order)):] {
			out = append(out, *f)
			pending = pending || f.State == "in progress"
		}
		p.mu.Unlock()
		if !pending || time.Now().After(until) {
			return out
		}
	}
}

// Files are all downloads, oldest first.
func (p *Model) Files() []Download { return p.DownloadsSince(0, 0) }

// safeName is a file name that is one plain part on every system: no folders, no dots that climb or
// hide, none of the characters Windows gives a meaning.
func safeName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimLeft(strings.TrimRight(strings.TrimSpace(name), ". "), ".")
	if r := []rune(name); len(r) > 100 {
		ext := []rune(filepath.Ext(name))
		if len(ext) > 10 {
			ext = nil
		}
		name = string(r[:100-len(ext)]) + string(ext)
	}
	if name == "" {
		return "download"
	}
	return name
}
