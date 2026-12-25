package securitysignal

// Ingest refusals without a database (issue #2328): every refusal happens
// before ingest touches the transaction, is counted with its reason, and
// writes nothing.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"sync/atomic"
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

// Begin opens a recorded savepoint on the same recorder.
func (r *recordingTx) Begin(context.Context) (pgx.Tx, error) {
	r.calls = append(r.calls, "SAVEPOINT")
	return r, nil
}

func (r *recordingTx) Commit(context.Context) error   { return nil }
func (r *recordingTx) Rollback(context.Context) error { return nil }

// statements are the recorded calls other than savepoints.
func (r *recordingTx) statements() []string {
	var out []string
	for _, c := range r.calls {
		if c != "SAVEPOINT" {
			out = append(out, c)
		}
	}
	return out
}

type errRow struct{}

func (errRow) Scan(...any) error { return errors.New("recordingTx: no database") }

type staticKeys []DigestKey

func (k staticKeys) DigestKeys() ([]DigestKey, error) { return k, nil }

// steppingClock is an ingest clock that moves by step on every read.
func steppingClock(step time.Duration) func() time.Time {
	var n atomic.Int64
	base := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	return func() time.Time { return base.Add(time.Duration(n.Add(1)) * step) }
}

func testKeys() staticKeys {
	return staticKeys{{ID: "k1", Secret: []byte(strings.Repeat("s", 32)), Created: time.Unix(1, 0)}}
}

type fixedOverride Severity

func (f fixedOverride) SeverityOverride(context.Context, pgx.Tx, objectids.ProjectID, string, Disposition, string) (Severity, bool, error) {
	return Severity(f), true, nil
}

func validInput() Input {
	return Input{
		EventID: uuid.NewString(), Time: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)),
		Actor: InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(11), Role: "affected"},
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
		{"no deployment key", func(*Input) {}, nil, nil, ReasonKeyMissing, ErrNoDigestKey},
		// The key is checked before the severity and before any override
		// read: a key-less signal counts key_missing even when its severity
		// is also wrong, and reads no override.
		{"no deployment key and a wrong severity", func(in *Input) { in.Severity = SeverityLow }, nil, nil, ReasonKeyMissing, ErrNoDigestKey},
		{"no deployment key reads no override", func(*Input) {}, panickingOverrides{}, nil, ReasonKeyMissing, ErrNoDigestKey},
		{"a person named by a string id", func(in *Input) { in.Actor.ID = "someone@example.com" }, nil, testKeys(), "entry", ErrInvalidEntry},
		{"a system actor with a numeric id", func(in *Input) { in.Actor = InputActor{Type: "system", ID: "42"} }, nil, testKeys(), "entry", ErrInvalidEntry},
		{"an attribution ingest does not know", func(in *Input) { in.Attribution = "trusted" }, nil, testKeys(), "entry", ErrInvalidEntry},
		{"an execution id a text column refuses", func(in *Input) { in.ExecutionID = "exec\x00id" }, nil, testKeys(), "entry", ErrInvalidEntry},
		{"a client key that is not text", func(in *Input) { in.ClientKey = "\xff\xfe" }, nil, testKeys(), "entry", ErrInvalidEntry},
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
			if st := tx.statements(); len(st) != 0 {
				t.Fatalf("a refused signal ran statements: %q", st)
			}
			if got := ingestCounts(t, reader); got["rejected/"+c.reason] != 1 || len(got) != 1 {
				t.Fatalf("counter: %v, want rejected/%s once", got, c.reason)
			}
		})
	}
}

// panickingOverrides fails a test that reads it.
type panickingOverrides struct{}

func (panickingOverrides) SeverityOverride(context.Context, pgx.Tx, objectids.ProjectID, string, Disposition, string) (Severity, bool, error) {
	panic("the severity overrides were read")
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
			in.Type, in.Disposition, in.ProjectID = "platform.signal_dropped", DispositionObserved, objectids.ProjectIDFromTestNumber(uint64(0))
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
		if got := numberOfTestProject(owningProject(Input{ProjectID: objectids.ProjectIDFromTestNumber(uint64(c.project)), SpansProjects: c.spans}, typ)); got != c.expected {
			t.Errorf("%s: partition %d, want %d", c.name, got, c.expected)
		}
	}
}

func TestAttributionIsNeverUpgraded(t *testing.T) {
	known := runFacts{known: true, projectID: objectids.ProjectIDFromTestNumber(uint64(4))}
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
		// A platform-partition signal: attached only when the producer named
		// the run's project.
		{"", "exec", 0, known, AttributionUnresolved, false},
		{AttributionStaleLease, "exec", 4, known, AttributionStaleLease, true},
		{AttributionReconciled, "exec", 4, known, AttributionReconciled, true},
		{AttributionUnresolved, "exec", 4, known, AttributionUnresolved, false},
	}
	// A platform signal that names the run's project (partition 0, project 4).
	if got, attach := attributionOf(prepared{in: Input{ExecutionID: "exec", ProjectID: objectids.ProjectIDFromTestNumber(uint64(4))}, projectID: objectids.ProjectIDFromTestNumber(uint64(0))}, known); got != AttributionResolved || !attach {
		t.Errorf("a platform signal naming the run's project: %q/%v", got, attach)
	}
	for _, c := range cases {
		p := prepared{in: Input{Attribution: c.caller, ExecutionID: c.execution, ProjectID: objectids.ProjectIDFromTestNumber(uint64(c.projectID))}, projectID: objectids.ProjectIDFromTestNumber(uint64(c.projectID))}
		got, attach := attributionOf(p, c.facts)
		if got != c.want || attach != c.attach {
			t.Errorf("caller %q execution %q project %d: got %q/%v, want %q/%v", c.caller, c.execution, c.projectID, got, attach, c.want, c.attach)
		}
	}
}

type failingOverride struct{}

func (failingOverride) SeverityOverride(context.Context, pgx.Tx, objectids.ProjectID, string, Disposition, string) (Severity, bool, error) {
	return "", false, errors.New("override store is down")
}

func TestIngestBatchCountsEverythingWhenItFails(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Overrides: failingOverride{}, Meter: meter})
	bad := validInput()
	bad.Type = "content.not_a_type"
	if _, err := ing.IngestBatch(context.Background(), &recordingTx{}, []Input{bad, validInput()}); err == nil || errors.Is(err, ErrRejected) {
		t.Fatalf("want a failure, got %v", err)
	}
	if got := ingestCounts(t, reader); got["rejected/type"] != 1 || got["failed/"] != 1 {
		t.Fatalf("counter: %v", got)
	}
}

func TestOnlyAnApplicationTargetGetsTheRunsRelease(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	app, release := int64(42), objectids.V4FromTestNumber[objectids.ReleaseID](8)
	facts := runFacts{known: true, projectID: objectids.ProjectIDFromTestNumber(uint64(7)), applicationID: new(objectids.ApplicationIDFromTestNumber(uint64(app))), releaseID: &release}
	for _, c := range []struct {
		target *Target
		want   string
	}{
		{nil, release.String()},
		{&Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(42).String()}, release.String()},
		{&Target{Type: "toolkit", ID: "42"}, ""},
		{&Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(43).String(), ReleaseID: "3"}, "3"},
	} {
		in := validInput()
		in.Actor = InputActor{Type: "system", ID: "elitea-main"}
		in.ExecutionID, in.Target = "exec", c.target
		e, _, err := ing.entry(context.Background(), nil, prepared{in: in, projectID: objectids.ProjectIDFromTestNumber(uint64(7)), severity: SeverityHigh, defaultSeverity: SeverityHigh, origin: OriginServer}, facts)
		if err != nil {
			t.Fatal(err)
		}
		if e.Target == nil || e.Target.ReleaseID != c.want {
			t.Errorf("target %+v: got %+v, want release %q", c.target, e.Target, c.want)
		}
	}
	// Main has no release for the run: the producer's stays.
	in := validInput()
	in.Actor = InputActor{Type: "system", ID: "elitea-main"}
	in.ExecutionID, in.Target = "exec", &Target{Type: "application", ID: "42", ReleaseID: "5"}
	e, _, err := ing.entry(context.Background(), nil, prepared{in: in, projectID: objectids.ProjectIDFromTestNumber(uint64(7)), origin: OriginServer}, runFacts{known: true, projectID: objectids.ProjectIDFromTestNumber(uint64(7)), applicationID: new(objectids.ApplicationIDFromTestNumber(uint64(app)))})
	if err != nil || e.Target.ReleaseID != "5" {
		t.Fatalf("producer release dropped: %+v %v", e.Target, err)
	}
}

// The store switch off refuses a non-floor signal before any statement (the
// recording transaction sees none) and counts it as rejected_store_disabled;
// a floor type passes the switch.
func TestStoreSwitchOffRefusesOnlyNonFloorTypes(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys(), StoreDisabled: true})
	tx := &recordingTx{}
	_, err := ing.prepare(context.Background(), tx, validInput())
	var re *RejectError
	if !errors.As(err, &re) || re.Reason != ReasonStoreDisabled || !errors.Is(err, ErrRejected) {
		t.Fatalf("a non-floor signal with the store off: %v, want refused %s", err, ReasonStoreDisabled)
	}
	if len(tx.calls) != 0 {
		t.Fatalf("a refused signal ran statements: %v", tx.calls)
	}
	ing.countErr(context.Background(), err)
	if got := scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsDropped][`reason="rejected_store_disabled"`]; got != 1 {
		t.Fatalf("dropped{reason=rejected_store_disabled} = %v, want 1", got)
	}
	floor := validInput()
	floor.Type = TypeControlDisabled
	if _, err := ing.prepare(context.Background(), &recordingTx{}, floor); errors.As(err, &re) && re.Reason == ReasonStoreDisabled {
		t.Fatalf("a floor type was refused for the store switch: %v", err)
	}
	// A signal the registry does not know, or of a bad disposition, keeps
	// its own reason, which alerts, and does not hide under store_disabled.
	unknown := validInput()
	unknown.Type = "content.not_registered"
	if _, err := ing.prepare(context.Background(), &recordingTx{}, unknown); !errors.As(err, &re) || re.Reason != "type" {
		t.Fatalf("an unknown type with the store off: %v, want refused type", err)
	}
	badDisposition := validInput()
	badDisposition.Disposition = "nonsense"
	if _, err := ing.prepare(context.Background(), &recordingTx{}, badDisposition); !errors.As(err, &re) || re.Reason != "disposition" {
		t.Fatalf("a bad disposition with the store off: %v, want refused disposition", err)
	}
	badShape := validInput()
	badShape.EventID = "not-a-uuid"
	if _, err := ing.prepare(context.Background(), &recordingTx{}, badShape); !errors.As(err, &re) || re.Reason != "entry" {
		t.Fatalf("a bad event id with the store off: %v, want refused entry", err)
	}
}
