package auditexport_test

// The exported address of a security signal (ADR-0058 E7.4, issue 2432):
// OCSF src_endpoint.ip of an access.* signal carries the /24 or /48 by
// default and the full key when the platform administrator switched full
// addresses on, for both address families; a signal that is not access.*
// carries no address in any format; the elitea envelope never carries the
// field (its schema has none).

import (
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
)

// addressedEvent is a refused request of signalType whose ledger row holds
// clientKey, exported at the setting full.
func addressedEvent(signalType, disposition, clientKey string, full bool) auditexport.Event {
	project := objectids.ProjectIDFromTestNumber(7)
	category, _, _ := strings.Cut(signalType, ".")
	return auditexport.Event{
		Schema: auditexport.SchemaVersion, EventID: "0192f0c1-7b6e-7c3a-8f00-000000000001",
		Time:   time.Date(2026, 12, 5, 9, 30, 0, 0, time.UTC).Format(time.RFC3339Nano),
		Source: auditexport.SourceSecuritySignal, EventType: "security_signal." + signalType,
		Tenant: auditexport.Tenant{ProjectID: &project},
		Actor:  auditexport.Actor{Type: "user", ID: "5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47", Role: "subject"},
		Action: signalType, Outcome: auditexport.OutcomeDeny, Details: map[string]any{},
		Signal: &auditexport.Signal{
			Type: signalType, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: category,
			Severity: "low", DefaultSeverity: "low", Disposition: disposition,
			API:           "/api/v2/projects/{projectID}/applications",
			ClientAddress: securitysignal.ExportClientAddress(signalType, clientKey, full),
		},
	}
}

func mappedIP(t *testing.T, e auditexport.Event) (class int, ip string) {
	t.Helper()
	class, ip, _ = mappedEndpoint(t, e)
	return class, ip
}

// mappedEndpoint is the OCSF class, src_endpoint.ip and
// unmapped.src_endpoint.prefix of e.
func mappedEndpoint(t *testing.T, e auditexport.Event) (class int, ip, prefix string) {
	t.Helper()
	out, err := ocsf.Map(e, securitysignal.Builtin())
	if err != nil {
		t.Fatalf("Map: %v", err)
	}
	if out.SrcEndpoint != nil {
		ip = out.SrcEndpoint.IP
	}
	if m, ok := out.Unmapped["src_endpoint"].(map[string]any); ok {
		prefix, _ = m["prefix"].(string)
	}
	return out.ClassUID, ip, prefix
}

// OCSF ip is an IP address, never a prefix (review finding): a truncated
// address is exported as its network address, with the prefix beside it in
// unmapped.src_endpoint.prefix.
func TestOCSFSourceEndpointCarriesTheExportedAddress(t *testing.T) {
	cases := []struct {
		key                       string
		truncatedIP, truncatedPfx string
		fullIP, fullPfx           string
	}{
		{"203.0.113.9", "203.0.113.0", "203.0.113.0/24", "203.0.113.9", ""},
		{"2001:db8:1:2::/64", "2001:db8:1::", "2001:db8:1::/48", "2001:db8:1:2::", "2001:db8:1:2::/64"},
		{"::ffff:198.51.100.7", "198.51.100.0", "198.51.100.0/24", "198.51.100.7", ""},
	}
	for _, c := range cases {
		for _, full := range []bool{false, true} {
			wantIP, wantPfx := c.truncatedIP, c.truncatedPfx
			if full {
				wantIP, wantPfx = c.fullIP, c.fullPfx
			}
			class, ip, prefix := mappedEndpoint(t, addressedEvent("access.authz_denied", "rejected", c.key, full))
			if class != ocsf.ClassAPIActivity || ip != wantIP || prefix != wantPfx {
				t.Errorf("%s full=%v: class %d ip %q prefix %q, want API Activity with ip %q prefix %q",
					c.key, full, class, ip, prefix, wantIP, wantPfx)
			}
			if _, err := netip.ParseAddr(ip); err != nil {
				t.Errorf("%s full=%v: src_endpoint.ip %q is not an IP address: %v", c.key, full, ip, err)
			}
		}
	}
}

// A signal that is not access.* carries no address in any format, even
// when the event was given one.
func TestOnlyAccessSignalsCarryAnAddressInAnyFormat(t *testing.T) {
	for _, full := range []bool{false, true} {
		e := addressedEvent("resource.rate_limited", "throttled", "203.0.113.9", full)
		if e.Signal.ClientAddress != "" {
			t.Fatalf("ExportClientAddress gave %q to a resource signal", e.Signal.ClientAddress)
		}
		// Even a caller that sets the field does not get it exported.
		e.Signal.ClientAddress = "203.0.113.0/24"
		if _, ip := mappedIP(t, e); ip != "" {
			t.Errorf("full=%v: resource.rate_limited exported ip %q", full, ip)
		}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "203.0.113") {
			t.Errorf("the elitea envelope holds an address: %s", raw)
		}
	}
	// The elitea envelope of an access.* signal holds none either.
	raw, err := json.Marshal(addressedEvent("access.authz_denied", "rejected", "203.0.113.9", true))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "203.0.113") {
		t.Errorf("the elitea envelope of an access.* signal holds an address: %s", raw)
	}
}
