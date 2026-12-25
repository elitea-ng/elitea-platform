package securitysignal

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAppendRefusesAnEntryThatDoesNotFitTheLedger(t *testing.T) {
	cases := map[string]func(*Entry){
		"bad event id":               func(e *Entry) { e.EventID = "not-a-uuid" },
		"no time":                    func(e *Entry) { e.Time = time.Time{} },
		"type outside the pattern":   func(e *Entry) { e.Signal.Type = "Access.Denied" },
		"category is not the prefix": func(e *Entry) { e.Signal.Category = "content" },
		"the sink test event":        func(e *Entry) { e.Signal.Type, e.Signal.Category = "platform.sink_test", "platform" },
		"unknown severity":           func(e *Entry) { e.Signal.Severity = "urgent" },
		"unknown disposition":        func(e *Entry) { e.Signal.Disposition = "frobnicated" },
		"no taxonomy version":        func(e *Entry) { e.Signal.TaxonomyVersion = "" },
		"no actor":                   func(e *Entry) { e.Actor = Actor{} },
		"bad conversation id":        func(e *Entry) { e.Correlation.ConversationID = "c-1" },
		"long client key":            func(e *Entry) { e.ClientKey = strings.Repeat("1", 65) },
		"platform signal in a project": func(e *Entry) {
			e.Signal.Type, e.Signal.Category = "platform.sink_changed", "platform"
		},
		"actor id is a user id": func(e *Entry) { e.Actor.ID = "42" },
		"actor id is an email":  func(e *Entry) { e.Actor.ID = "alice@example.com" },
		"author is an email":    func(e *Entry) { e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: "bob@example.com"} },
		"author is a user id":   func(e *Entry) { e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: "7"} },
		"unknown actor type":    func(e *Entry) { e.Actor.Type = "person" },
		"user actor is not a surrogate": func(e *Entry) {
			e.Actor.ID = "alice"
		},
		"principal actor is a user id": func(e *Entry) { e.Actor.Type, e.Actor.ID = "principal", "42" },
		"surrogate not in canonical form": func(e *Entry) {
			e.Actor.ID = strings.ToUpper(testSurrogate)
		},
		"agent actor is an email":   func(e *Entry) { e.Actor.Type, e.Actor.ID = "agent", "bob@example.com" },
		"system actor is a number":  func(e *Entry) { e.Actor.Type, e.Actor.ID = "system", "42" },
		"unknown actor is a number": func(e *Entry) { e.Actor.Type, e.Actor.ID = "unknown", "42" },
		"author is not a surrogate": func(e *Entry) {
			e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: "bob"}
		},
		"clear client key digest": func(e *Entry) { e.ClientKeyDigest = "203.0.113.7" },
		"clear dedup key":         func(e *Entry) { e.Signal.DedupKey = "access.authz_denied|42" },
		"clear provenance digest": func(e *Entry) {
			e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Digest: strings.Repeat("a", 64)}
		},
		"clear evidence digest": func(e *Entry) { e.Signal.Evidence = &SignalEvidence{Digest: "sha256:abc"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e := testEntry(3, 1)
			mutate(&e)
			if _, err := NewAppender(nil).Append(context.Background(), nil, e); !errors.Is(err, ErrNoTransaction) {
				t.Fatalf("without a transaction: %v", err)
			}
			if err := e.validate(); !errors.Is(err, ErrInvalidEntry) {
				t.Fatalf("accepted: %v", err)
			}
		})
	}
}

func TestCanonicalFormIsTheStoredForm(t *testing.T) {
	e := testEntry(3, 1)
	e.EventID = strings.ToUpper("0192f0c1-7b6e-7c3a-8f00-000000000010")
	e.Correlation.ConversationID = "{0192F0C1-7B6E-7C3A-8F00-000000000011}"
	e.Time = time.Date(2026, 12, 2, 10, 0, 0, 123456789, time.FixedZone("x", 3600))
	if err := e.validate(); err != nil {
		t.Fatal(err)
	}
	n := e.normalized()
	if n.EventID != "0192f0c1-7b6e-7c3a-8f00-000000000010" || n.Correlation.ConversationID != "0192f0c1-7b6e-7c3a-8f00-000000000011" {
		t.Fatalf("ids not normalized: %s %s", n.EventID, n.Correlation.ConversationID)
	}
	if !n.Time.Equal(time.Date(2026, 12, 2, 9, 0, 0, 123456000, time.UTC)) || n.Time.Location() != time.UTC {
		t.Fatalf("time not normalized: %s", n.Time)
	}
	if e.Correlation.ConversationID == n.Correlation.ConversationID {
		t.Fatal("normalizing changed the caller's correlation")
	}
	a, err := n.canonical(PartitionFor(n.ProjectID), 1, 7)
	if err != nil {
		t.Fatal(err)
	}
	b, err := n.canonical(PartitionFor(n.ProjectID), 1, 7)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatalf("the canonical form is not deterministic: %v", err)
	}
	if !bytes.HasPrefix(a, []byte(`{"form":"elitea.security_signal.v2","partition":"`+PartitionFor(n.ProjectID)+`","epoch":1,"partition_seq":7,`)) ||
		!bytes.Contains(a, []byte(`"time":"2026-12-02T09:00:00.123456Z"`)) {
		t.Fatalf("canonical form: %s", a)
	}
	// The clear client key is a side column, never in the chained form.
	if bytes.Contains(a, []byte(e.ClientKey)) {
		t.Fatal("the clear client key is in the chained form")
	}
}

func TestAgentAndSystemActorsNeedNoSurrogate(t *testing.T) {
	for _, a := range []Actor{{Type: "agent", ID: "42"}, {Type: "agent", ID: "application:42"}, {Type: "system", ID: "scheduler"}} {
		e := testEntry(3, 1)
		e.Actor = a
		if err := e.validate(); err != nil {
			t.Fatalf("%s actor refused: %v", a.Type, err)
		}
		if len(e.subjectSurrogates()) != 0 {
			t.Fatalf("%s actor is checked against the subjects table", a.Type)
		}
	}
	e := testEntry(3, 1)
	e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: testSurrogate}
	if got := e.subjectSurrogates(); len(got) != 2 || got[0].name != "actor.id" || got[1].name != "signal.provenance.author" {
		t.Fatalf("subject fields: %+v", got)
	}
}
