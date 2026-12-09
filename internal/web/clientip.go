package web

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// forwardedForHeader is the standard proxy header. It needs special handling
// because every hop appends to it, so it can hold the whole chain rather than
// one address.
const forwardedForHeader = "X-Forwarded-For"

// clientAddressKey returns the key a per-client limit buckets a request by,
// for example the sign-up rate limit. It is not an identity: the configured
// header is only trustworthy when the app is unreachable except through the
// proxy. It returns a plain string rather than a netip.Addr because an IPv6
// group is a prefix, not one address.
func (s *Server) clientAddressKey(r *http.Request) string {
	remote := hostFromRemoteAddr(r.RemoteAddr)

	// The header is the only way to see the client behind a proxy, but a
	// proxy that does not set it, or a client that sends junk in it, must not
	// collapse every visitor into one bucket. Both cases fall back to the
	// socket address.
	if s.cfg.ClientIPHeader != "" {
		if value := clientHeaderValue(r.Header, s.cfg.ClientIPHeader); value != "" {
			if key, ok := rateLimitKey(value); ok {
				return key
			}
		}
	}

	if key, ok := rateLimitKey(remote); ok {
		return key
	}
	return remote
}

// clientHeaderValue returns the address a proxy header carries. http.Header
// matches header names case-insensitively, but the name still needs its own
// case-insensitive comparison to recognise X-Forwarded-For and take the last
// entry instead of the whole value.
func clientHeaderValue(header http.Header, name string) string {
	if strings.EqualFold(name, forwardedForHeader) {
		// A client can send its own X-Forwarded-For line, which a proxy may
		// forward as a separate header line next to the one it writes. Only
		// the last line was written by the nearest proxy; earlier lines come
		// from the client and can say anything. Within the line, each hop
		// appends the address of the peer it saw, so the last entry is the
		// client address.
		lines := header.Values(name)
		if len(lines) == 0 {
			return ""
		}
		entries := strings.Split(lines[len(lines)-1], ",")
		return strings.TrimSpace(entries[len(entries)-1])
	}

	return strings.TrimSpace(header.Get(name))
}

// hostFromRemoteAddr drops the port from a connection address. A value that
// SplitHostPort cannot parse, such as a bare address in a test, is returned
// unchanged and the parse step decides what to do with it.
func hostFromRemoteAddr(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// rateLimitKey normalises an address into a bucket key. An IPv6 address is
// masked to /64 because one subscriber usually controls the whole prefix and
// could otherwise rotate through it to dodge the limit. An IPv4-mapped IPv6
// address is unmapped first, so the same client gets the same key whether the
// proxy reached it over IPv4 or IPv6.
func rateLimitKey(value string) (string, bool) {
	address, err := netip.ParseAddr(value)
	if err != nil {
		return "", false
	}

	address = address.Unmap()
	if address.Is4() {
		return address.String(), true
	}
	return netip.PrefixFrom(address, 64).Masked().String(), true
}
