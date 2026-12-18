package netwall

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A page is allowed a great many connections (a news site opens a hundred), but not an unbounded
// number of tunnels held open.
const (
	maxTunnels  = 512
	dialTimeout = 10 * time.Second
	lookupTime  = 5 * time.Second
	halfClose   = 30 * time.Second
)

// Resolver is the name lookup the wall trusts. *net.Resolver is one; tests give a fake, since the
// tests may not touch the network.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Wall is one browser's way out: an HTTP proxy on 127.0.0.1 that Chromium is started against. It
// speaks CONNECT (https, wss, and ws, which Chromium also tunnels) and absolute-form requests (plain
// http). Every connection it makes goes through dial, which judges the destination and opens the
// socket on the address it judged.
type Wall struct {
	// Resolver looks names up; nil is the system's.
	Resolver Resolver
	// Redirect is for tests only: the address actually dialled for a judged one, so a name a fake
	// resolver calls public can be served by a loopback fixture.
	Redirect func(netip.AddrPort) netip.AddrPort

	ln    net.Listener
	port  int
	srv   *http.Server
	tr    *http.Transport
	slots chan struct{}

	mu      sync.Mutex
	local   bool            // this machine was opened
	hosts   map[string]bool // hosts of the private network that were
	inside  map[string]bool // hosts that were reached and are on one of the two
	refused map[string]string
	tunnels map[net.Conn]bool
	closed  bool
}

// Listen starts the proxy. Start the browser with Args, and Close the wall when it has exited.
func (w *Wall) Listen() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	w.ln, w.port = ln, ln.Addr().(*net.TCPAddr).Port
	w.slots, w.hosts, w.inside, w.refused, w.tunnels = make(chan struct{}, maxTunnels), map[string]bool{}, map[string]bool{}, map[string]string{}, map[net.Conn]bool{}
	w.tr = &http.Transport{
		// Never the environment's proxy: the wall is the way out, not a hop before another one.
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, portText, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			port, _ := strconv.Atoi(portText)
			conn, v := w.dial(ctx, host, port)
			if foreign, _ := ctx.Value(foreignKey{}).(bool); foreign && conn != nil && v.Inside {
				conn.Close()
				v.Decision, v.Reason = Deny, ReasonForeign
				return nil, &blockedError{v}
			}
			if conn == nil {
				if v.Allowed() {
					return nil, fmt.Errorf("could not reach %s", addr)
				}
				return nil, &blockedError{v}
			}
			return conn, nil
		},
		DisableCompression:    true, // the page's bytes pass through as the server sent them
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   dialTimeout,
		ExpectContinueTimeout: time.Second,
	}
	// What a page's broken connections have to say is of no use, and the standard logger would write it
	// across the person's screen.
	quiet := log.New(io.Discard, "", 0)
	forward := &httputil.ReverseProxy{
		// Rewrite rather than Director: it adds no X-Forwarded-For, so a site never learns the
		// browser's addresses from the proxy.
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.Header.Del("Proxy-Connection")
			r.Out.Header.Del("Proxy-Authorization")
		},
		Transport:     w.tr,
		FlushInterval: -1, // server-sent events and long polls reach the page as they come
		ErrorLog:      quiet,
		ErrorHandler: func(rw http.ResponseWriter, r *http.Request, err error) {
			var blocked *blockedError
			if errors.As(err, &blocked) {
				refuse(rw, blocked.v)
				return
			}
			http.Error(rw, "the browser could not reach "+r.URL.Host, http.StatusBadGateway)
		},
	}
	w.srv = &http.Server{ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: quiet,
		Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodConnect {
				w.tunnel(rw, r)
				return
			}
			// A proxy request names its destination in full. One that does not is somebody using the
			// proxy's port as a web server, which it is not.
			if !r.URL.IsAbs() || r.URL.Scheme != "http" || r.URL.Host == "" {
				http.Error(rw, "this takes the requests of a browser only", http.StatusBadRequest)
				return
			}
			if w.foreign(r.Header) {
				// A new connection says itself where it leads, a kept one is known.
				if w.isInside(r.URL.Hostname()) {
					refuse(rw, Verdict{Decision: Deny, Reason: ReasonForeign, Host: normalHost(r.URL.Hostname())})
					return
				}
				r = r.WithContext(context.WithValue(r.Context(), foreignKey{}, true))
			}
			forward.ServeHTTP(rw, r)
		})}
	go w.srv.Serve(ln)
	return nil
}

// Close stops the proxy and ends every connection it holds.
func (w *Wall) Close() {
	w.mu.Lock()
	if w.closed || w.srv == nil {
		w.mu.Unlock()
		return
	}
	w.closed = true
	for c := range w.tunnels {
		c.Close()
	}
	w.mu.Unlock()
	w.tr.CloseIdleConnections()
	_ = w.srv.Close()
}

// Open lets the browser reach the place a verdict asked about, until it ends. For this machine that is
// every port of it, since the page on one port gets its data from another; on the private network it
// is the one host.
func (w *Wall) Open(v Verdict) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch v.Reason {
	case ReasonLocal:
		w.local = true
	case ReasonPrivate:
		w.hosts[v.Host] = true
	}
}

// Take opens what is open in another wall, when one browser takes the place of another.
func (w *Wall) Take(from *Wall) {
	from.mu.Lock()
	local, hosts, inside := from.local, maps.Clone(from.hosts), maps.Clone(from.inside)
	from.mu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.local, w.hosts, w.inside = local, hosts, inside
}

// foreign reports that a page of the internet makes the request: what was opened on this machine and the
// private network is for the agent and for the pages there, not for whatever other page is open beside
// them. A browser says who asks in Origin and Sec-Fetch-Site. Going to an address in the window is not
// meant: a sign-in on the internet returns to a developer's own server that way, and the page that sent
// it cannot read the answer.
func (w *Wall) foreign(h http.Header) bool {
	if h.Get("Sec-Fetch-Mode") == "navigate" && h.Get("Sec-Fetch-Dest") == "document" {
		return false
	}
	from := h.Get("Origin")
	if from == "" {
		if h.Get("Sec-Fetch-Site") != "cross-site" {
			return false
		}
		from = h.Get("Referer")
	}
	u, err := url.Parse(from)
	if err != nil {
		return true
	}
	host := normalHost(u.Hostname()) // empty for the origin "null"
	return !Local(host) && !w.isInside(host)
}

// isInside reports a host that connections were made to and that is not on the internet.
func (w *Wall) isInside(host string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inside[normalHost(host)]
}

type foreignKey struct{}

// Refused is why the last connection to host and port was not made, or nothing. Chromium reports a
// refused tunnel as ERR_TUNNEL_CONNECTION_FAILED, which says nothing to anybody.
func (w *Wall) Refused(host string, port int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.refused[net.JoinHostPort(normalHost(host), strconv.Itoa(port))]
}

// Args are the switches that put a browser behind its wall. Each closes a way around it:
//
//   - --proxy-server sends every http, https and WebSocket connection to the proxy, and with it the
//     name rather than an address: Chromium looks nothing up for a proxied request.
//   - --proxy-bypass-list=<-loopback> takes away Chromium's built-in exception for loopback, which
//     would otherwise let a page reach this machine's ports directly.
//   - --host-resolver-rules maps every name to "not found" for anything that would still resolve one
//     itself. The rule applies to address literals as well, the proxy's own included, so the proxy's
//     address is the one exception.
//   - --disable-quic, because QUIC is UDP and cannot go through an HTTP proxy.
//   - --webrtc-ip-handling-policy=disable_non_proxied_udp keeps WebRTC's UDP off the network. Only
//     this spelling is honoured, the one that begins with --force- is not.
func (w *Wall) Args() []string {
	return []string{
		"--proxy-server=http://" + w.ln.Addr().String(),
		"--proxy-bypass-list=<-loopback>",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--disable-quic",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
	}
}

// Judge answers a page the agent wants to open. "about:blank" is always allowed. Only http and https
// are: data: and blob: carry no host to judge, and file: reads the disk past every rule.
func (w *Wall) Judge(ctx context.Context, raw string) Verdict {
	raw = strings.TrimSpace(raw)
	if raw == "about:blank" {
		return Verdict{Decision: Allow, Host: raw}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return Verdict{Decision: Deny, Reason: ReasonScheme}
	}
	port, err := PortOf(u)
	if err != nil {
		return Verdict{Decision: Deny, Reason: ReasonBadTarget, Host: normalHost(u.Hostname())}
	}
	return w.judge(ctx, u.Hostname(), port)
}

// PortOf is the port an address goes to, whether it names one or not.
func PortOf(u *url.URL) (int, error) {
	switch {
	case u.Port() != "":
		return strconv.Atoi(u.Port())
	case strings.EqualFold(u.Scheme, "https"), strings.EqualFold(u.Scheme, "wss"):
		return 443, nil
	}
	return 80, nil
}

// judge resolves host and decides about a connection to it. The strictest answer over every address
// wins: a name that answers with a public address and a private one is refused, because that mixture
// is what a rebinding attack looks like.
func (w *Wall) judge(ctx context.Context, host string, port int) Verdict {
	host = normalHost(host)
	v := Verdict{Host: host, Port: port, Decision: Allow}
	if host == "" || port < 1 || port > 65535 {
		v.Decision, v.Reason = Deny, ReasonBadTarget
		return v
	}
	addrs, err := w.lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		v.Decision, v.Reason = Deny, ReasonUnresolvable
		return v
	}
	public, inside := false, false
	for _, a := range addrs {
		d, reason := w.judgeAddr(host, a, port)
		if severity(d) > severity(v.Decision) {
			v.Decision, v.Reason = d, reason
		}
		if classify(a) == classPublic {
			public = true
		} else {
			inside = true
		}
	}
	if public && inside && v.Decision != Deny {
		v.Decision, v.Reason = Deny, ReasonMixed
	}
	if v.Decision == Allow {
		v.Addrs, v.Inside = addrs, inside
	}
	return v
}

func (w *Wall) judgeAddr(host string, a netip.Addr, port int) (Decision, string) {
	w.mu.Lock()
	local, opened := w.local, w.hosts[host]
	w.mu.Unlock()
	c := classify(a)
	switch c {
	case classMetadata:
		return Deny, ReasonMetadata
	case classMulticast:
		return Deny, ReasonMulticast
	case classReserved:
		return Deny, ReasonReserved
	case classLinkLocal:
		// On a home network it is a device that failed to get an address, and it is the neighbourhood
		// the metadata services live in.
		return Deny, ReasonLinkLocal
	}
	if c == classLoopback || ownAddress(a) {
		switch {
		case port == w.port:
			return Deny, ReasonBadTarget // a page cannot use the proxy to reach the proxy
		case local:
			return Allow, ""
		}
		return Ask, ReasonLocal
	}
	if c == classPrivate && !opened {
		return Ask, ReasonPrivate
	}
	return Allow, ""
}

// ownAddress reports an address of one of this machine's interfaces: a service that listens on all of
// them is reached there just as well.
func ownAddress(a netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, own := range addrs {
		if n, ok := own.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap() == a {
				return true
			}
		}
	}
	return false
}

func (w *Wall) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	// "localhost" and everything under ".localhost" are this machine by definition (RFC 6761), as
	// Chromium itself treats them: they are never asked of a resolver that might say otherwise.
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTime)
	defer cancel()
	var resolver Resolver = net.DefaultResolver
	if w.Resolver != nil {
		resolver = w.Resolver
	}
	addrs, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
	}
	return addrs, nil
}

// normalHost is a host as the rules compare it: lower case, no brackets, no trailing dot.
func normalHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	// An IPv6 zone names an interface of this machine: it is only ever used for link-local addresses,
	// which are refused anyway, and it would otherwise let "fe80::1%eth0" dodge the parser.
	host, _, _ = strings.Cut(host, "%")
	return strings.TrimSuffix(host, ".")
}

type blockedError struct{ v Verdict }

func (e *blockedError) Error() string { return e.v.Message() }

// refuse answers a refused request. Chromium shows the body for a plain http page; for a CONNECT it
// shows its own tunnel error, and the reason is kept for Refused.
func refuse(rw http.ResponseWriter, v Verdict) {
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	rw.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(rw, "Not opened: "+v.Message()+".\n")
}

// dial is the one place the proxy opens a connection. It judges the destination, then dials only the
// addresses it judged, and the socket itself checks that the address it connects to is one of them:
// nothing between the judgement and the connect can change where the connection goes.
func (w *Wall) dial(ctx context.Context, host string, port int) (net.Conn, Verdict) {
	v := w.judge(ctx, host, port)
	key := net.JoinHostPort(v.Host, strconv.Itoa(port))
	w.mu.Lock()
	if v.Allowed() {
		delete(w.refused, key)
		if v.Inside {
			w.inside[v.Host] = true
		}
	} else if len(w.refused) < 1000 {
		w.refused[key] = v.Message()
	}
	w.mu.Unlock()
	if !v.Allowed() {
		return nil, v
	}
	for _, a := range v.Addrs {
		target := netip.AddrPortFrom(a, uint16(port))
		if w.Redirect != nil {
			target = w.Redirect(target)
		}
		d := net.Dialer{Timeout: dialTimeout, Control: func(network, address string, _ syscall.RawConn) error {
			got, err := netip.ParseAddrPort(address)
			if err != nil || got.Addr().Unmap() != target.Addr().Unmap() || got.Port() != target.Port() {
				return fmt.Errorf("refusing to connect to %s: judged %s", address, target)
			}
			return nil
		}}
		if conn, err := d.DialContext(ctx, "tcp", target.String()); err == nil {
			return conn, v
		}
	}
	// Open by the rules and out of reach by the network: the page gets a 502, not a refusal.
	if ctx.Err() == nil {
		w.mu.Lock()
		w.refused[key] = "nothing answers at " + key
		w.mu.Unlock()
	}
	return nil, Verdict{Decision: Allow, Host: v.Host, Port: port}
}

// tunnel serves a CONNECT: the destination is judged and dialled, then the two sockets are joined.
// The proxy never sees inside: TLS goes end to end between Chromium and the site.
func (w *Wall) tunnel(rw http.ResponseWriter, r *http.Request) {
	host, portText, err := net.SplitHostPort(r.Host)
	port, perr := strconv.Atoi(portText)
	if err != nil || perr != nil {
		refuse(rw, Verdict{Decision: Deny, Reason: ReasonBadTarget, Host: normalHost(r.Host)})
		return
	}
	select {
	case w.slots <- struct{}{}:
	default:
		http.Error(rw, "the browser has too many connections open", http.StatusServiceUnavailable)
		return
	}
	defer func() { <-w.slots }()
	upstream, v := w.dial(r.Context(), host, port)
	if upstream == nil {
		if v.Allowed() {
			http.Error(rw, "the browser could not reach "+r.Host, http.StatusBadGateway)
			return
		}
		refuse(rw, v)
		return
	}
	client, buf, err := rw.(http.Hijacker).Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if !w.hold(client, upstream) {
		client.Close()
		upstream.Close()
		return
	}
	defer w.release(client, upstream)
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	if v.Inside {
		// Any page may open a WebSocket to any server, which is why its handshake says who asks. It is
		// read here, and sent on as it came. Inside TLS it cannot be.
		first, err := buf.Reader.Peek(1)
		if err != nil {
			return
		}
		if first[0] == 'G' {
			var raw bytes.Buffer
			r, err := http.ReadRequest(bufio.NewReader(io.TeeReader(buf.Reader, &raw)))
			if err != nil || w.foreign(r.Header) {
				return
			}
			if _, err := upstream.Write(raw.Bytes()); err != nil {
				return
			}
		}
	}
	splice(client, buf.Reader, upstream)
}

func (w *Wall) hold(conns ...net.Conn) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	for _, c := range conns {
		w.tunnels[c] = true
	}
	return true
}

func (w *Wall) release(conns ...net.Conn) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range conns {
		c.Close()
		delete(w.tunnels, c)
	}
}

// splice copies both ways until both sides have finished, then ends both. Bytes the client sent after
// its CONNECT, already read into the server's buffer, go first. Once one direction ends the other
// gets halfClose to finish: a peer that half-closes and then never speaks again would otherwise hold
// the tunnel, and its slot, for ever.
func splice(client net.Conn, buffered *bufio.Reader, upstream net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		if n := buffered.Buffered(); n > 0 {
			head, _ := buffered.Peek(n)
			_, _ = upstream.Write(head)
		}
		_, _ = io.Copy(upstream, client)
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	select {
	case <-done:
	case <-time.After(halfClose):
		client.Close()
		upstream.Close()
		<-done
	}
}

func closeWrite(c net.Conn) {
	if tc, ok := c.(interface{ CloseWrite() error }); ok {
		_ = tc.CloseWrite()
		return
	}
	c.Close()
}
