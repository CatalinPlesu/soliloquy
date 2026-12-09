package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skorokithakis/soliloquy/internal/config"
)

func TestClientAddressKey(t *testing.T) {
	tests := []struct {
		name       string
		header     string
		remoteAddr string
		headers    map[string]string
		want       string
	}{
		{
			name:       "no configured header uses the connection address",
			remoteAddr: "203.0.113.5:4321",
			want:       "203.0.113.5",
		},
		{
			name:       "configured header missing uses the connection address",
			header:     "X-Real-IP",
			remoteAddr: "203.0.113.5:4321",
			want:       "203.0.113.5",
		},
		{
			name:       "configured header present uses its value",
			header:     "X-Real-IP",
			remoteAddr: "10.0.0.1:4321",
			headers:    map[string]string{"X-Real-IP": "  198.51.100.7  "},
			want:       "198.51.100.7",
		},
		{
			name:       "forwarded-for takes the last entry, not the first",
			header:     "X-Forwarded-For",
			remoteAddr: "10.0.0.1:4321",
			headers:    map[string]string{"X-Forwarded-For": "203.0.113.9, 198.51.100.7, 192.0.2.4"},
			want:       "192.0.2.4",
		},
		{
			name:       "forwarded-for is matched case-insensitively",
			header:     "x-forwarded-for",
			remoteAddr: "10.0.0.1:4321",
			headers:    map[string]string{"X-Forwarded-For": "203.0.113.9, 198.51.100.7"},
			want:       "198.51.100.7",
		},
		{
			name:       "forwarded-for with one entry uses it",
			header:     "X-Forwarded-For",
			remoteAddr: "10.0.0.1:4321",
			headers:    map[string]string{"X-Forwarded-For": "198.51.100.7"},
			want:       "198.51.100.7",
		},
		{
			name:       "ipv6 header is masked to its /64",
			header:     "X-Real-IP",
			remoteAddr: "10.0.0.1:4321",
			headers:    map[string]string{"X-Real-IP": "2001:db8:1:2:aaaa:bbbb:cccc:dddd"},
			want:       "2001:db8:1:2::/64",
		},
		{
			name:       "ipv6 connection address is masked to its /64",
			remoteAddr: "[2001:db8:1:2::1]:4321",
			want:       "2001:db8:1:2::/64",
		},
		{
			name:       "unparseable header falls back to the connection address",
			header:     "X-Real-IP",
			remoteAddr: "203.0.113.5:4321",
			headers:    map[string]string{"X-Real-IP": "not-an-address"},
			want:       "203.0.113.5",
		},
		{
			name:       "ipv4-mapped ipv6 uses the ipv4 address",
			header:     "X-Real-IP",
			remoteAddr: "10.0.0.1:4321",
			headers:    map[string]string{"X-Real-IP": "::ffff:198.51.100.7"},
			want:       "198.51.100.7",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := &Server{cfg: config.Config{ClientIPHeader: test.header}}

			request := httptest.NewRequest(http.MethodPost, "/invite/token", nil)
			request.RemoteAddr = test.remoteAddr
			for name, value := range test.headers {
				request.Header.Set(name, value)
			}

			if got := server.clientAddressKey(request); got != test.want {
				t.Errorf("clientAddressKey = %q, want %q", got, test.want)
			}
		})
	}
}

// TestClientAddressKeyIgnoresClientForwardedForLine checks that a client cannot
// pick its own bucket by sending an X-Forwarded-For line, which the proxy's
// line arrives after.
func TestClientAddressKeyIgnoresClientForwardedForLine(t *testing.T) {
	server := &Server{cfg: config.Config{ClientIPHeader: "X-Forwarded-For"}}

	request := httptest.NewRequest(http.MethodPost, "/signup", nil)
	request.RemoteAddr = "10.0.0.1:4321"
	request.Header.Add("X-Forwarded-For", "203.0.113.9")
	request.Header.Add("X-Forwarded-For", "198.51.100.7, 192.0.2.4")

	if got := server.clientAddressKey(request); got != "192.0.2.4" {
		t.Errorf("clientAddressKey = %q, want %q", got, "192.0.2.4")
	}
}

// TestClientAddressKeyGroupsIPv6 checks the behaviour the /64 mask exists for:
// a client that rotates through addresses in its own prefix still counts as
// one, while a neighbour outside the prefix does not.
func TestClientAddressKeyGroupsIPv6(t *testing.T) {
	key := func(address string) string {
		server := &Server{cfg: config.Config{ClientIPHeader: "X-Forwarded-For"}}
		request := httptest.NewRequest(http.MethodPost, "/invite/token", nil)
		request.RemoteAddr = "10.0.0.1:4321"
		request.Header.Set("X-Forwarded-For", address)
		return server.clientAddressKey(request)
	}

	first := key("2001:db8:1:2:aaaa:bbbb:cccc:dddd")
	second := key("2001:db8:1:2:1111:2222:3333:4444")
	neighbour := key("2001:db8:1:3::1")

	if first != second {
		t.Errorf("addresses in one /64 got different keys: %q and %q", first, second)
	}
	if first == neighbour {
		t.Errorf("addresses in different /64s shared the key %q", first)
	}
}
