// Package netwall is the browser's one way out: an HTTP proxy inside this program that every request
// Chromium makes goes through, and the rules it judges them by.
//
// The rules are judged on the address a connection is actually made to, never on the name a page
// asked for. The proxy resolves the name itself, judges every address the answer holds, and dials
// only an address it judged: a name that answers with a public address when it is checked and a
// private one when it is used (DNS rebinding) cannot slip between the two, because there is only one
// lookup and the socket is opened on its result.
//
// Lists of allowed sites in browser automation have been walked around by redirects and by data: and
// blob: URLs, because they are checked in the code that navigates. This wall is below every
// navigation, script, worker and socket a page has.
//
// The public internet is open. This machine and the private network are closed until the conversation
// opens them (Open): a page from the internet must not find the services that listen here by itself.
package netwall

import (
	"fmt"
	"net/netip"
	"strings"
)

// Decision is what the wall says about one destination.
type Decision string

const (
	Allow Decision = "allow"
	// Ask is a refusal that Open lifts.
	Ask  Decision = "ask"
	Deny Decision = "deny"
)

// The reasons a destination is refused.
const (
	ReasonLocal        = "local"        // this machine
	ReasonPrivate      = "private"      // a private, carrier-grade NAT or unique-local address
	ReasonLinkLocal    = "link_local"   // 169.254/16 and fe80::/10
	ReasonMetadata     = "metadata"     // a cloud provider's instance metadata service
	ReasonMulticast    = "multicast"    // multicast and broadcast
	ReasonReserved     = "reserved"     // unspecified, reserved, benchmarking, or an address that embeds one of the above
	ReasonUnresolvable = "unresolvable" // the name has no address
	ReasonScheme       = "scheme"       // file:, data:, blob:, javascript:, chrome: and the rest
	ReasonMixed        = "mixed"        // a name that answers with a public address and a private one at once
	ReasonRebound      = "rebound"      // a name that went from the internet to what is not on it, or back
	ReasonForeign      = "foreign"      // a page of the internet asks for what is not on it
	ReasonBadTarget    = "bad_target"   // not a host and port the proxy can make sense of
)

func mustPrefixes(texts ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(texts))
	for i, t := range texts {
		out[i] = netip.MustParsePrefix(t)
	}
	return out
}

// The address classes, judged in this order. An address that falls in none is public.
var (
	metadataAddrs = []netip.Addr{
		netip.MustParseAddr("169.254.169.254"), // AWS, GCP, Azure, OpenStack, DigitalOcean …
		netip.MustParseAddr("169.254.170.2"),   // the ECS task metadata endpoint
		netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
		netip.MustParseAddr("fd00:ec2::254"),   // AWS over IPv6
	}
	reservedPrefixes = mustPrefixes(
		"0.0.0.0/8",      // "this network": connecting to 0.0.0.0 reaches this machine on Linux
		"192.0.0.0/24",   // protocol assignments
		"198.18.0.0/15",  // benchmarking, used by some appliances for internal networks
		"240.0.0.0/4",    // reserved, and the limited broadcast address
		"::/128",         // unspecified
		"100::/64",       // discard
		"2001::/32",      // Teredo: an IPv4 address tunnelled inside
		"2001:db8::/32",  // documentation
		"64:ff9b:1::/48", // local-use NAT64
	)
	multicastPrefixes = mustPrefixes("224.0.0.0/4", "ff00::/8")
	linkLocalPrefixes = mustPrefixes("169.254.0.0/16", "fe80::/10")
	privatePrefixes   = append(mustPrefixes(
		"10.0.0.0/8",
		"172.16.0.0/12",
		"100.64.0.0/10", // carrier-grade NAT, and the address space of overlay networks
		"fc00::/7",      // unique-local
		"fec0::/10",     // site-local, deprecated but still routed on some networks
	), netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, 0, 0}), 16))
	nat64Prefix      = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour        = netip.MustParsePrefix("2002::/16")
	loopbackPrefixes = mustPrefixes("127.0.0.0/8", "::1/128")
)

type class int

const (
	classPublic class = iota
	classLoopback
	classPrivate
	classLinkLocal
	classMetadata
	classMulticast
	classReserved
)

// classify says what kind of address a is. An IPv4 address inside IPv6 (mapped, NAT64, 6to4) is
// judged as the IPv4 address it carries, so a private address cannot be spelled as a public-looking
// IPv6 one.
func classify(a netip.Addr) class {
	a = a.Unmap()
	if a.Is6() {
		if nat64Prefix.Contains(a) {
			b := a.As16()
			return classify(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		}
		if sixToFour.Contains(a) {
			b := a.As16()
			if inner := classify(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})); inner != classPublic {
				return classReserved
			}
		}
	}
	for _, m := range metadataAddrs {
		if a == m {
			return classMetadata
		}
	}
	for _, of := range []struct {
		prefixes []netip.Prefix
		class    class
	}{
		{loopbackPrefixes, classLoopback}, {reservedPrefixes, classReserved}, {multicastPrefixes, classMulticast},
		{linkLocalPrefixes, classLinkLocal}, {privatePrefixes, classPrivate},
	} {
		for _, p := range of.prefixes {
			if p.Contains(a) {
				return of.class
			}
		}
	}
	return classPublic
}

// Verdict is the wall's answer for one destination.
type Verdict struct {
	Decision Decision
	Reason   string // one of the Reason constants; empty when allowed
	Host     string // as asked, lower case
	Port     int
	// Addrs are the addresses the proxy may dial, judged; only when allowed.
	Addrs []netip.Addr
	// Inside says they are on this machine or the private network.
	Inside bool
}

// Allowed reports whether the destination is open.
func (v Verdict) Allowed() bool { return v.Decision == Allow }

// Message is the refusal as a sentence.
func (v Verdict) Message() string {
	where := fmt.Sprintf("%s:%d", v.Host, v.Port)
	switch v.Reason {
	case ReasonLocal:
		return where + " is this machine, and no page of it was opened with BrowserOpen yet"
	case ReasonPrivate:
		return where + " is on the private network; it opens once BrowserOpen was allowed to go there"
	case ReasonMixed:
		return v.Host + " answers with a public address and a private one at once, which is what a rebinding attack looks like"
	case ReasonRebound:
		return v.Host + " changed between the internet and this machine or the private network, which is what a rebinding attack looks like"
	case ReasonLinkLocal:
		return where + " is a link-local address"
	case ReasonMetadata:
		return where + " is a cloud metadata service"
	case ReasonMulticast:
		return where + " is a multicast or broadcast address"
	case ReasonReserved:
		return where + " is a reserved address"
	case ReasonUnresolvable:
		return v.Host + " does not resolve"
	case ReasonScheme:
		return "the browser opens only http and https addresses"
	case ReasonForeign:
		return v.Host + " is not on the internet, and it was asked for by a page from there or by one that does not say where it is from. BrowserOpen can go there"
	case ReasonBadTarget:
		return where + " is not a destination the browser can open"
	}
	return where + " is open"
}

// severity orders decisions so that the strictest of several wins.
func severity(d Decision) int {
	switch d {
	case Deny:
		return 2
	case Ask:
		return 1
	}
	return 0
}

// Local reports a host that is this machine by its name or its number alone. A name that only resolves
// here is not one.
func Local(host string) bool {
	host = normalHost(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}
