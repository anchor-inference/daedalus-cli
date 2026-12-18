package tui

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/websearch"
)

// WebSearch is a person's services: two with keys, one of them at its limit.
func (f *FakeLocal) WebSearch() SearchKeeper {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.searches == nil {
		now := time.Now
		if f.Now != nil {
			now = f.Now
		}
		f.searches = &fakeSearches{f: f, services: []websearch.Service{
			{ID: "brave", Label: "Brave Search", Needs: websearch.NeedsKey, KeyURL: "https://api-dashboard.search.brave.com/app/keys", Ready: true, On: true, From: "stored", Worked: now().Add(-5 * time.Minute).Unix()},
			{ID: "exa", Label: "Exa", Needs: websearch.NeedsKey, KeyURL: "https://dashboard.exa.ai/api-keys", Reads: true, Ready: true, On: true, From: "EXA_API_KEY",
				Fault: &websearch.Fault{Why: "has reached its limit (429): Too many requests this minute", At: now().Unix(), Until: now().Add(50 * time.Second).Unix()}},
			{ID: "model", Label: "The model's own search", Needs: websearch.NeedsModel, Ready: true, On: true},
			{ID: "keenable", Label: "Keenable", Needs: websearch.NeedsNothing, KeyURL: "https://app.keenable.ai/console/api-keys", Reads: true, Ready: true, On: false},
			{ID: "serper", Label: "Serper", Needs: websearch.NeedsKey, KeyURL: "https://serper.dev/api-key", On: true},
			{ID: "jina", Label: "Jina", Needs: websearch.NeedsKey, KeyURL: "https://jina.ai/?sui=apikey", Reads: true, On: true},
			{ID: websearch.SearXNG, Label: "SearXNG", Needs: websearch.NeedsAddress, On: true},
		}}
	}
	return f.searches
}

type fakeSearches struct {
	f        *FakeLocal
	services []websearch.Service
	reader   string
}

func (s *fakeSearches) Services(context.Context) (websearch.Services, error) {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return websearch.Services{Services: slices.Clone(s.services), Reader: s.reader}, nil
}

func (s *fakeSearches) Search(ctx context.Context, ask websearch.Ask) (websearch.Answer, error) {
	if !s.f.sleep(ctx, 12) {
		return websearch.Answer{}, ctx.Err()
	}
	return websearch.Answer{ID: "brave", Label: "Brave Search", Ms: 640, Results: []websearch.Result{
		{Title: "Write-Ahead Logging", URL: "https://www.sqlite.org/wal.html", Snippet: "The default method by which SQLite implements atomic commit and rollback is a rollback journal.", Date: "2026-08-25"},
		{Title: "Checkpoint a database", URL: "https://www.sqlite.org/c3ref/wal_checkpoint_v2.html", Snippet: "Checkpoint as many frames as possible without waiting for any database readers."},
	}, Passed: []websearch.Passed{{Label: "Exa", Why: "has reached its limit (429): Too many requests this minute"}}}, nil
}

func (s *fakeSearches) Check(ctx context.Context, id, key string) (websearch.Answer, error) {
	if key == "wrong" {
		return websearch.Answer{}, errors.New("the key was refused (401)")
	}
	return s.Search(ctx, websearch.Ask{Service: id})
}

func (s *fakeSearches) change(id string, change func(one *websearch.Service)) error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	for i := range s.services {
		if s.services[i].ID == id {
			change(&s.services[i])
		}
	}
	// As the engine lists them: those that can be asked first.
	slices.SortStableFunc(s.services, func(a, b websearch.Service) int {
		switch {
		case a.Ready == b.Ready:
			return 0
		case a.Ready:
			return -1
		}
		return 1
	})
	return nil
}

func (s *fakeSearches) SetKey(ctx context.Context, id, key string) error {
	if _, err := s.Check(ctx, id, key); err != nil {
		return err
	}
	return s.change(id, func(one *websearch.Service) { one.Ready, one.From, one.Fault = true, "stored", nil })
}

func (s *fakeSearches) ForgetKey(_ context.Context, id string) error {
	return s.change(id, func(one *websearch.Service) { one.Ready, one.From = one.Needs == websearch.NeedsNothing, "" })
}

func (s *fakeSearches) Move(_ context.Context, id string, by int) error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	at := slices.IndexFunc(s.services, func(one websearch.Service) bool { return one.ID == id })
	if to := at + by; at >= 0 && to >= 0 && to < len(s.services) && s.services[to].Ready {
		s.services[at], s.services[to] = s.services[to], s.services[at]
	}
	return nil
}

func (s *fakeSearches) Switch(_ context.Context, id string, on bool) error {
	return s.change(id, func(one *websearch.Service) { one.On = on })
}

func (s *fakeSearches) SetAddress(_ context.Context, id, address string) error {
	return s.change(id, func(one *websearch.Service) {
		one.Ready, one.Address, one.From = address != "", address, map[bool]string{true: "settings"}[address != ""]
	})
}

func (s *fakeSearches) SetReader(_ context.Context, id string) error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.reader = id
	return nil
}
