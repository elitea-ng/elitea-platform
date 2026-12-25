package auditexport

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// The test event is a platform.sink_test with no chain, the delivery_seq
// given, and a fresh id per test (ADR-0058 decision 1, E4.3b).
func TestSinkTestEventHasNoChain(t *testing.T) {
	e := SinkTestEvent("id-1", 7, time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC))
	if e.Chain != nil || e.Signal == nil || e.Signal.Type != SinkTestType || *e.DeliverySeq != 7 || e.Source != SourceSecuritySignal {
		t.Fatalf("test event: %+v", e)
	}
}

// The outcome text is built from codes: no error text (a host, a header
// value) reaches the answer.
func TestSinkTestOutcomeIsSecretFree(t *testing.T) {
	const leak = "header-value-0123456789"
	cases := []struct {
		err     error
		outcome string
		status  int
	}{
		{nil, SinkTestDelivered, 200},
		{&PermanentError{Err: &ReceiverStatusError{Status: 400}}, SinkTestRefused, 400},
		{fmt.Errorf("x %s: %w", leak, &ReceiverStatusError{Status: 401}), SinkTestRefused, 401},
		{fmt.Errorf("sink x: %w", ErrTargetNotAllowed), SinkTestFailed, 0},
		{fmt.Errorf("post %s: %w", leak, egress.ErrDestinationRefused), SinkTestFailed, 0},
		{context.DeadlineExceeded, SinkTestFailed, 0},
		{errors.New("dial " + leak), SinkTestFailed, 0},
	}
	for _, c := range cases {
		outcome, status, message := testOutcome(c.err)
		if outcome != c.outcome || status != c.status || strings.Contains(message, leak) || message == "" {
			t.Fatalf("%v: %s %d %q", c.err, outcome, status, message)
		}
	}
}

// One test per sink per TestInterval.
func TestSinkTesterRateLimit(t *testing.T) {
	now := time.Unix(1_000, 0)
	tester := &SinkTester{Now: func() time.Time { return now }}
	if !tester.reserve("a") || tester.reserve("a") || !tester.reserve("b") {
		t.Fatal("the first test of each sink passes, a second of one in the window does not")
	}
	now = now.Add(TestInterval)
	if !tester.reserve("a") {
		t.Fatal("a test after the window passes")
	}
}

// oneTry makes the webhook try once and keeps the record name.
func TestOneTryKeepsTheName(t *testing.T) {
	client, err := guardedClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := NewWebhookSink(WebhookConfig{URL: "https://siem.acme.example", Keys: func() ([]SigningKey, error) { return nil, nil },
		Client: client, MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	got := oneTry(named(sink, "corp"))
	inner, ok := got.(recordNamedSink)
	if !ok || got.Name() != "corp" || inner.Sink.(*WebhookSink).cfg.MaxAttempts != 1 || sink.cfg.MaxAttempts != 3 {
		t.Fatalf("oneTry: %T %s", got, got.Name())
	}
}

// A filter change keeps every field it does not send (the console may send
// one field of the filter).
func TestFilterPatchKeepsTheAbsentFields(t *testing.T) {
	before := StoredFilter{Sources: []string{"security_signals"}, MinSeverity: "high", Projects: []objectids.ProjectID{objectids.V4FromTestNumber[objectids.ProjectID](7)}, ContentLevel: "metadata"}
	got := FilterPatch{Categories: &[]string{"identity"}}.apply(before)
	if got.MinSeverity != "high" || len(got.Projects) != 1 || got.Projects[0] != objectids.V4FromTestNumber[objectids.ProjectID](7) || len(got.Sources) != 1 ||
		got.ContentLevel != "metadata" || len(got.Categories) != 1 {
		t.Fatalf("absent fields changed: %+v", got)
	}
	got = FilterPatch{Projects: &[]objectids.ProjectID{}, MinSeverity: ptr("low")}.apply(before)
	if len(got.Projects) != 0 || got.MinSeverity != "low" || len(got.Sources) != 1 {
		t.Fatalf("sent fields not applied: %+v", got)
	}
}

// The operator switch off refuses a test before the record is read.
func TestSinkTesterHonoursTheOperatorSwitch(t *testing.T) {
	// The database and the recorder are never used: the switch refuses first.
	tester := &SinkTester{DB: struct{ BackfillDB }{}, Factory: &SinkFactory{}, AdminAudit: &recordingRecorder{}, Enabled: func() bool { return false }}
	_, err := tester.Test(context.Background(), "id", SinkActor{UserID: objectids.UserIDFromTestNumber(1)})
	var sinkErr *SinkError
	if !errors.As(err, &sinkErr) || sinkErr.Code != SinkErrAdministratorSinksDisabled {
		t.Fatalf("want administrator_sinks_disabled, got %v", err)
	}
}
