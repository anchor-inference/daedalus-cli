package sources

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// patience is how long one fetch may take.
const patience = 3 * time.Minute

// Most an archive may weigh, and hold once it is unpacked. A small file can unpack to a great one.
const (
	maxDownload = 200 << 20
	maxUnpacked = 1 << 30
	maxEntries  = 100_000
)

// Tree is what was fetched, in a folder of its own.
type Tree struct {
	// Dir holds the files. Nothing in it is to be trusted: there may be links that lead out of it.
	Dir string
	// Commit is the commit of a repository, empty for a folder and for an archive.
	Commit string
	temp   string
}

// Close removes what was fetched.
func (t *Tree) Close() {
	if t != nil && t.temp != "" {
		_ = os.RemoveAll(t.temp)
	}
}

// Get fetches a source. A folder is used where it lies.
func Get(ctx context.Context, s Source) (*Tree, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	if s.Kind == Folder {
		if st, err := os.Stat(s.Where); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("there is no folder %s", s.Where)
		}
		return &Tree{Dir: s.Where}, nil
	}
	temp, err := os.MkdirTemp("", "dae-fetch-")
	if err != nil {
		return nil, err
	}
	t := &Tree{Dir: filepath.Join(temp, "tree"), temp: temp}
	if err := os.Mkdir(t.Dir, 0o700); err != nil {
		return nil, err
	}
	switch s.Kind {
	case Git:
		err = t.git(ctx, s)
	case Archive:
		err = t.archive(ctx, s.Where, s.SHA256)
	default:
		err = fmt.Errorf("%q is not a kind of source", s.Kind)
	}
	if err != nil {
		t.Close()
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("%s did not answer within %d minutes", s, int(patience.Minutes()))
		}
		return nil, err
	}
	return t, nil
}

var wholeCommit = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func (t *Tree) git(ctx context.Context, s Source) error {
	program, err := exec.LookPath("git")
	if err != nil {
		repo, ok := s.repository()
		if !ok {
			return errors.New("git is not installed, and only repositories at GitHub can be had without it")
		}
		ref := s.Ref
		if ref == "" {
			ref = "HEAD"
		}
		if err := t.archive(ctx, gitHub+repo+"/archive/"+ref+".tar.gz", ""); err != nil {
			return err
		}
		if t.Commit == "" {
			return errors.New("the archive of GitHub does not say which commit it is")
		}
		return nil
	}
	ref := s.Ref
	if ref == "" {
		ref = "HEAD"
	}
	// A template folder of the person may hold hooks, which git would copy and run.
	if _, err := git(ctx, program, t.Dir, "init", "--quiet", "--template="); err != nil {
		return err
	}
	if _, err := git(ctx, program, t.Dir, "fetch", "--quiet", "--depth", "1", "--no-tags", "--", s.Where, ref); err != nil {
		return explain(s, err)
	}
	if _, err := git(ctx, program, t.Dir, "checkout", "--quiet", "--detach", "FETCH_HEAD"); err != nil {
		return explain(s, err)
	}
	commit, err := git(ctx, program, t.Dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	t.Commit = strings.TrimSpace(commit)
	if wholeCommit.MatchString(s.Ref) && t.Commit != s.Ref {
		return fmt.Errorf("%s answered with the commit %s", s, t.Commit)
	}
	return os.RemoveAll(filepath.Join(t.Dir, ".git"))
}

// git runs one command of git that runs nothing else: no hooks, no filters that fetch, no transport
// that is a program named by the address, and no question nobody would see.
func git(ctx context.Context, program, dir string, args ...string) (string, error) {
	plain := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "protocol.ext.allow=never", "-c", "submodule.recurse=false", "-c", "core.autocrlf=false", "-c", "core.longpaths=true"}
	cmd := exec.CommandContext(ctx, program, append(plain, args...)...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	// Set by a program that runs inside a repository, such as a hook of it, and meant for that one.
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_TEMPLATE_DIR"} {
		cmd.Env = without(cmd.Env, name)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1", "GCM_INTERACTIVE=never", "LC_ALL=C")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -oBatchMode=yes")
	}
	var out, wrong bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &wrong
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if text := strings.TrimSpace(wrong.String()); text != "" {
			return "", errors.New(text)
		}
		return "", err
	}
	return out.String(), nil
}

func without(env []string, name string) []string {
	var out []string
	for _, entry := range env {
		if !strings.HasPrefix(entry, name+"=") {
			out = append(out, entry)
		}
	}
	return out
}

// explain says in a person's words what git said.
func explain(s Source, err error) error {
	text := err.Error()
	switch {
	case strings.Contains(text, "couldn't find remote ref") || strings.Contains(text, "not our ref"):
		return fmt.Errorf("%s has no version %s", Source{Kind: s.Kind, Where: s.Where}, s.Ref)
	case strings.Contains(text, "could not read Username") || strings.Contains(text, "Authentication failed") || strings.Contains(text, "Repository not found"):
		return fmt.Errorf("there is no repository %s, or it is private and git is not signed in to it", Source{Kind: s.Kind, Where: s.Where})
	}
	lines := strings.Split(text, "\n")
	return fmt.Errorf("%s could not be fetched: %s", s, strings.TrimPrefix(lines[len(lines)-1], "fatal: "))
}

// archive downloads one and unpacks it.
func (t *Tree) archive(ctx context.Context, address, want string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "daedalus-cli")
	client := http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" && !loopback(r.URL.Hostname()) {
			return errors.New("it leads to an address without https")
		}
		if len(via) >= 10 {
			return errors.New("it leads from one address to the next")
		}
		return nil
	}}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%s could not be fetched: %w", address, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", address, response.Status)
	}
	file, err := os.Create(filepath.Join(t.temp, "archive"))
	if err != nil {
		return err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(response.Body, maxDownload+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if n > maxDownload {
		return fmt.Errorf("%s is larger than %d MB", address, maxDownload>>20)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); want != "" && !strings.EqualFold(got, want) {
		return fmt.Errorf("%s is not what its publisher says it is: its SHA-256 is %s", address, got)
	}
	if err := bounded(file.Name()); err != nil {
		return fmt.Errorf("the archive %s cannot be used: %w", address, err)
	}
	if err := fetch.Unpack(ctx, file.Name(), t.Dir, nil); err != nil {
		return fmt.Errorf("the archive %s cannot be used: %w", address, err)
	}
	t.Commit = commitOf(file.Name())
	return t.descend()
}

// bounded reads an archive through without writing anything, and refuses one that is small and unpacks
// to a great deal. Who published it is nobody dae knows.
func bounded(archive string) error {
	entries, left := 0, int64(maxUnpacked)
	return fetch.Entries(archive, func(e fetch.Entry) error {
		if entries++; entries > maxEntries {
			return fmt.Errorf("it holds more than %d files", maxEntries)
		}
		if !e.Mode.IsRegular() || e.Hard {
			return nil
		}
		n, err := io.Copy(io.Discard, io.LimitReader(e.Body, left+1))
		if left -= n; left < 0 {
			return fmt.Errorf("it unpacks to more than %d MB", maxUnpacked>>20)
		}
		return err
	}, nil)
}

// commitOf is the commit `git archive` writes at the start of a .tar.gz, which is how GitHub makes its
// archives. Empty is that it does not say.
func commitOf(archive string) string {
	file, err := os.Open(archive)
	if err != nil {
		return ""
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return ""
	}
	header, err := tar.NewReader(unzipped).Next()
	if err != nil || header.Typeflag != tar.TypeXGlobalHeader || !wholeCommit.MatchString(header.PAXRecords["comment"]) {
		return ""
	}
	return header.PAXRecords["comment"]
}

// descend goes into the one folder an archive usually has at its top.
func (t *Tree) descend() error {
	entries, err := os.ReadDir(t.Dir)
	if err != nil {
		return err
	}
	if len(entries) == 1 && entries[0].IsDir() {
		t.Dir = filepath.Join(t.Dir, entries[0].Name())
	}
	return nil
}
