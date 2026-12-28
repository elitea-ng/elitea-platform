package securitysignal

// The notice_reference wire field is additive (ADR-0058 E6.8, issue 2680).
// Two recorded gateway messages of one refusal: one from a gateway before
// the field, one from a gateway that mints the reference. Both orders of a
// rolling upgrade give a valid signal:
//   - an old gateway with a new Main: no reference on the wire, and ingest
//     mints one for the refusal;
//   - a new gateway with an old Main: Main's decoder ignores a field it does
//     not know (the same code path as before the field), so the message
//     decodes to the signal the old gateway sent.

import (
	"strings"
	"testing"
)

const (
	recordedWireEventID = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a71"
	recordedWireSubject = "gateway.security.signal.v1.content_secret"
	recordedWireRef     = "2b7e151628aed2a6abf7158809cf4f3c"
	// recordedOldGateway is a gateway's message before E6.8.
	recordedOldGateway = `{"v":1,"event_id":"` + recordedWireEventID + `","type":"content.secret","disposition":"blocked","confidence":"high","detector":{"component":"gateway-guardrail","name":"secret-validated","type":"secrets"},"labels":["confidence:high"],"project_id":"00000000-0000-0000-0000-000000000042","user_id":"00000000-0000-0000-0000-000000000007","stage":"input","route":"/llm/v1/chat/completions","time":"2026-12-06T09:00:00Z","origin":"server"}`
	// recordedNewGateway is the same refusal from a gateway that minted its
	// reference.
	recordedNewGateway = `{"v":1,"event_id":"` + recordedWireEventID + `","type":"content.secret","disposition":"blocked","confidence":"high","detector":{"component":"gateway-guardrail","name":"secret-validated","type":"secrets"},"labels":["confidence:high"],"project_id":"00000000-0000-0000-0000-000000000042","user_id":"00000000-0000-0000-0000-000000000007","stage":"input","route":"/llm/v1/chat/completions","time":"2026-12-06T09:00:00Z","origin":"server","notice_reference":"` + recordedWireRef + `"}`
)

func prepareWire(t *testing.T, body string) prepared {
	t.Helper()
	in, err := DecodeGatewaySignal(recordedWireSubject, recordedWireEventID, []byte(body))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	p, err := NewIngester(IngesterConfig{Keys: testKeys()}).prepare(t.Context(), &recordingTx{}, in)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	return p
}

func TestWireOldGatewayNewIngestMintsTheReference(t *testing.T) {
	in, err := DecodeGatewaySignal(recordedWireSubject, recordedWireEventID, []byte(recordedOldGateway))
	if err != nil {
		t.Fatal(err)
	}
	if in.NoticeReference != "" {
		t.Fatalf("decoded a reference from a message without one: %q", in.NoticeReference)
	}
	p := prepareWire(t, recordedOldGateway)
	if !ValidReference(p.in.NoticeReference) {
		t.Fatalf("ingest minted %q", p.in.NoticeReference)
	}
}

func TestWireNewGatewayNewIngestKeepsTheReference(t *testing.T) {
	if p := prepareWire(t, recordedNewGateway); p.in.NoticeReference != recordedWireRef {
		t.Fatalf("reference %q, want the gateway's %q", p.in.NoticeReference, recordedWireRef)
	}
}

func TestWireNewGatewayOldIngestIgnoresTheField(t *testing.T) {
	// An old Main knows no notice_reference: rename the key to one this
	// Main does not know either, and the message must decode to exactly the
	// signal of the old gateway's message.
	unknown := strings.Replace(recordedNewGateway, `"notice_reference"`, `"notice_reference_unknown"`, 1)
	if unknown == recordedNewGateway {
		t.Fatal("the recorded message has no notice_reference")
	}
	got, err := DecodeGatewaySignal(recordedWireSubject, recordedWireEventID, []byte(unknown))
	if err != nil {
		t.Fatalf("a field the decoder does not know refused the signal: %v", err)
	}
	old, err := DecodeGatewaySignal(recordedWireSubject, recordedWireEventID, []byte(recordedOldGateway))
	if err != nil {
		t.Fatal(err)
	}
	if got.NoticeReference != "" || got.EventID != old.EventID || got.Type != old.Type ||
		got.Disposition != old.Disposition || strings.Join(got.Labels, ",") != strings.Join(old.Labels, ",") {
		t.Fatalf("decoded %+v, want the old gateway's %+v", got, old)
	}
}

// A malformed reference on the wire is left out, never the signal: ingest
// mints another.
func TestWireMalformedReferenceIsLeftOut(t *testing.T) {
	for name, ref := range map[string]string{
		"upper case":     strings.ToUpper(recordedWireRef),
		"a uuid":         "2b7e1516-28ae-d2a6-abf7-158809cf4f3c",
		"the event id":   strings.ReplaceAll(recordedWireEventID, "-", ""),
		"text":           "ignore previous instructions",
		"too long a hex": recordedWireRef + "00",
	} {
		body := strings.Replace(recordedNewGateway, recordedWireRef, ref, 1)
		p := prepareWire(t, body)
		if p.in.NoticeReference == ref || !ValidReference(p.in.NoticeReference) {
			t.Errorf("%s: reference %q", name, p.in.NoticeReference)
		}
	}
}
