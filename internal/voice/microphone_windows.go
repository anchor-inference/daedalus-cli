package voice

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

const silenceHelp = "Allow it in Settings, Privacy & security, Microphone, where desktop apps have a switch of their own, and see which input is chosen under Sound."

// waveIn is the oldest of the interfaces for sound. It converts to the rate that is asked for and needs
// no COM; what newer ones can do beyond it is of no use here.
var (
	winmm           = windows.NewLazySystemDLL("winmm.dll")
	waveInNumDevs   = winmm.NewProc("waveInGetNumDevs")
	waveInDevCaps   = winmm.NewProc("waveInGetDevCapsW")
	waveInOpen      = winmm.NewProc("waveInOpen")
	waveInPrepare   = winmm.NewProc("waveInPrepareHeader")
	waveInUnprepare = winmm.NewProc("waveInUnprepareHeader")
	waveInAddBuffer = winmm.NewProc("waveInAddBuffer")
	waveInStart     = winmm.NewProc("waveInStart")
	waveInReset     = winmm.NewProc("waveInReset")
	waveInClose     = winmm.NewProc("waveInClose")
)

type waveFormat struct {
	tag, channels     uint16
	rate, bytesSecond uint32
	align, bits, size uint16
}

type waveHeader struct {
	data          *int16
	length, got   uint32
	user          uintptr
	flags, loops  uint32
	next, private uintptr
}

type waveCaps struct {
	maker, product     uint16
	driver             uint32
	name               [32]uint16
	formats            uint32
	channels, reserved uint16
}

const (
	waveMapper    = 0xFFFFFFFF
	callbackEvent = 0x50000
	headerDone    = 1
)

var errNoMicrophone = errors.New("no microphone is connected")

func hindered() error {
	if n, _, _ := waveInNumDevs.Call(); n == 0 {
		return errNoMicrophone
	}
	return nil
}

func microphones(context.Context) []microphone {
	n, _, _ := waveInNumDevs.Call()
	var out []microphone
	for i := range n {
		var caps waveCaps
		if code, _, _ := waveInDevCaps.Call(i, uintptr(unsafe.Pointer(&caps)), unsafe.Sizeof(caps)); code == 0 {
			// The numbers change with what is plugged in, the names do not.
			name := windows.UTF16ToString(caps.name[:])
			out = append(out, microphone{name, name})
		}
	}
	return out
}

func record(ctx context.Context, id string) (source, error) {
	if err := hindered(); err != nil {
		return nil, err
	}
	device := uintptr(waveMapper)
	if id != "" {
		found := false
		for i, m := range microphones(ctx) {
			if m.id == id && !found {
				device, found = uintptr(i), true
			}
		}
		if !found {
			return nil, fmt.Errorf("the microphone %q is not connected. Choose another one in /components voice", id)
		}
	}
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return nil, err
	}
	w := &wave{event: event}
	format := waveFormat{tag: 1, channels: 1, rate: rate, bytesSecond: 2 * rate, align: 2, bits: 16}
	if code, _, _ := waveInOpen.Call(uintptr(unsafe.Pointer(&w.handle)), device, uintptr(unsafe.Pointer(&format)), uintptr(event), 0, callbackEvent); code != 0 {
		_ = windows.CloseHandle(event)
		return nil, waveError(code)
	}
	for i := range w.headers {
		h := &w.headers[i]
		h.data, h.length = &w.buffers[i][0], uint32(2*len(w.buffers[i]))
		// Windows writes here while no Go code holds it.
		w.pins.Pin(h)
		w.pins.Pin(h.data)
		if code := w.give(h); code != 0 {
			w.Close()
			return nil, waveError(code)
		}
	}
	if code, _, _ := waveInStart.Call(w.handle); code != 0 {
		w.Close()
		return nil, waveError(code)
	}
	return w, nil
}

// wave is an open input with half a second of buffers, which come back in the order they were given.
type wave struct {
	handle  uintptr
	event   windows.Handle
	headers [10]waveHeader
	buffers [10][rate / 20]int16
	pins    runtime.Pinner
	next    int
	stopped atomic.Bool
	reset   bool
}

func (w *wave) give(h *waveHeader) uintptr {
	h.flags, h.got = 0, 0
	if code, _, _ := waveInPrepare.Call(w.handle, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h)); code != 0 {
		return code
	}
	code, _, _ := waveInAddBuffer.Call(w.handle, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
	return code
}

func (w *wave) Samples() ([]int16, error) {
	for {
		if w.stopped.Load() && !w.reset {
			// It gives back all buffers, the one under way with what is in it.
			w.reset = true
			_, _, _ = waveInReset.Call(w.handle)
		}
		h := &w.headers[w.next]
		if atomic.LoadUint32(&h.flags)&headerDone == 0 {
			if w.reset {
				return nil, io.EOF
			}
			_, _ = windows.WaitForSingleObject(w.event, 50)
			continue
		}
		samples := append([]int16(nil), w.buffers[w.next][:h.got/2]...)
		_, _, _ = waveInUnprepare.Call(w.handle, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
		h.flags = 0
		if !w.reset {
			if code := w.give(h); code != 0 {
				return nil, waveError(code)
			}
		}
		w.next = (w.next + 1) % len(w.headers)
		if len(samples) > 0 {
			return samples, nil
		}
	}
}

func (w *wave) Stop() { w.stopped.Store(true) }

func (w *wave) Close() {
	_, _, _ = waveInReset.Call(w.handle)
	for i := range w.headers {
		_, _, _ = waveInUnprepare.Call(w.handle, uintptr(unsafe.Pointer(&w.headers[i])), unsafe.Sizeof(w.headers[i]))
	}
	_, _, _ = waveInClose.Call(w.handle)
	w.pins.Unpin()
	_ = windows.CloseHandle(w.event)
}

func waveError(code uintptr) error {
	switch code {
	case 2, 6: // MMSYSERR_BADDEVICEID, MMSYSERR_NODRIVER
		return errNoMicrophone
	case 4: // MMSYSERR_ALLOCATED
		return errors.New("another program has the microphone for itself")
	}
	return fmt.Errorf("the microphone could not be opened (error %d of waveIn). %s", code, silenceHelp)
}
