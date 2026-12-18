package hands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"crypto/sha256"

	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

func (h *Hands) prepareRead(a args) (*Prepared, error) {
	path, err := h.path(a.str("file_path"))
	if err != nil {
		return nil, err
	}
	return &Prepared{
		Call: permission.Call{Reads: []string{path}},
		Text: h.show(path),
		Run:  func(ctx context.Context) Result { return h.read(ctx, path, a) },
	}, nil
}

func (h *Hands) read(ctx context.Context, path string, a args) Result {
	r := h.readAny(ctx, path, a)
	if filepath.Dir(path) == filepath.Clean(h.opt.Outputs) {
		// The whole of an output that was cut. Any other file is given as it is: the agent may write
		// back what it has read.
		r.Text = h.keys.Replace(r.Text)
	}
	return r
}

func (h *Hands) readAny(ctx context.Context, path string, a args) Result {
	f, st, err := openRegular(path)
	if st != nil && st.IsDir() {
		return h.list(path)
	}
	if err != nil {
		return Result{Text: h.explain(path, err), IsError: true}
	}
	defer f.Close()
	start := make([]byte, 8<<10)
	n, _ := io.ReadFull(f, start)
	start = start[:n]
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail("%v", err)
	}
	switch {
	case imageType(start) != "":
		return h.picture(path, f, st.Size(), imageType(start))
	case bytes.HasPrefix(start, []byte("%PDF-")):
		return h.pdf(ctx, path, a.str("pages"))
	case strings.EqualFold(filepath.Ext(path), ".ipynb"):
		if r, ok := h.notebook(path); ok {
			return r
		}
	case bytes.HasPrefix(start, []byte{0xff, 0xfe}) || bytes.HasPrefix(start, []byte{0xfe, 0xff}):
		t, err := load(path)
		if err != nil {
			return fail("%v", err)
		}
		h.remember(path, t.raw)
		return h.numbered(strings.NewReader(t.text), a, nil)
	case isBinary(start):
		return fail("%s is a binary file (%s). `file`, `xxd` or `strings` say more.", h.show(path), sizeOf(st.Size()))
	}
	sum := sha256.New()
	r := h.numbered(f, a, sum)
	if !r.IsError {
		var seen [32]byte
		copy(seen[:], sum.Sum(nil))
		h.mu.Lock()
		h.seen[path] = seen
		h.mu.Unlock()
	}
	return r
}

// numbered is the part of a text asked for, with its line numbers. The rest is still read, to count
// its lines and to know later whether the file changed.
func (h *Hands) numbered(in io.Reader, a args, sum hash.Hash) Result {
	offset, limit := a.num("offset", 1), a.num("limit", readLines)
	if offset < 0 {
		offset = 1
	}
	offset = max(offset, 1)
	if limit <= 0 {
		limit = readLines
	}
	limit = min(limit, maxOutputLines)
	if sum != nil {
		in = io.TeeReader(in, sum)
	}
	r := bufio.NewReaderSize(in, 64<<10)
	var out strings.Builder
	line, last := 0, 0
	full := false
	for {
		text, err := readText(r)
		if text == "" && err != nil {
			break
		}
		line++
		if line >= offset && !full {
			// Cleaned before it is cut, since nobody would know half a secret again.
			text = clipLine(h.opt.Secrets.Clean(validText(strings.TrimRight(text, "\r\n"))), maxLineChars)
			if line == 1 {
				text = strings.TrimPrefix(text, "\ufeff")
			}
			if line >= offset+limit || out.Len()+len(text) > maxOutputBytes && out.Len() > 0 {
				full = true
			} else {
				fmt.Fprintf(&out, "%d\t%s\n", line, text)
				last = line
			}
		}
		if err != nil {
			break
		}
	}
	switch {
	case line == 0:
		return Result{Text: "(the file is empty)"}
	case last == 0:
		return fail("the file has only %d lines", line)
	case last < line:
		fmt.Fprintf(&out, "[lines %d-%d of %d; read on with offset %d]", offset, last, line, last+1)
	}
	return Result{Text: strings.TrimRight(out.String(), "\n")}
}

// readText is one line with its end; of a very long one the rest is read and dropped.
func readText(r *bufio.Reader) (string, error) {
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(b) < 4*maxLineChars {
			b = append(b, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return string(b), err
		}
	}
}

// list answers a Read of a folder with what is in it, which is what was wanted.
func (h *Hands) list(path string) Result {
	entries, err := os.ReadDir(path)
	if err != nil {
		return fail("%v", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s is a folder with %d entries:\n", h.show(path), len(entries))
	for i, e := range entries {
		if i == globResults {
			fmt.Fprintf(&b, "[… %d more]\n", len(entries)-i)
			break
		}
		b.WriteString(e.Name())
		if e.IsDir() {
			b.WriteByte('/')
		}
		b.WriteByte('\n')
	}
	return Result{Text: strings.TrimRight(b.String(), "\n")}
}

func imageType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF8")):
		return "image/gif"
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

func (h *Hands) picture(path string, f *os.File, size int64, mime string) Result {
	if size > maxReadFile {
		return fail("%s is too large a picture (%s)", h.show(path), sizeOf(size))
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return fail("%v", err)
	}
	data, mime, note, err := FitImage(raw, mime)
	if err != nil {
		return fail("%s: %v", h.show(path), err)
	}
	return Result{Text: h.show(path) + " (" + note + ")", Images: []engine.Content{{Type: "image", Mime: mime, DataB64: base64.StdEncoding.EncodeToString(data)}}}
}

// FitImage makes a picture small enough for every provider: they scale a larger one down themselves
// and charge for it, or refuse it.
func FitImage(raw []byte, mime string) (data []byte, outMime, note string, err error) {
	if mime == "" {
		mime = imageType(raw)
	}
	conf, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		if mime == "image/webp" && len(raw) <= maxImageBytes {
			return raw, mime, "WebP, " + sizeOf(int64(len(raw))), nil // not decoded here, and the providers take it
		}
		return nil, "", "", fmt.Errorf("not a picture this can read: %w", err)
	}
	note = fmt.Sprintf("%dx%d", conf.Width, conf.Height)
	long := max(conf.Width, conf.Height)
	if long <= maxImageSide && len(raw) <= maxImageBytes {
		return raw, mime, note, nil
	}
	if conf.Width*conf.Height > 100_000_000 {
		return nil, "", "", fmt.Errorf("a picture of %s pixels is too large", note)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", "", err
	}
	if long > maxImageSide {
		w, ht := max(conf.Width*maxImageSide/long, 1), max(conf.Height*maxImageSide/long, 1)
		img = shrink(img, w, ht)
		note += fmt.Sprintf(", shown at %dx%d", w, ht)
	}
	var b bytes.Buffer
	if mime != "image/jpeg" {
		// PNG first: screenshots have text that JPEG smears.
		if err := png.Encode(&b, img); err == nil && b.Len() <= maxImageBytes {
			return b.Bytes(), "image/png", note, nil
		}
		b.Reset()
	}
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, "", "", err
	}
	return b.Bytes(), "image/jpeg", note, nil
}

// shrink averages the pixels each new one stands for.
func shrink(src image.Image, w, h int) image.Image {
	in := src.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := in.Min.Y+y*in.Dy()/h, in.Min.Y+max((y+1)*in.Dy()/h, y*in.Dy()/h+1)
		for x := range w {
			x0, x1 := in.Min.X+x*in.Dx()/w, in.Min.X+max((x+1)*in.Dx()/w, x*in.Dx()/w+1)
			var r, g, b, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					pr, pg, pb, pa := src.At(sx, sy).RGBA()
					r, g, b, a, n = r+uint64(pr), g+uint64(pg), b+uint64(pb), a+uint64(pa), n+1
				}
			}
			out.Set(x, y, color.RGBA64{R: uint16(r / n), G: uint16(g / n), B: uint16(b / n), A: uint16(a / n)})
		}
	}
	return out
}

// text of a notebook may be a string or a list of them.
type pieces string

func (p *pieces) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*p = pieces(one)
		return nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		*p = pieces(raw) // an object: application/json output
		return nil
	}
	*p = pieces(strings.Join(many, ""))
	return nil
}

func (h *Hands) notebook(path string) (Result, bool) {
	t, err := load(path)
	if err != nil {
		return Result{}, false
	}
	var book struct {
		Cells []struct {
			ID      string `json:"id"`
			Type    string `json:"cell_type"`
			Source  pieces `json:"source"`
			Outputs []struct {
				Text      pieces            `json:"text"`
				Data      map[string]pieces `json:"data"`
				Name      string            `json:"ename"`
				Value     string            `json:"evalue"`
				Traceback []string          `json:"traceback"`
			} `json:"outputs"`
		} `json:"cells"`
	}
	if json.Unmarshal([]byte(t.text), &book) != nil || book.Cells == nil {
		return Result{}, false
	}
	h.remember(path, t.raw)
	var b strings.Builder
	var r Result
	for i, c := range book.Cells {
		fmt.Fprintf(&b, "--- cell %d (%s)\n%s\n", i, c.Type, strings.TrimRight(string(c.Source), "\n"))
		for _, o := range c.Outputs {
			text := string(o.Text)
			if text == "" {
				text = string(o.Data["text/plain"])
			}
			if o.Name != "" {
				text = o.Name + ": " + o.Value + "\n" + strings.Join(o.Traceback, "\n")
			}
			if text = strings.TrimSpace(plain([]byte(text))); text != "" {
				short, _ := shorten(clipOutput(text), "")
				b.WriteString("--- output\n" + short + "\n")
			}
			if data := strings.Join(strings.Fields(string(o.Data["image/png"])), ""); data != "" && len(r.Images) < 8 {
				if raw, err := base64.StdEncoding.DecodeString(data); err == nil {
					if fit, mime, note, err := FitImage(raw, "image/png"); err == nil {
						r.Images = append(r.Images, engine.Content{Type: "image", Mime: mime, DataB64: base64.StdEncoding.EncodeToString(fit)})
						b.WriteString("--- output: picture " + strconv.Itoa(len(r.Images)) + " (" + note + ")\n")
					}
				}
			}
		}
	}
	r.Text = h.limited(strings.TrimRight(b.String(), "\n"))
	return r, true
}

// clipOutput keeps one cell's output from taking the whole result.
func clipOutput(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 60 {
		return s
	}
	return strings.Join(lines[:20], "\n") + fmt.Sprintf("\n[… %d lines left out …]\n", len(lines)-60) + strings.Join(lines[len(lines)-40:], "\n")
}

var pageRange = regexp.MustCompile(`^\s*(\d+)\s*(?:-\s*(\d*)\s*)?$`)

func (h *Hands) pdf(ctx context.Context, path, pages string) Result {
	tool, err := exec.LookPath("pdftotext")
	if err != nil {
		return fail("%s is a PDF, and pdftotext (poppler) is not installed to read it with", h.show(path))
	}
	argv := []string{"-layout", "-enc", "UTF-8"}
	if pages != "" {
		m := pageRange.FindStringSubmatch(pages)
		if m == nil {
			return fail("pages is a range like 1-5, not %q", pages)
		}
		argv = append(argv, "-f", m[1])
		if !strings.Contains(pages, "-") {
			argv = append(argv, "-l", m[1])
		} else if m[2] != "" {
			argv = append(argv, "-l", m[2])
		}
	}
	cmd := exec.CommandContext(ctx, tool, append(argv, path, "-")...)
	var errText bytes.Buffer
	cmd.Stderr = &errText
	out, err := cmd.Output()
	if err != nil {
		return fail("pdftotext: %s", strings.TrimSpace(errText.String()+" "+err.Error()))
	}
	var b strings.Builder
	for i, page := range strings.Split(strings.TrimRight(string(out), "\f\n "), "\f") {
		first := 1
		if m := pageRange.FindStringSubmatch(pages); m != nil {
			first, _ = strconv.Atoi(m[1])
		}
		fmt.Fprintf(&b, "--- page %d\n%s\n", first+i, strings.TrimRight(page, "\n "))
	}
	if len(strings.Fields(b.String())) < 10 {
		return fail("%s has no text: it is probably a scan", h.show(path))
	}
	return Result{Text: h.limited(b.String())}
}
