//go:build unix && !darwin

package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const silenceHelp = "See whether it is muted or another one is chosen in the sound settings of the system; `/voice test` shows what is heard."

// recorders are the programs a Linux desktop has for it, the first that is there is used. All of them
// reach the sound server of the session. They give bare samples, so that none needs a file.
var recorders = []struct {
	program string
	args    []string
	target  string
}{
	// Of PulseAudio, and PipeWire answers it as well. It is the quickest to begin.
	{"parec", []string{"--raw", "--format=s16le", "--rate=" + strconv.Itoa(rate), "--channels=1", "--latency-msec=50", "--client-name=dae"}, "--device="},
	{"pw-record", []string{"--format=s16", "--rate=" + strconv.Itoa(rate), "--channels=1", "--latency=50ms"}, "--target="},
	{"arecord", []string{"-q", "-t", "raw", "-f", "S16_LE", "-r", strconv.Itoa(rate), "-c", "1"}, "--device="},
}

var errNoRecorder = errors.New("no program to record with was found. Install pulseaudio-utils (parec), pipewire-bin (pw-record) or alsa-utils (arecord)")

func recorder() (int, error) {
	for i, r := range recorders {
		if _, err := exec.LookPath(r.program); err == nil {
			return i, nil
		}
	}
	return 0, errNoRecorder
}

// hindered says why nothing can be recorded here, as far as that can be seen without trying.
func hindered() error {
	_, err := recorder()
	return err
}

func record(ctx context.Context, id string) (source, error) {
	i, err := recorder()
	if err != nil {
		return nil, err
	}
	r := recorders[i]
	args := r.args[:len(r.args):len(r.args)]
	if id != "" {
		args = append(args, r.target+id)
	}
	if r.program == "pw-record" {
		// Older ones give bare samples to a pipe, newer ones a file's header with them unless told, by an
		// option that stops the older.
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if help, _ := exec.CommandContext(ctx, r.program, "--help").CombinedOutput(); bytes.Contains(help, []byte("--raw")) {
			args = append(args, "--raw")
		}
		args = append(args, "-")
	}
	p := &program{name: r.program, cmd: exec.Command(r.program, args...)}
	// A group of its own: what the person presses in the terminal is not meant for it.
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.Stderr = &p.said
	if p.out, err = p.cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	return p, nil
}

// program is a recorder at work. When dae is killed it ends with the next sample it cannot write.
type program struct {
	name    string
	cmd     *exec.Cmd
	out     io.ReadCloser
	said    bytes.Buffer
	stopped atomic.Bool
	half    []byte
}

func (p *program) Samples() ([]int16, error) {
	buffer := make([]byte, 2*rate/10)
	n := copy(buffer, p.half)
	read, err := p.out.Read(buffer[n:])
	if n += read; n < 2 && err != nil {
		ended := p.cmd.Wait()
		if p.stopped.Load() {
			return nil, io.EOF // some of them call it a failure to be stopped
		}
		if ended == nil {
			ended = errors.New("it stopped by itself")
		}
		return nil, fmt.Errorf("%s could not go on recording: %w%s", p.name, ended, lastLine(p.said.String()))
	}
	p.half = append([]byte(nil), buffer[n&^1:n]...)
	samples := make([]int16, n/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(buffer[2*i:]))
	}
	return samples, nil
}

func (p *program) Stop() {
	p.stopped.Store(true)
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	// dae waits for its end, also before it ends itself.
	time.AfterFunc(time.Second, func() { _ = p.cmd.Process.Kill() })
}

func (p *program) Close() {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

// microphones are those the sound server knows, without the sound of the speakers it offers as well.
func microphones(ctx context.Context) []microphone {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	i, err := recorder()
	if err != nil || recorders[i].program == "arecord" {
		return nil // its list is one of wires, which says nothing to a person
	}
	raw, err := exec.CommandContext(ctx, "pactl", "--format=json", "list", "sources").Output()
	if err != nil {
		return nil
	}
	var all []struct {
		Name, Description string
		Monitor           string `json:"monitor_source"`
	}
	if json.Unmarshal(raw, &all) != nil {
		return nil
	}
	var out []microphone
	for _, s := range all {
		if s.Monitor == "" && !strings.HasSuffix(s.Name, ".monitor") {
			out = append(out, microphone{s.Name, s.Description})
		}
	}
	return out
}
