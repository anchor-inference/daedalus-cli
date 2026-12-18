package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/feature"
)

// theEngine answers as the engine does for these services, and takes one key.
type theEngine struct {
	services Services
	good     string
	searched []map[string]any
	given    map[string]any
}

func (e *theEngine) call(_ context.Context, method string, params map[string]any, result any) error {
	var answer any
	switch method {
	case "web.services":
		answer = e.services
	case "web.search":
		e.searched = append(e.searched, params)
		if params["service"] == "searxng" || params["key"] != nil && params["key"] != e.good {
			return errors.New("it refused the key (401)")
		}
		answer = Answer{Label: "Exa", Text: "red\x1b[31m\nnext"}
	case "credentials.set":
		e.given[params["provider"].(string)] = params["key"]
		return nil
	}
	text, _ := json.Marshal(answer)
	return json.Unmarshal(text, result)
}

func newFeature(t *testing.T) (*Feature, *theEngine) {
	t.Helper()
	t.Setenv(auth.EnvStore, "file")
	dir := t.TempDir()
	store, err := auth.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &theEngine{good: "good", given: map[string]any{}, services: Services{Services: []Service{
		{ID: "exa", Label: "Exa", Needs: NeedsKey, Reads: true, Ready: true, On: true, From: "EXA_API_KEY"},
		{ID: "model", Label: "The model's own search", Needs: NeedsModel, Ready: true, On: true},
		{ID: "keenable", Label: "Keenable", Needs: NeedsNothing, Reads: true, Ready: true, On: true},
		{ID: "brave", Label: "Brave Search", Needs: NeedsKey, On: true},
		{ID: "firecrawl", Label: "Firecrawl", Needs: NeedsKey, Reads: true, On: true},
		{ID: "searxng", Label: "SearXNG", Needs: NeedsAddress, On: true},
	}}}
	f := New(dir, t.TempDir(), "dev", store)
	f.Attach(e.call)
	return f, e
}

func (f *Feature) kept(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(f.config.Dir, "config.json"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(text)
}

func TestAKeyIsTriedBeforeItIsKeptAndNeverGoesIntoTheSettings(t *testing.T) {
	f, e := newFeature(t)
	ctx := context.Background()
	if err := f.Set(ctx, "key-brave", "bad"); err == nil {
		t.Fatal("a key that does not work was taken")
	}
	if len(f.Keys()) != 0 || f.kept(t) != "" {
		t.Fatalf("something was kept of it: %s", f.kept(t))
	}
	if err := f.Set(ctx, "key-brave", " good\n"); err != nil {
		t.Fatal(err)
	}
	if got := f.Keys(); len(got) != 1 || got["search:brave"] != "good" || e.given["search:brave"] != "good" {
		t.Fatalf("the key is not where it belongs: %v %v", got, e.given)
	}
	if kept := f.kept(t); strings.Contains(kept, "good") || !strings.Contains(kept, "brave") {
		t.Fatalf("the settings: %s", kept)
	}
	if err := f.Set(ctx, "key-brave", ""); err != nil {
		t.Fatal(err)
	}
	if key, given := e.given["search:brave"]; len(f.Keys()) != 0 || !given || key != nil {
		t.Fatalf("it was not forgotten: %v %v", f.Keys(), e.given)
	}
}

func TestTheOrderIsWhatThePersonSawWithOneMoved(t *testing.T) {
	f, _ := newFeature(t)
	ctx := context.Background()
	if err := f.config.Set(ID, "order", []string{"exa", "serper"}); err != nil {
		t.Fatal(err)
	}
	if err := f.Move(ctx, "keenable", -1); err != nil {
		t.Fatal(err)
	}
	var order []string
	f.config.Get(ID, "order", &order)
	if want := []string{"exa", "keenable", "model", "serper"}; !slices.Equal(order, want) {
		t.Fatalf("%v, not %v", order, want)
	}
	if err := errors.Join(f.Move(ctx, "exa", -1), f.Move(ctx, "brave", 1), f.Switch(ctx, "exa", false)); err != nil {
		t.Fatal(err)
	}
	if err := f.Switch(ctx, "exa", true); err != nil || strings.Contains(f.kept(t), "off") {
		t.Fatalf("%v: %s", err, f.kept(t))
	}
}

func TestAReaderAndAnAddressHaveToWork(t *testing.T) {
	f, _ := newFeature(t)
	ctx := context.Background()
	for key, value := range map[string]string{"reader": "firecrawl", "searxng": "ftp://somewhere"} {
		if err := f.Set(ctx, key, value); err == nil {
			t.Errorf("%s was taken as the %s", value, key)
		}
	}
	// Nobody answers there: what was there before stays.
	if err := f.Set(ctx, "searxng", "127.0.0.1:1"); err == nil || strings.Contains(f.kept(t), "addresses") {
		t.Errorf("an address nobody answers at was kept: %s", f.kept(t))
	}
	if err := f.Set(ctx, "reader", "exa"); err != nil || !strings.Contains(f.kept(t), `"reader"`) {
		t.Errorf("%v: %s", err, f.kept(t))
	}
	if err := f.Set(ctx, "reader", "none"); err != nil || strings.Contains(f.kept(t), `"reader"`) {
		t.Errorf("%v: %s", err, f.kept(t))
	}
}

func TestItSaysWhoIsAskedAndShowsNoKey(t *testing.T) {
	f, e := newFeature(t)
	ctx := context.Background()
	if got, want := f.State(ctx), (feature.State{Condition: feature.Ready, Text: "Exa, then the model's own search, then Keenable"}); got != want {
		t.Errorf("%+v", got)
	}
	for _, s := range f.Settings(ctx) {
		if _, plain := s.Value.(bool); s.Kind == feature.Secret && !plain {
			t.Errorf("%s shows %v", s.Key, s.Value)
		}
	}
	for i := range e.services.Services {
		e.services.Services[i].On = false
	}
	if got := f.State(ctx); got.Condition != feature.Off {
		t.Errorf("%+v", got)
	}
	a, err := f.Search(ctx, Ask{Query: "x", TimeRange: "day"})
	if err != nil || a.Text != "red[31m\nnext" || e.searched[0]["time_range"] != "day" {
		t.Errorf("%v %q %v", err, a.Text, e.searched)
	}
}
