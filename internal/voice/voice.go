// Package voice lets a person speak into the prompt: it records the microphone, and a speech engine on
// this machine turns that into words. Nothing is sent anywhere, and a recording is gone with its words.
package voice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// ID is its name on the command line and in the settings.
const ID = "voice"

// Feature is the component.
type Feature struct {
	Config feature.Config
	// Dir is where the engine and the models are.
	Dir string
}

// New takes the folders of dae.
func New(configDir, dataDir string) *Feature {
	return &Feature{Config: feature.Config{Dir: configDir}, Dir: filepath.Join(dataDir, ID)}
}

func (f *Feature) engineDir() string             { return filepath.Join(f.Dir, "engine-"+engineVersion) }
func (f *Feature) modelDir(id string) string     { return filepath.Join(f.Dir, "models", id) }
func (f *Feature) downloads() string             { return filepath.Join(f.Dir, "downloads") }
func there(dir string) bool                      { _, err := os.Stat(dir); return err == nil }
func (f *Feature) has(m model) bool              { return there(f.modelDir(m.id)) }
func (f *Feature) setting(key string) (v string) { f.Config.Get(ID, key, &v); return v }

// chosen is the model the person wants, in use the one there is until that is downloaded.
func (f *Feature) chosen() model {
	m, _ := modelOf(f.setting("model"))
	return m
}

func (f *Feature) inUse() (model, bool) {
	if m := f.chosen(); f.has(m) {
		return m, true
	}
	i := slices.IndexFunc(models, f.has)
	if i < 0 {
		return model{}, false
	}
	return models[i], true
}

// Info says what it is and what it costs.
func (f *Feature) Info() feature.Info {
	engine, _ := engineHere()
	return feature.Info{ID: ID, Title: "Voice input", Summary: "Speak, and the words appear in the prompt", Size: engine.Size + models[0].file.Size,
		Description: "Press " + defaultKey() + ", say what you want, and press it again: your words stand in the prompt, to be changed or sent. While you speak, they appear at every pause.\n\n" +
			"It all happens on this machine. Nothing you say is sent anywhere, and no recording is kept. It understands 25 languages of Europe, English and Russian among them; other models are in the settings.\n\n" +
			"It takes 0.8 GB on the disk, and " + models[0].memory + " of memory for the seconds in which it recognises. The engine is sherpa-onnx (Apache-2.0) with ONNX Runtime (MIT), the model " + models[0].label + " (" + models[0].licence + ")."}
}

// State looks for the engine and a model.
func (f *Feature) State(context.Context) feature.State {
	if _, err := engineHere(); err != nil {
		return feature.State{Condition: feature.Unavailable, Text: err.Error()}
	}
	m, has := f.inUse()
	if !there(f.engineDir()) {
		if older, _ := filepath.Glob(filepath.Join(f.Dir, "engine-*[0-9]")); has && len(older) > 0 {
			return feature.State{Condition: feature.Broken, Text: "this version of dae needs a newer speech engine: install it again"}
		}
		has = false
	}
	if !has {
		return feature.State{Condition: feature.Missing, Text: "not installed"}
	}
	if !f.Config.On(ID, true) {
		return feature.State{Condition: feature.Off, Text: "the microphone is left alone"}
	}
	text := f.key() + " begins to listen, with " + m.label
	for _, look := range []func() error{hindered, elsewhere} {
		if err := look(); err != nil {
			text = err.Error()
		}
	}
	return feature.State{Condition: feature.Ready, Text: text}
}

// defaultKey is ctrl+space, as in many programs; a Mac has that for the choice of the keyboard.
func defaultKey() string {
	if runtime.GOOS == "darwin" {
		return "ctrl+q"
	}
	return "ctrl+space"
}

var keys = []string{"ctrl+space", "ctrl+q", "ctrl+y", "alt+r", "f8", "f9", "f10"}

func (f *Feature) key() string {
	if key := f.setting("key"); slices.Contains(keys, key) {
		return key
	}
	return defaultKey()
}

func (f *Feature) language() string {
	if code := f.setting("language"); slices.ContainsFunc(languages, func(l struct{ code, name string }) bool { return l.code == code }) {
		return code
	}
	return "auto"
}

// Settings are its rows.
func (f *Feature) Settings(ctx context.Context) []feature.Setting {
	chosen := f.chosen()
	choice := feature.Setting{Key: "model", Label: "Model", Kind: feature.Choice, Value: chosen.id,
		Help: "It understands " + chosen.speaks + ". " + chosen.memory + " of memory while it recognises. Licence: " + chosen.licence + "."}
	for _, m := range models {
		note := m.about + ", " + megabytes(m.file.Size)
		if f.has(m) {
			note = m.about + ", downloaded"
		}
		choice.Options = append(choice.Options, feature.Option{Value: m.id, Label: m.label, Note: note})
	}
	if inUse, _ := f.inUse(); inUse.id != chosen.id {
		choice.Help = "It is not downloaded, and " + inUse.label + " is used until then. Choose it again to download it. " + choice.Help
	}
	language := feature.Setting{Key: "language", Label: "Language", Kind: feature.Choice, Value: f.language(),
		Help:    "The model hears by itself which language you speak. Choose one if it takes yours for another.",
		Options: []feature.Option{{Value: "auto", Label: "automatic"}}}
	if chosen.stream {
		for _, l := range languages {
			language.Options = append(language.Options, feature.Option{Value: l.code, Label: l.name})
		}
	} else {
		language.Value = "auto"
		language.Help = chosen.label + " hears by itself which language you speak, also when you change it, and cannot be told one. Nemotron 3.5 can."
	}
	key := feature.Setting{Key: "key", Label: "Key", Kind: feature.Choice, Value: f.key(),
		Help: "Press it to begin and again to end, or hold it while you speak. The action voice:pushToTalk in keybindings.json takes any other key."}
	for _, k := range keys {
		key.Options = append(key.Options, feature.Option{Value: k})
	}
	out := []feature.Setting{
		{Key: feature.Enabled, Label: "Enabled", Kind: feature.Toggle, Value: f.Config.On(ID, true), Help: "Whether the key and /voice listen to you."},
		choice, language, key,
		{Key: "send", Label: "Send at once", Kind: feature.Toggle, Value: f.sends(), Help: "Sends the prompt as soon as you have ended, without a look at the words. Off, they wait in the prompt for enter."},
	}
	if all := microphones(ctx); len(all) > 0 {
		wanted := f.setting("microphone")
		row := feature.Setting{Key: "microphone", Label: "Microphone", Kind: feature.Choice, Value: wanted, Help: "The one of the system follows what you choose in its sound settings.",
			Options: []feature.Option{{Value: "", Label: "the one of the system"}}}
		for _, m := range all {
			row.Options = append(row.Options, feature.Option{Value: m.id, Label: m.name})
		}
		if !slices.ContainsFunc(row.Options, func(o feature.Option) bool { return o.Value == wanted }) {
			row.Options = append(row.Options, feature.Option{Value: wanted, Label: wanted, Note: "not connected"})
		}
		out = append(out, row)
	}
	out = append(out, feature.Setting{Key: "test", Label: "Try it", Kind: feature.Open, Value: "/voice test", Help: "Listens for a moment, and shows how loud you are and what was understood. Nothing of it goes into the prompt."})
	if spare := f.spare(); len(spare) > 0 {
		var size int64
		for _, m := range spare {
			size += used(f.modelDir(m.id))
		}
		out = append(out, feature.Setting{Key: "clean", Label: "Delete unused models (" + megabytes(size) + ")", Kind: feature.Action, Help: "Deletes the models you have downloaded and do not use now."})
	}
	return out
}

func (f *Feature) sends() (on bool) { f.Config.Get(ID, "send", &on); return on }

// spare are the downloaded models that are not in use.
func (f *Feature) spare() []model {
	inUse, _ := f.inUse()
	var out []model
	for _, m := range models {
		if m.id != inUse.id && f.has(m) {
			out = append(out, m)
		}
	}
	return out
}

// Set keeps a setting. Another model is downloaded when it is not here yet.
func (f *Feature) Set(_ context.Context, key string, value any) error {
	switch key {
	case "clean":
		var failed []error
		for _, m := range f.spare() {
			failed = append(failed, os.RemoveAll(f.modelDir(m.id)))
		}
		return errors.Join(failed...)
	case "language":
		if !f.chosen().stream {
			return nil // there is only "automatic" to choose, and what was said for Nemotron stays
		}
	case "model":
		id, _ := value.(string)
		m, known := modelOf(id)
		if !known {
			return fmt.Errorf("there is no model %q", id)
		}
		if err := f.Config.Set(ID, key, value); err != nil {
			return err
		}
		if !f.has(m) {
			return feature.ErrToFetch
		}
		// What is there of another one, whose download was stopped for this, is of no use any more.
		return os.RemoveAll(f.downloads())
	}
	if value == "" {
		value = nil
	}
	return f.Config.Set(ID, key, value)
}

// Install brings the engine and the chosen model, whichever is missing. The models are unpacked into
// their place whole, so half of one is never taken for one.
func (f *Feature) Install(ctx context.Context, report func(feature.Progress)) error {
	engine, err := engineHere()
	if err != nil {
		return err
	}
	if err := f.bring(ctx, report, "the speech engine", engine, f.engineDir(), func(path string) bool {
		switch strings.TrimSuffix(filepath.Base(path), ".exe") {
		case "sherpa-onnx", "sherpa-onnx-offline":
			return true
		}
		// The libraries, which are beside the programs on Windows, and the licence.
		return !strings.Contains(filepath.ToSlash(path), "/bin/") || strings.HasSuffix(path, ".dll")
	}); err != nil {
		return err
	}
	m := f.chosen()
	if err := f.bring(ctx, report, m.label, m.file, f.modelDir(m.id), func(path string) bool {
		return !strings.Contains(filepath.ToSlash(path), "/test_wavs/")
	}); err != nil {
		return err
	}
	older, _ := filepath.Glob(filepath.Join(f.Dir, "engine-*"))
	for _, dir := range older {
		if dir != f.engineDir() {
			_ = os.RemoveAll(dir)
		}
	}
	return os.RemoveAll(f.downloads())
}

// bring downloads an archive and unpacks it into dir, unless it is there. What keep does not want is
// deleted: the examples and the programs nobody calls are a third of it.
func (f *Feature) bring(ctx context.Context, report func(feature.Progress), what string, file fetch.File, dir string, keep func(path string) bool) error {
	if there(dir) {
		return nil
	}
	archive := filepath.Join(f.downloads(), filepath.Base(file.URL))
	if err := os.MkdirAll(filepath.Dir(archive), 0o755); err != nil {
		return err
	}
	step := func(name string) func(done, total int64) {
		return func(done, total int64) {
			report(feature.Progress{Step: name + " " + what, Done: done, Total: total})
		}
	}
	if err := file.Get(ctx, archive, step("Downloading")); err != nil {
		return err
	}
	fresh := dir + ".new"
	if err := fetch.Unpack(ctx, archive, fresh, step("Unpacking")); err != nil {
		return err
	}
	if err := filepath.WalkDir(fresh, func(path string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() && !keep(path) {
			err = os.Remove(path)
		}
		return err
	}); err != nil {
		return err
	}
	if err := fetch.Rename(fresh, dir); err != nil {
		return err
	}
	return os.Remove(archive)
}

// Remove deletes the engine and all models.
func (f *Feature) Remove(context.Context) error { return os.RemoveAll(f.Dir) }

// Ready is what the screen has to know before somebody speaks.
type Ready struct {
	// Condition is as in State, Text what stands in the way.
	Condition feature.Condition
	Text      string
	Key       string
	// Send sends the words at once.
	Send bool
	// With names the model and the microphone.
	With string
}

// Ready looks whether somebody can speak now.
func (f *Feature) Ready(ctx context.Context) Ready {
	s := f.State(ctx)
	r := Ready{Condition: s.Condition, Text: s.Text, Key: f.key(), Send: f.sends()}
	if m, ok := f.inUse(); ok {
		r.With = m.label
	}
	if id := f.setting("microphone"); id != "" {
		name := id
		for _, m := range microphones(ctx) {
			if m.id == id {
				name = m.name
			}
		}
		r.With += " and " + name
	}
	return r
}

// Listen begins to listen.
func (f *Feature) Listen(ctx context.Context) Dictation {
	m, _ := f.inUse()
	r := recogniser{dir: f.modelDir(m.id), model: m, language: f.language()}
	if programs, _ := filepath.Glob(filepath.Join(f.engineDir(), "*", "bin")); len(programs) > 0 {
		r.bin = programs[0]
	}
	id := f.setting("microphone")
	return listen(ctx, func(ctx context.Context) (source, error) { return listenTo(ctx, id) }, r.recognise)
}

func megabytes(n int64) string { return fmt.Sprintf("%d MB", (n+500_000)/1_000_000) }

// used is how much a folder holds.
func used(dir string) (size int64) {
	_ = filepath.WalkDir(dir, func(_ string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if st, err := e.Info(); err == nil {
				size += st.Size()
			}
		}
		return nil
	})
	return size
}
