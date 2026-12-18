package voice

import "math"

// A recording is judged by frames of 20 milliseconds: short enough to find the gap between two words.
const (
	frame    = rate / 50
	perFrame = 1.0 / 50
)

// window is the end of a recording that has no final words yet.
type window struct {
	samples []int16
	// levels are the loudness of each whole frame, voiced whether somebody spoke in it.
	levels []float64
	voiced []bool
	// floor is the loudness of the room. It follows a quieter frame at once and a louder one slowly, so
	// that the hum of a fan is soon not taken for speech, and speech not for a fan.
	floor float64
	peak  float64
}

func (w *window) add(samples []int16) {
	w.samples = append(w.samples, samples...)
	for len(w.samples) >= (len(w.levels)+1)*frame {
		at := len(w.levels) * frame
		level := loudness(w.samples[at : at+frame])
		if w.floor == 0 {
			w.floor = 100 // whoever speaks at once must not be taken for the room
		}
		w.floor = max(min(level, 1.002*w.floor), 1)
		w.levels = append(w.levels, level)
		w.voiced = append(w.voiced, level > max(60, 3*w.floor))
		w.peak = max(w.peak, level)
	}
}

// loudness is the root of the mean square, in units of a sample.
func loudness(samples []int16) float64 {
	sum := 0.0
	for _, s := range samples {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(max(len(samples), 1)))
}

// meter is a loudness as a share of a bar: from a quiet room to somebody close by.
func meter(level float64) float64 {
	return min(max((20*math.Log10(max(level, 1)/math.MaxInt16)+55)/45, 0), 1)
}

// lastVoice is the frame after the last one somebody spoke in, 0 when nobody did.
func (w *window) lastVoice() int {
	for i := len(w.voiced) - 1; i >= 0; i-- {
		if w.voiced[i] {
			return i + 1
		}
	}
	return 0
}

// speech is what was said in the first frames, with a breath around it. The silence before and after
// is left out, because the models make up words for it.
func (w *window) speech(frames int) []int16 {
	from, to := -1, 0
	for i := range frames {
		if w.voiced[i] {
			if from < 0 {
				from = i
			}
			to = i + 1
		}
	}
	if from < 0 {
		return nil
	}
	return w.samples[max(from-15, 0)*frame : min(to+25, frames)*frame]
}

// quietest is the best frame to cut at in the last ten seconds, but not in the very last one, where a
// word may have just begun.
func (w *window) quietest() int {
	best := len(w.levels) - int(1/perFrame)
	for i := best; i > max(len(w.levels)-int(10/perFrame), 0); i-- {
		if w.levels[i] < w.levels[best] {
			best = i
		}
	}
	return best
}

// drop forgets the first frames.
func (w *window) drop(frames int) {
	w.samples = append([]int16(nil), w.samples[frames*frame:]...)
	w.levels = append([]float64(nil), w.levels[frames:]...)
	w.voiced = append([]bool(nil), w.voiced[frames:]...)
}
