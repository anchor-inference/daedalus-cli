package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/client"
	"github.com/anchor-inference/daedalus-cli/internal/config"
	"github.com/anchor-inference/daedalus-cli/internal/device"
	"github.com/anchor-inference/daedalus-cli/internal/exec"
	"github.com/anchor-inference/daedalus-cli/internal/tui"
)

const (
	// maxUnread is how many batches may be under way before the server has said it took one.
	maxUnread = 8
	// batchSize is what a batch of records aims at, maxRecord what the largest message leaves for one.
	batchSize = 256 << 10
	maxRecord = 900 << 10
	// rhythm is the shortest time between two states, and between two pieces of a preview.
	rhythm = 100 * time.Millisecond
	// parting is how long leaving may take: what is not written down by then arrives with the next open.
	parting = 2 * time.Second
)

// Options say how to reach a server, and where this machine's credentials are.
type Options struct {
	Version string
	// Server is the address to offer before looking on this machine: the profile's.
	Server string
	// Token is the stored device token for an address, empty when this machine is not paired with it.
	Token func(server string) string
	// Paired is the address this machine is paired with, empty without a pairing. Forget ends that.
	Paired func() string
	Forget func() error
	// Save keeps the outcome of a pairing.
	Save func(server string, approved auth.Approved) error
	Log  *slog.Logger
	// MinBackoff and MaxBackoff are the link's; tests make them short.
	MinBackoff, MaxBackoff time.Duration
}

// connection is remote control being on: from /remote-control until Disconnect, through every drop of
// the link between.
type connection struct {
	b      *Bridge
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	client *client.Client
	// opens keeps one open under way at a time.
	opens sync.Mutex
	wake  chan struct{}

	// The rest is under the bridge's lock.

	status tui.RemoteStatus
	link   *device.Link
	// public is the address the app is reached at from elsewhere, when the server knows one.
	public string
	// ready is whether the server has answered the open, so that records may follow it.
	ready bool
	// stream names the sequence the records are numbered in, epoch how often it has begun anew.
	stream string
	epoch  int
	// session is the conversation in the app, local the session here it shows.
	session, local string
	// known are the conversations of this connection, by the session here. A reconnect names the one it
	// was in, so that one deleted in the app is not made again behind the person's back.
	known map[string]string
	// base is the record numbered one, next the first not sent, past the first that is not over.
	base, next, past int
	// unread are the numbers of the last records of the batches the server has not taken yet.
	unread []int
	// dirty is whether the state changed since it was sent; told is what was sent last.
	dirty     bool
	told      []byte
	stateAt   time.Time
	previewAt time.Time
	// seen are the app's messages that were handed on, so a repeat is not a second one.
	seen map[string]bool
}

func newID() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// wake lets the sender look again. The lock is held, here and in the two below.
func (b *Bridge) wake() {
	if b.link != nil {
		b.link.kick()
	}
}

// changed marks the state to be sent.
func (b *Bridge) changed() {
	if b.link != nil {
		b.link.dirty = true
		b.link.kick()
	}
}

// restream begins the records anew, after the conversation was replaced by another or cut.
func (b *Bridge) restream() {
	if c := b.link; c != nil {
		c.epoch++
		c.stream, c.ready = newID(), false
		if c.link != nil {
			go c.open()
		}
	}
}

func (c *connection) kick() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Remote is where remote control stands.
func (b *Bridge) Remote() tui.RemoteStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.link != nil {
		return b.link.status
	}
	return b.last
}

// RemoteServers are the address used before, then whatever answers on this machine.
func (b *Bridge) RemoteServers(ctx context.Context) []tui.RemoteServer {
	var out []tui.RemoteServer
	if b.opt.Server != "" {
		out = append(out, tui.RemoteServer{Address: b.opt.Server, Paired: b.token(b.opt.Server) != ""})
	}
	for _, found := range Discover(ctx) {
		if found != b.opt.Server {
			out = append(out, tui.RemoteServer{Address: found, Local: true, Paired: b.token(found) != ""})
		}
	}
	return out
}

func (b *Bridge) token(server string) string {
	if b.opt.Token == nil {
		return ""
	}
	return b.opt.Token(server)
}

// PairedWith is the server /logout offers to forget.
func (b *Bridge) PairedWith() string {
	if b.opt.Paired == nil {
		return ""
	}
	return b.opt.Paired()
}

// Unpair ends remote control, which lives on the pairing, and forgets its token.
func (b *Bridge) Unpair(ctx context.Context) error {
	if b.opt.Forget == nil {
		return errors.New("this terminal keeps no pairing")
	}
	if err := b.DisconnectRemote(ctx); err != nil {
		return err
	}
	return b.opt.Forget()
}

// ConnectRemote turns remote control on. With it on already, it takes the name and leaves the rest.
func (b *Bridge) ConnectRemote(ctx context.Context, server, name string) error {
	if name != "" {
		if err := b.rename(ctx, name); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.link != nil {
		return nil
	}
	if server == "" {
		return errors.New("which Daedalus? give its address")
	}
	server, err := config.NormalizeServer(server)
	if err != nil {
		return err
	}
	run, cancel := context.WithCancel(context.Background())
	c := &connection{b: b, ctx: run, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), stream: newID(),
		known: map[string]string{}, seen: map[string]bool{}, status: tui.RemoteStatus{State: tui.RemoteConnecting, Server: server}}
	b.link = c
	b.emit(tui.RemoteChanged{Status: c.status})
	go c.run(server)
	return nil
}

// DisconnectRemote turns it off and tells the server, so the app knows that nobody is coming back.
func (b *Bridge) DisconnectRemote(ctx context.Context) error {
	b.mu.Lock()
	c := b.link
	b.mu.Unlock()
	if c != nil {
		c.leave(tui.RemoteStatus{State: tui.RemoteOff, Server: c.server()})
	}
	return nil
}

// Close is DisconnectRemote at the end of the program.
func (b *Bridge) Close() { _ = b.DisconnectRemote(context.Background()) }

// leave sends what is written down, says goodbye, and ends the connection.
func (c *connection) leave(status tui.RemoteStatus) {
	ctx, cancel := context.WithTimeout(c.ctx, parting)
	defer cancel()
	for ctx.Err() == nil && !c.settled() {
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Millisecond):
		}
	}
	c.b.mu.Lock()
	link, session := c.link, c.session
	c.b.mu.Unlock()
	if link != nil && session != "" {
		_ = link.Call(ctx, "mirror.close", map[string]any{"session_id": session}, nil)
	}
	c.end(status)
	<-c.done
}

// settled is whether nothing is under way, or nothing can be.
func (c *connection) settled() bool {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	return !c.ready || c.next >= len(c.b.log.records) && len(c.unread) == 0
}

// end takes the connection away. The first reason stands: what follows it is only its consequence.
func (c *connection) end(status tui.RemoteStatus) {
	c.b.mu.Lock()
	mine := c.b.link == c
	if mine {
		c.b.link, c.b.last = nil, status
		clear(c.b.pictures)
	}
	c.b.mu.Unlock()
	c.cancel()
	if mine {
		c.b.emit(tui.RemoteChanged{Status: status})
	}
}

func (c *connection) stop(why string) {
	c.end(tui.RemoteStatus{State: tui.RemoteStopped, Server: c.server(), Err: why})
}

func (c *connection) server() string {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	return c.status.Server
}

// show changes the status and tells the screen.
func (c *connection) show(change func(*tui.RemoteStatus)) {
	c.b.mu.Lock()
	before := c.status
	change(&c.status)
	status, mine := c.status, c.b.link == c
	c.b.mu.Unlock()
	if mine && status != before {
		c.b.emit(tui.RemoteChanged{Status: status})
	}
}

// run pairs if it has to and keeps the link up until remote control ends.
func (c *connection) run(server string) {
	defer close(c.done)
	token := c.b.token(server)
	paired := false
	for {
		if token == "" {
			approved, ok := c.pair(server)
			if !ok {
				return
			}
			token, paired = approved.Token, true
		}
		welcomed, err := c.carry(server, token)
		switch {
		case c.ctx.Err() != nil:
			return
		case errors.Is(err, device.ErrUnauthorized) && !welcomed && !paired:
			// The stored token is an old one: this device was taken off the list, or the server is another.
			token = ""
		case errors.Is(err, device.ErrUnauthorized), errors.Is(err, device.ErrForbidden):
			c.stop("this device was removed in the app's settings")
			return
		default:
			c.stop(orElse(text(err), "the connection ended"))
			return
		}
	}
}

func text(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (c *connection) pair(server string) (auth.Approved, bool) {
	api := client.New(server, "")
	api.UserAgent = "daedalus-cli/" + c.b.opt.Version
	for {
		challenge, err := auth.Start(c.ctx, api, auth.ThisDevice("", c.b.opt.Version))
		if err != nil {
			if c.ctx.Err() == nil {
				c.stop(fmt.Sprintf("could not ask %s for a pairing code: %v", server, err))
			}
			return auth.Approved{}, false
		}
		c.show(func(s *tui.RemoteStatus) {
			s.State, s.Err = tui.RemotePairing, ""
			s.Challenge = tui.LoginChallenge{Code: challenge.UserCode, URL: challenge.VerificationURIComplete, ExpiresAt: challenge.Expires(time.Now())}
		})
		approved, err := auth.Wait(c.ctx, api, challenge)
		switch {
		case err == nil:
			if c.b.opt.Save != nil {
				if err := c.b.opt.Save(server, approved); err != nil {
					c.b.emit(tui.Notice{Level: tui.NoticeWarning, Text: "This machine is paired for now only, its token could not be stored: " + err.Error()})
				}
			}
			c.show(func(s *tui.RemoteStatus) { s.State, s.Challenge = tui.RemoteConnecting, tui.LoginChallenge{} })
			return approved, true
		case c.ctx.Err() != nil:
			return auth.Approved{}, false
		}
		c.stop(err.Error())
		return auth.Approved{}, false
	}
}

// carry holds the link with one token until it is over, and says whether it was ever up.
func (c *connection) carry(server, token string) (welcomed bool, err error) {
	api := client.New(server, token)
	api.UserAgent = "daedalus-cli/" + c.b.opt.Version
	opt := device.Options{Server: server, Token: token, ClientVersion: c.b.opt.Version, Mirror: c, Log: c.b.opt.Log,
		MinBackoff: c.b.opt.MinBackoff, MaxBackoff: c.b.opt.MaxBackoff,
		OnStatus: func(s device.Status) {
			if s.State != device.Reconnecting {
				return
			}
			c.b.mu.Lock()
			c.ready = false
			c.b.mu.Unlock()
			c.show(func(status *tui.RemoteStatus) {
				if status.URL != "" {
					status.State = tui.RemoteReconnecting
				}
				status.Err = text(s.Err)
			})
		},
		OnWelcome: func(w device.Welcome) {
			welcomed = true
			if w.Contract < device.Contract {
				go c.stop("this Daedalus is too old for remote control; update it and connect again")
				return
			}
			go c.open()
		}}
	link := device.New(opt)
	c.b.mu.Lock()
	c.link, c.client = link, api
	c.b.mu.Unlock()
	sending := make(chan struct{})
	ctx, cancel := context.WithCancel(c.ctx)
	go func() {
		defer close(sending)
		c.send(ctx, link)
	}()
	err = link.Run(ctx)
	cancel()
	<-sending
	return welcomed, err
}

// open puts the session before the server and learns where to go on from. It runs after every welcome
// and whenever the conversation was replaced.
func (c *connection) open() {
	c.opens.Lock()
	defer c.opens.Unlock()
	b := c.b
	c.learn()
	for {
		b.mu.Lock()
		link, epoch, local := c.link, c.epoch, b.info.ID
		if b.link != c || local == "" || c.ready {
			b.mu.Unlock()
			return
		}
		leaving := ""
		if c.local != "" && c.local != local {
			leaving = c.session
		}
		params := map[string]any{"client_session": local, "stream": c.stream, "title": b.title(), "cwd": b.info.Cwd, "running": b.log.turn >= 0, "segments": b.log.keys()}
		if known := c.known[local]; known != "" {
			params["session_id"] = known
		}
		b.mu.Unlock()

		if leaving != "" {
			if link.Call(c.ctx, "mirror.close", map[string]any{"session_id": leaving}, nil) != nil {
				return // the link is down; the next welcome opens again
			}
			b.mu.Lock()
			c.session, c.local = "", ""
			b.mu.Unlock()
		}
		var answer struct {
			SessionID string `json:"session_id"`
			Path      string `json:"path"`
			Keep      int    `json:"keep"`
			After     *int   `json:"after"`
		}
		if err := link.Call(c.ctx, "mirror.open", params, &answer); err != nil {
			var refused *exec.Error
			if errors.As(err, &refused) {
				if refused.Code == exec.CodeNotFound {
					c.stop("this conversation was deleted in the app")
				} else {
					c.stop(refused.Message)
				}
			}
			return
		}

		b.mu.Lock()
		c.session, c.local, c.known[local] = answer.SessionID, local, answer.SessionID
		if c.epoch != epoch {
			b.mu.Unlock()
			continue // replaced again while the server was answering
		}
		if answer.After != nil {
			c.next = c.base + *answer.After
		} else {
			c.base = b.log.from(answer.Keep)
			c.next = c.base
			c.past = max(b.log.past(), c.base)
		}
		for _, block := range b.log.open {
			// What was on its way when the link dropped may not have arrived: the server takes from the
			// beginning only what it lacks.
			block.sentBytes, block.sentRunes = 0, 0
		}
		c.unread, c.told, c.dirty, c.ready = nil, nil, true, true
		base := c.public
		if base == "" {
			base = c.status.Server
		}
		url := strings.TrimRight(base, "/") + answer.Path
		b.mu.Unlock()
		c.show(func(s *tui.RemoteStatus) { s.State, s.URL, s.Err = tui.RemoteOnline, url, "" })
		c.kick()
		return
	}
}

// learn asks once for what the link needs besides the conversation: the address the app has from
// elsewhere, and the names of the models. Neither is worth stopping for.
func (c *connection) learn() {
	c.b.mu.Lock()
	api, known := c.client, c.public != ""
	c.b.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	if !known {
		if me, err := api.Me(ctx); err == nil {
			c.b.mu.Lock()
			c.public = me.Server.PublicURL
			c.b.mu.Unlock()
		}
	}
	c.b.mu.Lock()
	have := c.b.models != nil
	c.b.mu.Unlock()
	if !have {
		_, _ = c.b.listModels(ctx)
	}
}

func (b *Bridge) listModels(ctx context.Context) ([]tui.ModelOption, error) {
	models, err := b.Backend.Models(ctx)
	if err == nil {
		b.mu.Lock()
		b.models = models
		b.changed()
		b.mu.Unlock()
	}
	return models, err
}

// send is the one sender of a link: records first, then the state, then the preview.
func (c *connection) send(ctx context.Context, link *device.Link) {
	for {
		wait := c.step(ctx, link)
		var due <-chan time.Time
		if wait > 0 {
			due = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		case <-due:
		}
	}
}

// step sends everything that may go now, and returns when to look again; zero is when something happens.
func (c *connection) step(ctx context.Context, link *device.Link) time.Duration {
	b := c.b
	for ctx.Err() == nil {
		b.mu.Lock()
		if !c.ready {
			b.mu.Unlock()
			return 0
		}
		now := time.Now()
		var method string
		var params any
		var wait time.Duration
		switch {
		case c.next < len(b.log.records) && len(c.unread) < maxUnread:
			if at := c.unsent(); at >= 0 {
				r, epoch, session := b.log.records[at], c.epoch, c.session
				b.mu.Unlock()
				c.upload(ctx, session, epoch, at, r)
				continue
			}
			method, params = "mirror.records", c.batch()
		case c.dirty && now.Sub(c.stateAt) >= rhythm:
			c.dirty, c.stateAt = false, now
			s := b.state()
			s.SessionID = c.session
			raw, err := json.Marshal(s)
			if err != nil || bytes.Equal(raw, c.told) {
				b.mu.Unlock()
				continue
			}
			c.told = raw
			method, params = "mirror.state", json.RawMessage(raw)
		case c.next == len(b.log.records) && now.Sub(c.previewAt) >= rhythm && c.preview() != nil:
			block := c.preview()
			c.previewAt = now
			piece := block.text.String()[block.sentBytes:]
			piece = piece[:cutAt(piece, batchSize)]
			method, params = "mirror.live", map[string]any{"session_id": c.session, "id": block.id, "thinking": block.thinking, "offset": block.sentRunes, "text": piece}
			block.shown = true
			block.sentBytes += len(piece)
			block.sentRunes += len([]rune(piece))
		default:
			if c.dirty {
				wait = max(rhythm-now.Sub(c.stateAt), time.Millisecond)
			}
			if c.next == len(b.log.records) && c.preview() != nil {
				if left := max(rhythm-now.Sub(c.previewAt), time.Millisecond); wait == 0 || left < wait {
					wait = left
				}
			}
			b.mu.Unlock()
			return wait
		}
		b.mu.Unlock()
		if !link.Notify(ctx, method, params) {
			return 0 // the link is down; opening it again puts everything back in its place
		}
	}
	return 0
}

// preview is the block with words the app has not seen, if any. The lock is held, as in the next two.
func (c *connection) preview() *block {
	for _, b := range c.b.log.open {
		if b.text.Len() > b.sentBytes && b.text.Len() <= maxText {
			return b
		}
	}
	return nil
}

// unsent is the place of the next record whose images the server lacks, if it is the one to send now.
func (c *connection) unsent() int {
	if len(c.b.log.records[c.next].pictures) > 0 {
		return c.next
	}
	return -1
}

// upload stores a message's images, so that the record can name them. One that does not go is counted
// instead: the conversation matters more than the picture.
func (c *connection) upload(ctx context.Context, session string, epoch, at int, r record) {
	var files []string
	for i, picture := range r.pictures {
		id := fmt.Sprintf("%s-%d", fileID(r.ID), i)
		name := orElse(picture.Name, "image.png")
		if err := c.client.PutMirrorFile(ctx, session, id, name, picture.Data); err == nil {
			files = append(files, id)
		} else if ctx.Err() != nil {
			return
		}
	}
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	if c.epoch == epoch && at < len(c.b.log.records) {
		c.b.log.records[at].Files, c.b.log.records[at].pictures = files, nil
	}
}

// fileID makes a message's id one the server takes as a file's.
func fileID(id string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, id)
	if len(safe) > 48 {
		safe = safe[:48]
	}
	return "terminal-" + safe
}

// batch takes the next records, as many as fit, all of them over or none.
func (c *connection) batch() map[string]any {
	records := c.b.log.records
	first, size := c.next, 0
	var out []json.RawMessage
	for c.next < len(records) {
		if c.next > first && (c.next == c.past || size >= batchSize || len(records[c.next].pictures) > 0) {
			break
		}
		raw := encode(records[c.next])
		out = append(out, raw)
		size += len(raw)
		c.next++
	}
	c.unread = append(c.unread, c.next-c.base)
	return map[string]any{"session_id": c.session, "stream": c.stream, "first": first - c.base + 1, "past": first < c.past, "records": out}
}

// encode writes a record down for the wire. Text that grows past the largest message when written as
// JSON would close the connection, and again after every reconnect.
func encode(r record) json.RawMessage {
	for {
		raw, err := json.Marshal(r)
		if err == nil && len(raw) <= maxRecord {
			return raw
		}
		if err != nil || len(r.Text)+len(r.Summary) < 1000 {
			raw, _ = json.Marshal(record{Kind: "notice", Level: "warning", Text: "Something here could not be shown: it is too large."})
			return raw
		}
		r.Text, r.Summary = clip(r.Text, len(r.Text)/2), clip(r.Summary, len(r.Summary)/2)
	}
}

// Notification takes what the server says about the mirror.
func (c *connection) Notification(method string, params json.RawMessage) {
	var p struct {
		SessionID string `json:"session_id"`
		Stream    string `json:"stream"`
		Seq       int    `json:"seq"`
		Reason    string `json:"reason"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	c.b.mu.Lock()
	mine := p.SessionID == c.session
	if method == "mirror.ack" && mine && p.Stream == c.stream {
		for len(c.unread) > 0 && c.unread[0] <= p.Seq {
			c.unread = c.unread[1:]
		}
		c.kick()
	}
	c.b.mu.Unlock()
	if method == "mirror.closed" && mine {
		if p.Reason == "deleted" {
			go c.stop("this conversation was deleted in the app")
		} else {
			go c.stop("another terminal shows this session now")
		}
	}
}
