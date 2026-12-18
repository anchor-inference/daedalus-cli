// Package update replaces this program and the engine beside it with those of a newer release, and
// says that there is one.
//
// A release is trusted for its signature and nothing else: SHA256SUMS.sig is the project's signature
// over the release's tag and its SHA256SUMS, and the archive must match that file. Where the files
// came from, and over what, does not matter. scripts/install.sh checks the same.
package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// Variable names another place to take releases from: a mirror, or a test's. The signature is
// checked there too.
const Variable = "DAE_RELEASES"

const home = "https://github.com/anchor-inference/daedalus-cli/releases"

// largest bounds a program of a release, which is some twenty megabytes.
const largest = 256 << 20

// ErrNone means that nothing has been released yet.
var ErrNone = errors.New("there is no release yet")

// Source is where releases are.
type Source struct {
	url    string
	client *http.Client
}

// Releases is the source in force: this repository's releases, or what DAE_RELEASES names.
func Releases() *Source {
	url := home
	if v := os.Getenv(Variable); v != "" {
		url = strings.TrimRight(v, "/")
	}
	return &Source{url: url, client: &http.Client{}}
}

var versionText = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// Parse is a version as a person writes it, with or without the tag's v, as this package names it.
func Parse(text string) (string, error) {
	tag := "v" + strings.TrimPrefix(text, "v")
	if !versionText.MatchString(text) || !semver.IsValid(tag) {
		return "", fmt.Errorf("%q is not a version such as 0.1.0", text)
	}
	return tag[1:], nil
}

// Newer reports whether version a comes after b.
func Newer(a, b string) bool { return semver.Compare("v"+a, "v"+b) > 0 }

// Newest is the version of the latest release. GitHub answers `latest` with a redirect to the
// release's tag, which needs no API and so has no hourly limit to run into.
func (s *Source) Newest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.url+"/latest", nil)
	if err != nil {
		return "", err
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("look for a newer release: %w", err)
	}
	_ = res.Body.Close()
	if res.StatusCode >= 400 && res.StatusCode != http.StatusNotFound {
		return "", fmt.Errorf("look for a newer release: %s answered %s", s.url, res.Status)
	}
	to, err := res.Location()
	if err != nil || path.Base(path.Dir(to.Path)) != "tag" {
		return "", ErrNone
	}
	return Parse(path.Base(to.Path))
}

// asset is the archive of this system.
func asset() string {
	name := "daedalus-cli-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		return name + ".zip"
	}
	return name + ".tar.gz"
}

// Fetch puts the two programs of a release into dir, after its signature and checksum were checked
// and both programs have said on this machine that they are that version.
func (s *Source) Fetch(ctx context.Context, version, dir string) error {
	tag, name := "v"+version, asset()
	from := s.url + "/download/" + tag + "/"
	sums, err := s.text(ctx, from+"SHA256SUMS")
	if err != nil {
		return err
	}
	signature, err := s.text(ctx, from+"SHA256SUMS.sig")
	if err != nil {
		return err
	}
	if err := verify(releaseKey, tag, sums, signature); err != nil {
		return fmt.Errorf("release %s: %w", tag, err)
	}
	archive := filepath.Join(dir, name)
	want := listed(sums, name)
	if want == "" {
		return fmt.Errorf("release %s has no build for %s/%s", tag, runtime.GOOS, runtime.GOARCH)
	}
	if err := (fetch.File{URL: from + name, SHA256: want}).Get(ctx, archive, nil); err != nil {
		return err
	}
	if err := unpack(archive, dir); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	for _, p := range []struct{ file, says string }{{Client, "dae " + version}, {Engine, "dae-engine " + version}} {
		// What does not start here (another C library, a processor too old) must not replace what does.
		out, err := exec.CommandContext(ctx, filepath.Join(dir, p.file), "--version").Output()
		if err != nil {
			return fmt.Errorf("the new %s does not start on this machine: %w", p.file, err)
		}
		if said := strings.TrimSpace(string(out)); said != p.says {
			return fmt.Errorf("the new %s says it is %q", p.file, said)
		}
	}
	return nil
}

func (s *Source) get(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("%s answered %s", url, res.Status)
	}
	return res.Body, nil
}

func (s *Source) text(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := s.get(ctx, url)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(io.LimitReader(body, 1<<20))
}
