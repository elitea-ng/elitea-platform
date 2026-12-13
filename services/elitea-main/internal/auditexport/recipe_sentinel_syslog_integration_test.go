package auditexport_test

// The Microsoft Sentinel recipe, the syslog CEF path (ADR-0058 E4.11,
// issue 2398), against the syslog-ng container of the audit-export-syslog
// job in .github/workflows/ci-go.yml (E4.5, the same container and the same
// ELITEA_TEST_SYSLOG_* variables as syslog_integration_test.go; without it
// the test skips, and scripts/go/declared-skips.txt declares that). The
// page's `recipe-config` syslog block is loaded and checked the way boot
// does, and the CEF events it sends are parsed by syslog-ng; each parsed
// header field and extension is compared with the page's "Mapping to
// CommonSecurityLog" table, row by row.

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
)

// The header rows of the page's table and the syslog-ng field each one is.
var cefHeaderFields = map[string]string{
	"Device Vendor":  "cef.vendor",
	"Device Product": "cef.product",
	"Device Version": "cef.device_version",
	"Signature ID":   "cef.class",
	"Name":           "cef.name",
	"Severity":       "cef.severity",
}

var mappingRowRe = regexp.MustCompile("^\\| (`?)([A-Za-z0-9 ]+)`? \\| `([A-Za-z0-9]+)` \\| (.*) \\|$")

// sentinelMapping is the page's mapping table: CEF key (or header field)
// to the syslog-ng field that holds it.
func sentinelMapping(t *testing.T) map[string]string {
	t.Helper()
	text := pageText(t, sentinelPage)
	start := strings.Index(text, "### Mapping to CommonSecurityLog")
	if start < 0 {
		t.Fatal("the page has no CommonSecurityLog mapping")
	}
	section := text[start:]
	if end := strings.Index(section[4:], "\n#"); end >= 0 {
		section = section[:end+4]
	}
	out := map[string]string{}
	for _, line := range strings.Split(section, "\n") {
		m := mappingRowRe.FindStringSubmatch(line)
		if m == nil || m[2] == "CEF" {
			continue
		}
		key := m[2]
		if m[1] == "`" {
			out[key] = "cef.ext." + key
			continue
		}
		field, ok := cefHeaderFields[key]
		if !ok {
			t.Fatalf("the mapping names the header field %q, which CEF has not", key)
		}
		out[key] = field
	}
	if len(out) < 10 {
		t.Fatalf("the mapping has %d rows", len(out))
	}
	return out
}

// want is the value the writer puts in each mapped key for e: the
// documented mapping, written out from the envelope.
func wantCEF(e auditexport.Event) map[string]string {
	sev := map[string]string{"critical": "10", "high": "8", "medium": "5", "low": "3", "info": "1"}
	return map[string]string{
		"Device Vendor": "Elitea", "Device Product": "Elitea AI", "Device Version": auditexport.SchemaVersion,
		"Signature ID": e.EventType, "Name": e.Signal.Type, "Severity": sev[e.Signal.Severity],
		"externalId": e.EventID, "cat": e.Signal.Category, "act": e.Action, "outcome": e.Outcome, "suid": e.Actor.ID,
		"reason": e.Signal.Disposition, "request": e.Signal.API,
		"cn1": strconv.FormatInt(*e.Tenant.ProjectID, 10), "cn2": strconv.FormatInt(*e.DeliverySeq, 10), "cs3": e.Chain.Partition,
	}
}

func TestSyslogNGParsesTheSentinelCEFMapping(t *testing.T) {
	b := block(t, sentinelPage, "values.yaml (Microsoft Sentinel, syslog CEF)")
	rig := auditexport.RecipeSyslogSinkForTest(t, b.entryJSON(t))
	if rig.Options.ReplayWindow < rig.Options.UserTimeout || rig.Options.ReplayWindow == 0 {
		t.Fatalf("replay window %s", rig.Options.ReplayWindow)
	}
	base := int(time.Now().UnixNano() % 1_000_000)
	events := recipeEvents(t, 4)
	for i := range events {
		// Unique per run: the container's records file outlives a test.
		n := base*10 + i
		events[i] = signalOf(t, events[i].Signal.Type, n)
		seq := int64(n)
		events[i].DeliverySeq = &seq
		events[i].Signal.Disposition = "refused"
		events[i].Signal.API = "/api/v2/elitea_core/applications/{project_id}"
	}
	if err := rig.Sink.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.EventID
	}
	got := rig.WaitFor(t, ids)
	mapping := sentinelMapping(t)
	for _, e := range events {
		recs := got[e.EventID]
		if len(recs) != 1 {
			t.Fatalf("event %s has %d records", e.EventID, len(recs))
		}
		rec := recs[0]
		want := wantCEF(e)
		for key, field := range mapping {
			w, documented := want[key]
			if !documented {
				t.Fatalf("the page maps %s, which this test has no expected value for", key)
			}
			if g := unescapeCEF(rec[field]); g != w {
				t.Errorf("event %s: %s (%s) parsed as %q, want %q", e.EventID, key, field, g, w)
			}
		}
		for _, label := range [][2]string{{"cn1Label", "projectId"}, {"cn2Label", "deliverySeq"}, {"cs3Label", "chainPartition"}} {
			if rec["cef.ext."+label[0]] != label[1] {
				t.Errorf("event %s: %s is %q, want %q", e.EventID, label[0], rec["cef.ext."+label[0]], label[1])
			}
		}
	}
}

// unescapeCEF reads the escapes the CEF writer writes in an extension
// value (syslog-ng's kv-parser keeps them).
func unescapeCEF(v string) string {
	return strings.NewReplacer(`\=`, "=", `\\`, `\`, `\n`, "\n", `\r`, "\r").Replace(v)
}
