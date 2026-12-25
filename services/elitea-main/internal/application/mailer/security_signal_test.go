package mailer

// The security contact mail (ADR-0058 decision 2, story E0.15b, issue
// 2641), through the fake transport.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Markers a signal's labels, hosts and people could hold: none of them may
// reach a security contact mail.
const (
	plantedLabel = "planted-label-value-7c1e"
	plantedHost  = "planted-host.internal.example"
	plantedUser  = "planted.person@example.test"
)

func floorSignal() SecuritySignal {
	return SecuritySignal{
		ID: 4711, EventID: "0b0c2d4e-6f70-4182-93a4-b5c6d7e8f901", Type: "platform.control_disabled",
		Severity: "high", Time: time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC), ProjectID: objectids.ProjectIDFromTestNumber(0),
	}
}

func TestSecuritySignalMailGoesOnceToTheContactWithoutContent(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatal(err)
	}
	if err := composer.SendSecuritySignal(context.Background(), "soc@acme.example", floorSignal()); err != nil {
		t.Fatalf("SendSecuritySignal: %v", err)
	}
	if len(sink.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(sink.sent))
	}
	m := sink.sent[0]
	if m.To.Address != "soc@acme.example" {
		t.Fatalf("recipient %q", m.To.Address)
	}
	for _, part := range []string{m.Subject, m.Text, m.HTML} {
		for _, want := range []string{"platform.control_disabled", "high"} {
			if !strings.Contains(part, want) {
				t.Fatalf("the message lacks %q:\n%s", want, part)
			}
		}
		for _, marker := range []string{plantedLabel, plantedHost, plantedUser} {
			if strings.Contains(part, marker) {
				t.Fatalf("the message carries the planted %q", marker)
			}
		}
	}
	for _, want := range []string{"4711", "0b0c2d4e-6f70-4182-93a4-b5c6d7e8f901", "2026-12-07 09:30:00 UTC", "platform",
		"https://ai.acme.example/admin/app/security/signals"} {
		if !strings.Contains(m.Text, want) {
			t.Fatalf("the text lacks %q:\n%s", want, m.Text)
		}
	}
}

func TestSecuritySignalMailWithoutAContactSendsNothing(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatal(err)
	}
	for _, contact := range []string{"", "   "} {
		if err := composer.SendSecuritySignal(context.Background(), contact, floorSignal()); err != nil {
			t.Fatalf("contact %q: %v", contact, err)
		}
	}
	if len(sink.sent) != 0 {
		t.Fatalf("sent %d messages with no contact", len(sink.sent))
	}
}

// A value carrying a planted marker where a grammar-bound field is expected
// is refused: nothing is sent.
func TestSecuritySignalMailRefusesFieldsOutsideTheirGrammar(t *testing.T) {
	sink := &recordingTransport{}
	composer, err := New(Config{Transport: sink, PublicBaseURL: "https://ai.acme.example/"})
	if err != nil {
		t.Fatal(err)
	}
	hostile := []func(*SecuritySignal){
		func(s *SecuritySignal) { s.Type = "platform.control_disabled " + plantedHost },
		func(s *SecuritySignal) { s.Severity = plantedLabel },
		func(s *SecuritySignal) { s.EventID = plantedUser },
		func(s *SecuritySignal) { s.ID = 0 },
	}
	for n, mutate := range hostile {
		s := floorSignal()
		mutate(&s)
		if err := composer.SendSecuritySignal(context.Background(), "soc@acme.example", s); err == nil {
			t.Fatalf("case %d: a field outside its grammar was sent", n)
		}
	}
	if len(sink.sent) != 0 {
		t.Fatalf("sent %d messages for refused signals", len(sink.sent))
	}
}

// The signal type has no field that could carry free text: ids, a type, an
// enumeration, a time.
func TestSecuritySignalCarriesNoFreeText(t *testing.T) {
	want := map[string]reflect.Kind{
		"ID": reflect.Int64, "EventID": reflect.String, "Type": reflect.String,
		"Severity": reflect.String, "Time": reflect.Struct, "ProjectID": reflect.Array,
	}
	typ := reflect.TypeOf(SecuritySignal{})
	if typ.NumField() != len(want) {
		t.Fatalf("SecuritySignal has %d fields, want %d: a new field needs a grammar and this test", typ.NumField(), len(want))
	}
	for i := range typ.NumField() {
		f := typ.Field(i)
		if k, ok := want[f.Name]; !ok || f.Type.Kind() != k {
			t.Fatalf("unexpected field %s %s", f.Name, f.Type)
		}
		// A GUID is an array of bytes: the project must be the typed id, not any array.
		if f.Name == "ProjectID" && f.Type != reflect.TypeFor[objectids.ProjectID]() {
			t.Fatalf("ProjectID is %s, want objectids.ProjectID", f.Type)
		}
	}
}
