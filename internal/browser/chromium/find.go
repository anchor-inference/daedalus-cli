// Package chromium finds a Chromium, starts it on a profile of its own behind the network wall, and
// follows its tabs over its debugging pipe. What is on a page is the business of package page.
package chromium

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Installed is a browser of the person's own.
type Installed struct{ ID, Name, Path string }

// Find lists the browsers of this machine that can be driven: Google Chrome, Chromium and Microsoft
// Edge. Firefox and Safari do not speak the protocol.
func Find() []Installed {
	var found []Installed
	add := func(id, name string, paths ...string) {
		for _, p := range paths {
			if p = executable(p); p != "" {
				found = append(found, Installed{id, name, p})
				return
			}
		}
	}
	switch runtime.GOOS {
	case "darwin":
		app := func(name string) []string {
			home, _ := os.UserHomeDir()
			program := name + ".app/Contents/MacOS/" + name
			return []string{"/Applications/" + program, filepath.Join(home, "Applications", program)}
		}
		add("chrome", "Google Chrome", app("Google Chrome")...)
		add("chromium", "Chromium", app("Chromium")...)
		add("edge", "Microsoft Edge", app("Microsoft Edge")...)
	case "windows":
		below := func(program string) (out []string) {
			for _, name := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
				if dir := os.Getenv(name); dir != "" {
					out = append(out, filepath.Join(dir, program))
				}
			}
			return out
		}
		add("chrome", "Google Chrome", below(`Google\Chrome\Application\chrome.exe`)...)
		add("chromium", "Chromium", below(`Chromium\Application\chrome.exe`)...)
		add("edge", "Microsoft Edge", below(`Microsoft\Edge\Application\msedge.exe`)...)
	default:
		add("chrome", "Google Chrome", "google-chrome", "google-chrome-stable")
		add("chromium", "Chromium", "chromium", "chromium-browser")
		add("edge", "Microsoft Edge", "microsoft-edge", "microsoft-edge-stable")
	}
	return found
}

// executable is where a program is, by its path or its name, or nothing. A Chromium that came as a
// snap is left out: it may write only in folders of its own, so it neither opens a profile of ours nor
// leaves a download where the agent finds it.
func executable(path string) string {
	if !filepath.IsAbs(path) {
		var err error
		if path, err = exec.LookPath(path); err != nil {
			return ""
		}
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return ""
	}
	if runtime.GOOS == "linux" && snapped(path) {
		return ""
	}
	return path
}

func snapped(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	if len(real) > 6 && real[:6] == "/snap/" || filepath.Base(real) == "snap" {
		return true
	}
	// Ubuntu's chromium-browser is a script of a few lines that starts the snap.
	if st, err := os.Stat(real); err == nil && st.Size() < 8<<10 {
		_, err := os.Stat("/snap/bin/chromium")
		return err == nil && filepath.Base(path) == "chromium-browser"
	}
	return false
}

// Display reports whether a window would be seen by somebody.
func Display() bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return os.Getenv("SSH_CONNECTION") == ""
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}
