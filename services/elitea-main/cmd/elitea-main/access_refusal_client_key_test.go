package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	scimapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/scim"
)

func TestAccessRefusalClientKeyTrustsOnlyTheProxyList(t *testing.T) {
	resolver, err := scimapi.NewClientAddressResolver([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	key := accessRefusalClientKey(resolver)
	request := func(peer, forwarded string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/x", nil)
		r.RemoteAddr = peer
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		return r
	}
	cases := []struct {
		name, peer, forwarded, want string
		ok                          bool
	}{
		{"direct IPv4 caller", "203.0.113.7:5000", "", "203.0.113.7", true},
		{"a direct caller's own header is ignored", "203.0.113.7:5000", "198.51.100.1", "203.0.113.7", true},
		{"through a trusted proxy", "10.1.2.3:5000", "198.51.100.1", "198.51.100.1", true},
		{"IPv6 is its /64", "[2001:db8:1:2:3:4:5:6]:5000", "", "2001:db8:1:2::/64", true},
		{"a trusted proxy with no forwarded header", "10.1.2.3:5000", "", "", false},
		{"an unparsable forwarded header", "10.1.2.3:5000", "not-an-address", "", false},
	}
	for _, tc := range cases {
		got, ok := key(request(tc.peer, tc.forwarded))
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: %q %v, want %q %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}

	unconfigured, err := scimapi.NewClientAddressResolver(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := accessRefusalClientKey(unconfigured)(request("203.0.113.7:5000", "")); ok || got != "" {
		t.Fatalf("no trusted proxy list recorded %q", got)
	}
	var none *scimapi.ClientAddressResolver
	if accessRefusalClientKey(none) != nil {
		t.Fatal("a nil resolver must give a nil key function")
	}
}
