package securitysignal

// The decoder's half of the author claim (ADR-0058 E1.18b, #2652): which
// gateway signals may carry a provenance, and which are claims.

import (
	"strings"
	"testing"
)

func TestDecodeTheSelfSuppliedClaim(t *testing.T) {
	const id = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a61"
	base := `{"v":1,"event_id":"` + id + `","type":"TYPE","disposition":"blocked","user_id":7,"project_id":42,"time":"2026-12-05T10:00:00Z","origin":"ORIGIN"LABELSPROV}`
	body := func(typ, origin, labels, prov string) string {
		r := strings.NewReplacer("TYPE", typ, "ORIGIN", origin, "LABELS", labels, "PROV", prov)
		return r.Replace(base)
	}
	const claim = `,"provenance":{"kind":"attachment","source_record_id":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b","self_supplied":true}`
	const plain = `,"provenance":{"kind":"attachment","source_record_id":"812"}`
	const selfLabel = `,"labels":["found_in:self_supplied","origin:server"]`
	const bothLabels = `,"labels":["found_in:self_supplied","found_in:user_turn","origin:server"]`
	for _, c := range []struct {
		name, typ, origin, labels, prov string
		claim, ok                       bool
	}{
		{"a server jailbreak with the claim", TypeJailbreak, "server", selfLabel, claim, true, true},
		{"a reconciled jailbreak: the label alone", TypeJailbreak, "server", selfLabel, "", true, true},
		{"typed text decides: no claim", TypeJailbreak, "server", bothLabels, "", false, true},
		{"a plain jailbreak", TypeJailbreak, "server", "", "", false, true},
		{"a jailbreak with an injection's provenance", TypeJailbreak, "server", selfLabel, plain, false, false},
		{"a client jailbreak with the claim", TypeJailbreak, "client", selfLabel, claim, false, false},
		{"an injection with the claim", TypePromptInjection, "server", "", claim, false, false},
		{"an injection with a uuid record", TypePromptInjection, "server", "", strings.Replace(claim, `,"self_supplied":true`, "", 1), false, true},
	} {
		in, err := DecodeGatewaySignal(GatewaySignalSubject(c.typ), id, []byte(body(c.typ, c.origin, c.labels, c.prov)))
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
			continue
		}
		if err == nil && in.authorClaim != c.claim {
			t.Errorf("%s: claim %v, want %v", c.name, in.authorClaim, c.claim)
		}
	}
}

func TestAuthorClaimReasonsAreExportedAtZero(t *testing.T) {
	series := scrapeSeries(t, writeText(t, NewSignalMetrics(nil)))[MetricAuthorClaimRefused]
	for _, r := range AuthorClaimReasons {
		if v, ok := series[`reason="`+r+`"`]; !ok || v != 0 {
			t.Errorf("reason %s: %v %v", r, v, ok)
		}
	}
}
