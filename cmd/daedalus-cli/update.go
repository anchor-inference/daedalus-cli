package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/update"
)

const updateUsage = `Replaces dae and its engine with those of the newest release.

  %[1]s update              install the newest release, if it is newer
  %[1]s update --check      only say whether there is one
  %[1]s update <version>    install that release, older ones too

The release's signature is checked before anything is replaced. Conversations that are open go on
with the version they were started with; the background service takes the new one, and what runs in it
goes on.

Once a day an interactive start looks whether there is a newer release and says so when you leave.
%[1]s config set update_check false  turns that off.
`

func cmdUpdate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var check, help bool
	fs.BoolVar(&check, "check", false, "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(permute(fs, args)); err != nil {
		return fail(stderr, usageError{fmt.Errorf("update: %w", err)})
	}
	if help {
		fmt.Fprintf(stdout, updateUsage, name())
		return 0
	}
	if fs.NArg() > 1 || check && fs.NArg() > 0 {
		return fail(stderr, usageError{fmt.Errorf("update takes one version; `%s update --help` says more", name())})
	}
	if version == engine.Development {
		return fail(stderr, errors.New("this dae was built by hand and has no version to update: scripts/install.sh --from-source builds it again"))
	}
	ctx, cancel := signalContext()
	defer cancel()
	releases := update.Releases()
	want, err := fs.Arg(0), error(nil)
	if want != "" {
		if want, err = update.Parse(want); err != nil {
			return fail(stderr, usageError{err})
		}
	} else if want, err = releases.Newest(ctx); err != nil {
		return fail(stderr, err)
	}
	if check {
		if update.Newer(want, version) {
			fmt.Fprintf(stdout, "dae %s is out; this is %s. `%s update` installs it.\n", want, version, name())
		} else {
			fmt.Fprintf(stdout, "dae %s is the newest.\n", version)
		}
		return 0
	}
	folder, err := update.Folder()
	if err != nil {
		return fail(stderr, err)
	}
	// An engine of another version is an update cut short or a file copied by hand: the same release
	// is put there again.
	if whole := engineVersion(ctx, folder) == version; whole && (want == version || fs.NArg() == 0 && !update.Newer(want, version)) {
		fmt.Fprintf(stdout, "dae %s is installed already.\n", version)
		return 0
	}
	staged, err := update.Stage(folder)
	if err != nil {
		return fail(stderr, err)
	}
	defer os.RemoveAll(staged)
	fmt.Fprintf(stdout, "Downloading dae %s…\n", want)
	if err := releases.Fetch(ctx, want, staged); err != nil {
		return fail(stderr, fmt.Errorf("nothing was changed: %w", err))
	}
	if err := update.Replace(staged, folder); err != nil {
		return fail(stderr, fmt.Errorf("the update was not installed: %w", err))
	}
	if want == version {
		fmt.Fprintf(stdout, "dae %s is installed again.\n", want)
		return 0
	}
	refreshService()
	fmt.Fprintf(stdout, "dae %s is installed in place of %s. Conversations that are open go on with %[2]s.\n", want, version)
	return 0
}

// engineVersion is what the engine in a folder says it is, empty when it does not answer.
func engineVersion(ctx context.Context, folder string) string {
	out, _ := exec.CommandContext(ctx, filepath.Join(folder, update.Engine), "--version").Output()
	return strings.TrimSpace(strings.TrimPrefix(string(out), "dae-engine "))
}

// newRelease looks for a newer release while a conversation is shown, unless the person turned that
// off. The channel stays empty when there is nothing to say.
func newRelease(ctx context.Context) <-chan string {
	if version == engine.Development {
		return nil
	}
	on := true
	dir, err := config.Dir()
	if err != nil {
		return nil
	}
	if o, err := config.ReadObject(filepath.Join(dir, "config.json")); err == nil {
		o.Get("update_check", &on)
	}
	data, err := config.DataDir()
	if err != nil || !on {
		return nil
	}
	return update.Daily(ctx, data, version)
}
