package netwall

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fixture is a loopback server standing in for a host on the internet. The fake resolver gives the
// host a public address; the wall judges that address, and the test redirect dials the fixture.
type fixture struct {
	hits atomic.Int64
	srv  *httptest.Server
}

func newFixture(t *testing.T, tlsOn bool, body string) *fixture {
	f := &fixture{}
	h := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		fmt.Fprintf(rw, "%s host=%s path=%s xff=%q", body, r.Host, r.URL.Path, r.Header.Get("X-Forwarded-For"))
	})
	if tlsOn {
		f.srv = httptest.NewTLSServer(h)
	} else {
		f.srv = httptest.NewServer(h)
	}
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) addr() netip.AddrPort {
	return netip.MustParseAddrPort(f.srv.Listener.Addr().String())
}

// proxied is an http.Client that goes through p, as Chromium does.
func proxied(p *Wall) *http.Client {
	u, _ := url.Parse("http://" + p.ln.Addr().String())
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true},
		Timeout:   10 * time.Second,
	}
}

type setup struct {
	p       *Wall
	res     *fakeResolver
	public  *fixture
	private *fixture
}

func newSetup(t *testing.T) *setup {
	t.Helper()
	s := &setup{public: newFixture(t, false, "public"), private: newFixture(t, false, "private")}
	secure := newFixture(t, true, "secure")
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { echo.Close() })
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	s.p, s.res = newWall(t, map[string][]string{
		"public.test":  {"203.0.113.10"},
		"secure.test":  {"203.0.113.11"},
		"echo.test":    {"203.0.113.12"},
		"private.test": {"10.255.254.1"},
		"rebind.test":  {"203.0.113.10"},
	})
	routes := map[netip.AddrPort]netip.AddrPort{
		netip.MustParseAddrPort("203.0.113.10:80"):  s.public.addr(),
		netip.MustParseAddrPort("203.0.113.11:443"): secure.addr(),
		netip.MustParseAddrPort("203.0.113.12:7"):   netip.MustParseAddrPort(echo.Addr().String()),
		netip.MustParseAddrPort("10.255.254.1:80"):  s.private.addr(),
	}
	s.p.Redirect = func(a netip.AddrPort) netip.AddrPort {
		if to, ok := routes[a]; ok {
			return to
		}
		return a
	}
	return s
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestPlainHTTPGoesThroughAndAddsNothing(t *testing.T) {
	s := newSetup(t)
	code, body := get(t, proxied(s.p), "http://public.test/page")
	if code != 200 || !strings.Contains(body, "public host=public.test path=/page") {
		t.Fatalf("%d %q", code, body)
	}
	if !strings.Contains(body, `xff=""`) {
		t.Fatalf("the proxy told the site the browser's address: %q", body)
	}
}

func TestHTTPSIsTunnelledEndToEnd(t *testing.T) {
	s := newSetup(t)
	code, body := get(t, proxied(s.p), "https://secure.test/x")
	if code != 200 || !strings.Contains(body, "secure host=secure.test") {
		t.Fatalf("%d %q", code, body)
	}
}

func TestRefusalsNeverReachTheDestination(t *testing.T) {
	s := newSetup(t)
	c := proxied(s.p)
	for _, u := range []string{
		"http://private.test/", // a name that resolves into the private network
		"http://10.255.254.1/",
		"http://169.254.169.254/latest/meta-data/iam/security-credentials/",
		s.public.srv.URL, // this machine, asked by nobody
		"http://nowhere.test/",
		"http://" + s.p.ln.Addr().String() + "/", // the wall itself
	} {
		code, body := get(t, c, u)
		if code != http.StatusForbidden || !strings.Contains(body, "Not opened: ") {
			t.Errorf("%s: %d %q", u, code, body)
		}
	}
	// And the same over CONNECT, which is how https and WebSockets travel.
	for _, target := range []string{"private.test:443", "127.0.0.1:8765", "169.254.169.254:443", "[fd00:ec2::254]:80", "0.0.0.0:8765"} {
		conn, err := net.Dial("tcp", s.p.ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
		conn.Close()
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("CONNECT %s: %v %v", target, resp, err)
		}
	}
	if s.public.hits.Load()+s.private.hits.Load() != 0 {
		t.Fatal("a refused place was reached")
	}
	if why := s.p.Refused("private.test", 443); !strings.Contains(why, "private") {
		t.Errorf("why a tunnel was refused is not kept: %q", why)
	}
}

func TestATunnelCarriesBothWaysLikeAWebSocket(t *testing.T) {
	s := newSetup(t)
	conn, err := net.Dial("tcp", s.p.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The first bytes of the tunnel ride in the same packet as the CONNECT, as a client in a hurry
	// sends them: they must not be lost in the proxy's buffer.
	fmt.Fprintf(conn, "CONNECT echo.test:7 HTTP/1.1\r\nHost: echo.test:7\r\n\r\nearly ")
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	fmt.Fprint(conn, "and late")
	got := make([]byte, len("early and late"))
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(r, got); err != nil || string(got) != "early and late" {
		t.Fatalf("%q %v", got, err)
	}
	// Closing the browser's proxy ends its open tunnels.
	s.p.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := r.ReadByte(); err == nil {
		t.Fatal("a tunnel outlived its proxy")
	}
}

func TestTheProxyIsNotAWebServer(t *testing.T) {
	s := newSetup(t)
	resp, err := http.Get("http://" + s.p.ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an origin-form request got %d", resp.StatusCode)
	}
	// Only http is forwarded in absolute form; anything else must come as a CONNECT.
	conn, _ := net.Dial("tcp", s.p.ln.Addr().String())
	defer conn.Close()
	fmt.Fprint(conn, "GET ftp://public.test/ HTTP/1.1\r\nHost: public.test\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || r.StatusCode != http.StatusBadRequest {
		t.Fatalf("%v %v", r, err)
	}
}

// DNS rebinding at the proxy: each connection is judged on the answer it is dialled with. A name
// that answered with a public address and then answers with a private one is refused the second time,
// and nothing ever connects to the private address.
func TestRebindingIsJudgedOnTheAddressDialled(t *testing.T) {
	s := newSetup(t)
	c := proxied(s.p)
	if code, _ := get(t, c, "http://rebind.test/"); code != 200 {
		t.Fatalf("first answer: %d", code)
	}
	// A connection already open to the public address stays that address: the proxy keeps it for
	// the next request, and nothing about it changed. The rebinding lands on the next connection.
	s.p.tr.CloseIdleConnections()
	s.res.set("rebind.test", "10.255.254.1")
	if code, body := get(t, c, "http://rebind.test/"); code != http.StatusForbidden {
		t.Fatalf("second answer: %d %q", code, body)
	}
	s.p.tr.CloseIdleConnections()
	s.res.set("rebind.test", "203.0.113.10", "10.255.254.1")
	if code, body := get(t, c, "http://rebind.test/"); code != http.StatusForbidden {
		t.Fatalf("a mixed answer: %d %q", code, body)
	}
	if s.private.hits.Load() != 0 {
		t.Fatal("the private fixture was reached")
	}
}

// Opening a page of this machine opens it to the names that are always this machine, not to every name
// that comes to lead here: a page of the internet could otherwise have its own name do so.
func TestANameThatTurnsToThisMachineIsRefused(t *testing.T) {
	s := newSetup(t)
	before := s.p.Redirect
	s.p.Redirect = func(a netip.AddrPort) netip.AddrPort {
		if a.Addr().IsLoopback() {
			return s.private.addr()
		}
		return before(a)
	}
	c := proxied(s.p)
	post := func(url, origin string) int {
		t.Helper()
		r, _ := http.NewRequest("POST", url, strings.NewReader("x"))
		r.Header.Set("Origin", origin)
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	s.p.Open(s.p.Judge(t.Context(), "http://localhost:3000/"))
	if code := post("http://127.0.0.1:8000/", "http://localhost:3000"); code != 200 {
		t.Fatalf("another port of this machine: %d", code)
	}
	if code, _ := get(t, c, "http://rebind.test/"); code != 200 {
		t.Fatal("the page did not come")
	}
	s.p.tr.CloseIdleConnections()
	s.res.set("rebind.test", "127.0.0.1")
	s.res.set("new.rebind.test", "127.0.0.1")
	hits := s.private.hits.Load()
	for _, u := range []string{"http://rebind.test/secret", "http://new.rebind.test/secret"} {
		s.p.Expect(u)
		if code, body := get(t, c, u); code != 403 {
			t.Errorf("%s: %d %q", u, code, body)
		}
		if code := post(u, "http://rebind.test"); code != 403 {
			t.Errorf("POST %s: %d", u, code)
		}
	}
	if n := s.private.hits.Load() - hits; n != 0 {
		t.Errorf("%d requests arrived", n)
	}
	if v := s.p.Judge(t.Context(), "http://rebind.test/"); v.Decision != Deny || v.Reason != ReasonRebound {
		t.Errorf("a name that was on the internet: %+v", v)
	}

	// A name that leads here from the start can be opened, by that name and for this machine only.
	v := s.p.Judge(t.Context(), "http://new.rebind.test/")
	if v.Decision != Ask || v.Reason != ReasonLocal {
		t.Fatalf("a name of this machine: %+v", v)
	}
	s.p.Open(v)
	s.p.Expect("http://new.rebind.test/")
	if code, body := get(t, c, "http://new.rebind.test/"); code != 200 {
		t.Errorf("after it was opened: %d %q", code, body)
	}
	s.res.set("new.rebind.test", "10.255.254.1")
	if v := s.p.Judge(t.Context(), "http://new.rebind.test/"); v.Decision != Ask || v.Reason != ReasonPrivate {
		t.Errorf("the same name on the private network: %+v", v)
	}
	s.res.set("new.rebind.test", "203.0.113.10")
	if v := s.p.Judge(t.Context(), "http://new.rebind.test/"); v.Reason != ReasonRebound {
		t.Errorf("the same name on the internet: %+v", v)
	}

	// What the wall knows goes with the pages to the browser that takes this one's place.
	next, _ := newWall(t, map[string][]string{"rebind.test": {"127.0.0.1"}})
	next.Take(s.p)
	if v := next.Judge(t.Context(), "http://rebind.test/"); v.Reason != ReasonRebound {
		t.Errorf("after the browser was started again: %+v", v)
	}
}

// A request that names nobody reaches the private network only where the browser itself was sent there.
func TestWhereTheBrowserIsSentIsLetThroughOnce(t *testing.T) {
	s := newSetup(t)
	s.private.srv.Config.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Referrer-Policy", "strict-origin, no-referrer")
		if r.URL.Path == "/start" {
			http.Redirect(rw, r, "/landed", http.StatusFound)
		}
	})
	s.public.srv.Config.Handler = http.RedirectHandler("http://private.test/from-outside", http.StatusFound)
	s.p.Open(s.p.Judge(t.Context(), "http://private.test/"))
	c := proxied(s.p)
	s.p.Expect("http://PRIVATE.test:80/a b?q=ä#part")
	if code, _ := get(t, c, "http://private.test/a%20b?q=%C3%A4"); code != 200 {
		t.Errorf("the address it was sent to: %d", code)
	}
	if code, _ := get(t, c, "http://private.test/a%20b?q=%C3%A4"); code != 403 {
		t.Errorf("the same once more: %d", code)
	}
	s.p.Expect("http://private.test/start")
	if code, _ := get(t, c, "http://private.test/landed"); code != 403 {
		t.Errorf("another address: %d", code)
	}
	if code, _ := get(t, c, "http://private.test/start"); code != 200 {
		t.Errorf("where the server sent it on: %d", code)
	}
	s.p.Expect("http://public.test/")
	if code, _ := get(t, c, "http://public.test/"); code != 403 {
		t.Errorf("where the internet sent it: %d", code)
	}

	// The browser's word may come after the request.
	r, _ := http.NewRequest("GET", "http://private.test/late", nil)
	r.Header.Set("Upgrade-Insecure-Requests", "1")
	time.AfterFunc(50*time.Millisecond, func() { s.p.Expect("http://private.test/late") })
	resp, err := c.Do(r)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	resp.Body.Close()
	if policy := resp.Header.Get("Referrer-Policy"); policy != "same-origin" {
		t.Errorf("the page's own requests would name nobody: %q", policy)
	}
}

// What was opened on the private network is not open to every page of the internet that is open beside it.
func TestAPageOfTheInternetDoesNotReachWhatWasOpenedInside(t *testing.T) {
	s := newSetup(t)
	s.p.Open(s.p.Judge(t.Context(), "http://private.test/"))
	ask := func(url string, headers ...string) int {
		t.Helper()
		r, _ := http.NewRequest("GET", url, nil)
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		resp, err := proxied(s.p).Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// The first connection to the host is judged as well as those after it.
	if code := ask("http://private.test/", "Origin", "http://public.test"); code != 403 {
		t.Fatalf("a script of the internet got %d", code)
	}
	if n := s.private.hits.Load(); n != 0 {
		t.Fatal("the request arrived")
	}
	for _, c := range []struct {
		headers []string
		want    int
	}{
		{nil, 403},
		{[]string{"Upgrade-Insecure-Requests", "1"}, 403},
		{[]string{"Referer", "http://public.test/"}, 403},
		{[]string{"Referer", "http://private.test/a"}, 200},
		{[]string{"Referer", "http://localhost:3000/"}, 200},
		{[]string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"}, 200},
		{[]string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "iframe"}, 403},
		{[]string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Dest", "image"}, 403},
		{[]string{"Sec-Fetch-Site", "cross-site", "Referer", "http://private.test/a"}, 200},
		{[]string{"Sec-Fetch-Site", "same-origin"}, 200},
		{[]string{"Origin", "http://localhost:3000"}, 200},
		{[]string{"Origin", "http://private.test"}, 200},
		{[]string{"Origin", "http://public.test"}, 403},
		{[]string{"Origin", "null"}, 403},
	} {
		if code := ask("http://private.test/", c.headers...); code != c.want {
			t.Errorf("%v: %d", c.headers, code)
		}
	}
	if code := ask("http://public.test/", "Origin", "http://other.test"); code != 200 {
		t.Errorf("the internet itself: %d", code)
	}
	for origin, want := range map[string]bool{"http://private.test": true, "https://public.test": false} {
		conn, err := net.Dial("tcp", s.p.ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		r := bufio.NewReader(conn)
		fmt.Fprintf(conn, "CONNECT private.test:80 HTTP/1.1\r\nHost: private.test:80\r\n\r\n")
		if resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect}); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v", resp, err)
		}
		fmt.Fprintf(conn, "GET /socket HTTP/1.1\r\nHost: private.test\r\nOrigin: %s\r\n\r\n", origin)
		if resp, err := http.ReadResponse(r, nil); (err == nil && resp.StatusCode == 200) != want {
			t.Errorf("a socket from %s: %v %v", origin, resp, err)
		}
	}
}
