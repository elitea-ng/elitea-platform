package securitysignal

// Ingest refusals without a database (issue #2328): every refusal happens
// before ingest touches the transaction, is counted with its reason, and
// writes nothing.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// recordingTx is a transaction that records every statement. Any method it
// does not override panics (the embedded interface is nil), which is also a
// failure.
type recordingTx struct {
	pgx.Tx
	calls []string
}

func (r *recordingTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	r.calls = append(r.calls, sql)
	return pgconn.CommandTag{}, errors.New("recordingTx: no database")
}

func (r *recordingTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	r.calls = append(r.calls, sql)
	return nil, errors.New("recordingTx: no database")
}

func (r *recordingTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	r.calls = append(r.calls, sql)
	return errRow{}
}

func (r *recordingTx) Begin(context.Context) (pgx.Tx, error) {
	r.calls = append(r.calls, "SAVEPOINT")
	return nil, errors.New("recordingTx: no database")
}

type errRow struct{}

func (errRow) Scan(...any) error { return errors.New("recordingTx: no database") }

type staticKeys []DigestKey

func (k staticKeys) DigestKeys() ([]DigestKey, error) { return k, nil }

func testKeys() staticKeys {
	return staticKeys{{ID: "k1", Secret: []byte(strings.Repeat("s", 32)), Created: time.Unix(1, 0)}}
}

type fixedOverride Severity

func (f fixedOverride) SeverityOverride(context.Context, pgx.Tx, int64, string, Disposition, string) (Severity, bool, error) {
	return Severity(f), true, nil
}

func validInput() Input {
	return Input{
		EventID: uuid.NewString(), Time: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), ProjectID: 7,
		Actor: InputActor{Type: "user", UserID: 11, Role: "affected"},
		Type:  "content.prompt_injection", Disposition: DispositionBlocked,
	}
}

func ingestCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricIngest {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				result, _ := dp.Attributes.Value("result")
				reason, _ := dp.Attributes.Value("reason")
				out[result.AsString()+"/"+reason.AsString()] += dp.Value
			}
		}
	}
	return out
}

func TestIngestRejectsCountsAndWritesNothing(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*Input)
		overrides SeverityOverrides
		keys      KeySource
		reason    string
		cause     error
	}{
		{"unknown type", func(in *Input) { in.Type = "content.not_a_type" }, nil, testKeys(), "type", ErrUnknownType},
		{"unknown disposition", func(in *Input) { in.Disposition = DispositionThrottled }, nil, testKeys(), "disposition", ErrUnknownDisposition},
		{"not a disposition at all", func(in *Input) { in.Disposition = "exploded" }, nil, testKeys(), "disposition", ErrUnknownDisposition},
		{"severity that is not the registry value", func(in *Input) { in.Severity = SeverityLow }, nil, testKeys(), "severity", ErrUnknownSeverity},
		{"severity that is neither registry nor override", func(in *Input) { in.Severity = SeverityLow }, fixedOverride(SeverityCritical), testKeys(), "severity", ErrUnknownSeverity},
		{"severity outside the scale", func(in *Input) { in.Severity = "severe" }, nil, testKeys(), "severity", ErrUnknownSeverity},
		{"undeclared detector", func(in *Input) {
			in.Detector = &SignalDetector{Component: "guardrail", Name: "nobody-declared-me", Type: "pattern"}
		}, nil, testKeys(), "detector", ErrUnknownDetector},
		{"no deployment key", func(*Input) {}, nil, nil, "digest_key", ErrNoDigestKey},
		{"a person named by a string id", func(in *Input) { in.Actor.ID = "someone@example.com" }, nil, testKeys(), "entry", ErrInvalidEntry},
		{"a system actor with a numeric id", func(in *Input) { in.Actor = InputActor{Type: "system", ID: "42"} }, nil, testKeys(), "entry", ErrInvalidEntry},
		{"an attribution ingest does not know", func(in *Input) { in.Attribution = "trusted" }, nil, testKeys(), "entry", ErrInvalidEntry},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reader := sdkmetric.NewManualReader()
			meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
			ing := NewIngester(IngesterConfig{Keys: c.keys, Overrides: c.overrides, Meter: meter})
			in := validInput()
			c.mutate(&in)
			tx := &recordingTx{}
			_, err := ing.Ingest(context.Background(), tx, in)
			if !errors.Is(err, ErrRejected) || !errors.Is(err, c.cause) {
				t.Fatalf("want a refusal with %v, got %v", c.cause, err)
			}
			if len(tx.calls) != 0 {
				t.Fatalf("a refused signal touched the transaction: %q", tx.calls)
			}
			if got := ingestCounts(t, reader); got["rejected/"+c.reason] != 1 || len(got) != 1 {
				t.Fatalf("counter: %v, want rejected/%s once", got, c.reason)
			}
		})
	}
}

func TestIngestBatchRejectsPerInput(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	bad := validInput()
	bad.Type = "content.not_a_type"
	tx := &recordingTx{}
	results, err := ing.IngestBatch(context.Background(), tx, []Input{bad})
	if err != nil {
		t.Fatalf("a per-input refusal failed the batch: %v", err)
	}
	if len(results) != 1 || !errors.Is(results[0].Err, ErrUnknownType) {
		t.Fatalf("results: %+v", results)
	}
	if len(tx.calls) != 0 {
		t.Fatalf("a refused batch touched the transaction: %q", tx.calls)
	}
}

func TestSeverityOverridesAndTheFloor(t *testing.T) {
	ctx := context.Background()
	tx := &recordingTx{}
	cases := []struct {
		name      string
		in        func() Input
		override  Severity
		effective Severity
		accepted  []Severity
	}{
		{"no override", validInput, "", SeverityHigh, []Severity{"", SeverityHigh}},
		{"an override", validInput, SeverityCritical, SeverityCritical, []Severity{"", SeverityHigh, SeverityCritical}},
		{"an override below a floor type's default is ignored", func() Input {
			in := validInput()
			in.Type, in.Disposition, in.ProjectID = "platform.signal_dropped", DispositionObserved, 0
			in.Actor = InputActor{Type: "system", ID: "elitea-main"}
			return in
		}, SeverityLow, SeverityHigh, []Severity{"", SeverityHigh}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := IngesterConfig{Keys: testKeys()}
			if c.override != "" {
				cfg.Overrides = fixedOverride(c.override)
			}
			ing := NewIngester(cfg)
			for _, s := range c.accepted {
				in := c.in()
				in.Severity = s
				p, err := ing.prepare(ctx, tx, in)
				if err != nil {
					t.Fatalf("severity %q: %v", s, err)
				}
				if p.severity != c.effective {
					t.Fatalf("severity %q stored as %q, want the effective %q", s, p.severity, c.effective)
				}
			}
			if c.override != "" && c.override != c.effective {
				in := c.in()
				in.Severity = c.override
				if _, err := ing.prepare(ctx, tx, in); !errors.Is(err, ErrUnknownSeverity) {
					t.Fatalf("a below-floor override was accepted as the severity: %v", err)
				}
			}
		})
	}
}

func TestOwningProject(t *testing.T) {
	reg := Builtin()
	cases := []struct {
		name     string
		typ      string
		project  int64
		spans    bool
		expected int64
	}{
		{"the control's project", "access.authz_denied", 9, false, 9},
		{"no project", "access.authn_failed", 0, false, 0},
		{"a platform signal", "platform.signal_dropped", 9, false, 0},
		{"a derived signal across projects", "access.authz_denied", 9, true, 0},
	}
	for _, c := range cases {
		typ, ok := reg.Lookup(c.typ)
		if !ok {
			t.Fatalf("%s is not registered", c.typ)
		}
		if got := owningProject(Input{ProjectID: c.project, SpansProjects: c.spans}, typ); got != c.expected {
			t.Errorf("%s: partition %d, want %d", c.name, got, c.expected)
		}
	}
}

func TestAttributionIsNeverUpgraded(t *testing.T) {
	known := runFacts{known: true, projectID: 4}
	cases := []struct {
		caller, execution string
		projectID         int64
		facts             runFacts
		want              string
		attach            bool
	}{
		{"", "", 4, runFacts{}, AttributionResolved, false},
		{"", "exec", 4, runFacts{}, AttributionUnresolved, false},
		{"", "exec", 4, known, AttributionResolved, true},
		{"", "exec", 5, known, AttributionUnresolved, false},
		{"", "exec", 0, known, AttributionResolved, true},
		{AttributionStaleLease, "exec", 4, known, AttributionStaleLease, true},
		{AttributionReconciled, "exec", 4, known, AttributionReconciled, true},
		{AttributionUnresolved, "exec", 4, known, AttributionUnresolved, true},
	}
	for _, c := range cases {
		p := prepared{in: Input{Attribution: c.caller, ExecutionID: c.execution}, projectID: c.projectID}
		got, attach := attributionOf(p, c.facts)
		if got != c.want || attach != c.attach {
			t.Errorf("caller %q execution %q project %d: got %q/%v, want %q/%v", c.caller, c.execution, c.projectID, got, attach, c.want, c.attach)
		}
	}
}
