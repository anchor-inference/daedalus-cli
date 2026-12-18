package voice

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/feature"
	"github.com/anchor-inference/daedalus-cli/internal/fetch"
)

// engineSays makes this test program the speech engine: it reads the recording the way the real one
// does, and answers with the words in the variable.
const engineSays = "DAE_TEST_SPEECH"

func TestMain(m *testing.M) {
	text, is := os.LookupEnv(engineSays)
	if !is {
		os.Exit(m.Run())
	}
	path := os.Args[len(os.Args)-1]
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		os.Stderr.WriteString("no such recording\n")
		os.Exit(1)
	}
	sound, _ := os.ReadFile(path)
	if at := soundAt(sound); at == 0 || len(sound) == int(at) {
		os.Stderr.WriteString("an empty recording\n")
		os.Exit(1)
	}
	os.Stdout.WriteString("Started\n{\"lang\": \"\", \"text\": \"" + text + "\", \"tokens\": []}\n")
	os.Stderr.WriteString("OnlineRecognizerConfig(" + strings.Join(os.Args[1:], " ") + ")\n{ \"text\": \"" + text + " streamed\" }\n")
	os.Exit(0)
}

// tone is speech as far as the loudness goes, quiet a room.
func tone(d time.Duration) []int16 {
	out := make([]int16, int(d.Seconds()*rate))
	for i := range out {
		out[i] = int16(6000 * math.Sin(float64(i)/5))
	}
	return out
}

func quiet(d time.Duration) []int16 {
	out := make([]int16, int(d.Seconds()*rate))
	for i := range out {
		out[i] = int16(20 * math.Sin(float64(i)/7))
	}
	return out
}

// tape is a microphone somebody else speaks into.
type tape struct {
	sound  chan []int16
	broken error
	once   sync.Once
	closed chan struct{}
}

func newTape() *tape { return &tape{sound: make(chan []int16), closed: make(chan struct{})} }

func (s *tape) Samples() ([]int16, error) {
	select {
	case samples, ok := <-s.sound:
		if ok {
			return samples, nil
		}
		if s.broken != nil {
			return nil, s.broken
		}
	case <-s.closed:
	}
	return nil, io.EOF
}
func (s *tape) Stop()                                { s.once.Do(func() { close(s.closed) }) }
func (s *tape) Close()                               {}
func (s *tape) open(context.Context) (source, error) { return s, nil }
func (s *tape) says(t *testing.T, parts ...[]int16) {
	t.Helper()
	for _, part := range parts {
		select {
		case s.sound <- part:
		case <-time.After(5 * time.Second):
			t.Fatal("nobody listens")
		}
	}
}

func until(t *testing.T, l *listening, what string, is func(h Heard) bool) Heard {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		h := l.Now()
		if is(h) {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("not %s: %+v", what, h)
		}
	}
}

func done(h Heard) bool { return h.Stage == Done }

func seconds(samples []int16) float64 { return float64(len(samples)) / rate }

func TestTheWordsComeAtAPauseAndAreThereAtTheEnd(t *testing.T) {
	mic, passes := newTape(), 0
	l := listen(t.Context(), mic.open, func(_ context.Context, samples []int16) (string, error) {
		passes++
		if s := seconds(samples); s < 1 || s > 2 {
			t.Errorf("heard %.1f s of a second with a breath around it", s)
		}
		return "a second", nil
	})
	mic.says(t, quiet(2*time.Second), tone(time.Second), quiet(time.Second))
	h := until(t, l, "understood", func(h Heard) bool { return h.Text != "" })
	if h.Stage != Hearing || h.Text != "a second" || h.Silent || !slices.ContainsFunc(h.Levels, func(v float64) bool { return v > 0.5 }) {
		t.Errorf("%+v", h)
	}
	l.Finish()
	if h := until(t, l, "done", done); h.Text != "a second" || h.Err != nil || passes != 1 {
		t.Errorf("%+v after %d passes: what was recognised is recognised again", h, passes)
	}
}

func TestWhatWasSaidLastIsRecognisedAfterTheEnd(t *testing.T) {
	mic := newTape()
	l := listen(t.Context(), mic.open, func(ctx context.Context, samples []int16) (string, error) {
		if seconds(samples) < 3 {
			<-ctx.Done() // it is of no use any more once the person has ended
			return "", ctx.Err()
		}
		return "all of it", nil
	})
	mic.says(t, tone(time.Second), quiet(time.Second), tone(2*time.Second))
	l.Finish()
	if h := until(t, l, "done", done); h.Text != "all of it" || h.Err != nil {
		t.Errorf("%+v", h)
	}
}

func TestALongSpeechIsCutAtItsPauses(t *testing.T) {
	mic := newTape()
	var mu sync.Mutex
	longestPiece, n := 0.0, 0
	l := listen(t.Context(), mic.open, func(_ context.Context, samples []int16) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		longestPiece = max(longestPiece, seconds(samples))
		n = int(math.Round(seconds(samples) / 5))
		return strings.TrimSpace(strings.Repeat("five ", n)), nil
	})
	for range 12 {
		mic.says(t, tone(4500*time.Millisecond), quiet(500*time.Millisecond))
		time.Sleep(5 * time.Millisecond)
	}
	l.Finish()
	h := until(t, l, "done", done)
	if got := strings.Count(h.Text, "five"); got < 11 || got > 13 || longestPiece > 30 {
		t.Errorf("a minute came as %d times five seconds, the longest piece was %.0f s", got, longestPiece)
	}
}

func TestSilenceIsNotRecognised(t *testing.T) {
	never := func(context.Context, []int16) (string, error) {
		t.Error("the engine was asked about silence")
		return "thank you", nil
	}
	mic := newTape()
	l := listen(t.Context(), mic.open, never)
	mic.says(t, make([]int16, 3*rate))
	if h := until(t, l, "heard", func(h Heard) bool { return h.Stage == Hearing }); !h.Silent {
		t.Error("a muted microphone is not said to be one")
	}
	l.Finish()
	if h := until(t, l, "done", done); !errors.Is(h.Err, ErrSilence) {
		t.Errorf("%+v", h)
	}

	mic = newTape()
	l = listen(t.Context(), mic.open, never)
	l.Finish()
	if h := until(t, l, "done", done); h.Err != nil || h.Text != "" {
		t.Errorf("ended before it began: %+v", h)
	}

	mic = newTape()
	l = listen(t.Context(), mic.open, never)
	mic.says(t, quiet(25*time.Second))
	l.Finish()
	if h := until(t, l, "done", done); h.Err != nil || h.Text != "" || h.Silent {
		t.Errorf("a quiet room: %+v", h)
	}
}

func TestWhatWasSaidBeforeAFailureIsKept(t *testing.T) {
	mic := newTape()
	mic.broken = errors.New("it was unplugged")
	l := listen(t.Context(), mic.open, func(context.Context, []int16) (string, error) { return "so far", nil })
	mic.says(t, tone(time.Second))
	close(mic.sound)
	if h := until(t, l, "done", done); h.Text != "so far" || h.Err == nil || !strings.Contains(h.Err.Error(), "unplugged") {
		t.Errorf("%+v", h)
	}
}

func TestAnEngineThatFailsEndsTheListening(t *testing.T) {
	mic := newTape()
	l := listen(t.Context(), mic.open, func(context.Context, []int16) (string, error) { return "", errors.New("a library is missing") })
	mic.says(t, tone(time.Second), quiet(time.Second))
	if h := until(t, l, "done", done); h.Err == nil || !strings.Contains(h.Err.Error(), "library") {
		t.Errorf("%+v", h)
	}
}

func TestThrowingAwayEndsTheEngine(t *testing.T) {
	mic, began, ended := newTape(), make(chan struct{}), false
	l := listen(t.Context(), mic.open, func(ctx context.Context, _ []int16) (string, error) {
		close(began)
		<-ctx.Done()
		ended = true
		return "", ctx.Err()
	})
	mic.says(t, tone(time.Second), quiet(time.Second))
	<-began
	l.Cancel()
	if h := l.Now(); !ended || h.Stage != Done || h.Text != "" {
		t.Errorf("ended %v, %+v", ended, h)
	}
}

func TestAQuietVoiceIsMadeLouder(t *testing.T) {
	soft := []int16{0, 500, -700}
	if got := louder(soft); got[2] > -20000 || soft[2] != -700 {
		t.Errorf("%v from %v", got, soft)
	}
	if got := louder([]int16{0, 20000}); got[1] != 20000 {
		t.Errorf("a loud one became %v", got)
	}
}

func TestTheHeadOfARecording(t *testing.T) {
	sound := wav([]int16{1, 2, 3})
	if at := soundAt(sound); at != 44 || len(sound) != 50 {
		t.Errorf("the samples are at %d of %d", at, len(sound))
	}
	// The recorder of a Mac puts padding before them.
	padded := append(append(append([]byte(nil), sound[:36]...), "FLLR\x05\x00\x00\x00abcde\x00"...), sound[36:]...)
	if at := soundAt(padded); at != 58 {
		t.Errorf("the samples are at %d", at)
	}
	if soundAt(sound[:40]) != 0 || soundAt(nil) != 0 {
		t.Error("half a head has samples")
	}
}

// archive is what the servers have, in miniature: one folder with these files.
func archive(t *testing.T, server *[]byte, files map[string][]byte) fetch.File {
	t.Helper()
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.NoCompression) // this program is large
	w := tar.NewWriter(z)
	for name, body := range files {
		_ = w.WriteHeader(&tar.Header{Name: "sherpa/" + name, Mode: 0o755, Size: int64(len(body))})
		_, _ = w.Write(body)
	}
	_, _ = w.Close(), z.Close()
	*server = out.Bytes()
	sum := sha256.Sum256(out.Bytes())
	return fetch.File{Size: int64(out.Len()), SHA256: hex.EncodeToString(sum[:])}
}

// installed is the component with an engine and models of this test.
func installed(t *testing.T) *Feature {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	var engineFile, modelFile []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := modelFile
		if r.URL.Path == "/engine" {
			body = engineFile
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(server.Close)
	here := runtime.GOOS + "/" + runtime.GOARCH
	engineBefore, modelsBefore := engines[here], models
	t.Cleanup(func() { engines[here], models = engineBefore, modelsBefore })
	engine := archive(t, &engineFile, map[string][]byte{"bin/sherpa-onnx" + exe(): program, "bin/sherpa-onnx-offline" + exe(): program, "bin/sherpa-onnx-microphone" + exe(): []byte("x"), "lib/libonnxruntime.so": []byte("x")})
	engine.URL = server.URL + "/engine"
	engines[here] = engine
	file := archive(t, &modelFile, map[string][]byte{"encoder.int8.onnx": []byte("e"), "decoder.onnx": []byte("d"), "joiner.int8.onnx": []byte("j"), "tokens.txt": []byte("t"), "test_wavs/en.wav": []byte("w")})
	file.URL = server.URL + "/model"
	models = slices.Clone(models)
	for i := range models {
		models[i].file = file
	}
	f := New(t.TempDir(), t.TempDir())
	if s := f.State(t.Context()); s.Condition == feature.Unavailable {
		t.Skip(s.Text)
	} else if s.Condition != feature.Missing {
		t.Fatalf("before: %+v", s)
	}
	if err := f.Install(t.Context(), func(feature.Progress) {}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestInstall(t *testing.T) {
	f := installed(t)
	if s := f.State(t.Context()); s.Condition != feature.Ready {
		t.Fatalf("%+v", s)
	}
	for path, want := range map[string]bool{
		f.engineDir() + "/sherpa/bin/sherpa-onnx-offline" + exe():    true,
		f.engineDir() + "/sherpa/bin/sherpa-onnx-microphone" + exe(): false,
		f.engineDir() + "/sherpa/lib/libonnxruntime.so":              true,
		f.modelDir("parakeet-redux") + "/sherpa/tokens.txt":          true,
		f.modelDir("parakeet-redux") + "/sherpa/test_wavs/en.wav":    false,
		f.downloads(): false,
	} {
		if there(path) != want {
			t.Errorf("%s: %v", path, !want)
		}
	}

	// Another model has to be fetched, and until then there is the one before.
	if err := f.Set(t.Context(), "model", "nemotron"); !errors.Is(err, feature.ErrToFetch) {
		t.Fatal(err)
	}
	if m, _ := f.inUse(); m.id != "parakeet-redux" || f.chosen().id != "nemotron" {
		t.Errorf("in use is %s", m.id)
	}
	if err := f.Install(t.Context(), func(feature.Progress) {}); err != nil {
		t.Fatal(err)
	}
	if m, _ := f.inUse(); m.id != "nemotron" {
		t.Errorf("in use is %s", m.id)
	}
	if err := f.Set(t.Context(), "clean", nil); err != nil || there(f.modelDir("parakeet-redux")) || !f.has(models[3]) {
		t.Errorf("after cleaning: %v", err)
	}

	// The next version of dae comes with another engine.
	if err := os.Rename(f.engineDir(), filepath.Join(f.Dir, "engine-1.0.0")); err != nil {
		t.Fatal(err)
	}
	if s := f.State(t.Context()); s.Condition != feature.Broken {
		t.Errorf("%+v", s)
	}
	if err := f.Install(t.Context(), func(feature.Progress) {}); err != nil || there(filepath.Join(f.Dir, "engine-1.0.0")) {
		t.Errorf("the old engine is left, %v", err)
	}
	if err := f.Remove(t.Context()); err != nil || f.State(t.Context()).Condition != feature.Missing {
		t.Error("it is not removed", err)
	}
}

func TestTheSettingsFitTheModel(t *testing.T) {
	f := installed(t)
	options := func(key string) (value any, n int) {
		for _, s := range f.Settings(t.Context()) {
			if s.Key == key {
				return s.Value, len(s.Options)
			}
		}
		return nil, 0
	}
	if v, n := options("language"); v != "auto" || n != 1 {
		t.Errorf("a model that cannot be told a language offers %d", n)
	}
	_ = f.Set(t.Context(), "model", "nemotron")
	_ = f.Set(t.Context(), "language", "ru")
	if v, n := options("language"); v != "ru" || n != len(languages)+1 {
		t.Errorf("%v of %d", v, n)
	}
	if r := f.Ready(t.Context()); r.Key != defaultKey() || r.Send {
		t.Errorf("%+v", r)
	}
	_, _ = f.Set(t.Context(), "key", "f9"), f.Set(t.Context(), "send", true)
	if r := f.Ready(t.Context()); r.Key != "f9" || !r.Send {
		t.Errorf("%+v", r)
	}
	_ = f.Set(t.Context(), feature.Enabled, false)
	if r := f.Ready(t.Context()); r.Condition != feature.Off {
		t.Errorf("%+v", r)
	}
}

func TestTheEngineIsAskedAndNothingIsLeft(t *testing.T) {
	f := installed(t)
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	t.Setenv(engineSays, "two  words ")
	bin := filepath.Join(f.engineDir(), "sherpa", "bin")
	r := recogniser{bin: bin, dir: f.modelDir("parakeet-redux"), model: models[0], language: "auto"}
	text, err := r.recognise(t.Context(), tone(time.Second))
	if err != nil || text != "two words" {
		t.Errorf("%q, %v", text, err)
	}
	r.model = models[3]
	if text, err = r.recognise(t.Context(), tone(time.Second)); err != nil || text != "two words streamed" {
		t.Errorf("%q, %v", text, err)
	}
	if _, err = r.recognise(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "an empty recording") {
		t.Errorf("a failure is told as %v", err)
	}
	if left, _ := os.ReadDir(temp); len(left) > 0 {
		t.Errorf("left on the disk: %v", left)
	}
}

func TestOverSSHThereIsNoMicrophone(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "127.0.0.1 1 127.0.0.1 2")
	t.Setenv("PULSE_SERVER", "")
	if _, err := listenTo(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "SSH") {
		t.Error(err)
	}
}
