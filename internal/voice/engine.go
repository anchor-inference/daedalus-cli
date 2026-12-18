package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// rate is how many samples a second the models want, and what is asked of a microphone.
const rate = 16000

// recogniser turns a stretch of speech into words.
type recogniser struct {
	// bin is the folder of the engine's programs, dir the one of the model.
	bin, dir string
	model    model
	language string
}

// recognise runs the engine on samples. The program ends with ctx, and by itself within seconds when
// dae was killed outright.
func (r recogniser) recognise(ctx context.Context, samples []int16) (string, error) {
	program := "sherpa-onnx-offline"
	args := []string{"--model-type=nemo_transducer"}
	if r.model.stream {
		program, args = "sherpa-onnx", []string{"--language=" + r.language}
	}
	for _, p := range []struct{ flag, file string }{{"encoder", "encoder"}, {"decoder", "decoder"}, {"joiner", "joiner"}, {"tokens", "tokens.txt"}} {
		file, err := part(r.dir, p.file)
		if err != nil {
			return "", err
		}
		args = append(args, "--"+p.flag+"="+file)
	}
	// More threads gain nothing, and fewer would do for a small machine whose other half is at work.
	args = append(args, fmt.Sprintf("--num-threads=%d", min(max(runtime.NumCPU()/2, 1), 4)))
	sound, name, forget, err := lend(wav(louder(samples)))
	if err != nil {
		return "", fmt.Errorf("the recording could not be handed to the speech engine: %w", err)
	}
	defer forget()
	cmd := exec.CommandContext(ctx, filepath.Join(r.bin, program+exe()), append(args, name)...)
	cmd.Stdin = sound
	cmd.SysProcAttr = unseen()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	said := &out
	if r.model.stream {
		said = &errOut
	}
	if text, ok := words(said.String()); ok && err == nil {
		return text, nil
	}
	if err == nil {
		err = errors.New("it answered without words")
	}
	return "", fmt.Errorf("the speech engine failed: %w%s", err, lastLine(errOut.String()))
}

// words finds the line of JSON among what the engine writes.
func words(out string) (string, bool) {
	for line := range strings.Lines(out) {
		var result struct{ Text *string }
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &result) == nil && result.Text != nil {
			return strings.Join(strings.Fields(*result.Text), " "), true
		}
	}
	return "", false
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		if len(last) > 300 {
			last = strings.ToValidUTF8(last[:300], "") + "…"
		}
		return ": " + last
	}
	return ""
}

func exe() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// wav is a recording in the one container the engine reads.
func wav(samples []int16) []byte {
	size := uint32(2 * len(samples))
	out := bytes.NewBuffer(make([]byte, 0, 44+int(size)))
	for _, v := range []any{[]byte("RIFF"), 36 + size, []byte("WAVEfmt "), uint32(16), uint16(1), uint16(1), uint32(rate), uint32(2 * rate), uint16(2), uint16(16), []byte("data"), size, samples} {
		_ = binary.Write(out, binary.LittleEndian, v)
	}
	return out.Bytes()
}

// soundAt is where the samples begin in the head of a WAV file, 0 when that is not in it.
func soundAt(head []byte) int64 {
	if len(head) < 12 || string(head[:4]) != "RIFF" {
		return 0
	}
	for at := int64(12); at+8 <= int64(len(head)); {
		if string(head[at:at+4]) == "data" {
			return at + 8
		}
		size := int64(binary.LittleEndian.Uint32(head[at+4:]))
		at += 8 + size + size&1
	}
	return 0
}

// louder brings a quiet recording to a usual loudness: the models hear whispers badly, and many
// microphones of laptops give no more than that.
func louder(samples []int16) []int16 {
	peak := 1
	for _, s := range samples {
		peak = max(peak, int(math.Abs(float64(s))))
	}
	gain := min(0.7*math.MaxInt16/float64(peak), 30)
	if gain < 1.5 {
		return samples
	}
	out := make([]int16, len(samples))
	for i, s := range samples {
		out[i] = int16(float64(s) * gain)
	}
	return out
}

const leftover = "dae-voice-"

// onDisk writes a recording into a file of the person's own, for systems where the engine can be given
// nothing else.
func onDisk(sound []byte) (stdin io.Reader, name string, forget func(), err error) {
	f, err := os.CreateTemp("", leftover+"*.wav")
	if err != nil {
		return nil, "", nil, err
	}
	forget = func() { _ = os.Remove(f.Name()) }
	_, err = f.Write(sound)
	if err = errors.Join(err, f.Close()); err != nil {
		forget()
		return nil, "", nil, err
	}
	return nil, f.Name(), forget, nil
}

// sweep deletes recordings that were left because dae was killed in the middle of one.
func sweep() {
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), leftover+"*"))
	for _, path := range left {
		if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) > time.Hour {
			_ = os.RemoveAll(path)
		}
	}
}
