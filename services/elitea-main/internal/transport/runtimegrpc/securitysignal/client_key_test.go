package securitysignal

import (
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// The report service accepts exactly the client key forms Main's own
// pre-authentication aggregation stores (the key level and the prefix
// level, #2630), canonical only (#2363). A /48 used to be refused; it is now
// the IPv6 prefix level.
func TestValidClientKeyForms(t *testing.T) {
	for key, want := range map[string]bool{
		"203.0.113.9":       true,
		"203.0.113.0/24":    true,
		"2001:db8:1:2::/64": true,
		"2001:db8:1::/48":   true,
		"2001:db8::/48":     true,

		"203.0.113.9/24":         false, // host bits set
		"203.0.113.0/16":         false,
		"203.0.0.0/16":           false,
		"203.0.113.0/32":         false,
		"203.0.113.9/32":         false,
		"2001:db8::/56":          false,
		"2001:db8::/32":          false,
		"2001:db8:1:2::1/64":     false, // host bits set
		"2001:db8:1::1/48":       false,
		"2001:DB8:1::/48":        false, // not canonical
		"2001:0db8:1::/48":       false,
		"2001:db8::1":            false, // a full IPv6 address
		"::ffff:203.0.113.0/120": false, // IPv4-mapped
		"::ffff:203.0.113.9":     false,
		"203.0.113.009":          false,
		"alice@example.com":      false,
		"":                       false,
	} {
		if got := validClientKey(key); got != want {
			t.Errorf("validClientKey(%q) = %v, want %v", key, got, want)
		}
	}
}

// Byte-identical: the forms Main's aggregation writes for both levels are
// accepted as they are, so a reporter that folds with the same rule sends
// the same text Main itself would store.
func TestTheAggregationFormsPassTheReportService(t *testing.T) {
	for _, address := range []string{"203.0.113.7", "198.51.100.200", "2001:db8:1:2:3:4:5:6", "2001:db8:ffff:abcd::9", "::ffff:192.0.2.1"} {
		levels, ok := browserapp.ClientKeyLevelsOf(address)
		if !ok {
			t.Fatalf("%s has no levels", address)
		}
		if !validClientKey(levels.Key) || !validClientKey(levels.Prefix) {
			t.Fatalf("%s: key %q prefix %q refused", address, levels.Key, levels.Prefix)
		}
	}
}

// Through Report: a prefix-level key on an access.* type reaches the
// ingester as sent; on any other type it is still refused.
func TestAPrefixClientKeyThroughReport(t *testing.T) {
	ingester := &recorder{}
	server, _ := newServer(t, ingester)
	v4, v6 := valid(), valid()
	v4.ClientKey, v4.Count, v4.FirstSeenUnixMs = "203.0.113.0/24", 9, now.Add(-2*time.Minute).UnixMilli()
	v6.EventId, v6.ClientKey = eventID(9), "2001:db8:1::/48"
	if _, err := server.Report(peerContext(caller), request(v4, v6)); err != nil {
		t.Fatal(err)
	}
	if got := ingester.batches[0]; got[0].ClientKey != "203.0.113.0/24" || got[0].Count != 9 || got[1].ClientKey != "2001:db8:1::/48" {
		t.Fatalf("batch %+v", got)
	}
	host := valid()
	host.Type, host.Disposition, host.ClientKey = "egress.host_refused", "blocked", "203.0.113.0/24"
	if _, err := server.Report(peerContext(caller), request(host)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a prefix key on egress.host_refused: %v", err)
	}
}
