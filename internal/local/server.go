package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/permission"
)

// AddServer looks for an OpenAI-compatible server at an address and writes it into the person's
// config.json. People give the address with and without the /v1 it answers under, so both are tried.
func (b *Backend) AddServer(ctx context.Context, address, key string) (string, error) {
	if err := b.idle(); err != nil {
		return "", err
	}
	base, err := b.findServer(ctx, address, key)
	if err != nil {
		return "", err
	}
	id := serverID(base)
	entry := map[string]any{"label": base.Host, "wire": "chat", "base_url": base.String()}
	if nearby(base.Hostname()) {
		// Asked for its models every time: what it serves changes with what the person started.
		entry["local"] = "plain"
	} else {
		entry["list_models"] = true
		if key != "" {
			entry["api_key_env"] = strings.ToUpper(strings.ReplaceAll(id, "-", "_")) + "_API_KEY"
		}
	}
	if key != "" {
		if err := b.opt.Store.Set(account(id), key); err != nil {
			return "", fmt.Errorf("the key could not be stored: %w", err)
		}
		if err := b.rememberProvider(id); err != nil {
			return "", err
		}
	}
	return id, b.editServers(func(servers *config.Object) error { return servers.Set(id, entry) })
}

// editServers changes `providers` of the person's config.json. The engine reads it when it starts, so it
// is started anew; the conversation is taken up again with the next thing that is asked.
func (b *Backend) editServers(change func(*config.Object) error) error {
	if err := b.idle(); err != nil {
		return err
	}
	err := b.places.Edit(permission.ScopeUser, func(o *config.Object) error {
		servers, err := o.Object("providers")
		if err != nil {
			return err
		}
		if err := change(servers); err != nil {
			return err
		}
		return o.Set("providers", servers)
	})
	if err != nil {
		return err
	}
	b.mu.Lock()
	p := b.proc
	b.proc, b.live = nil, false
	// That was no crash, and does not count as one.
	b.starts = nil
	b.mu.Unlock()
	if p != nil {
		p.Close()
	}
	return nil
}

// idle is an error while a turn runs, which would end with the engine.
func (b *Backend) idle() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running != "" {
		return errors.New("a turn is running: stop it first")
	}
	return nil
}

// ownServers are the ids of the servers in the person's config.json.
func (b *Backend) ownServers() map[string]bool {
	own := map[string]bool{}
	path, err := b.places.File(permission.ScopeUser)
	if err != nil {
		return own
	}
	o, err := config.ReadObject(path)
	if err != nil {
		return own
	}
	servers := map[string]struct {
		BaseURL string `json:"base_url"`
		Label   string `json:"label"`
	}{}
	o.Get("providers", &servers)
	for id, s := range servers {
		// An entry without an address only changes a provider that is built in.
		if s.BaseURL != "" {
			own[id] = true
		}
	}
	return own
}

func (b *Backend) findServer(ctx context.Context, address, key string) (*url.URL, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		scheme := "https://"
		if host, _, _ := strings.Cut(address, "/"); nearby(hostOf(host)) {
			scheme = "http://"
		}
		address = scheme + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.RawQuery != "" {
		return nil, errors.New("that is no address of a server; one looks like http://127.0.0.1:8000/v1")
	}
	u.Fragment = ""
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/chat/completions")
	tries := []url.URL{*u}
	if !strings.HasSuffix(u.Path, "/v1") {
		longer := *u
		longer.Path += "/v1"
		// The longer one first: many answer at the shorter too, with a page for people.
		tries = []url.URL{longer, *u}
	}
	var first error
	for _, t := range tries {
		err := b.listsModels(ctx, t.String()+"/models", key)
		if err == nil {
			return &t, nil
		}
		if first == nil || errors.Is(err, errKey) {
			first = err
		}
	}
	return nil, first
}

var errKey = errors.New("the server wants a key, or another one")

func (b *Backend) listsModels(ctx context.Context, address, key string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "dae/"+b.opt.Version)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		// Without the address and the method, which the person just typed or never heard of.
		var inner *url.Error
		if errors.As(err, &inner) {
			err = inner.Err
		}
		return fmt.Errorf("the server does not answer: %w", err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return errKey
	default:
		return fmt.Errorf("%s answered %d", address, res.StatusCode)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&list); err != nil {
		return fmt.Errorf("%s gives no list of models", address)
	}
	if len(list.Data) == 0 {
		return errors.New("the server has no model loaded")
	}
	return nil
}

func hostOf(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

// nearby reports a host on this machine or in the person's own network.
func nearby(host string) bool {
	host = strings.ToLower(host)
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		_, shared, _ := net.ParseCIDR("100.64.0.0/10")
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || shared.Contains(ip)
	}
	return !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".lan") || strings.HasSuffix(host, ".internal")
}

// serverID is a name for config.json and for the models: "localhost-8000".
func serverID(u *url.URL) string {
	var id strings.Builder
	for _, r := range strings.ToLower(u.Host) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			id.WriteRune(r)
		} else if s := id.String(); s != "" && !strings.HasSuffix(s, "-") {
			id.WriteByte('-')
		}
	}
	return strings.Trim(id.String(), "-")
}
