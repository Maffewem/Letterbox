package main

// What Letterbox can tell about a visitor when it sits behind a reverse proxy or a Cloudflare tunnel.

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

var (
	tailnet = netip.MustParsePrefix("100.64.0.0/10") // Tailscale and carrier-grade NAT
	docNet  = netip.MustParsePrefix("192.0.2.0/24")  // reserved for examples and tests, never on the internet
)

func isLocal(a netip.Addr) bool {
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || tailnet.Contains(a) || docNet.Contains(a)
}

func parseAddr(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	return a.Unmap().WithZone(""), err == nil
}

// visitor is the address of the person's own connection. Headers are believed only as far as they can be
// trusted: the last X-Forwarded-For entry is written by our own proxy, and Cloudflare's header counts only
// when every hop we can see is local, which is what a tunnel looks like. Someone reaching the proxy
// directly from the internet therefore cannot pretend to be somebody else.
func visitor(r *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	at, ok := parseAddr(host)
	if !ok || !isLocal(at) {
		return at, ok
	}
	if f := r.Header.Values("X-Forwarded-For"); len(f) > 0 {
		last := f[len(f)-1]
		if hop, ok := parseAddr(last[strings.LastIndex(last, ",")+1:]); ok {
			if at = hop; !isLocal(hop) {
				return hop, true
			}
		}
	}
	if cf, ok := parseAddr(r.Header.Get("Cf-Connecting-Ip")); ok {
		return cf, true
	}
	return at, true
}

func clientIP(r *http.Request) string {
	if a, ok := visitor(r); ok {
		return a.String()
	}
	return r.RemoteAddr
}

// limitKey groups addresses that one person controls: a home IPv6 connection has billions.
func limitKey(r *http.Request) string {
	a, ok := visitor(r)
	if ok && a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return clientIP(r)
}

// fromInternet reports whether this request came from outside the home network.
func fromInternet(r *http.Request) bool {
	a, ok := visitor(r)
	return !ok || !isLocal(a) || r.Header.Get("Cf-Ray") != ""
}

// plainAtCloudflare reports a visitor who used http:// where Cloudflare also offers https://.
func plainAtCloudflare(r *http.Request) bool {
	return r.TLS == nil && strings.Contains(strings.ReplaceAll(r.Header.Get("Cf-Visitor"), " ", ""), `"scheme":"http"`)
}
