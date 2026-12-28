package securitysignal

// The gateway wire's client key (ADR-0058 E2.4c, #2362) and egress
// destination (E3.5b, #2374): an edge identity refusal names the refused
// socket peer, kept on access.* only; an egress refusal names its
// destination in provenance.url_host, kind egress, and nothing else.

import (
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const edgeEventID = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a91"

func TestDecodeGatewayEdgeRefusalKeepsItsClientKey(t *testing.T) {
	body := `{"v":1,"event_id":"` + edgeEventID + `","type":"access.authn_failed","disposition":"rejected","labels":["plane:gateway_http","reason:signature_invalid"],"route":"/llm/v1/chat/completions","time":"2026-12-04T10:11:12Z","origin":"server","count":10000,"last_seen":"2026-12-04T10:11:12.9Z","client_key":"10.1.2.3"}`
	in, err := DecodeGatewaySignal(GatewayRoutedSubject("access.authn_failed"), edgeEventID, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if in.ClientKey != "10.1.2.3" || in.aggregated == nil || in.aggregated.count != 10000 || in.Actor.Type != "unknown" || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) {
		t.Fatalf("decoded %+v", in)
	}
}

func TestDecodeGatewaySignalLeavesAClientKeyOffANonAccessType(t *testing.T) {
	body := `{"v":1,"event_id":"` + edgeEventID + `","type":"resource.rate_limited","disposition":"throttled","time":"2026-12-04T10:11:12Z","origin":"server","client_key":"10.1.2.3"}`
	in, err := DecodeGatewaySignal(GatewayRoutedSubject("resource.rate_limited"), edgeEventID, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if in.ClientKey != "" {
		t.Fatalf("a resource.* signal kept the client key %q", in.ClientKey)
	}
}

func TestDecodeGatewaySignalRefusesADestinationOutsideAnEgressRefusal(t *testing.T) {
	for name, c := range map[string]struct{ typ, prov string }{
		"url_host on an injection":     {"content.prompt_injection", `{"kind":"attachment","url_host":"llm.example.com:443"}`},
		"a kind on an egress refusal":  {"egress.host_refused", `{"kind":"tool_result","url_host":"llm.example.com:443"}`},
		"content on an egress refusal": {"egress.host_refused", `{"url_host":"llm.example.com:443","toolkit":"x"}`},
		"no host on an egress refusal": {"egress.host_refused", `{"document_id":"812"}`},
	} {
		body := `{"v":1,"event_id":"` + edgeEventID + `","type":"` + c.typ + `","disposition":"blocked","time":"2026-12-04T10:11:12Z","origin":"server","provenance":` + c.prov + `}`
		if _, err := DecodeGatewaySignal(GatewayRoutedSubject(c.typ), edgeEventID, []byte(body)); !errors.Is(err, ErrNotDecodable) {
			t.Errorf("%s: err %v, want ErrNotDecodable", name, err)
		}
	}
}
