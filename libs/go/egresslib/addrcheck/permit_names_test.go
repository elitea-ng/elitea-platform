package addrcheck

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
)

// NamesAddress is what tells a port refusal from an address refusal
// (ADR-0058 E3.4's reason table): an address an entry names on another
// port, in either IPv4 form.
func TestPermitSetNamesAddressOnAnyPort(t *testing.T) {
	allowlist, err := egresslib.Parse([]string{"10.9.9.9:8443", "192.168.4.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	permits := PrivatePermits(allowlist)
	for ip, want := range map[string]bool{
		"10.9.9.9": true, "::ffff:10.9.9.9": true, "192.168.4.20": true,
		"10.9.9.8": false, "169.254.169.254": false,
	} {
		if got := permits.NamesAddress(net.ParseIP(ip)); got != want {
			t.Errorf("NamesAddress(%s) = %v, want %v", ip, got, want)
		}
	}
	if PermitSet(nil).NamesAddress(net.ParseIP("10.9.9.9")) {
		t.Error("an empty set names an address")
	}
}

type countResolver int

func (n countResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	out := make([]net.IPAddr, int(n))
	for i := range out {
		out[i] = net.IPAddr{IP: net.IPv4(93, 184, 216, byte(i))}
	}
	return out, nil
}

// A resolution with too many addresses is a typed error with the text
// Resolve has always returned.
func TestResolveTooManyAddressesIsTyped(t *testing.T) {
	_, err := Resolve(context.Background(), countResolver(MaxResolvedAddresses+1), "many.example")
	var tooMany *TooManyAddressesError
	if !errors.As(err, &tooMany) || tooMany.Count != MaxResolvedAddresses+1 {
		t.Fatalf("err = %v, want a TooManyAddressesError", err)
	}
	if want := "addresses returned, more than"; !strings.Contains(err.Error(), want) {
		t.Fatalf("text %q lost %q", err.Error(), want)
	}
}
