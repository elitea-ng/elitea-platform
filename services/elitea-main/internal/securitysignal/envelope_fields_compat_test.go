package securitysignal

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// compatEntry is a full ledger entry with none of the fields #2366 added.
func compatEntry() Entry {
	return Entry{
		EventID: "0192f0c1-7b6e-7c3a-8f00-000000000042", Time: time.Date(2026, 12, 4, 9, 0, 0, 123456000, time.UTC),
		ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), Actor: Actor{Type: "agent", ID: "42", Role: "subject"},
		Target:      &Target{Type: "application", ID: "42", ReleaseID: "7"},
		Correlation: &Correlation{CorrelationID: "exec-1", ConversationID: "0192f0c1-7b6e-7c3a-8f00-000000000043"},
		Signal: Signal{
			Type: "access.credential_denied", TaxonomyVersion: "1.3.0", Category: "access", Severity: SeverityMedium,
			DefaultSeverity: SeverityMedium, Disposition: DispositionRejected, Attribution: AttributionResolved,
			Labels: []string{"audit_event:x"}, Origin: OriginServer,
		},
	}
}

// compatCanonical is the chained form of compatEntry as the ledger wrote it
// before signal.api and signal.src_endpoint existed (the same bytes on
// origin/main at 1670e0fa5), in the form the ledger wrote before the switch to
// GUIDs: the project is a number.
const compatCanonical = `{"form":"elitea.security_signal.v1","partition":"3","epoch":1,"partition_seq":7,` +
	`"event_id":"0192f0c1-7b6e-7c3a-8f00-000000000042","time":"2026-12-04T09:00:00.123456Z","project_id":3,` +
	`"actor":{"type":"agent","id":"42","role":"subject"},"target":{"type":"application","id":"42","release_id":"7"},` +
	`"correlation":{"correlation_id":"exec-1","conversation_id":"0192f0c1-7b6e-7c3a-8f00-000000000043"},` +
	`"signal":{"type":"access.credential_denied","taxonomy_version":"1.3.0","category":"access","severity":"medium",` +
	`"default_severity":"medium","disposition":"rejected","attribution":"resolved","labels":["audit_event:x"],"origin":"server"}}`

// compatCanonicalGUID is the same row in the form of the GUID switch: the
// project is GUID text and the partition is that text.
const compatCanonicalGUID = `{"form":"elitea.security_signal.v2","partition":"00000000-0000-0000-0000-000000000003","epoch":1,"partition_seq":7,` +
	`"event_id":"0192f0c1-7b6e-7c3a-8f00-000000000042","time":"2026-12-04T09:00:00.123456Z","project_guid":"00000000-0000-0000-0000-000000000003",` +
	`"actor":{"type":"agent","id":"42","role":"subject"},"target":{"type":"application","id":"42","release_id":"7"},` +
	`"correlation":{"correlation_id":"exec-1","conversation_id":"0192f0c1-7b6e-7c3a-8f00-000000000043"},` +
	`"signal":{"type":"access.credential_denied","taxonomy_version":"1.3.0","category":"access","severity":"medium",` +
	`"default_severity":"medium","disposition":"rejected","attribution":"resolved","labels":["audit_event:x"],"origin":"server"}}`

const compatPartitionGUID = "00000000-0000-0000-0000-000000000003"

// A row without the new fields chains the bytes it always did, so every
// stored chain still verifies; the fields are appended at the end of the
// signal object when present. The old form is never written any more, but its
// bytes must stay the ones the stored rows were hashed over.
func TestEnvelopeFieldsKeepTheOldCanonicalBytes(t *testing.T) {
	e0 := compatEntry()
	old, err := json.Marshal(LegacyCanonical{
		Form: LegacyCanonicalForm, Partition: "3", Epoch: 1, PartitionSeq: 7,
		EventID: e0.EventID, Time: e0.Time.Format(timeLayout), ProjectID: 3,
		Actor: e0.Actor, Target: e0.Target, Correlation: e0.Correlation, Signal: e0.Signal,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(old) != compatCanonical {
		t.Fatalf("the old canonical form changed:\n got %s\nwant %s", old, compatCanonical)
	}
	got, err := compatEntry().canonical(compatPartitionGUID, 1, 7)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != compatCanonicalGUID {
		t.Fatalf("the canonical form of a row without api and src_endpoint changed:\n got %s\nwant %s", got, compatCanonicalGUID)
	}
	e := compatEntry()
	e.Signal.API = "credential.use"
	e.Signal.SrcEndpoint = &SignalEndpoint{SvcName: "elitea-worker"}
	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	with, err := e.canonical(compatPartitionGUID, 1, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(with, []byte(`"origin":"server","api":"credential.use","src_endpoint":{"svc_name":"elitea-worker"}}}`)) {
		t.Fatalf("the new fields are not appended to the signal object: %s", with)
	}
}

func TestLedgerRefusesAnUncheckedAPIOrService(t *testing.T) {
	for name, mutate := range map[string]func(*Entry){
		"api with a line break": func(e *Entry) { e.Signal.API = "credential.use\nx" },
		"api not normalised":    func(e *Entry) { e.Signal.API = "café" },
		"unknown service":       func(e *Entry) { e.Signal.SrcEndpoint = &SignalEndpoint{SvcName: "elitea-other"} },
		"empty service":         func(e *Entry) { e.Signal.SrcEndpoint = &SignalEndpoint{} },
	} {
		e := compatEntry()
		mutate(&e)
		if err := e.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Ingest drops (and counts) an API that fails the name grammar and a
// service outside SourceServices; it never stores either.
func TestSanitizeDropsAnUncheckedAPIOrService(t *testing.T) {
	in := validInput()
	in.API, in.SourceService = "a|b", "evil-service"
	out, drops := sanitize(in)
	if out.API != "" || out.SourceService != "" {
		t.Fatalf("kept api %q service %q", out.API, out.SourceService)
	}
	want := map[string]bool{FieldAPI: true, FieldSourceService: true}
	for _, d := range drops {
		delete(want, d.Field)
	}
	if len(want) != 0 {
		t.Fatalf("not counted: %v (drops %v)", want, drops)
	}
	in.API, in.SourceService = "credential.use", "elitea-worker"
	if out, drops := sanitize(in); out.API != "credential.use" || out.SourceService != "elitea-worker" || len(drops) != 0 {
		t.Fatalf("a valid api and service were dropped: %+v %v", out, drops)
	}
}
