package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
)

// trustedProxies are the reverse proxies whose X-Forwarded-For is believed (PASTEFY_TRUSTED_PROXIES).
var trustedProxies atomic.Pointer[[]netip.Prefix]

// SetTrustedProxies sets the trusted reverse proxies from a comma-separated list of IP addresses and CIDR ranges and
// returns the entries that aren't one. Only IP literals are accepted, so nothing is looked up in DNS.
func SetTrustedProxies(list string) (bad []string) {
	var parsed []netip.Prefix
	for _, entry := range strings.Split(list, ",") {
		e := strings.TrimSpace(entry)
		if e == "" {
			continue
		}
		p, ok := parsePrefix(e)
		if !ok {
			bad = append(bad, e)
			continue
		}
		parsed = append(parsed, p)
	}
	trustedProxies.Store(&parsed)
	return bad
}

// HasTrustedProxies reports whether any trusted proxy is set.
func HasTrustedProxies() bool {
	p := trustedProxies.Load()
	return p != nil && len(*p) > 0
}

func parsePrefix(s string) (netip.Prefix, bool) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, false
		}
		return p.Masked(), true
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(a, a.BitLen()), true
}

func isTrusted(addr string) bool {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	p := trustedProxies.Load()
	if p == nil {
		return false
	}
	a4 := a.Unmap()
	for _, prefix := range *p {
		if prefix.Contains(a) || prefix.Contains(a4) {
			return true
		}
	}
	return false
}

// ClientIP is the address of the client that made the request, for rate limits and sign-in limits. It is the
// connection's address, except for a connection from a trusted proxy (PASTEFY_TRUSTED_PROXIES): then it is the
// right-most address in X-Forwarded-For that isn't a trusted proxy. X-Forwarded-For from any other connection is
// ignored, because a client can write anything there.
func ClientIP(r *http.Request) string {
	remote := RemoteIP(r)
	if !HasTrustedProxies() || !isTrusted(remote) {
		return remote
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := stripPort(strings.TrimSpace(hops[i]))
		if hop == "" {
			continue
		}
		if !isTrusted(hop) {
			if _, err := netip.ParseAddr(hop); err != nil {
				return remote
			}
			return hop
		}
	}
	return remote
}

func stripPort(a string) string {
	if strings.HasPrefix(a, "[") {
		if end := strings.IndexByte(a, ']'); end > 0 {
			return a[1:end]
		}
		return a
	}
	if strings.Count(a, ":") == 1 {
		if host, _, err := net.SplitHostPort(a); err == nil {
			return host
		}
	}
	return a
}
