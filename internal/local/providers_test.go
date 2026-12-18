package local

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/chatgpt"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// openAI signs people in, gives out a new pair of tokens each time, and answers with a model.
type openAI struct {
	*httptest.Server
	mu sync.Mutex
	// count numbers the pairs; used are the refresh tokens that were exchanged.
	count int
	nonce string
	used  []string
	fail  string
	asked []string
	gone  []string
}

func newOpenAI(t *testing.T) *openAI {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	o := &openAI{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(m{"keys": []m{{"kty": "RSA", "kid": "k", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /api/accounts/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		defer o.mu.Unlock()
		_ = r.ParseForm()
		if old := r.PostForm.Get("refresh_token"); old != "" {
			if o.fail != "" || slices.Contains(o.used, old) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, firstNonEmpty(o.fail, `{"error":"refresh_token_reused"}`))
				return
			}
			o.used = append(o.used, old)
		}
		o.count++
		part := func(v any) string { raw, _ := json.Marshal(v); return b64(raw) }
		text := part(m{"alg": "RS256", "kid": "k"}) + "." + part(m{"iss": o.URL, "aud": "oaiapp_1", "sub": "person", "nonce": o.nonce, "exp": time.Now().Add(time.Hour).Unix()})
		digest := sha256.Sum256([]byte(text))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		n := string(rune('0' + o.count))
		_ = json.NewEncoder(w).Encode(m{"access_token": "access-" + n, "refresh_token": "refresh-" + n, "id_token": text + "." + b64(sig), "expires_in": 3600, "scope": "openid chatgpt.tokens.use.direct"})
	})
	mux.HandleFunc("POST /api/accounts/oauth/revoke", func(_ http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		o.mu.Lock()
		o.gone = append(o.gone, r.PostForm.Get("token"))
		o.mu.Unlock()
	})
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.asked = append(o.asked, r.URL.Path+" "+r.Header.Get("Authorization"))
		o.mu.Unlock()
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"gpt-6-luna","object":"model"}]}`)
	})
	o.Server = httptest.NewServer(mux)
	t.Cleanup(o.Close)
	return o
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// atOpenAI is a Backend whose ChatGPT is the stand-in.
func atOpenAI(t *testing.T, o Options, srv *openAI) *Backend {
	t.Helper()
	raw, _ := json.Marshal(m{"providers": m{"chatgpt": m{"base_url": srv.URL + "/v1"}}})
	if err := os.WriteFile(filepath.Join(o.ConfigDir, "config.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	b.chatgpt.client.Issuer = srv.URL
	return b
}

func provider(t *testing.T, b *Backend, id string) tui.ProviderInfo {
	t.Helper()
	all, err := b.Providers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(p tui.ProviderInfo) bool { return p.ID == id })
	if at < 0 {
		return tui.ProviderInfo{}
	}
	return all[at]
}

func TestSignInToChatGPTFromBeginningToEnd(t *testing.T) {
	ctx := context.Background()
	o, srv := home(t), newOpenAI(t)
	b := atOpenAI(t, o, srv)
	if p := provider(t, b, chatGPT); !p.SignsIn || p.NeedsKey || p.Ready || p.Group != tui.GroupPlan {
		t.Fatalf("%+v", p)
	}
	attempt, err := b.SignIn(ctx, chatGPT)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	u, _ := url.Parse(attempt.URL())
	q := u.Query()
	srv.nonce = q.Get("nonce")
	if err := attempt.Paste(q.Get("redirect_uri") + "?code=c&client_id=oaiapp_1&state=" + q.Get("state")); err != nil {
		t.Fatal(err)
	}
	if err := attempt.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if p := provider(t, b, chatGPT); !p.Ready || !p.Stored {
		t.Fatalf("%+v", p)
	}
	models, err := b.Models(ctx)
	if err != nil || !slices.ContainsFunc(models, func(o tui.ModelOption) bool { return o.ID == "chatgpt/gpt-6-luna" && o.Plan }) {
		t.Fatal(models, err)
	}
	if len(srv.asked) == 0 || !strings.HasSuffix(srv.asked[0], " Bearer access-1") {
		t.Fatal(srv.asked)
	}
	raw, _ := os.ReadFile(filepath.Join(o.ConfigDir, "state.json"))
	if text := string(raw); !strings.Contains(text, "oaiapp_1") || strings.Contains(text, "access-") || strings.Contains(text, "refresh-") {
		t.Fatal(text)
	}
	// The next sign-in is the same program to OpenAI.
	again, err := b.SignIn(ctx, chatGPT)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	u, _ = url.Parse(again.URL())
	if u.Query().Get("client_id") != "oaiapp_1" || u.Query().Get("ext_agent_host_id") != q.Get("ext_agent_host_id") {
		t.Fatal(again.URL())
	}
	if err := b.RemoveProvider(ctx, chatGPT); err != nil {
		t.Fatal(err)
	}
	if p := provider(t, b, chatGPT); p.Ready || p.Stored || !slices.Equal(srv.gone, []string{"refresh-1"}) {
		t.Fatalf("%+v %v", p, srv.gone)
	}
	if known := settings.LoadState(o.ConfigDir).ChatGPT; known.Client != "oaiapp_1" {
		t.Fatalf("the registration was forgotten: %+v", known)
	}
}

// signedIn puts tokens into the store that end at a time.
func signedIn(t *testing.T, o Options, left time.Duration) {
	t.Helper()
	tokens := chatgpt.Tokens{Access: "access-0", Refresh: "refresh-0", ID: "id", Expires: time.Now().Add(left)}
	if err := o.Store.Set(account(chatGPT), tokens.Encode()); err != nil {
		t.Fatal(err)
	}
	o.State.Providers = []string{chatGPT}
	if err := o.State.Save(); err != nil {
		t.Fatal(err)
	}
	if err := o.State.KeepChatGPT(chatgpt.Account{Host: "urn:uuid:h", Client: "oaiapp_1", Subject: "person"}); err != nil {
		t.Fatal(err)
	}
}

// Each refresh makes the token before it worthless, so two programs that refresh at once would sign the
// person out.
func TestProgramsThatShareTheSignInRefreshItOnce(t *testing.T) {
	o, srv := home(t), newOpenAI(t)
	signedIn(t, o, time.Minute)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			store, err := auth.OpenStore(o.ConfigDir)
			if err != nil {
				t.Error(err)
				return
			}
			s := newSignIn(store, settings.LoadState(o.ConfigDir), o.ConfigDir, "test")
			s.client.Issuer = srv.URL
			if token, err := s.token(context.Background()); err != nil || token != "access-1" {
				t.Error(token, err)
			}
		})
	}
	wg.Wait()
	if !slices.Equal(srv.used, []string{"refresh-0"}) {
		t.Fatal(srv.used)
	}
	// One that was killed in the middle leaves its lock behind.
	lock := filepath.Join(o.ConfigDir, "chatgpt.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	signedIn(t, o, time.Minute)
	srv.used = nil
	s := newSignIn(o.Store, o.State, o.ConfigDir, "test")
	s.client.Issuer = srv.URL
	if token, err := s.token(context.Background()); err != nil || token != "access-2" {
		t.Fatal(token, err)
	}
}

func TestTheEngineGetsTheNewTokenAndTheEndOfTheSignInIsSaid(t *testing.T) {
	o, srv := home(t), newOpenAI(t)
	signedIn(t, o, time.Hour)
	b := atOpenAI(t, o, srv)
	if p := provider(t, b, chatGPT); !p.Ready {
		t.Fatalf("%+v", p)
	}
	if b.renew(renewBefore); len(srv.used) != 0 {
		t.Fatal("a good token was replaced")
	}

	signedIn(t, o, time.Minute)
	b.chatgpt.expires = time.Now().Add(time.Minute)
	srv.fail = `{"error":"server_error"}`
	b.renew(renewBefore)
	if _, err := b.chatgpt.stored(); err != nil {
		t.Fatal("a failure of the server signed the person out")
	}
	srv.fail = ""
	b.renew(renewBefore)
	if t1, err := b.chatgpt.stored(); err != nil || t1.Access != "access-1" {
		t.Fatal(err)
	}
	if _, err := b.Models(context.Background()); err != nil {
		t.Fatal(err)
	}

	signedIn(t, o, time.Minute)
	b.chatgpt.expires = time.Now()
	srv.fail = `{"error":"invalid_grant"}`
	b.renew(renewBefore)
	if _, err := b.chatgpt.stored(); !errors.Is(err, auth.ErrNotFound) {
		t.Fatal("the ended sign-in was kept", err)
	}
	if p := provider(t, b, chatGPT); p.Ready {
		t.Fatalf("%+v", p)
	}
	select {
	case e := <-b.Events():
		if n, ok := e.(tui.Notice); !ok || !strings.Contains(n.Text, "/login") {
			t.Fatalf("%+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was said")
	}
}

func TestAServerOfOnesOwn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer right":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/v1/models":
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"small-one","object":"model"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	o := home(t)
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx := context.Background()
	address := strings.TrimPrefix(srv.URL, "http://")
	for given, want := range map[string]string{"": "no address", "ftp://x/y": "no address", "127.0.0.1:1": "does not answer", address: "wants a key"} {
		if _, err := p.AddServer(ctx, given, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", given, err)
		}
	}
	id, err := p.AddServer(ctx, address, "right")
	if err != nil {
		t.Fatal(err)
	}
	if info := provider(t, p, id); !info.Own || !info.Ready || !info.Stored || info.Group != tui.GroupLocal {
		t.Fatalf("%s %+v", id, info)
	}
	models, err := p.Models(ctx)
	if err != nil || !slices.ContainsFunc(models, func(m tui.ModelOption) bool { return m.ID == id+"/small-one" }) {
		t.Fatal(models, err)
	}
	if err := p.RemoveProvider(ctx, id); err != nil {
		t.Fatal(err)
	}
	if info := provider(t, p, id); info.ID != "" {
		t.Fatalf("%+v", info)
	}
}

// The engine is started anew for another server, which nobody should notice.
func TestTheConversationGoesOnAfterAServerWasAdded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"small-one","object":"model"}]}`)
	}))
	defer srv.Close()
	p, _ := start(t, home(t), m{"replies": m{"main": []m{says("One."), says("Two.")}}}, tui.StartRequest{})
	// Before anything was said there is no conversation to take up.
	id, err := p.AddServer(p.ctx(), srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	p.send("hello")
	p.ended()
	if err := p.RemoveProvider(p.ctx(), id); err != nil {
		t.Fatal(err)
	}
	before := p.SessionID()
	p.send("and now")
	p.ended()
	if p.SessionID() != before {
		t.Fatal("the conversation was not taken up again")
	}
	if n := len(p.requests()); n < 2 || !strings.Contains(p.requests()[n-1], "hello") {
		t.Fatal(p.requests())
	}
}

func TestWhereAServerIs(t *testing.T) {
	for host, want := range map[string]bool{"localhost": true, "127.0.0.1": true, "[::1]": true, "10.1.2.3": true, "100.100.1.1": true, "box": true, "box.local": true, "api.example.com": false, "8.8.8.8": false} {
		if nearby(host) != want {
			t.Error(host)
		}
	}
	u, _ := url.Parse("http://Box.local:8000/v1")
	if got := serverID(u); got != "box-local-8000" {
		t.Error(got)
	}
}
