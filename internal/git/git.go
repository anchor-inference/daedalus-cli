// Package git runs git in the folders people work in.
//
// Git starts programs that the configuration of a repository names, and that configuration lies in the
// folder: whoever packed it can have written it, and put hooks beside it. So where nobody has said that
// they trust the folder, git is told to start none of them.
package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Run runs a command in a folder and returns what it printed. What went wrong is git's own word.
//
// In a folder that is not trusted no hook runs, no file monitor and no filter. Nothing is fetched, also
// not what a partial clone lacks, and submodules are passed over, since each has a configuration of its
// own. Files a filter fills, such as those of Git LFS, stay as they were committed.
func Run(ctx context.Context, dir string, trusted bool, args ...string) (string, error) {
	return command(ctx, dir, trusted, nil, args)
}

// Look runs a command that only reads, for a screen. It takes no lock, since the person or the agent may
// be committing at the same moment, and starts no file monitor.
func Look(ctx context.Context, dir string, trusted bool, args ...string) (string, error) {
	return command(ctx, dir, trusted, []string{"--no-optional-locks", "-c", "core.fsmonitor=false"}, args)
}

func command(ctx context.Context, dir string, trusted bool, options, args []string) (string, error) {
	var env []string
	if !trusted {
		quiet, err := nothingRuns(ctx, dir, args)
		if err != nil {
			return "", err
		}
		options = append(options, quiet...)
		// A commit that is not there is fetched when it is asked for, and the repository says by what
		// program. The first of the two is for a git before 2.45.
		env = []string{"GIT_ALLOW_PROTOCOL=none", "GIT_NO_LAZY_FETCH=1"}
		switch args[0] {
		case "status":
			args = slices.Insert(slices.Clone(args), 1, "--ignore-submodules=all")
		case "diff":
			args = slices.Insert(slices.Clone(args), 1, "--ignore-submodules=all", "--no-ext-diff", "--no-textconv")
		}
	}
	return run(ctx, dir, options, env, args)
}

// nothingRuns are the options with which a command starts no program of the repository's.
func nothingRuns(ctx context.Context, dir string, args []string) ([]string, error) {
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// Nothing can lie below a file, on no system. An empty value would mean the root of the disk.
	options := []string{"-c", "core.hooksPath=" + filepath.Join(program, "none"), "-c", "core.fsmonitor=false"}
	seen := map[string]bool{}
	folders := []string{dir}
	if len(args) > 2 && args[0] == "worktree" && args[1] == "remove" {
		// It looks for changes in there, and a configuration can have parts for one worktree alone.
		folders = append(folders, args[len(args)-1])
	}
	for _, folder := range folders {
		// Filters have names, and there is no option against all of them. The person's own go too: what the
		// one of Git LFS starts is written in the repository.
		names, err := run(ctx, folder, nil, nil, []string{"config", "--list", "--null", "--name-only"})
		if err != nil {
			return nil, err
		}
		for name := range strings.SplitSeq(names, "\x00") {
			section, _, _ := strings.Cut(name, ".")
			last := strings.LastIndexByte(name, '.')
			if section != "filter" && section != "hook" || last <= len(section) {
				continue
			}
			driver := name[:last]
			if seen[driver] {
				continue
			}
			seen[driver] = true
			if strings.Contains(driver, "=") {
				// The option would end there, and change another one.
				return nil, fmt.Errorf("the configuration of the repository has a %s with a name that cannot be switched off, %q. Start dae there once and say that you trust the folder", section, driver)
			}
			if section == "hook" {
				options = append(options, "-c", driver+".enabled=false")
				continue
			}
			options = append(options, "-c", driver+".clean=", "-c", driver+".smudge=", "-c", driver+".process=", "-c", driver+".required=false")
		}
	}
	return options, nil
}

func run(ctx context.Context, dir string, options, env, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(options, []string{"-C", dir}, args)...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) && len(failed.Stderr) > 0 {
		err = errors.New(strings.TrimSpace(string(failed.Stderr)))
	}
	return string(out), err
}
