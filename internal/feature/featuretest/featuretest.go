// Package featuretest has components that are made up: one that is downloaded slowly, one with every
// kind of setting, and a background service others need. The screen, the command and the setup are
// tried with them.
package featuretest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/fetch"
	"github.com/anchor-inference/daedalus-cli/internal/hands"
)

// Variable says to the program built with these components where Browser is downloaded from. Its value
// is a fetch.File as JSON.
const Variable = "DAE_FAKE_COMPONENT"

// All are the components, as a person would see them.
func All(configDir, dataDir string) []feature.Feature {
	config := feature.Config{Dir: configDir}
	var file fetch.File
	_ = json.Unmarshal([]byte(os.Getenv(Variable)), &file)
	return []feature.Feature{
		&Service{Config: config},
		&Browser{Config: config, Dir: filepath.Join(dataDir, "browser"), File: file},
		&Speech{Config: config},
		&Desktop{},
	}
}

// Serve gives a component's archive over a slow line: bytes a second, 0 for as fast as it goes.
func Serve(size, rate int) (*httptest.Server, fetch.File) {
	var packed bytes.Buffer
	z := zip.NewWriter(&packed)
	w, _ := z.CreateHeader(&zip.FileHeader{Name: "browser/run", Method: zip.Store})
	body := make([]byte, size)
	_, _ = rand.NewChaCha8([32]byte{7}).Read(body)
	_, _ = w.Write(body)
	_ = z.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(&slow{w, r.Context(), rate}, r, "", time.Time{}, bytes.NewReader(packed.Bytes()))
	}))
	sum := sha256.Sum256(packed.Bytes())
	return server, fetch.File{URL: server.URL + "/browser.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(packed.Len())}
}

type slow struct {
	http.ResponseWriter
	ctx  context.Context
	rate int
}

func (s *slow) Write(p []byte) (int, error) {
	if s.rate == 0 {
		return s.ResponseWriter.Write(p)
	}
	written := 0
	for len(p) > 0 {
		n := min(len(p), max(s.rate/20, 1))
		w, err := s.ResponseWriter.Write(p[:n])
		if written += w; err != nil {
			return written, err
		}
		_ = http.NewResponseController(s.ResponseWriter).Flush()
		p = p[n:]
		select {
		case <-s.ctx.Done():
			return written, s.ctx.Err()
		case <-time.After(time.Second / 20):
		}
	}
	return written, nil
}

// Service is the background service: on unless it is switched off.
type Service struct{ Config feature.Config }

func (s *Service) Info() feature.Info {
	return feature.Info{ID: feature.Service, Title: "Background service", Summary: "Work that goes on when dae is closed",
		Description: "A small process that keeps schedules, waits and goals going after you have closed the terminal. It starts with the first thing that needs it, and ends when nothing does."}
}

func (s *Service) State(context.Context) feature.State {
	if !s.Config.On(feature.Service, true) {
		return feature.State{Condition: feature.Off, Text: "nothing goes on while dae is closed"}
	}
	return feature.State{Condition: feature.Ready, Text: "idle, nothing to do"}
}

func (s *Service) Settings(context.Context) []feature.Setting {
	return []feature.Setting{{Key: feature.Enabled, Label: "Enabled", Kind: feature.Toggle, Value: s.Config.On(feature.Service, true),
		Help: "Whether dae may go on working in the background."}}
}

// Tools is one tool, so that a conversation always has a way to tools outside its list.
func (s *Service) Tools(feature.Session) (feature.Toolbox, error) {
	return tool{"Schedule", "Does something at a later time."}, nil
}

func (s *Service) Set(_ context.Context, key string, value any) error {
	return s.Config.Set(feature.Service, key, value)
}

// Browser is downloaded and gives the agent a tool.
type Browser struct {
	Config feature.Config
	Dir    string
	File   fetch.File
	// Before is called at the beginning of an installation, for what a test wants to go wrong.
	Before func(ctx context.Context) error
}

func (b *Browser) Info() feature.Info {
	return feature.Info{ID: "browser", Title: "Browser", Summary: "The agent opens pages, clicks and reads them", Size: b.File.Size,
		Description: "A Chromium of its own, apart from your browser and its sign-ins. With it the agent can open a page, click through it, fill in a form and take a picture, which helps it check what it has built."}
}

func (b *Browser) State(context.Context) feature.State {
	if _, err := os.Stat(b.Dir); err != nil {
		return feature.State{Condition: feature.Missing, Text: "not installed"}
	}
	if !b.Config.On("browser", true) {
		return feature.State{Condition: feature.Off, Text: "the agent does not see it"}
	}
	return feature.State{Condition: feature.Ready, Text: "version 141, in " + b.Dir}
}

func (b *Browser) Settings(context.Context) []feature.Setting {
	return []feature.Setting{
		{Key: feature.Enabled, Label: "Enabled", Kind: feature.Toggle, Value: b.Config.On("browser", true), Help: "Off, it stays installed and the agent does not see it."},
		{Key: "window", Label: "Show its window", Kind: feature.Toggle, Value: b.Config.On("browser-window", false), Help: "Watch the agent at work. Without it the browser runs unseen."},
	}
}

func (b *Browser) Set(_ context.Context, key string, value any) error {
	if key == "window" {
		return b.Config.Set("browser-window", feature.Enabled, value)
	}
	return b.Config.Set("browser", key, value)
}

func (b *Browser) Install(ctx context.Context, report func(feature.Progress)) error {
	if b.Before != nil {
		if err := b.Before(ctx); err != nil {
			return err
		}
	}
	archive := b.Dir + ".zip"
	if err := b.File.Get(ctx, archive, func(done, total int64) {
		report(feature.Progress{Step: "Downloading Chromium", Done: done, Total: total})
	}); err != nil {
		return err
	}
	if err := fetch.Unpack(ctx, archive, b.Dir, func(done, total int64) {
		report(feature.Progress{Step: "Unpacking", Done: done, Total: total})
	}); err != nil {
		return err
	}
	return os.Remove(archive)
}

func (b *Browser) Remove(context.Context) error {
	return errors.Join(os.RemoveAll(b.Dir), os.RemoveAll(b.Dir+".zip"), os.RemoveAll(b.Dir+".zip.part"))
}

// Tools is one tool.
func (b *Browser) Tools(feature.Session) (feature.Toolbox, error) {
	return tool{"OpenPage", "Opens a page in the browser."}, nil
}

// tool is a tool that says that it was used.
type tool struct{ name, about string }

func (t tool) Specs() []engine.ToolSpec {
	return []engine.ToolSpec{{Name: t.name, Description: t.about, ReadOnly: true, Deferred: true,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"what": map[string]any{"type": "string"}}, "required": []string{"what"}}}}
}

func (t tool) Prepare(_, _ string, input map[string]any) (*hands.Prepared, error) {
	what, _ := input["what"].(string)
	p := &hands.Prepared{Text: what, Run: func(context.Context) hands.Result { return hands.Result{Text: t.name + " has done " + what + "."} }}
	p.Call.ReadOnly = true
	return p, nil
}

func (tool) Close() {}

// Speech has every kind of setting and is a part of the program.
type Speech struct {
	Config feature.Config
	Keys   map[string]string
}

func (s *Speech) Info() feature.Info {
	return feature.Info{ID: "speech", Title: "Dictation", Summary: "Say the message instead of typing it", OffAtFirst: true,
		Description: "Hold a key, say what you want, and the words appear in the prompt.",
		Background:  "dictation while another window is in front"}
}

func (s *Speech) State(context.Context) feature.State {
	if !s.Config.On("speech", false) {
		return feature.State{Condition: feature.Off, Text: "the microphone is not used"}
	}
	return feature.State{Condition: feature.Ready, Text: "the microphone of this machine"}
}

func (s *Speech) Settings(context.Context) []feature.Setting {
	language, seconds, words := "auto", 30.0, ""
	s.Config.Get("speech", "language", &language)
	s.Config.Get("speech", "seconds", &seconds)
	s.Config.Get("speech", "words", &words)
	_, kept := s.Keys["key"]
	return []feature.Setting{
		{Key: feature.Enabled, Label: "Enabled", Kind: feature.Toggle, Value: s.Config.On("speech", false), Help: "Whether the key for dictation does anything."},
		{Key: "language", Label: "Language", Kind: feature.Choice, Value: language, Help: "The language you speak. Naming it makes short messages come out better.",
			Options: []feature.Option{{Value: "auto", Label: "Automatic", Note: "heard from the first words"}, {Value: "en", Label: "English"}, {Value: "de", Label: "German"}, {Value: "ru", Label: "Russian"}}},
		{Key: "seconds", Label: "Longest message", Kind: feature.Number, Value: seconds, Min: 5, Max: 300, Help: "In seconds. The recording ends by itself after that."},
		{Key: "words", Label: "Own words", Kind: feature.Text, Value: words, Help: "Names and terms it should know, separated by commas."},
		{Key: "key", Label: "Access key", Kind: feature.Secret, Value: kept, Help: "Only for a transcription service. The model on this machine needs none."},
		{Key: "test", Label: "Try the microphone", Kind: feature.Action, Help: "Records a second and says how loud it was."},
		{Key: "more", Label: "Shortcuts", Kind: feature.Open, Value: "/help", Help: "The keys of the screen."},
	}
}

func (s *Speech) Set(ctx context.Context, key string, value any) error {
	switch key {
	case "key":
		if value == "" {
			delete(s.Keys, key)
			return nil
		}
		if s.Keys == nil {
			s.Keys = map[string]string{}
		}
		s.Keys[key] = fmt.Sprint(value)
		return nil
	case "test":
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(700 * time.Millisecond):
		}
		return errors.New("no microphone answered; plug one in and try again")
	}
	return s.Config.Set("speech", key, value)
}

// Desktop cannot be used on this machine.
type Desktop struct{}

func (Desktop) Info() feature.Info {
	return feature.Info{ID: "desktop", Title: "Computer control", Summary: "The agent uses your mouse and keyboard",
		Description: "The agent looks at the screen and works programs that have no command line."}
}

func (Desktop) State(context.Context) feature.State {
	return feature.State{Condition: feature.Unavailable, Text: "there is no screen here: neither X11 nor Wayland answers"}
}

func (Desktop) Settings(context.Context) []feature.Setting { return nil }

func (Desktop) Set(context.Context, string, any) error { return errors.New("it cannot be used here") }
