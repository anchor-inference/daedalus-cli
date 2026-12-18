package chatgpt

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// openai is a stand-in for the sign-in service.
type openai struct {
	*httptest.Server
	t *testing.T
	// key signs; what is published is the first one for good.
	key *rsa.PrivateKey
	// claims and scope are what the next exchange gives.
	claims map[string]any
	scope  string
	forms  []url.Values
	fail   string
}

func serve(t *testing.T) *openai {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	o := &openai{t: t, key: key, scope: scopes}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		b64 := base64.RawURLEncoding.EncodeToString
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "k", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /api/accounts/oauth/{what}", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		o.forms = append(o.forms, r.PostForm)
		if r.PathValue("what") == "revoke" {
			return
		}
		if o.fail != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(o.fail))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access", "refresh_token": "refresh", "id_token": o.sign(o.key), "expires_in": 3600, "scope": o.scope})
	})
	o.Server = httptest.NewServer(mux)
	t.Cleanup(o.Close)
	return o
}

func (o *openai) sign(key *rsa.PrivateKey) string {
	enc := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	text := enc(map[string]any{"alg": "RS256", "kid": "k"}) + "." + enc(o.claims)
	digest := sha256.Sum256([]byte(text))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		o.t.Fatal(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (o *openai) client() *Client {
	return &Client{Name: "Daedalus CLI", Agent: "dae/test", Issuer: o.URL}
}

// begin starts a sign-in and gives the query of its address, with the claims a true answer has.
func (o *openai) begin(account Account, last, client string) (*SignIn, url.Values) {
	o.t.Helper()
	if account.Host == "" {
		account.Host = NewHost()
	}
	s, err := o.client().Begin(account, last)
	if err != nil {
		o.t.Fatal(err)
	}
	o.t.Cleanup(s.Close)
	u, err := url.Parse(s.URL)
	if err != nil {
		o.t.Fatal(err)
	}
	q := u.Query()
	o.claims = map[string]any{"iss": o.URL, "aud": client, "sub": "person", "nonce": q.Get("nonce"), "exp": time.Now().Add(time.Hour).Unix()}
	return s, q
}

func wait(s *SignIn) (Account, Tokens, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.Wait(ctx)
}

func TestTheFirstSignInRegistersAndTheNextDoesNot(t *testing.T) {
	o := serve(t)
	s, q := o.begin(Account{}, "", "oaiapp_1")
	if q.Get("client_id") != anyClient || q.Get("agent_name_hint") != "Daedalus CLI" || !strings.HasPrefix(q.Get("ext_agent_host_id"), "urn:uuid:") || !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Fatal(q)
	}
	// The browser comes back by itself.
	res, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{"code": {"c"}, "state": {q.Get("state")}, "client_id": {"oaiapp_1"}}.Encode())
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatal(res, err)
	}
	account, tokens, err := wait(s)
	if err != nil {
		t.Fatal(err)
	}
	if account.Client != "oaiapp_1" || account.Subject != "person" || account.Host != q.Get("ext_agent_host_id") || tokens.Access != "access" || time.Until(tokens.Expires) < 50*time.Minute {
		t.Fatalf("%+v %+v", account, tokens.Expires)
	}
	sent := o.forms[0]
	digest := sha256.Sum256([]byte(sent.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(digest[:]) != q.Get("code_challenge") || sent.Get("client_id") != "oaiapp_1" || sent.Get("redirect_uri") != q.Get("redirect_uri") || sent.Get("resource") != resource {
		t.Fatal(sent)
	}
	again, err := Decode(tokens.Encode())
	if err != nil || again != tokens {
		t.Fatal(again, err)
	}

	s, q = o.begin(account, tokens.ID, "oaiapp_1")
	if q.Get("client_id") != "oaiapp_1" || q.Has("agent_name_hint") || q.Get("id_token_hint") != tokens.ID || q.Get("ext_agent_host_id") != account.Host {
		t.Fatal(q)
	}
	// On another machine the browser shows an error, and its address is pasted.
	if err := s.Paste(q.Get("redirect_uri") + "?code=c&state=" + q.Get("state") + "\n"); err != nil {
		t.Fatal(err)
	}
	if kept, _, err := wait(s); err != nil || kept != account {
		t.Fatal(kept, err)
	}
}

func TestWhatIsNotAnAnswerToThisSignInIsRefused(t *testing.T) {
	o := serve(t)
	s, q := o.begin(Account{}, "", "oaiapp_1")
	for _, address := range []string{"", "hello", "http://127.0.0.1/other?state=" + q.Get("state"), q.Get("redirect_uri") + "?code=c&state=forged", q.Get("redirect_uri") + "?code=c"} {
		if s.Paste(address) == nil {
			t.Errorf("%q was taken", address)
		}
	}
	res, err := http.Get(q.Get("redirect_uri") + "?code=c&state=forged")
	if err != nil || res.StatusCode != http.StatusBadRequest {
		t.Fatal(res, err)
	}
	known := Account{Host: "urn:uuid:h", Client: "oaiapp_1", Subject: "person"}
	stranger, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, c := range map[string]struct {
		account Account
		answer  url.Values
		change  func()
		want    string
	}{
		"declined":             {answer: url.Values{"error": {"access_denied"}}, want: "declined"},
		"no registration":      {answer: url.Values{"code": {"c"}}, want: "registration"},
		"another registration": {account: known, answer: url.Values{"code": {"c"}, "client_id": {"oaiapp_2"}}, want: "another registration"},
		"another program":      {account: known, answer: url.Values{"code": {"c"}}, change: func() { o.claims["aud"] = []string{"x", "y"} }, want: "another program"},
		"another issuer":       {account: known, answer: url.Values{"code": {"c"}}, change: func() { o.claims["iss"] = "https://example.com" }, want: "somebody else"},
		"replayed":             {account: known, answer: url.Values{"code": {"c"}}, change: func() { o.claims["nonce"] = "old" }, want: "another sign-in"},
		"expired":              {account: known, answer: url.Values{"code": {"c"}}, change: func() { o.claims["exp"] = 1 }, want: "expired"},
		"another account":      {account: known, answer: url.Values{"code": {"c"}}, change: func() { o.claims["sub"] = "somebody" }, want: "another ChatGPT account"},
		"no plan":              {account: known, answer: url.Values{"code": {"c"}}, change: func() { o.scope = "openid" }, want: "did not allow"},
		"forged":               {account: known, answer: url.Values{"code": {"c"}}, change: func() { o.key = stranger }, want: "signature"},
	} {
		key := o.key
		s, q := o.begin(c.account, "", "oaiapp_1")
		if c.change != nil {
			c.change()
		}
		c.answer.Set("state", q.Get("state"))
		if err := s.Paste(q.Get("redirect_uri") + "?" + c.answer.Encode()); err != nil {
			t.Fatal(err)
		}
		if _, tokens, err := wait(s); err == nil || !strings.Contains(err.Error(), c.want) || tokens != (Tokens{}) {
			t.Errorf("%s: %v", name, err)
		}
		o.scope, o.key = scopes, key
	}
}

func TestRefreshAndRevoke(t *testing.T) {
	o := serve(t)
	account, old := Account{Client: "oaiapp_1"}, Tokens{Access: "a", Refresh: "r", ID: "i"}
	fresh, err := o.client().Refresh(context.Background(), account, old)
	if err != nil || fresh.Access != "access" || fresh.Refresh != "refresh" {
		t.Fatal(fresh, err)
	}
	if form := o.forms[0]; form.Get("refresh_token") != "r" || form.Get("client_id") != "oaiapp_1" || form.Has("scope") {
		t.Fatal(form)
	}
	for body, again := range map[string]bool{
		`{"error":"invalid_grant"}`:                       true,
		`{"error":{"code":"refresh_token_reused"}}`:       true,
		`{"error":"server_error"}`:                        false,
		`{"error":{"code":"x","message":"down for now"}}`: false,
		`<html>`: false,
	} {
		o.fail = body
		if _, err := o.client().Refresh(context.Background(), account, old); err == nil || errors.Is(err, ErrSignInAgain) != again {
			t.Errorf("%s: %v", body, err)
		}
	}
	if err := o.client().Revoke(context.Background(), account, old); err != nil || o.forms[len(o.forms)-1].Get("token") != "r" {
		t.Fatal(err)
	}
}
