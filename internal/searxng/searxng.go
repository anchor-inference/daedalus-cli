// Package searxng is the component of a search engine of one's own: SearXNG, which asks the big engines
// from this machine and needs no key. This package installs it into `<data>/searxng`; the engine starts
// it with the first search that needs it, and it ends when the last program that used it is gone
// (engine/crates/extend/src/web/local.rs and files/serve.py).
package searxng

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// SearXNG publishes no releases: a commit of its repository is its version. With another commit the
// digest changes, and requirements.txt is made anew from its own:
//
//	uv pip compile --universal --generate-hashes --python-version 3.10 --no-header --no-annotate requirements.txt
const (
	commit  = "3fdc6d753a339b5f4a7dc5842c94c0d8324726f1"
	version = "2026.9.8+3fdc6d753"
	archive = "https://github.com/searxng/searxng/archive/" + commit + ".tar.gz"
	digest  = "99656d7b2b72b97c716b0d43f83536183dc8cec94aeb6dbda604c5d4f0b672e0"
	// size is about what the archive and the packages weigh together.
	size = 38 << 20
)

// source is the archive. A variable for the tests. GitHub packs it when it is asked for and does not say
// how long it is.
var source = fetch.File{URL: archive, SHA256: digest}

var (
	//go:embed files/requirements.txt
	requirements []byte
	//go:embed files/serve.py
	serve []byte
	//go:embed files/settings.yml
	settings []byte
)

// Feature is the component.
type Feature struct{ dir string }

// New is the component that lives in dataDir.
func New(dataDir string) *Feature { return &Feature{dir: filepath.Join(dataDir, "searxng")} }

func (f *Feature) Info() feature.Info {
	return feature.Info{
		ID:      "searxng",
		Title:   "SearXNG",
		Summary: "A search engine of your own on this machine, without a key",
		Description: "SearXNG asks Google, Bing, Brave, DuckDuckGo, Yahoo and Wikipedia from this machine and puts their answers together. " +
			"There is no account and no bill, and no service sees your searches beside those engines.\n\n" +
			"It asks them the way a browser does, from your own address. They may refuse it for a few minutes after many searches; then the next service of /websearch answers.\n\n" +
			"It is a free program of its own under the AGPL, which dae downloads and does not change. It needs Python 3.10 to 3.14, or uv. " +
			"It starts with the first search, listens on this machine alone and ends a minute after the last dae has closed.",
		Size: size,
	}
}

// mark is what the installation writes last: the engine takes SearXNG for installed when it is there.
type mark struct {
	Version string `json:"version"`
}

func (f *Feature) path(name string) string { return filepath.Join(f.dir, name) }

func (f *Feature) State(ctx context.Context) feature.State {
	text, err := os.ReadFile(f.path("installed.json"))
	if err != nil {
		if _, err := find(ctx); err != nil {
			return feature.State{Condition: feature.Unavailable, Text: err.Error()}
		}
		return feature.State{Condition: feature.Missing, Text: "not installed"}
	}
	var m mark
	_ = json.Unmarshal(text, &m)
	if _, err := os.Stat(python(f.path("venv"))); err != nil {
		return feature.State{Condition: feature.Broken, Text: "The Python it was installed with is gone. Install it again."}
	}
	if m.Version != version {
		return feature.State{Condition: feature.Ready, Text: fmt.Sprintf("version %s; remove it and install it again for %s", m.Version, version)}
	}
	return feature.State{Condition: feature.Ready, Text: "version " + version + ", starts with the first search"}
}

func (f *Feature) Settings(context.Context) []feature.Setting {
	return []feature.Setting{{Key: "services", Label: "Search services", Kind: feature.Open, Value: "/websearch",
		Help: "Which services are asked, and in which order. SearXNG is one of them."}}
}

func (f *Feature) Set(_ context.Context, key string, _ any) error {
	return fmt.Errorf("SearXNG has no setting %q", key)
}

func (f *Feature) Install(ctx context.Context, report func(feature.Progress)) error {
	make, err := find(ctx)
	if err != nil {
		return err
	}
	// What was downloaded of the archive stays, so that another try goes on from there.
	if err := f.clear(ctx, "src", "venv", "download"); err != nil {
		return err
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}
	const step = "Downloading SearXNG"
	report(feature.Progress{Step: step})
	packed, unpacked := f.path("searxng.tar.gz"), f.path("download")
	err = source.Get(ctx, packed, func(done, total int64) {
		report(feature.Progress{Step: step, Done: done, Total: total})
	})
	if err != nil {
		return fmt.Errorf("SearXNG could not be downloaded: %w", err)
	}
	if err := fetch.Unpack(ctx, packed, unpacked, nil); err != nil {
		return err
	}
	// The program and its licence; the rest is documentation and tools for its developers.
	top := filepath.Join(unpacked, "searxng-"+commit)
	if err := os.MkdirAll(f.path("src"), 0o755); err != nil {
		return err
	}
	for _, name := range []string{"searx", "LICENSE"} {
		if err := os.Rename(filepath.Join(top, name), filepath.Join(f.path("src"), name)); err != nil {
			return err
		}
	}
	if err := errors.Join(os.RemoveAll(unpacked), os.Remove(packed)); err != nil {
		return err
	}
	for name, text := range map[string][]byte{
		"src/searx/version_frozen.py": []byte(frozen),
		"requirements.txt":            requirements,
		"serve.py":                    serve,
		"settings.yml":                settings,
	} {
		if err := os.WriteFile(f.path(name), text, 0o600); err != nil {
			return err
		}
	}

	report(feature.Progress{Step: "Making a Python environment with " + make.name})
	if err := run(ctx, f.dir, make.env(f.path("venv")), func(string) {}); err != nil {
		return fmt.Errorf("the Python environment could not be made: %w", err)
	}
	packages := int64(strings.Count("\n"+string(requirements), "=="))
	seen := int64(0)
	err = run(ctx, f.dir, make.packages(f.path("venv"), f.path("requirements.txt")), func(line string) {
		// pip names each package as it comes to it, uv only at the end.
		if strings.HasPrefix(line, "Collecting ") {
			seen = min(seen+1, packages)
		}
		report(feature.Progress{Step: "Installing the packages it needs", Done: seen, Total: packages, Unit: "packages"})
	})
	if err != nil {
		return fmt.Errorf("the packages it needs could not be installed: %w", err)
	}

	report(feature.Progress{Step: "Trying it"})
	const try = "import lxml.etree, msgspec, curl_cffi, yaml, babel, flask, werkzeug"
	if err := run(ctx, f.dir, []string{python(f.path("venv")), "-I", "-c", try}, func(string) {}); err != nil {
		return fmt.Errorf("what was installed does not run here: %w", err)
	}
	text, err := json.Marshal(mark{Version: version})
	if err != nil {
		return err
	}
	return os.WriteFile(f.path("installed.json"), text, 0o600)
}

// frozen tells SearXNG its version, which it otherwise reads from the history that an archive has not.
const frozen = `VERSION_STRING = "` + version + `"
VERSION_TAG = "` + version + `"
DOCKER_TAG = ""
GIT_URL = "https://github.com/searxng/searxng"
GIT_BRANCH = "` + commit + `"
`

// Remove takes it away.
func (f *Feature) Remove(ctx context.Context) error { return f.clear(ctx, "") }

// clear ends the instance and deletes these parts, the mark first: what is half gone must not look as if
// it were there.
func (f *Feature) clear(ctx context.Context, parts ...string) error {
	if err := os.Remove(f.path("installed.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f.stop(ctx)
	for _, part := range parts {
		if err := os.RemoveAll(f.path(part)); err != nil {
			return fmt.Errorf("a part of it could not be removed, try again in a moment: %w", err)
		}
	}
	return nil
}

// stop ends the instance that runs, if one does, and waits until it is gone: Windows keeps the files of a
// program that runs. Whoever answers on its port without knowing its mark is another program.
func (f *Feature) stop(ctx context.Context) {
	text, err := os.ReadFile(f.path("endpoint.json"))
	if err != nil {
		return
	}
	var endpoint struct {
		Lease int    `json:"lease"`
		Mark  string `json:"mark"`
	}
	if json.Unmarshal(text, &endpoint) != nil {
		return
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	c, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", endpoint.Lease))
	if err != nil {
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	from := bufio.NewReader(c)
	if hello, err := from.ReadString('\n'); err != nil || strings.TrimSpace(hello) != endpoint.Mark {
		return
	}
	if _, err := fmt.Fprintf(c, "stop %s\n", endpoint.Mark); err != nil {
		return
	}
	for err == nil {
		_, err = from.ReadString('\n')
	}
}
