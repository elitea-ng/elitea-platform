package securitysignal

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestExportedAddress(t *testing.T) {
	cases := []struct {
		key             string
		truncated, full string
	}{
		// IPv4: the address, a /24 already, a /32 prefix.
		{"192.0.2.77", "192.0.2.0/24", "192.0.2.77"},
		{"192.0.2.0/24", "192.0.2.0/24", "192.0.2.0/24"},
		{"192.0.2.77/32", "192.0.2.0/24", "192.0.2.77"},
		// IPv6: the limiter's /64, a full address, a /48 already.
		{"2001:db8:1:2::/64", "2001:db8:1::/48", "2001:db8:1:2::/64"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1::/48", "2001:db8:1:2:3:4:5:6"},
		{"2001:db8:1::/48", "2001:db8:1::/48", "2001:db8:1::/48"},
		// An IPv4-mapped IPv6 address is unmapped first.
		{"::ffff:198.51.100.7", "198.51.100.0/24", "198.51.100.7"},
		{"::ffff:198.51.100.7/128", "198.51.100.0/24", "198.51.100.7"},
		// A prefix wider than the target is never widened to fit.
		{"10.1.0.0/16", "", "10.1.0.0/16"},
		{"2001:db8::/32", "", "2001:db8::/32"},
		// Unparsable keys.
		{"", "", ""},
		{"unknown", "", ""},
		{"192.0.2.300", "", ""},
		{" 192.0.2.1", "", ""},
		{"fe80::1%eth0", "", ""},
		{"192.0.2.1/33", "", ""},
	}
	for _, c := range cases {
		if got := ExportedAddress(c.key, false); got != c.truncated {
			t.Errorf("ExportedAddress(%q, false) = %q, want %q", c.key, got, c.truncated)
		}
		if got := ExportedAddress(c.key, true); got != c.full {
			t.Errorf("ExportedAddress(%q, true) = %q, want %q", c.key, got, c.full)
		}
	}
}

// Only an access.* signal carries an address, whatever the setting.
func TestOnlyAccessSignalsCarryAnAddress(t *testing.T) {
	for _, full := range []bool{false, true} {
		if got := ExportClientAddress("access.authz_denied", "203.0.113.9", full); got == "" {
			t.Errorf("access.authz_denied full=%v carries no address", full)
		}
		for _, typ := range []string{"content.prompt_injection", "platform.sink_changed", "derived.authn_burst", "resource.rate_limited"} {
			if got := ExportClientAddress(typ, "203.0.113.9", full); got != "" {
				t.Errorf("%s full=%v carries %q", typ, full, got)
			}
		}
	}
}

// Truncation is idempotent and never widens: the result of a truncation is
// final, a truncated key truncates to itself, and its prefix is never
// shorter than the target.
func TestTruncationIsIdempotentAndNeverWidens(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		var b16 [16]byte
		for i := range b16 {
			b16[i] = byte(r.UintN(256))
		}
		var b4 [4]byte
		copy(b4[:], b16[:4])
		for _, key := range []string{
			netip.AddrFrom4(b4).String(),
			netip.AddrFrom16(b16).String(),
			netip.PrefixFrom(netip.AddrFrom16(b16), 64).Masked().String(),
			netip.PrefixFrom(netip.AddrFrom4(b4), 24).Masked().String(),
		} {
			got, ok := TruncatedClientKey(key)
			if !ok {
				t.Fatalf("%s did not truncate", key)
			}
			if again, _ := TruncatedClientKey(got); again != got || !IsTruncatedClientKey(got) {
				t.Fatalf("%s -> %s -> %s: not idempotent", key, got, again)
			}
			p := netip.MustParsePrefix(got)
			if want := map[bool]int{true: TruncatedIPv4Bits, false: TruncatedIPv6Bits}[p.Addr().Is4()]; p.Bits() != want {
				t.Fatalf("%s -> %s: %d bits", key, got, p.Bits())
			}
		}
	}
}

// The SQL pattern that keeps a truncated key out of the sweep agrees with
// IsTruncatedClientKey: on every truncated form, and on the forms that look
// close but are not final (host bits set, leading zeros, other lengths).
func TestTruncatedPatternAgreesWithTheGoForm(t *testing.T) {
	re := regexp.MustCompile(truncatedClientKeyPattern)
	r := rand.New(rand.NewPCG(3, 4))
	var keys []string
	for range 2000 {
		var b16 [16]byte
		for i := range b16 {
			b16[i] = byte(r.UintN(256))
		}
		// Many zero hextets, so the :: compression lands in every place.
		for i := range b16 {
			if r.UintN(3) == 0 {
				b16[i] = 0
			}
		}
		var b4 [4]byte
		copy(b4[:], b16[:4])
		v4, v6 := netip.AddrFrom4(b4), netip.AddrFrom16(b16)
		keys = append(keys, v4.String(), v6.String(),
			netip.PrefixFrom(v4, 24).Masked().String(), netip.PrefixFrom(v6, 48).Masked().String(),
			netip.PrefixFrom(v4, 24).String(), netip.PrefixFrom(v6, 48).String(),
			netip.PrefixFrom(v6, 64).Masked().String(), netip.PrefixFrom(v4, 16).Masked().String())
	}
	keys = append(keys, "010.0.0.0/24", "10.0.0.0/24", "0.0.0.0/24", "::/48", "0:0:1::/48", "2001:0db8:1::/48",
		"2001:db8:1::/48", "2001:db8:1:2::/48", "1.2.3.4/24", "unknown", "")
	for _, k := range keys {
		if got, want := re.MatchString(k), IsTruncatedClientKey(k); got != want {
			t.Errorf("%q: pattern %v, Go form %v", k, got, want)
		}
	}
}

// The migration's partial index has the sweeper's predicate, so the
// planner can use it.
func TestTheSweepIndexHasTheSweepPredicate(t *testing.T) {
	raw, err := os.ReadFile("../../migrations/shared/0311_security_signal_address_sweep.sql")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("WHERE %s;", addressPendingPredicate)
	if !strings.Contains(string(raw), want) {
		t.Fatalf("0311 does not hold the predicate\n%s", want)
	}
}

// The upgrade note's CONCURRENTLY statement builds the same index, so the
// migration finds it (review finding: large ledgers pre-create it).
func TestTheUpgradeNoteBuildsTheSameIndex(t *testing.T) {
	raw, err := os.ReadFile("../../../../docs/upgrading/2026-12-05-2432-address-truncation.md")
	if err != nil {
		t.Fatal(err)
	}
	note := strings.Join(strings.Fields(string(raw)), " ")
	want := strings.Join(strings.Fields("CREATE INDEX CONCURRENTLY IF NOT EXISTS security_signals_address_pending "+
		"ON elitea_runtime.security_signals (recorded_at) INCLUDE (partition, epoch) WHERE "+addressPendingPredicate+";"), " ")
	if !strings.Contains(note, want) {
		t.Fatalf("the upgrade note does not hold the index statement\n%s", want)
	}
}
