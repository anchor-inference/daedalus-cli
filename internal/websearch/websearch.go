// Package websearch is the component of the web search: which services are asked, in which order, and
// with which keys. The engine asks them (engine/crates/extend/src/web); this package keeps what the
// person decides, where the engine reads it at every search, and asks the engine how it stands.
package websearch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/engine"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// ID is the component's name.
const ID = "websearch"

// SearXNG is the id of the one service that has an address in place of a key.
const SearXNG = "searxng"

// Service is one search service as it stands.
type Service struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Needs is what it wants: NeedsKey, NeedsNothing (a key raises its limit), NeedsAddress or NeedsModel.
	Needs  string `json:"needs"`
	KeyURL string `json:"key_url"`
	// Variable is the one its key or address may be in.
	Variable string `json:"variable"`
	// Reads is whether it can read a page for WebFetch as well.
	Reads bool `json:"reads"`
	// Ready is whether it can be asked, On whether the person left it on.
	Ready bool `json:"ready"`
	On    bool `json:"on"`
	// From is where its key or address is from: "stored", "settings", "installed" or a variable.
	From    string `json:"from"`
	Address string `json:"address"`
	// Worked is when it last answered, in seconds since 1970; 0 is never.
	Worked int64  `json:"worked"`
	Fault  *Fault `json:"fault"`
}

const (
	NeedsKey     = "key"
	NeedsNothing = "nothing"
	NeedsAddress = "address"
	NeedsModel   = "model"
)

// Fault is why a service did not answer. Until then the others are asked first.
type Fault struct {
	Why   string `json:"why"`
	At    int64  `json:"at"`
	Until int64  `json:"until"`
}

// TakesKey is whether a key can be stored for it.
func (s Service) TakesKey() bool { return s.Needs == NeedsKey || s.Needs == NeedsNothing }

// Stored is whether its key is in the credential store.
func (s Service) Stored() bool { return s.From == "stored" }

// Services are all of them: those that can be asked in their order, then the others.
type Services struct {
	Services []Service `json:"services"`
	// Reader is the one that reads what WebFetch cannot, empty without one.
	Reader string `json:"reader"`
}

func (s Services) find(id string) (Service, error) {
	if i := slices.IndexFunc(s.Services, func(one Service) bool { return one.ID == id }); i >= 0 {
		return s.Services[i], nil
	}
	return Service{}, fmt.Errorf("there is no search service %q", id)
}

// Ask is one search. With Service only that one is asked.
type Ask struct {
	Query     string `json:"query"`
	TimeRange string `json:"time_range,omitempty"`
	Service   string `json:"service,omitempty"`
	key       string
}

// Answer is what came of it.
type Answer struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Ms      int64    `json:"ms"`
	Results []Result `json:"results"`
	// Text is the report of the model's own search, in place of results.
	Text   string `json:"text,omitempty"`
	Remark string `json:"remark,omitempty"`
	// Passed are the services that were asked before it and did not answer.
	Passed []Passed `json:"passed"`
}

// Took is how long the service needed, for a person.
func (a Answer) Took() string {
	return fmt.Sprintf("%.1f s", (time.Duration(a.Ms) * time.Millisecond).Seconds())
}

type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
	Date    string `json:"date,omitempty"`
}

type Passed struct {
	Label string `json:"label"`
	Why   string `json:"why"`
}

// Feature is the component.
type Feature struct {
	config  feature.Config
	store   auth.Store
	dataDir string
	version string
	call    feature.Call
}

// New is the component. Until Attach it starts an engine for each question.
func New(configDir, dataDir, version string, store auth.Store) *Feature {
	f := &Feature{config: feature.Config{Dir: configDir}, store: store, dataDir: dataDir, version: version}
	f.call = f.alone
	return f
}

// Attach has the engine of the conversation answer from now on, with the model's own search among the
// services.
func (f *Feature) Attach(call feature.Call) { f.call = call }

// alone asks an engine that lives for one question: the components can be set up without a conversation.
func (f *Feature) alone(ctx context.Context, method string, params map[string]any, result any) error {
	p, err := engine.Start(ctx, engine.Options{Initialize: engine.Initialize{
		Client: engine.ClientInfo{Name: "dae", Version: f.version}, ConfigDir: f.config.Dir, DataDir: f.dataDir,
		LogFile: filepath.Join(f.dataDir, "engine.log"), Credentials: f.Keys(),
	}})
	if err != nil {
		return err
	}
	defer p.Close()
	return p.Call(ctx, method, params, result)
}

// account is the name a key has in the credential store, and for the engine.
func account(id string) string { return "search:" + id }

// Keys are the stored keys under the names the engine knows them by.
func (f *Feature) Keys() map[string]string {
	keys := map[string]string{}
	for _, id := range f.stored() {
		if key, err := f.store.Get(account(id)); err == nil {
			keys[account(id)] = key
		}
	}
	return keys
}

// stored are the services with a key in the store. The list is in the settings because asking a keychain
// for each service in turn is slow.
func (f *Feature) stored() []string {
	var ids []string
	f.config.Get(ID, "keys", &ids)
	return ids
}

// Services are the services as they stand.
func (f *Feature) Services(ctx context.Context) (Services, error) {
	var s Services
	err := f.call(ctx, "web.services", map[string]any{}, &s)
	return s, err
}

// Search asks as the agent would.
func (f *Feature) Search(ctx context.Context, ask Ask) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	params := map[string]any{"query": ask.Query}
	for name, value := range map[string]string{"time_range": ask.TimeRange, "service": ask.Service, "key": ask.key} {
		if value != "" {
			params[name] = value
		}
	}
	var a Answer
	err := f.call(ctx, "web.search", params, &a)
	// The engine has cleaned the results. This is a text of a model, about pages of anybody: nothing in it
	// may move the cursor of a terminal.
	a.Text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return -1
		}
		return r
	}, a.Text)
	return a, err
}

// trial is what a key is tried with: it says nothing about the person and every service finds it.
const trial = "wikipedia"

// Check makes one request to a service with the key it has, or the one given.
func (f *Feature) Check(ctx context.Context, id, key string) (Answer, error) {
	return f.Search(ctx, Ask{Query: trial, Service: id, key: key})
}

// SetKey tries a key and keeps it when the service takes it.
func (f *Feature) SetKey(ctx context.Context, id, key string) error {
	if f.store == nil {
		return errors.New("there is no credential store on this machine to keep it in")
	}
	if key = strings.TrimSpace(key); key == "" {
		return f.ForgetKey(ctx, id)
	}
	all, err := f.Services(ctx)
	if err != nil {
		return err
	}
	if s, err := all.find(id); err != nil {
		return err
	} else if !s.TakesKey() {
		return fmt.Errorf("%s has no key", s.Label)
	}
	if _, err := f.Check(ctx, id, key); err != nil {
		return err
	}
	if err := f.store.Set(account(id), key); err != nil {
		return fmt.Errorf("the key works, but it could not be stored: %w", err)
	}
	if ids := f.stored(); !slices.Contains(ids, id) {
		if err := f.config.Set(ID, "keys", append(ids, id)); err != nil {
			return err
		}
	}
	return f.tell(ctx, id, key)
}

// ForgetKey takes a key out of the store.
func (f *Feature) ForgetKey(ctx context.Context, id string) error {
	if f.store == nil {
		return nil
	}
	if err := f.store.Delete(account(id)); err != nil && !errors.Is(err, auth.ErrNotFound) {
		return err
	}
	if err := f.keep("keys", without(f.stored(), id)); err != nil {
		return err
	}
	return f.tell(ctx, id, nil)
}

// tell gives a running engine the new key, nil for none.
func (f *Feature) tell(ctx context.Context, id string, key any) error {
	return f.call(ctx, "credentials.set", map[string]any{"provider": account(id), "key": key}, nil)
}

// Move puts a service a place nearer to the beginning, or to the end. From then on the order is the
// person's.
func (f *Feature) Move(ctx context.Context, id string, by int) error {
	all, err := f.Services(ctx)
	if err != nil {
		return err
	}
	var order []string
	for _, s := range all.Services {
		if s.Ready {
			order = append(order, s.ID)
		}
	}
	at := slices.Index(order, id)
	to := at + by
	if at < 0 || to < 0 || to >= len(order) {
		return nil
	}
	order[at], order[to] = order[to], order[at]
	// One whose key is missing today keeps its place behind the others for when it is back.
	var before []string
	f.config.Get(ID, "order", &before)
	for _, id := range before {
		if !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	return f.keep("order", order)
}

// Switch leaves a service out of the search, or takes it in again. Its key stays.
func (f *Feature) Switch(_ context.Context, id string, on bool) error {
	var off []string
	f.config.Get(ID, "off", &off)
	off = without(off, id)
	if !on {
		off = append(off, id)
	}
	return f.keep("off", off)
}

// SetAddress says where a service answers, empty for its usual place. SearXNG is tried first.
func (f *Feature) SetAddress(ctx context.Context, id, address string) error {
	address = strings.TrimSpace(address)
	if address != "" {
		if !strings.Contains(address, "://") {
			address = "http://" + address
		}
		if u, err := url.Parse(address); err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
			return errors.New("that is no address; one looks like http://127.0.0.1:8888")
		}
	}
	addresses := map[string]string{}
	f.config.Get(ID, "addresses", &addresses)
	before, had := addresses[id]
	set := func(address string) error {
		delete(addresses, id)
		if address != "" {
			addresses[id] = address
		}
		if len(addresses) == 0 {
			return f.config.Set(ID, "addresses", nil)
		}
		return f.config.Set(ID, "addresses", addresses)
	}
	if err := set(address); err != nil || address == "" {
		return err
	}
	if _, err := f.Check(ctx, id, ""); err != nil {
		if !had {
			before = ""
		}
		return errors.Join(err, set(before))
	}
	return nil
}

// SetReader chooses who reads the pages that WebFetch cannot; empty is nobody.
func (f *Feature) SetReader(ctx context.Context, id string) error {
	if id == "" {
		return f.config.Set(ID, "reader", nil)
	}
	all, err := f.Services(ctx)
	if err != nil {
		return err
	}
	s, err := all.find(id)
	switch {
	case err != nil:
		return err
	case !s.Reads:
		return fmt.Errorf("%s does not read pages", s.Label)
	case !s.CanRead():
		return fmt.Errorf("%s needs its key first", s.Label)
	}
	return f.config.Set(ID, "reader", id)
}

// CanRead is whether it can read a page as things are. Jina searches only with a key and reads without.
func (s Service) CanRead() bool { return s.Reads && (s.Ready || s.ID == "jina") }

// keep writes a list, and takes an empty one out.
func (f *Feature) keep(key string, ids []string) error {
	if len(ids) == 0 {
		return f.config.Set(ID, key, nil)
	}
	return f.config.Set(ID, key, ids)
}

func without(ids []string, id string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(one string) bool { return one == id })
}
