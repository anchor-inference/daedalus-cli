package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Object is a JSON object that keeps the order of its keys and everything it does not understand.
// The settings files are written by hand, by this program and by the engine alike: changing one entry
// must leave the rest of the file as its author wrote it.
type Object struct {
	keys   []string
	values map[string]json.RawMessage
}

// ParseObject reads an object; empty input is an empty one.
func ParseObject(raw []byte) (*Object, error) {
	o := &Object{values: map[string]json.RawMessage{}}
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(raw) == 0 {
		return o, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil {
		return nil, err
	} else if t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, seen := o.values[key]; !seen {
			o.keys = append(o.keys, key)
		}
		o.values[key] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return o, nil
}

// ReadObject reads a file; one that is not there is an empty object.
func ReadObject(path string) (*Object, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	o, err := ParseObject(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	return o, nil
}

// Keys are the keys in order.
func (o *Object) Keys() []string { return append([]string(nil), o.keys...) }

// Get decodes a value into v and reports whether there was one that fits.
func (o *Object) Get(key string, v any) bool {
	raw, ok := o.values[key]
	return ok && json.Unmarshal(raw, v) == nil
}

// Object is a value that is an object itself, an empty one when there is none.
func (o *Object) Object(key string) (*Object, error) {
	raw, ok := o.values[key]
	if !ok || string(raw) == "null" {
		return ParseObject(nil)
	}
	child, err := ParseObject(raw)
	if err != nil {
		return nil, fmt.Errorf("%q: %w", key, err)
	}
	return child, nil
}

// Set puts a value in, at the end when the key is new.
func (o *Object) Set(key string, v any) error {
	raw, err := marshal(v)
	if err != nil {
		return err
	}
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = raw
	return nil
}

// Delete takes a key out.
func (o *Object) Delete(key string) {
	if _, ok := o.values[key]; !ok {
		return
	}
	delete(o.values, key)
	for i, k := range o.keys {
		if k == key {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			return
		}
	}
}

// marshal keeps `&&` and `<` in a command readable instead of writing \u0026.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b.Bytes()), nil
}

// MarshalJSON writes the object back.
func (o *Object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := marshal(k)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(o.values[k])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Write replaces a file with the object.
func (o *Object) Write(path string, mode os.FileMode) error {
	raw, err := o.MarshalJSON()
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return err
	}
	b.WriteByte('\n')
	return WriteFile(path, b.Bytes(), mode)
}

// WriteFile replaces a file in one step, so that a reader, or a crash, never meets half of it. Its
// folder is made when it is missing, with the same closeness as the file.
func WriteFile(path string, body []byte, mode os.FileMode) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // a linked dotfile stays a link
	}
	dir := filepath.Dir(path)
	folder := os.FileMode(0o755)
	if mode&0o077 == 0 {
		folder = 0o700
	}
	if err := os.MkdirAll(dir, folder); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".dae-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
