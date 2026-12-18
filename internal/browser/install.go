package browser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/anchor-inference/daedalus-cli/internal/browser/chromium"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// version is the Chromium that is downloaded: the build Google makes of the stable Chrome for tests
// ("Chrome for Testing"), which never updates itself. A new one is a new line here and its digests below.
const version = "159.0.8154.112"

// build is a Chromium to download. It is unpacked into a folder of its version, and program is where
// in it the browser is.
type build struct {
	version string
	file    fetch.File
	program string
}

// builds are those there are, by system and architecture. For Windows on ARM none is made: the one for
// x64 runs there, slower, by the emulation of Windows 11.
var builds = map[string]build{
	"linux/amd64":   at("linux64", "chrome", 209036698, "6b10f4a9d82f26bff4c2ad4884f3ff955245de7cd8c9ec0745eee485fdd2f4eb"),
	"linux/arm64":   at("linux-arm64", "chrome", 207265436, "e843c235a8544e90d5db31d8113d49b3cffc40e57e3701280791a455c2994b5d"),
	"darwin/arm64":  at("mac-arm64", macProgram, 201509367, "5e17989f49537c43cc79c976d395f59fdae24d3e5c819922fd7ead662d9ad743"),
	"darwin/amd64":  at("mac-x64", macProgram, 213195981, "01d22a50096e9d46979845ec0b71ae54c2bc13334a474575ef7c7bd3f6c3a2dd"),
	"windows/amd64": at("win64", "chrome.exe", 218390088, "15213afbf51b58d415731ad42d53fac7e2151b534c4325c2b14c5899e9ca9f31"),
	"windows/arm64": at("win64", "chrome.exe", 218390088, "15213afbf51b58d415731ad42d53fac7e2151b534c4325c2b14c5899e9ca9f31"),
}

const macProgram = "Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"

func at(platform, program string, size int64, sum string) build {
	return build{version: version, program: "chrome-" + platform + "/" + program, file: fetch.File{Size: size, SHA256: sum,
		URL: "https://storage.googleapis.com/chrome-for-testing-public/" + version + "/" + platform + "/chrome-" + platform + ".zip"}}
}

func ownBuild() (build, error) {
	b, ok := builds[runtime.GOOS+"/"+runtime.GOARCH]
	switch {
	case !ok:
		return b, fmt.Errorf("there is no Chromium to download for %s on %s; install one with the packages of your system", runtime.GOOS, runtime.GOARCH)
	case musl():
		return b, errors.New("the Chromium to download needs glibc, which this system does not have; install Chromium with the packages of your system")
	}
	return b, nil
}

// unusable says why no browser can run here at all, or nothing.
func unusable() string {
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		return "Chromium does not run as root, because its sandbox cannot. Start dae as another user"
	}
	return ""
}

func (f Feature) builds() string { return filepath.Join(f.dir(), "chromium") }

func (f Feature) downloaded(version string) bool {
	b, err := ownBuild()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(f.builds(), version, filepath.FromSlash(b.program)))
	return err == nil
}

// ownProgram is the Chromium that was downloaded and its version, empty when there is none. After an
// update of dae that is an older one than it asks for, and it goes on working until it is replaced.
func (f Feature) ownProgram() (path, version string) {
	b, err := ownBuild()
	if err != nil {
		return "", ""
	}
	found, _ := os.ReadDir(f.builds())
	versions := []string{b.version}
	for _, e := range found {
		versions = append(versions, e.Name())
	}
	for _, v := range versions {
		if !strings.Contains(v, ".part") && !strings.Contains(v, ".old") && f.downloaded(v) {
			return filepath.Join(f.builds(), v, filepath.FromSlash(b.program)), v
		}
	}
	return "", ""
}

// Install takes the browser of this machine, if there is one and nothing else was chosen, or downloads
// one. It starts it once before it is done: what cannot start is better known now than in the middle
// of a conversation.
func (f Feature) Install(ctx context.Context, report func(feature.Progress)) error {
	if why := unusable(); why != "" {
		return errors.New(why)
	}
	found := chromium.Find()
	id := f.which()
	if id != own {
		if i := slices.IndexFunc(found, func(b chromium.Installed) bool { return b.ID == id }); i < 0 {
			if id = own; len(found) > 0 {
				id = found[0].ID
			}
		}
	}
	if id == own {
		if err := f.download(ctx, report); err != nil {
			return err
		}
	}
	if err := f.Config.Set(ID, "browser", id); err != nil {
		return err
	}
	program, err := f.program()
	if err != nil {
		return err
	}
	if id == own {
		if why := f.missing(ctx, program.Path); why != "" {
			return errors.New("one step is left to you. " + why)
		}
	}
	report(feature.Progress{Step: "Starting " + program.Name})
	return f.try(ctx, program)
}

func (f Feature) download(ctx context.Context, report func(feature.Progress)) error {
	b, err := ownBuild()
	if err != nil {
		return err
	}
	if !f.downloaded(b.version) {
		archive := filepath.Join(f.dir(), "chromium-"+b.version+".zip")
		if err := b.file.Get(ctx, archive, func(done, total int64) {
			report(feature.Progress{Step: "Downloading Chromium", Done: done, Total: total})
		}); err != nil {
			return err
		}
		if err := os.MkdirAll(f.builds(), 0o700); err != nil {
			return err
		}
		if err := fetch.Unpack(ctx, archive, filepath.Join(f.builds(), b.version), func(done, total int64) {
			report(feature.Progress{Step: "Unpacking", Done: done, Total: total})
		}); err != nil {
			return err
		}
		_ = os.Remove(archive)
	}
	// Those before it. One that runs now stays on Windows, and goes with the next.
	found, _ := os.ReadDir(f.builds())
	for _, e := range found {
		if e.Name() != b.version {
			_ = os.RemoveAll(filepath.Join(f.builds(), e.Name()))
		}
	}
	return nil
}

func (f Feature) try(ctx context.Context, program chromium.Installed) error {
	p, err := f.tempProfile()
	if err != nil {
		return err
	}
	defer p.release()
	r, err := p.start(ctx, program, false, filepath.Join(p.dir, "downloads"), nil, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	r.close()
	return nil
}

// Remove deletes what was downloaded and the kept profile, and forgets which browser was chosen.
func (f Feature) Remove(context.Context) error {
	if err := os.RemoveAll(f.dir()); err != nil {
		return err
	}
	return f.Config.Set(ID, "browser", nil)
}

// missing says what a downloaded Chromium needs from this system that a person has to give it, with the
// command that does, or nothing.
func (f Feature) missing(ctx context.Context, program string) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if libs := missingLibraries(ctx, program); len(libs) > 0 {
		return "Chromium needs libraries that are not here. " + installLibraries(libs)
	}
	if !f.sandboxAllowed() {
		return "This Ubuntu lets no program it does not know build the sandbox that keeps pages away from your files. Allow it for this Chromium, once: sudo sh " + shellQuoted(f.allowScript())
	}
	return ""
}

var complete sync.Map // the programs whose libraries were all found

func missingLibraries(ctx context.Context, program string) []string {
	if _, ok := complete.Load(program); ok {
		return nil
	}
	// Without ldd nothing is known, and the start says what is wrong.
	out, err := exec.CommandContext(ctx, "ldd", program).Output()
	if err != nil {
		return nil
	}
	var libs []string
	for line := range strings.Lines(string(out)) {
		if name, rest, ok := strings.Cut(strings.TrimSpace(line), " => "); ok && strings.HasPrefix(rest, "not found") && !slices.Contains(libs, name) {
			libs = append(libs, name)
		}
	}
	if len(libs) == 0 {
		complete.Store(program, true)
	}
	return libs
}

// debian are the packages of Debian and Ubuntu that have the libraries Chromium is linked with.
var debian = map[string]string{
	"libnss3.so": "libnss3", "libnssutil3.so": "libnss3", "libsmime3.so": "libnss3", "libnspr4.so": "libnspr4",
	"libatk-1.0.so.0": "libatk1.0-0", "libatk-bridge-2.0.so.0": "libatk-bridge2.0-0", "libatspi.so.0": "libatspi2.0-0",
	"libcups.so.2": "libcups2", "libdbus-1.so.3": "libdbus-1-3", "libxkbcommon.so.0": "libxkbcommon0",
	"libX11.so.6": "libx11-6", "libXcomposite.so.1": "libxcomposite1", "libXdamage.so.1": "libxdamage1", "libXext.so.6": "libxext6",
	"libXfixes.so.3": "libxfixes3", "libXrandr.so.2": "libxrandr2", "libxcb.so.1": "libxcb1", "libgbm.so.1": "libgbm1",
	"libpango-1.0.so.0": "libpango-1.0-0", "libcairo.so.2": "libcairo2", "libasound.so.2": "libasound2", "libexpat.so.1": "libexpat1",
	"libglib-2.0.so.0": "libglib2.0-0", "libgobject-2.0.so.0": "libglib2.0-0", "libgio-2.0.so.0": "libglib2.0-0", "libudev.so.1": "libudev1",
}

// renamed are the packages that have the ending t64 since 2024 and cannot be installed under the old name,
// because two others claim it.
var renamed = []string{"libasound2"}

// installLibraries is what a person does about missing libraries.
func installLibraries(libs []string) string {
	has := func(program string) bool { _, err := exec.LookPath(program); return err == nil }
	switch {
	case has("apt-get"):
		var packages []string
		for _, lib := range libs {
			name := debian[lib]
			if name == "" {
				return "Install what has " + strings.Join(libs, ", ")
			}
			if slices.Contains(renamed, name) && exec.Command("apt-cache", "show", name+"t64").Run() == nil {
				name += "t64"
			}
			if !slices.Contains(packages, name) {
				packages = append(packages, name)
			}
		}
		return "Install them: sudo apt-get install -y " + strings.Join(packages, " ")
	case has("dnf"), has("zypper"):
		// Their packages can be asked for by what is in them.
		program := "dnf"
		if !has("dnf") {
			program = "zypper"
		}
		wide := "()(64bit)"
		for i, lib := range libs {
			libs[i] = "'" + lib + wide + "'"
		}
		return "Install them: sudo " + program + " install -y " + strings.Join(libs, " ")
	case has("pacman"):
		return "Install them: sudo pacman -S --needed nss at-spi2-core libcups libxkbcommon libxcomposite libxdamage libxrandr mesa pango cairo alsa-lib"
	}
	return "Install what has " + strings.Join(libs, ", ")
}

// musl reports a system whose C library is not the one Chromium is built for, such as Alpine.
func musl() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	found, _ := filepath.Glob("/lib/ld-musl-*.so.1")
	glibc, _ := filepath.Glob("/lib*/ld-linux-*.so.*")
	return len(found) > 0 && len(glibc) == 0
}

// The profile for AppArmor that allows one program the sandbox, and where it goes.
const (
	profilePath = "/etc/apparmor.d/dae-chromium"
	profileText = `abi <abi/4.0>,
include <tunables/global>

profile dae-chromium "%s" flags=(unconfined) {
  userns,
}
`
)

func (f Feature) allowScript() string { return filepath.Join(f.dir(), "allow-sandbox.sh") }

// sandboxAllowed reports that nothing on this system stands between Chromium and its sandbox as far as
// can be seen without a start. Ubuntu has, since 23.10, a list of programs that may make a user namespace.
// The sandbox is never switched off instead: it is what stands between a page and the person's files.
func (f Feature) sandboxAllowed() bool {
	on, err := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if err != nil || strings.TrimSpace(string(on)) != "1" {
		return true
	}
	// The kernel compares the path a program really has.
	builds, err := filepath.EvalSymlinks(f.builds())
	if err != nil {
		return true
	}
	profile := fmt.Sprintf(profileText, filepath.Join(builds, "*", "chrome-linux*", "chrome"))
	if there, err := os.ReadFile(profilePath); err == nil && string(there) == profile {
		return true
	}
	script := "#!/bin/sh\n# Lets the Chromium of dae build its sandbox, and no other program.\nset -e\ncat > " + profilePath + " <<'END'\n" + profile + "END\napparmor_parser -r " + profilePath + "\n"
	if old, _ := os.ReadFile(f.allowScript()); !bytes.Equal(old, []byte(script)) {
		_ = os.WriteFile(f.allowScript(), []byte(script), 0o600)
	}
	return false
}

func shellQuoted(s string) string {
	if strings.ContainsAny(s, " '\"$&();|<>*?\\`") {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}
