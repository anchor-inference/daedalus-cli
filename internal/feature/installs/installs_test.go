package installs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/feature/featuretest"
	"github.com/anchor-inference/daedalus-cli/internal/feature/installs"
)

// The test program is the installer too: it is started again with the id of a component behind this
// word, as dae is.
const word = "run-installer"

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == word {
		os.Exit(installer(os.Args[2]))
	}
	os.Exit(m.Run())
}

func installer(id string) int {
	dir := os.Getenv("TEST_DIR")
	if os.Getenv("TEST_FAULT") == "early" {
		fmt.Fprintln(os.Stderr, "it was not given a chance")
		return 1
	}
	for _, f := range features(dir) {
		if f.Info().ID == id {
			if err := installs.New(filepath.Join(dir, "installs"), nil, nil).Run(context.Background(), f); err != nil {
				return 1
			}
			return 0
		}
	}
	return 2
}

func features(dir string) []feature.Feature {
	all := featuretest.All(dir, dir)
	for _, f := range all {
		b, ok := f.(*featuretest.Browser)
		if !ok {
			continue
		}
		b.Before = func(context.Context) error {
			switch os.Getenv("TEST_FAULT") {
			case "panic":
				panic("nobody thought of this")
			case "refuse":
				return errors.New("no room on the disk")
			case "deaf": // it does not hear that it was cancelled
				time.Sleep(time.Minute)
			}
			return nil
		}
	}
	return all
}

// place is a folder of installations whose component comes at rate bytes a second.
func place(t *testing.T, size, rate int) (*installs.Installs, string) {
	t.Helper()
	dir := t.TempDir()
	server, file := featuretest.Serve(size, rate)
	t.Cleanup(server.Close)
	raw, _ := json.Marshal(file)
	t.Setenv(featuretest.Variable, string(raw))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return installs.New(filepath.Join(dir, "installs"), []string{self, word}, []string{"TEST_DIR=" + dir}), dir
}

func until(t *testing.T, i *installs.Installs, fits func(installs.Record) bool) installs.Record {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		r := i.Look("browser")
		if fits(r) {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("it stays %+v", r)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func over(r installs.Record) bool { return r.State != installs.Running }

func TestAnInstallationRunsByItself(t *testing.T) {
	i, dir := place(t, 1_500_000, 1_000_000)
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal(err)
	}
	r := i.Look("browser")
	if r.State != installs.Running || r.PID == os.Getpid() || r.PID == 0 || r.Started.IsZero() {
		t.Fatalf("%+v", r)
	}
	if err := i.Start(t.Context(), "browser"); !errors.Is(err, installs.ErrRunning) {
		t.Fatal("a second one was started:", err)
	}
	if err := i.Run(t.Context(), features(dir)[1]); !errors.Is(err, installs.ErrRunning) {
		t.Fatal("a second one ran:", err)
	}
	if err := i.Remove(t.Context(), features(dir)[1]); !errors.Is(err, installs.ErrRunning) {
		t.Fatal("it was removed meanwhile:", err)
	}
	r = until(t, i, func(r installs.Record) bool { return r.Progress.Done > 0 && r.Rate > 0 || over(r) })
	if r.State != installs.Running || r.Progress.Step != "Downloading Chromium" || r.Progress.Total < 1_500_000 || r.Rate > 3_000_000 {
		t.Fatalf("%+v", r)
	}
	r = until(t, i, over)
	if r.State != installs.Done || r.Error != "" || r.Ended.IsZero() {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "browser", "browser", "run")); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(r.Log)
	if !strings.Contains(string(log), "Downloading Chromium") || !strings.Contains(string(log), "Unpacking") {
		t.Fatalf("the log is %q", log)
	}
	if err := i.Remove(t.Context(), features(dir)[1]); err != nil || i.Look("browser").State != "" || len(i.All()) != 0 {
		t.Fatal(err, i.All())
	}
}

func TestACancelledInstallationGoesOnLater(t *testing.T) {
	i, _ := place(t, 3_000_000, 1_500_000)
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal(err)
	}
	until(t, i, func(r installs.Record) bool { return r.Progress.Done > 500_000 || over(r) })
	if err := i.Cancel("browser"); err != nil {
		t.Fatal(err)
	}
	r := until(t, i, over)
	if r.State != installs.Cancelled || r.Error != "" {
		t.Fatalf("%+v", r)
	}
	if err := i.Cancel("browser"); err == nil {
		t.Fatal("nothing was there to cancel")
	}
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal(err)
	}
	first := until(t, i, func(r installs.Record) bool { return r.Progress.Done > 0 || over(r) })
	if first.Progress.Done < 500_000 {
		t.Fatalf("it began at %d again", first.Progress.Done)
	}
	if r := until(t, i, over); r.State != installs.Done {
		t.Fatalf("%+v", r)
	}
}

func TestADeadInstallationIsNotShownAsRunning(t *testing.T) {
	i, _ := place(t, 3_000_000, 500_000)
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal(err)
	}
	r := until(t, i, func(r installs.Record) bool { return r.Progress.Done > 0 || over(r) })
	p, err := os.FindProcess(r.PID)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	if r = until(t, i, over); r.State != installs.Failed || !strings.Contains(r.Error, "process is gone") {
		t.Fatalf("%+v", r)
	}
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal("it could not be tried again:", err)
	}
	_ = i.Cancel("browser")
	until(t, i, over)
}

func TestWhatGoesWrongIsSaid(t *testing.T) {
	i, _ := place(t, 10, 0)
	for fault, want := range map[string]string{"panic": "nobody thought of this", "refuse": "no room on the disk"} {
		t.Setenv("TEST_FAULT", fault)
		if err := i.Start(t.Context(), "browser"); err != nil {
			t.Fatal(err)
		}
		r := until(t, i, over)
		log, _ := os.ReadFile(r.Log)
		if r.State != installs.Failed || !strings.Contains(r.Error, want) || !strings.Contains(string(log), want) {
			t.Errorf("%s: %+v, the log %q", fault, r, log)
		}
	}
	t.Setenv("TEST_FAULT", "early")
	if err := i.Start(t.Context(), "browser"); err == nil || !strings.Contains(err.Error(), "not given a chance") {
		t.Error(err)
	}
	// And after all that it can be installed.
	t.Setenv("TEST_FAULT", "")
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal(err)
	}
	if r := until(t, i, over); r.State != installs.Done {
		t.Fatalf("%+v", r)
	}
}

func TestAnInstallerThatDoesNotListenIsEnded(t *testing.T) {
	i, _ := place(t, 10, 0)
	t.Setenv("TEST_FAULT", "deaf")
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal(err)
	}
	if err := i.Cancel("browser"); err != nil {
		t.Fatal(err)
	}
	if r := until(t, i, over); r.State != installs.Cancelled {
		t.Fatalf("%+v", r)
	}
}

func TestOnlyWhatWorksIsCalledInstalled(t *testing.T) {
	i, dir := place(t, 10, 0)
	err := i.Run(t.Context(), hollow{features(dir)[1].(*featuretest.Browser)})
	if err == nil || i.Look("browser").State != installs.Failed {
		t.Fatal(err, i.Look("browser"))
	}
	if err := i.Run(t.Context(), features(dir)[0]); err == nil {
		t.Fatal("a part of the program was installed")
	}
}

// hollow says it is installed and is not.
type hollow struct{ *featuretest.Browser }

func (hollow) Install(context.Context, func(feature.Progress)) error { return nil }

func TestTheInstallerIsInASessionOfItsOwn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("read from /proc")
	}
	i, _ := place(t, 3_000_000, 500_000)
	if err := i.Start(t.Context(), "browser"); err != nil {
		t.Fatal(err)
	}
	r := i.Look("browser")
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", r.PID))
	if err != nil {
		t.Fatal(err)
	}
	after := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	if after[3] != fmt.Sprint(r.PID) || after[4] != "0" {
		t.Fatalf("session %s, terminal %s", after[3], after[4])
	}
	_ = i.Cancel("browser")
	until(t, i, over)
}
