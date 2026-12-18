package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/chatgpt"
	"github.com/anchor-inference/daedalus-cli/internal/settings"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

// chatGPT is the provider one signs in to. The engine is only ever given the access token, which lasts
// an hour; what makes new ones stays on this side.
const chatGPT = "chatgpt"

// How long before its end a token is replaced: in time for the longest request that begins with it, and
// with a few tries left when the network is away.
const renewBefore = 10 * time.Minute

// signIn keeps the ChatGPT sign-in of this machine. Several programs share it, and a refresh makes the
// tokens before it worthless, so only one refreshes at a time and each looks at the store first.
type signIn struct {
	store  auth.Store
	state  *settings.State
	dir    string
	client *chatgpt.Client

	mu sync.Mutex
	// expires is when the token last seen ends; zero when none was.
	expires time.Time
}

func newSignIn(store auth.Store, state *settings.State, dir, version string) *signIn {
	return &signIn{store: store, state: state, dir: dir, client: &chatgpt.Client{Name: "Daedalus CLI", Agent: "dae/" + version}}
}

func (s *signIn) stored() (chatgpt.Tokens, error) {
	record, err := s.store.Get(account(chatGPT))
	if err != nil {
		return chatgpt.Tokens{}, err
	}
	return chatgpt.Decode(record)
}

func (s *signIn) keep(t chatgpt.Tokens) error {
	if err := s.store.Set(account(chatGPT), t.Encode()); err != nil {
		return err
	}
	s.mu.Lock()
	s.expires = t.Expires
	s.mu.Unlock()
	return nil
}

// due reports whether the token last seen ends within the time.
func (s *signIn) due(within time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Until(s.expires) < within
}

// token is an access token that is good for a while. With an error other than ErrSignInAgain it is the
// old one: the next try may go through.
func (s *signIn) token(ctx context.Context) (string, error) {
	t, err := s.stored()
	if err != nil {
		return "", err
	}
	fresh := func() bool { return time.Until(t.Expires) >= renewBefore }
	if !fresh() {
		unlock, err := s.lock(ctx)
		if err != nil {
			return t.Access, err
		}
		defer unlock()
		// Another program may have done it while this one waited.
		if t, err = s.stored(); err != nil {
			return "", err
		}
		if !fresh() {
			next, err := s.client.Refresh(ctx, settings.LoadState(s.dir).ChatGPT, t)
			if err != nil {
				return t.Access, err
			}
			if err := s.keep(next); err != nil {
				return next.Access, fmt.Errorf("the new sign-in to ChatGPT could not be stored: %w", err)
			}
			return next.Access, nil
		}
	}
	s.mu.Lock()
	s.expires = t.Expires
	s.mu.Unlock()
	return t.Access, nil
}

// stale is the age at which a lock is taken for one that a program left behind when it was killed: a
// refresh gives up long before.
const stale = time.Minute

func (s *signIn) lock(ctx context.Context) (func(), error) {
	path := filepath.Join(s.dir, "chatgpt.lock")
	for denied := 0; ; {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		st, statErr := os.Stat(path)
		switch {
		case statErr == nil && time.Since(st.ModTime()) > stale:
			_ = os.Remove(path)
		case errors.Is(err, os.ErrExist):
		case runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) && denied < 25:
			// Windows refuses a name whose file is just being removed, as it refuses a folder one may not
			// write to. The first is over in a moment, so five seconds tell them apart.
			denied++
		default:
			// Nothing can be made there, and waiting would not change it.
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// end signs out: at OpenAI too, as well as that goes, and then here.
func (s *signIn) end(ctx context.Context) error {
	told := false
	if t, err := s.stored(); err == nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		told = s.client.Revoke(ctx, settings.LoadState(s.dir).ChatGPT, t) == nil
	}
	if err := ForgetProvider(s.store, s.state, chatGPT); err != nil {
		return err
	}
	if !told {
		return ErrNotTold
	}
	return nil
}

// SignOut ends the sign-in of a provider one signs in to, and forgets the key of any other.
func SignOut(ctx context.Context, store auth.Store, state *settings.State, dir, version, id string) error {
	if id != chatGPT {
		return ForgetProvider(store, state, id)
	}
	return newSignIn(store, state, dir, version).end(ctx)
}

// ErrNotTold is a sign-out that is done on this machine only.
var ErrNotTold = errors.New("You are signed out on this machine only; to be sure, disconnect Daedalus CLI in ChatGPT's settings")

// keepSignedIn replaces the access token before it ends, for as long as the program runs.
func (b *Backend) keepSignedIn() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-tick.C:
		}
		// Only what is in use is kept fresh, and the store is not asked every minute: some ask the
		// person each time.
		b.mu.Lock()
		p := b.proc
		b.mu.Unlock()
		if p != nil {
			b.renew(renewBefore)
		}
	}
}

// renew gives the engine a new token when the one it has ends within the time.
func (b *Backend) renew(within time.Duration) {
	if !slices.Contains(b.opt.State.Providers, chatGPT) || !b.chatgpt.due(within) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	token, err := b.chatgpt.token(ctx)
	if errors.Is(err, chatgpt.ErrSignInAgain) {
		b.signedOut(err)
		_ = b.global(ctx, "credentials.set", map[string]any{"provider": chatGPT, "key": nil}, nil)
		return
	}
	if err != nil {
		b.opt.Log.Warn("the sign-in to ChatGPT was not renewed", "err", err)
	}
	if token != "" {
		_ = b.global(ctx, "credentials.set", map[string]any{"provider": chatGPT, "key": token}, nil)
	}
}

func (b *Backend) signedOut(why error) {
	if err := ForgetProvider(b.opt.Store, b.opt.State, chatGPT); err != nil {
		b.opt.Log.Warn("the ended sign-in to ChatGPT was not removed", "err", err)
	}
	b.emit(tui.Notice{Level: tui.NoticeWarning, Text: strings.ToUpper(why.Error()[:1]) + why.Error()[1:] + "."})
}

// attempt is a sign-in under way, as the screen sees it.
type attempt struct {
	*chatgpt.SignIn
	b *Backend
}

func (a attempt) URL() string { return a.SignIn.URL }

// SignIn begins a sign-in in the browser.
func (b *Backend) SignIn(_ context.Context, id string) (tui.SignInAttempt, error) {
	if id != chatGPT {
		return nil, fmt.Errorf("%s takes a key", id)
	}
	last := ""
	if t, err := b.chatgpt.stored(); err == nil {
		last = t.ID
	}
	known := settings.LoadState(b.opt.ConfigDir).ChatGPT
	if known.Host == "" {
		known.Host = chatgpt.NewHost()
		if err := b.opt.State.KeepChatGPT(known); err != nil {
			return nil, err
		}
	}
	begun, err := b.chatgpt.client.Begin(known, last)
	if err != nil {
		return nil, err
	}
	return attempt{begun, b}, nil
}

func (a attempt) Wait(ctx context.Context) error {
	b := a.b
	known, tokens, err := a.SignIn.Wait(ctx)
	if ctx.Err() == nil {
		if err := b.opt.State.KeepChatGPT(known); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	// Tried before it is kept, as a key is: an account may have no plan that can be used here.
	if err := b.check(ctx, map[string]any{"provider": chatGPT, "key": tokens.Access}); err != nil {
		return err
	}
	if err := b.chatgpt.keep(tokens); err != nil {
		return fmt.Errorf("you are signed in, but it could not be stored: %w", err)
	}
	if err := b.rememberProvider(chatGPT); err != nil {
		return err
	}
	return b.global(ctx, "credentials.set", map[string]any{"provider": chatGPT, "key": tokens.Access}, nil)
}
