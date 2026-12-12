package main

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// clientIPResolver finds the address to rate-limit and log. Headers are only
// believed when they come from a hop we trust:
//
//   - X-Forwarded-For is read from the right, skipping entries while the hop
//     that added them is in trusted (the reverse proxies in front of us).
//   - If the first untrusted hop is a Cloudflare address, CF-Connecting-IP
//     holds the real client. A request that reaches the proxy without going
//     through Cloudflare can't use it to pick its own address.
//
// With nothing configured, the TCP peer address is used.
type clientIPResolver struct {
	trusted    []netip.Prefix
	cloudflare []netip.Prefix
}

func (c *clientIPResolver) ClientIP(r *http.Request) netip.Addr {
	ip := parseHostAddr(r.RemoteAddr)
	if contains(c.trusted, ip) {
		hops := forwardedFor(r.Header)
		for i := len(hops) - 1; i >= 0; i-- {
			a, err := netip.ParseAddr(hops[i])
			if err != nil {
				break
			}
			ip = a.Unmap()
			if !contains(c.trusted, ip) {
				break
			}
		}
	}
	if contains(c.cloudflare, ip) {
		if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); err == nil {
			ip = a.Unmap()
		}
	}
	return ip
}

func forwardedFor(h http.Header) []string {
	var out []string
	for _, v := range h.Values("X-Forwarded-For") {
		for _, p := range strings.Split(v, ",") {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return out
}

func parseHostAddr(hostport string) netip.Addr {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}

func contains(ps []netip.Prefix, a netip.Addr) bool {
	if !a.IsValid() {
		return false
	}
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
