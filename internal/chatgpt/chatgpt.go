// Package chatgpt signs a person in with their ChatGPT account, so that their own plan pays for the
// models: OpenAI's "Sign in with ChatGPT" for open-source programs. The program registers under its own
// name at the first sign-in and is given an id of its own; there is no secret to ship.
package chatgpt

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	issuer   = "https://auth.openai.com"
	resource = "https://api.openai.com/v1"
	// anyClient begins a registration. It is never the id to keep or to exchange a code with.
	anyClient = "dynamic_agent_client"
	// usesPlan is the permission to let the plan pay. A sign-in can succeed without it.
	usesPlan = "chatgpt.tokens.use.direct"
	scopes   = "openid profile email offline_access resource.invoke " + usesPlan
	callback = "/auth/callback"
)

// UsagePage is where a person sees what is left of the plan and how much of it this program may take.
const UsagePage = "https://chatgpt.com/settings/usage"

// ErrSignInAgain is a sign-in that has ended: taken back, or not used for a month.
var ErrSignInAgain = errors.New("the sign-in to ChatGPT has ended; sign in again with /login")

// ErrOtherAccount is a sign-in to another account than the one this program is registered with.
var ErrOtherAccount = errors.New("that is another ChatGPT account than before; sign in once more to add it")

// Account is what is known of the sign-in and is no secret. It outlives a sign-out: the next sign-in
// of the same person is the same program to OpenAI, not one more in their list.
type Account struct {
	// Host names this machine to OpenAI, made up once.
	Host string `json:"host,omitempty"`
	// Client is the id this program was given at registration.
	Client string `json:"client,omitempty"`
	// Subject is the account, as an opaque id.
	Subject string `json:"subject,omitempty"`
}

// Tokens is the secret part, kept as one record: a refresh replaces all of it.
type Tokens struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	ID      string    `json:"id"`
	Expires time.Time `json:"expires"`
}

// Encode is the record as the credential store takes it.
func (t Tokens) Encode() string {
	raw, _ := json.Marshal(t)
	return string(raw)
}

func Decode(record string) (Tokens, error) {
	var t Tokens
	if err := json.Unmarshal([]byte(record), &t); err != nil || t.Access == "" {
		// The text of the error could quote a token.
		return Tokens{}, errors.New("the stored sign-in to ChatGPT is unreadable")
	}
	return t, nil
}

// Client talks to OpenAI's sign-in service.
type Client struct {
	// Name is the program as the person sees it when they allow it.
	Name string
	// Agent is the User-Agent.
	Agent string
	// HTTP and Issuer are set by tests.
	HTTP   *http.Client
	Issuer string
	Now    func() time.Time
}

func (c *Client) issuer() string {
	if c.Issuer != "" {
		return c.Issuer
	}
	return issuer
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func random(n int) string {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// NewHost makes a name for this machine. It is kept before the first sign-in and never changed.
func NewHost() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	raw[6], raw[8] = raw[6]&0x0f|0x40, raw[8]&0x3f|0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", raw[:4], raw[4:6], raw[6:8], raw[8:10], raw[10:])
}

// SignIn is one attempt: an address to open, and the answer the browser brings back.
type SignIn struct {
	// URL is the page to open. It can hold the last id token as a hint: not for a log.
	URL string

	client   *Client
	account  Account
	verifier string
	state    string
	nonce    string
	redirect string
	server   *http.Server
	answers  chan url.Values
}

// Begin listens for the answer and makes the address. last is the stored id token of the same
// account, or "".
func (c *Client) Begin(account Account, last string) (*SignIn, error) {
	// The exact host matters: "localhost" is refused.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the answer of the browser: %w", err)
	}
	s := &SignIn{client: c, account: account, verifier: random(48), state: random(24), nonce: random(24), answers: make(chan url.Values, 1),
		redirect: "http://" + listener.Addr().String() + callback}
	digest := sha256.Sum256([]byte(s.verifier))
	q := url.Values{
		"client_id": {account.Client}, "ext_agent_host_id": {account.Host}, "response_type": {"code"}, "redirect_uri": {s.redirect},
		"scope": {scopes}, "resource": {resource}, "state": {s.state}, "nonce": {s.nonce},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"},
	}
	if account.Client == "" {
		q.Set("client_id", anyClient)
		q.Set("agent_name_hint", c.Name)
	} else if last != "" {
		q.Set("id_token_hint", last)
	}
	s.URL = c.issuer() + "/api/accounts/authorize?" + q.Encode()
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+callback, s.receive)
	s.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.server.Serve(listener) }()
	return s, nil
}

const page = `<!doctype html><meta charset="utf-8"><title>Daedalus</title><style>body{font:16px system-ui;margin:20vh auto;max-width:28em;padding:0 1em;text-align:center}</style><p>%s`

func (s *SignIn) receive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The address of this page holds the code.
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.take(r.URL.Query()); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, page, "This is not the answer the terminal waits for. Begin again there.")
		return
	}
	fmt.Fprintf(w, page, "Done. You can close this page and go back to the terminal.")
}

// take accepts an answer that belongs to this attempt.
func (s *SignIn) take(answer url.Values) error {
	if subtle.ConstantTimeCompare([]byte(answer.Get("state")), []byte(s.state)) != 1 {
		return errors.New("this address is not the answer to this sign-in")
	}
	select {
	case s.answers <- answer:
	default: // an answer is there already: the page was loaded twice
	}
	return nil
}

// Paste takes the address the browser ended at: on another machine it cannot reach this one, and shows
// an error, but the address is the answer all the same.
func (s *SignIn) Paste(address string) error {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Path != callback {
		return errors.New("paste the whole address the browser ended at; it begins with http://127.0.0.1")
	}
	return s.take(u.Query())
}

// Close stops listening.
func (s *SignIn) Close() { _ = s.server.Close() }

// Wait takes the answer and exchanges it for tokens. The Account is to be kept whatever the error: a
// registration that was made is made.
func (s *SignIn) Wait(ctx context.Context) (Account, Tokens, error) {
	// The page that says "Done" is still on its way to the browser.
	defer func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.server.Shutdown(ctx)
		}()
	}()
	var answer url.Values
	select {
	case answer = <-s.answers:
	case <-ctx.Done():
		return s.account, Tokens{}, ctx.Err()
	}
	if code := answer.Get("error"); code != "" {
		if code == "access_denied" {
			return s.account, Tokens{}, errors.New("the sign-in was declined in the browser")
		}
		return s.account, Tokens{}, fmt.Errorf("ChatGPT did not sign you in: %s", said(code, answer.Get("error_description")))
	}
	given := answer.Get("client_id")
	switch {
	case s.account.Client == "" && (given == "" || given == anyClient):
		return s.account, Tokens{}, errors.New("ChatGPT did not finish the registration; try again")
	case s.account.Client == "":
		s.account.Client = given
	case given != "" && given != s.account.Client:
		return s.account, Tokens{}, errors.New("the answer is for another registration; try again")
	}
	reply, err := s.client.token(ctx, url.Values{"grant_type": {"authorization_code"}, "client_id": {s.account.Client}, "code": {answer.Get("code")},
		"code_verifier": {s.verifier}, "redirect_uri": {s.redirect}, "resource": {resource}})
	if err != nil {
		return s.account, Tokens{}, err
	}
	subject, err := s.client.verify(ctx, reply.ID, s.account.Client, s.nonce)
	if err != nil {
		return s.account, Tokens{}, err
	}
	if s.account.Subject != "" && subject != s.account.Subject {
		return Account{Host: s.account.Host}, Tokens{}, ErrOtherAccount
	}
	s.account.Subject = subject
	if !slices.Contains(strings.Fields(reply.Scope), usesPlan) {
		return s.account, Tokens{}, errors.New("you are signed in, but did not allow the use of your plan; sign in again and allow it, or use a key of the OpenAI API")
	}
	if reply.Refresh == "" {
		return s.account, Tokens{}, errors.New("ChatGPT gave no lasting sign-in; try again")
	}
	return s.account, s.client.tokens(reply, Tokens{}), nil
}

// Refresh exchanges the tokens for new ones. The old refresh token is worth nothing afterwards, so two
// processes must not do it at once.
func (c *Client) Refresh(ctx context.Context, account Account, old Tokens) (Tokens, error) {
	reply, err := c.token(ctx, url.Values{"grant_type": {"refresh_token"}, "client_id": {account.Client}, "refresh_token": {old.Refresh}, "resource": {resource}})
	if err != nil {
		return Tokens{}, err
	}
	return c.tokens(reply, old), nil
}

// Revoke ends the sign-in at OpenAI. The registration stays in the person's settings.
func (c *Client) Revoke(ctx context.Context, account Account, t Tokens) error {
	res, err := c.post(ctx, "/api/accounts/oauth/revoke", url.Values{"token": {t.Refresh}, "token_type_hint": {"refresh_token"}, "client_id": {account.Client}})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("ChatGPT answered %d", res.StatusCode)
	}
	return nil
}

type reply struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	ID      string `json:"id_token"`
	Expires int64  `json:"expires_in"`
	Scope   string `json:"scope"`
}

func (c *Client) tokens(r reply, old Tokens) Tokens {
	t := Tokens{Access: r.Access, Refresh: r.Refresh, ID: r.ID, Expires: c.now().Add(time.Duration(r.Expires) * time.Second).UTC()}
	if t.Refresh == "" {
		t.Refresh = old.Refresh
	}
	if t.ID == "" {
		t.ID = old.ID
	}
	return t
}

func (c *Client) post(ctx context.Context, path string, form url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.issuer()+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.do(req)
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", c.Agent)
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ChatGPT's sign-in cannot be reached: %w", err)
	}
	return res, nil
}

// ended are the codes of a refresh token that will not work again.
var ended = []string{"invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused"}

func (c *Client) token(ctx context.Context, form url.Values) (reply, error) {
	res, err := c.post(ctx, "/api/accounts/oauth/token", form)
	if err != nil {
		return reply{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return reply{}, fmt.Errorf("ChatGPT's sign-in broke off: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		code, words := problem(raw)
		if form.Get("grant_type") == "refresh_token" && slices.Contains(ended, code) {
			return reply{}, ErrSignInAgain
		}
		return reply{}, fmt.Errorf("ChatGPT's sign-in answered %d: %s", res.StatusCode, said(code, words))
	}
	var r reply
	if err := json.Unmarshal(raw, &r); err != nil || r.Access == "" {
		return reply{}, errors.New("ChatGPT's sign-in gave an answer without a token")
	}
	return r, nil
}

// problem reads an error: OAuth's {"error": "code"} or the API's {"error": {"code": …}}.
func problem(raw []byte) (code, words string) {
	var flat struct {
		Error       json.RawMessage `json:"error"`
		Description string          `json:"error_description"`
		Detail      string          `json:"detail"`
	}
	if json.Unmarshal(raw, &flat) != nil {
		return "", ""
	}
	words = flat.Description
	if words == "" {
		words = flat.Detail
	}
	if json.Unmarshal(flat.Error, &code) == nil {
		return code, words
	}
	var nested struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(flat.Error, &nested)
	if words == "" {
		words = nested.Message
	}
	return nested.Code, words
}

func said(code, words string) string {
	switch {
	case words == "" && code == "":
		return "no reason was given"
	case words == "":
		return code
	case code == "":
		return words
	}
	return words + " (" + code + ")"
}

// verify checks an id token and gives the account it names.
func (c *Client) verify(ctx context.Context, token, client, nonce string) (string, error) {
	bad := func(why string) (string, error) {
		return "", fmt.Errorf("the identity ChatGPT sent is not to be trusted: %s", why)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return bad("it is no signed token")
	}
	var head struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	var claims struct {
		Iss   string   `json:"iss"`
		Aud   audience `json:"aud"`
		Sub   string   `json:"sub"`
		Nonce string   `json:"nonce"`
		Exp   float64  `json:"exp"`
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || part(parts[0], &head) != nil || part(parts[1], &claims) != nil {
		return bad("it cannot be read")
	}
	if head.Alg != "RS256" {
		return bad("it is signed in an unexpected way")
	}
	key, err := c.signer(ctx, head.Kid)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	// A clock that is a little off is no forgery.
	const slack = 5 * time.Minute
	switch {
	case rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil:
		return bad("the signature is wrong")
	case claims.Iss != c.issuer():
		return bad("somebody else issued it")
	case !slices.Contains(claims.Aud, client):
		return bad("it is for another program")
	case claims.Nonce != nonce:
		return bad("it belongs to another sign-in")
	case c.now().Add(-slack).After(time.Unix(int64(claims.Exp), 0)):
		return bad("it has expired; is this machine's clock right?")
	case claims.Sub == "":
		return bad("it names no account")
	}
	return claims.Sub, nil
}

// audience is one name or a list of them.
type audience []string

func (a *audience) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(a))
}

func part(text string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func (c *Client) signer(ctx context.Context, id string) (*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.issuer()+"/.well-known/jwks.json", nil)
	if err != nil {
		return nil, err
	}
	res, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&set); err != nil {
		return nil, fmt.Errorf("the keys ChatGPT signs with cannot be read (%d)", res.StatusCode)
	}
	for _, key := range set.Keys {
		if key.Kty != "RSA" || key.Kid != id {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(key.N)
		e, errE := base64.RawURLEncoding.DecodeString(key.E)
		if errN != nil || errE != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			break
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	}
	return nil, errors.New("ChatGPT signed with a key it does not publish")
}
