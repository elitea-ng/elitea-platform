package browserauth

import (
	"net/netip"
	"testing"
)

func TestClientKeyLevelsGivesTheKeyAndThePrefixAbove(t *testing.T) {
	for raw, want := range map[string]ClientKeys{
		"203.0.113.7":            {Key: "203.0.113.7", Prefix: "203.0.113.0/24"},
		"::ffff:203.0.113.7":     {Key: "203.0.113.7", Prefix: "203.0.113.0/24"},
		"2001:db8:1:2:3:4:5:6":   {Key: "2001:db8:1:2::/64", Prefix: "2001:db8:1::/48"},
		"2001:db8:1:ffff::1":     {Key: "2001:db8:1:ffff::/64", Prefix: "2001:db8:1::/48"},
		"2001:db8:1:2::1%eth0":   {Key: "2001:db8:1:2::/64", Prefix: "2001:db8:1::/48"},
		"198.51.100.255":         {Key: "198.51.100.255", Prefix: "198.51.100.0/24"},
		"::ffff:198.51.100.0":    {Key: "198.51.100.0", Prefix: "198.51.100.0/24"},
		"2001:db8:abcd:12::beef": {Key: "2001:db8:abcd:12::/64", Prefix: "2001:db8:abcd::/48"},
	} {
		if got := ClientKeyLevels(netip.MustParseAddr(raw)); got != want {
			t.Errorf("ClientKeyLevels(%s) = %+v, want %+v", raw, got, want)
		}
	}
}

func TestClientKeyLevelsOfReadsTheTextForms(t *testing.T) {
	for raw, want := range map[string]ClientKeys{
		// The key forms AttemptClientKey writes.
		"203.0.113.7":       {Key: "203.0.113.7", Prefix: "203.0.113.0/24"},
		"2001:db8:1:2::/64": {Key: "2001:db8:1:2::/64", Prefix: "2001:db8:1::/48"},
		// An IPv4-mapped address keys as the IPv4 address it is.
		"::ffff:203.0.113.7": {Key: "203.0.113.7", Prefix: "203.0.113.0/24"},
		// A full IPv6 address keys as its /64.
		"2001:db8:1:2::9": {Key: "2001:db8:1:2::/64", Prefix: "2001:db8:1::/48"},
		// The upper level itself.
		"203.0.113.0/24":         {Key: "203.0.113.0/24", Prefix: "203.0.113.0/24"},
		"2001:db8:1::/48":        {Key: "2001:db8:1::/48", Prefix: "2001:db8:1::/48"},
		"::ffff:203.0.113.0/120": {Key: "203.0.113.0/24", Prefix: "203.0.113.0/24"},
		// Between the levels: the prefix is the lower key.
		"203.0.113.4/30":     {Key: "203.0.113.4/30", Prefix: "203.0.113.0/24"},
		"2001:db8:1:ff::/56": {Key: "2001:db8:1::/56", Prefix: "2001:db8:1::/48"},
		// Longer than the /64: keyed as the /64.
		"2001:db8:1:2::/80": {Key: "2001:db8:1:2::/64", Prefix: "2001:db8:1::/48"},
	} {
		got, ok := ClientKeyLevelsOf(raw)
		if !ok || got != want {
			t.Errorf("ClientKeyLevelsOf(%q) = %+v %v, want %+v", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", " 203.0.113.7", "203.0.113.0/16", "2001:db8::/32", "fe80::1%eth0", "not-an-address", "203.0.113.7:443"} {
		if got, ok := ClientKeyLevelsOf(raw); ok {
			t.Errorf("ClientKeyLevelsOf(%q) = %+v, want refused", raw, got)
		}
	}
}
