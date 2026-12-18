// Package secrets keeps passwords and tokens the person gives the agent to use and not to see.
//
// The agent knows a name and what the value is for. In a command it writes a variable,
// $DAE_SECRET_<NAME>, and the process of that command alone has the value in it. Everything that comes
// back is cleaned: where the value was, «secret:name» stands.
//
// The values never leave this program except into such a process. The engine, which talks to the
// models and writes the conversation down, is not given them, though it runs tools of its own: it
// sends what those return over here to be cleaned (text.clean). To hand it the values would have put
// them into a second process with a log, hooks and servers as its children, to save a question that
// takes less than a millisecond.
package secrets

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
)

// Prefix is how the variables begin that a command names a secret by.
const Prefix = "DAE_SECRET_"

// maxValue is a password, a key, a certificate. What is larger is a file.
const maxValue = 16 << 10

var (
	goodName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	// On Windows the names of variables have no case.
	variables = regexp.MustCompile(`(?i)(\$(?:\{|env:|\{env:)?)?\b` + Prefix + `([a-z0-9_]+)`)
	// keyShapes are the beginnings by which well-known services tell their keys, and private keys.
	keyShapes = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}|\bgh[opsur]_[A-Za-z0-9]{20,}|\bgithub_pat_[A-Za-z0-9_]{20,}|\bglpat-[A-Za-z0-9_-]{16,}|\bAKIA[0-9A-Z]{16}\b|\bxox[abposr]-[A-Za-z0-9-]{10,}|\bAIza[0-9A-Za-z_-]{30,}|\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.|-----BEGIN [A-Z ]*PRIVATE KEY`)
)

// Secret is what may be known of one.
type Secret struct {
	Name string `json:"name"`
	// Description is what the value is for, in the person's words. The agent reads it.
	Description string `json:"description,omitempty"`
	// Folder is the project it is for; empty is everywhere.
	Folder  string    `json:"folder,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// Variable is what the agent writes in a command.
func (s Secret) Variable() string { return Prefix + strings.ToUpper(s.Name) }

// account is its name in the store of keys.
func (s Secret) account() string {
	if s.Folder == "" {
		return "secret:" + s.Name
	}
	sum := sha256.Sum256([]byte(s.Folder))
	return "secret:" + s.Name + "@" + hex.EncodeToString(sum[:6])
}

// CleanName is a name as it is kept: what a variable can be made of.
func CleanName(name string) (string, error) {
	name = strings.Trim(regexp.MustCompile(`[\s.-]+`).ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "_"), "_")
	if !goodName.MatchString(name) {
		return "", errors.New("a name begins with a letter and has letters, digits and _ only, such as router_admin")
	}
	return name, nil
}

// LooksLikeKey reports a text with something in it that can only be a key.
func LooksLikeKey(text string) bool { return keyShapes.MatchString(text) }

// Keeper holds the secrets of this person: the names in secrets.json in the configuration folder, the
// values in the store the provider keys are in. A nil Keeper has none.
type Keeper struct {
	path  string
	store auth.Store
	log   *slog.Logger

	mu      sync.Mutex
	looked  time.Time
	state   os.FileInfo
	list    []Secret
	values  map[string]string // by account
	read    map[string]time.Time
	retired []known
	current atomic.Pointer[cleaner]
}

// New makes a keeper. It reads nothing yet.
func New(configDir string, store auth.Store, log *slog.Logger) *Keeper {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Keeper{path: filepath.Join(configDir, "secrets.json"), store: store, log: log, values: map[string]string{}, read: map[string]time.Time{}}
}

// lookAgain is how long a list that was read is believed: another program may have added to it.
const lookAgain = time.Second

// look reads the list when it changed, and the values that are new in it. The lock is held.
func (k *Keeper) look(now bool) error {
	if !now && time.Since(k.looked) < lookAgain {
		return nil
	}
	k.looked = time.Now()
	st, err := os.Stat(k.path)
	if errors.Is(err, os.ErrNotExist) {
		if len(k.list) > 0 {
			k.take(nil)
		}
		k.state = nil
		return nil
	}
	if err != nil {
		return err
	}
	if k.state != nil && st.ModTime().Equal(k.state.ModTime()) && st.Size() == k.state.Size() && (!now || len(k.values) == len(k.list)) {
		return nil
	}
	list, err := readList(k.path)
	if err != nil {
		return err
	}
	k.state = st
	k.take(list)
	return nil
}

func readList(path string) ([]Secret, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file struct {
		Secrets []Secret `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", path, err)
	}
	return slices.DeleteFunc(file.Secrets, func(s Secret) bool { return !goodName.MatchString(s.Name) }), nil
}

// take puts a list in the place of the last one and reads what it does not have the values of. One
// that is gone is still replaced for as long as the program runs: to delete a secret takes it away
// from the agent, and must not make it readable in what a command prints afterwards.
func (k *Keeper) take(list []Secret) {
	values, read := map[string]string{}, map[string]time.Time{}
	for _, s := range list {
		id := s.account()
		old, had := k.values[id]
		if had && k.read[id].Equal(s.Updated) {
			values[id], read[id] = old, s.Updated
			continue
		}
		coded, err := k.store.Get(id)
		raw, bad := base64.StdEncoding.DecodeString(coded)
		if err != nil || bad != nil || len(raw) == 0 {
			k.log.Warn("the value of a secret could not be read", "secret", s.Name, "err", errors.Join(err, bad))
			continue
		}
		values[id], read[id] = string(raw), s.Updated
	}
	for _, s := range k.list {
		if old, had := k.values[s.account()]; had && values[s.account()] != old {
			k.retired = append(k.retired, known{old, Placeholder(s.Name)})
		}
	}
	k.list, k.values, k.read = list, values, read
	var all []known
	for _, s := range list {
		if v, ok := values[s.account()]; ok {
			all = append(all, known{v, Placeholder(s.Name)})
		}
	}
	k.current.Store(newCleaner(append(all, k.retired...)))
}

func (k *Keeper) cleaner() *cleaner {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.look(false); err != nil {
		k.log.Warn("the list of secrets could not be read", "err", err)
	}
	return k.current.Load()
}

// Clean puts «secret:name» in the place of every value, whichever folder it is for.
func (k *Keeper) Clean(text string) string { return k.cleaner().clean(text) }

// Shown is the name of a secret whose placeholder stands in a text, empty when there is none. What the
// agent writes with one in it would put the placeholder where the value was.
func (k *Keeper) Shown(text string) string {
	c := k.cleaner()
	if c == nil {
		return ""
	}
	for _, m := range placeholders.FindAllStringSubmatch(text, -1) {
		if c.names[m[0]] {
			return m[1]
		}
	}
	return ""
}

// Any reports whether there is something to clean at all.
func (k *Keeper) Any() bool { return k.cleaner() != nil }

// Stream cleans what is written to it in pieces and gives it to out.
func (k *Keeper) Stream(out func([]byte)) *Stream { return &Stream{now: k.cleaner, out: out} }

// List is every secret, by name.
func (k *Keeper) List() ([]Secret, error) {
	if k == nil {
		return nil, nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.look(true); err != nil {
		return nil, err
	}
	out := slices.Clone(k.list)
	slices.SortStableFunc(out, func(a, b Secret) int { return strings.Compare(a.Name+"\x00"+a.Folder, b.Name+"\x00"+b.Folder) })
	return out, nil
}

// For are the ones that count in a folder. Of two with one name the project's own is meant.
func (k *Keeper) For(cwd string) ([]Secret, error) {
	all, err := k.List()
	if err != nil {
		return nil, err
	}
	project := settings.Repository(cwd)
	var out []Secret
	for _, s := range all {
		if s.Folder != "" && s.Folder != project {
			continue
		}
		// A name comes first without a folder, then with one.
		if n := len(out); n > 0 && out[n-1].Name == s.Name {
			out[n-1] = s
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// ErrUnknown is a command that names a secret there is none of.
type ErrUnknown struct {
	Name  string
	There []Secret
}

func (e ErrUnknown) Error() string {
	if len(e.There) == 0 {
		return fmt.Sprintf("The person has kept no secret %s for you, nor any other. Ask them to add it with /secrets.", e.Name)
	}
	names := make([]string, len(e.There))
	for i, s := range e.There {
		names[i] = "$" + s.Variable()
	}
	return fmt.Sprintf("The person has kept no secret %s for you. There are: %s.", e.Name, strings.Join(names, ", "))
}

// Used are the secrets a command names by their variables. One that is not there is an error where the
// command asks the shell for it; elsewhere it is a word, in a text about this very program perhaps.
func (k *Keeper) Used(cwd, command string) ([]Secret, error) {
	found := variables.FindAllStringSubmatch(command, -1)
	if found == nil {
		return nil, nil
	}
	there, err := k.For(cwd)
	if err != nil {
		return nil, err
	}
	var out []Secret
	for _, m := range found {
		name := strings.ToLower(m[2])
		i := slices.IndexFunc(there, func(s Secret) bool { return s.Name == name })
		if i < 0 && m[1] == "" {
			continue
		}
		if i < 0 {
			return nil, ErrUnknown{Name: name, There: there}
		}
		if !slices.Contains(out, there[i]) {
			out = append(out, there[i])
		}
	}
	return out, nil
}

// Environment is what the process of a command gets: the values of the secrets it names and of no
// other, so that `env` and a program that reports its environment have nothing to tell.
func (k *Keeper) Environment(cwd, command string) (map[string]string, error) {
	used, err := k.Used(cwd, command)
	if err != nil || len(used) == 0 {
		return nil, err
	}
	env := map[string]string{}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, s := range used {
		value, ok := k.values[s.account()]
		if !ok {
			return nil, fmt.Errorf("the value of the secret %s cannot be read from the %s", s.Name, k.store.Backend())
		}
		env[s.Variable()] = value
	}
	return env, nil
}

// edit changes the list while no other program does.
func (k *Keeper) edit(change func([]Secret) ([]Secret, error)) error {
	if err := os.MkdirAll(filepath.Dir(k.path), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unlock, err := config.Lock(ctx, k.path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.look(true); err != nil {
		return err
	}
	list, err := change(slices.Clone(k.list))
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(map[string]any{"secrets": list}, "", "  ")
	if err != nil {
		return err
	}
	if err := config.WriteFile(k.path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	k.state = nil
	return k.look(true)
}

func same(a, b Secret) bool { return a.Name == b.Name && a.Folder == b.Folder }

// Set keeps a value, or puts it in the place of the one that has this name and folder. With an empty
// value the description alone changes.
func (k *Keeper) Set(s Secret, value string) (Secret, error) {
	var err error
	if s.Name, err = CleanName(s.Name); err != nil {
		return s, err
	}
	// Copied out of a terminal or a file, a value brings the end of its line along.
	value = strings.TrimRight(value, "\r\n")
	s.Description = strings.Join(strings.Fields(s.Description), " ")
	if n := len([]rune(s.Description)); n > 200 {
		return s, errors.New("a description is one line of at most 200 characters")
	}
	switch {
	case value == "":
	case len(value) < minValue:
		return s, fmt.Errorf("a value has at least %d characters: a shorter one is a part of too many words to be kept out of what the agent reads", minValue)
	case len(value) > maxValue:
		return s, errors.New("a value is at most 16 KB; put what is larger into a file")
	case strings.ContainsRune(value, 0):
		return s, errors.New("a value with a zero byte fits into no variable")
	}
	err = k.edit(func(list []Secret) ([]Secret, error) {
		now := time.Now().UTC().Truncate(time.Millisecond)
		i := slices.IndexFunc(list, func(o Secret) bool { return same(o, s) })
		if i < 0 {
			if value == "" {
				return nil, errors.New("the value is empty")
			}
			s.Created, s.Updated = now, now
			list = append(list, s)
		} else {
			s.Created, s.Updated = list[i].Created, list[i].Updated
			if value != "" {
				s.Updated = now
			}
			list[i] = s
		}
		if value == "" {
			return list, nil
		}
		// In base64, because the keychain of macOS gives a value of several lines back in another form,
		// and the tools of both systems take a last newline away.
		return list, k.store.Set(s.account(), base64.StdEncoding.EncodeToString([]byte(value)))
	})
	return s, err
}

// Remove forgets one.
func (k *Keeper) Remove(s Secret) error {
	err := k.edit(func(list []Secret) ([]Secret, error) {
		n := len(list)
		if list = slices.DeleteFunc(list, func(o Secret) bool { return same(o, s) }); len(list) == n {
			return nil, fmt.Errorf("there is no secret %s", s.Name)
		}
		return list, nil
	})
	if err != nil {
		return err
	}
	if err := k.store.Delete(s.account()); err != nil && !errors.Is(err, auth.ErrNotFound) {
		return fmt.Errorf("%s is off the list, but its value is still in the %s: %w", s.Name, k.store.Backend(), err)
	}
	return nil
}
