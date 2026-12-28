package reportsink

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	report "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
)

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		err         error
		unavailable bool
		reason      string
	}{
		{&securitysignal.RejectError{Reason: securitysignal.ReasonKeyMissing}, true, ""},
		{&securitysignal.RejectError{Reason: securitysignal.ReasonSeverityOverrides}, true, ""},
		{&securitysignal.RejectError{Reason: securitysignal.ReasonProject}, false, report.ReasonProject},
		{&securitysignal.RejectError{Reason: "type"}, false, report.ReasonType},
		{&securitysignal.RejectError{Reason: "disposition"}, false, report.ReasonDisposition},
		{&securitysignal.RejectError{Reason: "entry"}, false, report.ReasonIngest},
		{errors.New("connection reset"), true, ""},
	} {
		err := classify(c.err)
		var refused *report.RefusedError
		switch {
		case c.unavailable && !errors.Is(err, report.ErrUnavailable):
			t.Errorf("%v: %v, want unavailable", c.err, err)
		case !c.unavailable && (!errors.As(err, &refused) || refused.Reason != c.reason):
			t.Errorf("%v: %v, want refused %q", c.err, err, c.reason)
		}
	}
}

func TestInput(t *testing.T) {
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	in := Input(report.Signal{
		EventID: "e", Type: "access.authn_failed", Disposition: "rejected", OccurredAt: at,
		ProjectID: objectids.ProjectIDFromTestNumber(3), ActorUserID: objectids.UserIDFromTestNumber(9), Labels: []string{"a"}, ClientKey: "203.0.113.9", Count: 1,
	})
	if in.Actor.Type != "user" || in.Actor.UserID != objectids.UserIDFromTestNumber(9) || in.Actor.Role != "subject" || in.ClientKey != "203.0.113.9" ||
		in.Origin != securitysignal.OriginServer || in.Summary != nil || in.ProjectID != objectids.ProjectIDFromTestNumber(3) || !in.Time.Equal(at) {
		t.Fatalf("access signal: %+v", in)
	}
	in = Input(report.Signal{
		EventID: "e", Type: "egress.host_refused", Disposition: "blocked", OccurredAt: at,
		ClientKey: "203.0.113.9", Count: 4, FirstSeen: at.Add(-time.Minute),
	})
	if in.Actor.Type != "unknown" || in.ClientKey != "" || in.Summary == nil || in.Summary.Count != 4 ||
		!in.Summary.FirstSeen.Equal(at.Add(-time.Minute)) || !in.Summary.LastSeen.Equal(at) {
		t.Fatalf("summary signal: %+v (summary %+v)", in, in.Summary)
	}
}

type keyless struct{}

func (keyless) DigestKeyReady() bool { return false }
func (keyless) IngestReported(context.Context, pgx.Tx, []securitysignal.Input) error {
	panic("offered a batch without the key")
}

type noDB struct{}

func (noDB) Begin(context.Context) (pgx.Tx, error) { panic("opened a transaction without the key") }

func TestMissingKeyAnswersUnavailableWithoutABatch(t *testing.T) {
	sink, err := New(keyless{}, noDB{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Report(context.Background(), []report.Signal{{EventID: "e"}}); !errors.Is(err, report.ErrUnavailable) {
		t.Fatalf("%v, want unavailable", err)
	}
	if _, err := New(nil, noDB{}); err == nil {
		t.Fatal("a sink without an ingester was built")
	}
}
