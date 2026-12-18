package netwall

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
)

// fakeResolver answers from a table; a name it does not know does not resolve.
type fakeResolver struct {
	mu      sync.Mutex
	answers map[string][]string
}

func (f *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	texts, ok := f.answers[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	out := make([]netip.Addr, len(texts))
	for i, t := range texts {
		out[i] = netip.MustParseAddr(t)
	}
	return out, nil
}

func (f *fakeResolver) set(host string, addrs ...string) {
	f.mu.Lock()
	f.answers[host] = addrs
	f.mu.Unlock()
}

func newWall(t *testing.T, answers map[string][]string) (*Wall, *fakeResolver) {
	t.Helper()
	res := &fakeResolver{answers: answers}
	w := &Wall{Resolver: res}
	if err := w.Listen(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	return w, res
}

func TestClassifyTable(t *testing.T) {
	cases := map[string]class{
		"8.8.8.8":                  classPublic,
		"203.0.113.10":             classPublic,
		"2606:4700::1111":          classPublic,
		"127.0.0.1":                classLoopback,
		"127.8.9.10":               classLoopback,
		"::1":                      classLoopback,
		"::ffff:127.0.0.1":         classLoopback,
		"10.0.0.1":                 classPrivate,
		"172.16.0.1":               classPrivate,
		"172.31.255.255":           classPrivate,
		"172.32.0.1":               classPublic,
		"100.64.0.1":               classPrivate,
		"fd12:3456::1":             classPrivate,
		"fec0::1":                  classPrivate,
		"169.254.1.1":              classLinkLocal,
		"fe80::1":                  classLinkLocal,
		"169.254.169.254":          classMetadata,
		"169.254.170.2":            classMetadata,
		"100.100.100.200":          classMetadata,
		"fd00:ec2::254":            classMetadata,
		"::ffff:169.254.169.254":   classMetadata,
		"0.0.0.0":                  classReserved,
		"0.1.2.3":                  classReserved,
		"::":                       classReserved,
		"255.255.255.255":          classReserved,
		"240.0.0.1":                classReserved,
		"198.18.0.1":               classReserved,
		"224.0.0.251":              classMulticast,
		"ff02::fb":                 classMulticast,
		"2001:0:4136:e378::1":      classReserved, // Teredo
		"64:ff9b::a00:1":           classPrivate,  // NAT64 of 10.0.0.1
		"64:ff9b::7f00:1":          classLoopback, // NAT64 of 127.0.0.1
		"64:ff9b::a9fe:a9fe":       classMetadata, // NAT64 of 169.254.169.254
		"64:ff9b::808:808":         classPublic,   // NAT64 of 8.8.8.8
		"2002:a00:1::1":            classReserved, // 6to4 of 10.0.0.1
		"2002:808:808::1":          classPublic,   // 6to4 of 8.8.8.8
		"2001:db8::1":              classReserved,
		"64:ff9b:1::1":             classReserved,
		"100::1":                   classReserved,
		"192.0.0.8":                classReserved,
		"224.0.0.1":                classMulticast,
		"239.255.255.250":          classMulticast,
		"::ffff:10.1.2.3":          classPrivate,
		"::ffff:172.20.10.10":      classPrivate,
		"::ffff:8.8.4.4":           classPublic,
		"2a00:1450:4001:80b::200e": classPublic,
	}
	for text, want := range cases {
		if got := classify(netip.MustParseAddr(text)); got != want {
			t.Errorf("classify(%s) = %v, want %v", text, got, want)
		}
	}
	// The range of most homes, built from bytes: written out it would look like somebody's address.
	for _, a := range []netip.Addr{netip.AddrFrom4([4]byte{192, 168, 0, 1}), netip.AddrFrom4([4]byte{192, 168, 255, 254}), netip.AddrFrom16(netip.AddrFrom4([4]byte{192, 168, 1, 1}).As16())} {
		if got := classify(a); got != classPrivate {
			t.Errorf("classify(%s) = %v, want private", a, got)
		}
	}
}

func TestRules(t *testing.T) {
	w, _ := newWall(t, map[string][]string{
		"example.com":      {"203.0.113.10"},
		"rebind.example":   {"10.255.254.1"},
		"mixed.example":    {"203.0.113.11", "172.20.0.10"},
		"metadata.example": {"169.254.169.254"},
		"six.example":      {"::ffff:10.255.254.1"},
		"zero.example":     {"0.0.0.0"},
	})
	for _, c := range []struct {
		host   string
		port   int
		d      Decision
		reason string
	}{
		{"example.com", 443, Allow, ""},
		{"EXAMPLE.com.", 443, Allow, ""},
		{"203.0.113.10", 80, Allow, ""},
		// A public-looking name that answers with a private address is judged by the address.
		{"rebind.example", 80, Ask, ReasonPrivate},
		{"six.example", 80, Ask, ReasonPrivate},
		{"mixed.example", 80, Deny, ReasonMixed},
		{"10.255.254.1", 80, Ask, ReasonPrivate},
		{"[fd00::1]", 80, Ask, ReasonPrivate},
		{"169.254.169.254", 80, Deny, ReasonMetadata},
		{"metadata.example", 80, Deny, ReasonMetadata},
		{"169.254.1.1", 80, Deny, ReasonLinkLocal},
		{"fe80::1%eth0", 80, Deny, ReasonLinkLocal},
		{"zero.example", 8765, Deny, ReasonReserved},
		{"224.0.0.251", 5353, Deny, ReasonMulticast},
		{"127.0.0.1", 3000, Ask, ReasonLocal},
		{"localhost", 3000, Ask, ReasonLocal},
		{"api.localhost", 3000, Ask, ReasonLocal},
		{"[::1]", 3000, Ask, ReasonLocal},
		{"nowhere.example", 80, Deny, ReasonUnresolvable},
		{"", 80, Deny, ReasonBadTarget},
		{"example.com", 0, Deny, ReasonBadTarget},
	} {
		v := w.judge(context.Background(), c.host, c.port)
		if v.Decision != c.d || v.Reason != c.reason {
			t.Errorf("%s:%d = %s/%s, want %s/%s", c.host, c.port, v.Decision, v.Reason, c.d, c.reason)
		}
		if v.Allowed() != (len(v.Addrs) > 0) {
			t.Errorf("%s:%d: allowed %v with addresses %v", c.host, c.port, v.Allowed(), v.Addrs)
		}
	}
}

func TestOnlyWhatWasAskedAboutIsOpened(t *testing.T) {
	ctx := context.Background()
	w, _ := newWall(t, map[string][]string{"nas.example": {"172.20.1.20"}})
	w.Open(w.Judge(ctx, "http://localhost:3000/"))
	if !w.judge(ctx, "127.0.0.1", 8080).Allowed() {
		t.Error("the page on one port of this machine gets its data from another")
	}
	if w.judge(ctx, "nas.example", 80).Allowed() {
		t.Error("opening this machine opened the network")
	}
	w.Open(w.Judge(ctx, "http://nas.example/"))
	if !w.judge(ctx, "nas.example", 5000).Allowed() || w.judge(ctx, "172.20.1.21", 80).Allowed() {
		t.Error("opening one host is for that host")
	}
	w.Open(w.Judge(ctx, "http://169.254.169.254/"))
	if w.judge(ctx, "169.254.169.254", 80).Allowed() {
		t.Error("a refusal was opened")
	}
}

func TestOnlyWebAddressesAreOpened(t *testing.T) {
	w, _ := newWall(t, map[string][]string{"example.com": {"203.0.113.10"}})
	for raw, want := range map[string]Decision{
		"https://example.com/a?b": Allow, "about:blank": Allow, "file:///etc/passwd": Deny, "data:text/html,x": Deny,
		"javascript:alert(1)": Deny, "chrome://settings": Deny, "view-source:https://example.com": Deny, "example.com": Deny,
		"http:///nothing": Deny,
	} {
		if v := w.Judge(context.Background(), raw); v.Decision != want {
			t.Errorf("%s: %s, want %s", raw, v.Decision, want)
		}
	}
}
