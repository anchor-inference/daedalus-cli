package browser

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/browser/netwall"
	"github.com/anchor-inference/daedalus-cli/internal/browser/page"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
	"github.com/anchor-inference/daedalus-cli/internal/tether"
)

// profile is a folder with a browser's profile in it, taken by one browser at a time.
type profile struct {
	dir  string
	lock *os.File
	temp bool
}

// newWall is another one in tests, which have their own names and no network.
var newWall = func() *netwall.Wall { return &netwall.Wall{} }

var errTaken = errors.New("the profile is in use")

func (p *profile) path() string { return filepath.Join(p.dir, "profile") }

func takeProfile(dir string) (*profile, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if mine, err := installs.TryLock(lock); err != nil || !mine {
		lock.Close()
		return nil, errors.Join(errTaken, err)
	}
	return &profile{dir: dir, lock: lock}, nil
}

func (p *profile) release() {
	p.lock.Close()
	if !p.temp {
		return
	}
	// The last of the browser's processes may hold a file of it for a moment.
	for range 20 {
		if os.RemoveAll(p.dir) == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// kept is where the profile that outlives a conversation is.
func (f Feature) kept() string { return filepath.Join(f.dir(), "kept") }

func (f Feature) temps() string { return filepath.Join(f.dir(), "temp") }

// tempProfile makes a clean profile, and deletes those that a crash left behind where nobody else did.
func (f Feature) tempProfile() (*profile, error) {
	left, _ := os.ReadDir(f.temps())
	for _, e := range left {
		if p, err := takeProfile(filepath.Join(f.temps(), e.Name())); err == nil {
			p.temp = true
			p.release()
		}
	}
	if err := os.MkdirAll(f.temps(), 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(f.temps(), "")
	if err != nil {
		return nil, err
	}
	p, err := takeProfile(dir)
	if err != nil {
		return nil, err
	}
	p.temp = true
	return p, nil
}

// running is a browser that was started, with all that belongs to it.
type running struct {
	*chromium.Browser
	page   *page.Model
	wall   *netwall.Wall
	window bool
	ends   []func()
}

// start starts a browser on a profile. Files that pages give go to keep.
func (p *profile) start(ctx context.Context, program chromium.Installed, window bool, keep string, t *tether.Tether, log *slog.Logger) (*running, error) {
	r := &running{wall: newWall(), window: window}
	arriving := filepath.Join(p.dir, "arriving")
	r.page = &page.Model{Downloads: arriving, Keep: keep}
	// What an earlier browser was still receiving when it was killed.
	_ = os.RemoveAll(arriving)
	if err := errors.Join(os.Mkdir(arriving, 0o700), r.wall.Listen()); err != nil {
		return nil, err
	}
	r.ends = append(r.ends, r.wall.Close)
	r.page.Refused = r.wall.Refused
	var err error
	r.Browser, err = chromium.Start(ctx, chromium.Options{Path: program.Path, Profile: p.path(), Downloads: arriving, Window: window,
		Wall: r.wall, Log: log, OnTab: r.page.TabEvent, OnBrowser: r.page.BrowserEvent,
		Started: func(pid int) { r.ends = append(r.ends, t.Hold(pid)) }})
	if err != nil {
		r.end()
		return nil, err
	}
	return r, nil
}

func (r *running) end() {
	for i := len(r.ends) - 1; i >= 0; i-- {
		r.ends[i]()
	}
}

func (r *running) close() {
	r.Browser.Close()
	r.end()
}
