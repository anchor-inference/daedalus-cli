package searxng

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// maker is what makes the environment: uv, which brings a Python of its own when it has to, or a
// Python that is here.
type maker struct {
	name string
	// env makes the environment in a folder, packages installs a list of requirements into it.
	env      func(folder string) []string
	packages func(folder, list string) []string
}

// The versions there are packages for. A newer Python has to wait for the next requirements.txt.
const (
	// probe succeeds in a Python that can make an environment with pip in it. Debian takes that part out.
	probe  = `import sys, venv, ensurepip; sys.exit(not (3, 10) <= sys.version_info[:2] <= (3, 14))`
	wanted = ">=3.10,<3.15"
)

// noPython says what helps, for the system this is.
func noPython() string {
	help := "Install Python from python.org, or uv from docs.astral.sh/uv, and look again."
	switch runtime.GOOS {
	case "linux":
		help = "Install python3-venv with the package manager (on Debian and Ubuntu: sudo apt install python3-venv), or uv from docs.astral.sh/uv, and look again."
	case "darwin":
		help = "Install one with brew install python, or uv with brew install uv, and look again."
	}
	return "It needs Python 3.10 to 3.14, which is not here. " + help
}

// find looks for what can make the environment. A variable for the tests.
var find = func(ctx context.Context) (maker, error) {
	// Only wheels: nothing is built here, and no package runs code of its own while it is installed.
	rules := []string{"--require-hashes", "--only-binary", ":all:", "-r"}
	if uv, err := exec.LookPath("uv"); err == nil {
		return maker{
			name: "uv",
			env: func(folder string) []string {
				return []string{uv, "venv", "--no-project", "--python", wanted, folder}
			},
			packages: func(folder, list string) []string {
				return append(append([]string{uv, "pip", "install", "--python", python(folder)}, rules...), list)
			},
		}, nil
	}
	candidates := [][]string{{"python3"}, {"python3.14"}, {"python3.13"}, {"python3.12"}, {"python3.11"}, {"python3.10"}, {"python"}}
	if runtime.GOOS == "windows" {
		// `python3` there may be a stub that opens the shop.
		candidates = [][]string{{"py", "-3"}, {"py", "-3.14"}, {"py", "-3.13"}, {"py", "-3.12"}, {"python"}}
	}
	for _, c := range candidates {
		path, err := exec.LookPath(c[0])
		if err != nil {
			continue
		}
		start := append([]string{path}, c[1:]...)
		asked, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = command(asked, "", append(append([]string{}, start...), "-I", "-c", probe)).Run()
		cancel()
		if err != nil {
			continue
		}
		return maker{
			name: "Python",
			env: func(folder string) []string {
				return append(append([]string{}, start...), "-I", "-m", "venv", folder)
			},
			packages: func(folder, list string) []string {
				return append(append([]string{python(folder), "-I", "-m", "pip", "install", "--disable-pip-version-check", "--no-input"}, rules...), list)
			},
		}, nil
	}
	return maker{}, errors.New(noPython())
}

// python is the interpreter of an environment.
func python(folder string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(folder, "Scripts", "python.exe")
	}
	return filepath.Join(folder, "bin", "python")
}

func command(ctx context.Context, dir string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	quiet(cmd)
	return cmd
}

// run runs a step in dir and hands on each line it prints. The error ends with the last of them, which is
// where pip and uv say what is wrong.
var run = func(ctx context.Context, dir string, args []string, line func(string)) error {
	cmd := command(ctx, dir, args)
	out, in := io.Pipe()
	cmd.Stdout, cmd.Stderr = in, in
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		in.Close()
		done <- err
	}()
	var last []string
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		text := strings.TrimSpace(lines.Text())
		if text == "" {
			continue
		}
		line(text)
		if last = append(last, text); len(last) > 6 {
			last = last[1:]
		}
	}
	// A line too long for the scanner must not leave the program waiting for a reader.
	_, _ = io.Copy(io.Discard, out)
	if err := <-done; err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s: %w: %s", filepath.Base(args[0]), err, strings.Join(last, " "))
	}
	return nil
}
