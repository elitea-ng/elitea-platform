package auditexport

// The identity mode rules (ADR-0058 decision 7, story E0.9b, issue 2634):
// the default mode by sink origin, and an audited key rotation that changes
// the pseudonym. The change guard against a real PostgreSQL is in
// identity_mode_postgres_integration_test.go.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

func TestDefaultIdentityModeBySinkOrigin(t *testing.T) {
	cases := []struct {
		name, origin, sink, deploymentDefault, ceiling, want string
	}{
		{"a new operator sink, identified default", SinkOriginOperator, "siem_eu", IdentityIdentified, "", IdentityIdentified},
		{"a new administrator sink, identified default", SinkOriginAdministrator, "admin_siem", IdentityIdentified, "", IdentityIdentified},
		{"a new platform sink with no default read", SinkOriginAdministrator, "admin_siem", "", "", IdentityPseudonymous},
		{"a new operator sink, pseudonymous default", SinkOriginOperator, "siem_eu", IdentityPseudonymous, "", IdentityPseudonymous},
		{"a new administrator sink, pseudonymous default", SinkOriginAdministrator, "admin_siem", IdentityPseudonymous, "", IdentityPseudonymous},
		{"the otlp environment sink after an upgrade", SinkOriginOperator, "otlp", IdentityPseudonymous, "", IdentityIdentified},
		{"the webhook environment sink after an upgrade", SinkOriginOperator, "webhook", IdentityPseudonymous, "", IdentityIdentified},
		{"an administrator sink named like an environment sink", SinkOriginAdministrator, "otlp", IdentityPseudonymous, "", IdentityPseudonymous},
		{"a project sink: the default ceiling", SinkOriginProject, "team_siem", IdentityIdentified, "", IdentityPseudonymous},
		{"a project sink: a ceiling the administrator raised", SinkOriginProject, "team_siem", IdentityPseudonymous, IdentityIdentified, IdentityIdentified},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := DefaultIdentityMode(c.origin, c.sink, c.deploymentDefault, c.ceiling)
			if err != nil || got != c.want {
				t.Fatalf("DefaultIdentityMode = %q, %v; want %q", got, err, c.want)
			}
		})
	}
	if DefaultProjectIdentityCeiling != IdentityPseudonymous {
		t.Fatalf("the default ceiling of a project sink is %q", DefaultProjectIdentityCeiling)
	}
	if _, err := DefaultIdentityMode("tenant", "x", IdentityIdentified, ""); !errors.Is(err, ErrUnknownSinkOrigin) {
		t.Fatalf("an unknown origin: %v", err)
	}
}

// fakeIdentityDB is one sink record behind a fake transaction: the reads,
// and the updates the service makes.
type fakeIdentityDB struct {
	record    SinkRecord
	committed bool
	updates   []string
}

func (f *fakeIdentityDB) Begin(context.Context) (pgx.Tx, error) {
	return &fakeIdentityTx{db: f, pending: f.record}, nil
}

type fakeIdentityTx struct {
	pgx.Tx
	db      *fakeIdentityDB
	pending SinkRecord
	done    bool
	updates []string
}

func (t *fakeIdentityTx) Commit(context.Context) error {
	if t.done {
		return pgx.ErrTxClosed
	}
	t.done = true
	t.db.record = t.pending
	t.db.committed = true
	t.db.updates = append(t.db.updates, t.updates...)
	return nil
}

func (t *fakeIdentityTx) Rollback(context.Context) error {
	if t.done {
		return pgx.ErrTxClosed
	}
	t.done = true
	return nil
}

func (t *fakeIdentityTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM elitea_runtime.audit_export_sinks"):
		if fmt.Sprint(args[0]) != t.pending.ID {
			return fakeRow{err: pgx.ErrNoRows}
		}
		r := t.pending
		return fakeRow{values: []any{r.ID, r.Name, r.Origin, r.ProjectID, r.Mode, r.KeyID}}
	case strings.Contains(sql, "FROM centry.platform_config"):
		return fakeRow{err: pgx.ErrNoRows}
	}
	return fakeRow{err: errors.New("unexpected query")}
}

func (t *fakeIdentityTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "SET identity_mode"):
		t.pending.Mode = args[1].(string)
		t.updates = append(t.updates, "identity_mode")
	case strings.Contains(sql, "SET pseudonym_key_id"):
		t.pending.KeyID = args[1].(string)
		t.updates = append(t.updates, "pseudonym_key_id")
	default:
		return pgconn.CommandTag{}, errors.New("unexpected statement")
	}
	return pgconn.NewCommandTag("OK 1"), nil
}

type fakeRow struct {
	values []any
	err    error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = r.values[i].(string)
		case *int64:
			*p = r.values[i].(int64)
		}
	}
	return nil
}

// recordingRecorder records the admin audit rows the service hands it.
type recordingRecorder struct {
	mu     sync.Mutex
	events []audit.Event
}

func (r *recordingRecorder) Record(_ context.Context, e audit.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

type recordingAppender struct{ events []securityaudit.SecurityEvent }

func (a *recordingAppender) AppendRecord(_ context.Context, tx pgx.Tx, e securityaudit.SecurityEvent) (securityaudit.Record, error) {
	if tx == nil {
		return securityaudit.Record{}, securityaudit.ErrNoTransaction
	}
	a.events = append(a.events, e)
	return securityaudit.Record{}, nil
}

// lastBatchSink keeps the last batch it was sent.
type lastBatchSink struct{ last []Event }

func (c *lastBatchSink) Name() string { return "siem-eu" }

func (c *lastBatchSink) Send(_ context.Context, events []Event) error {
	c.last = events
	return nil
}

func TestKeyRotationIsAuditedAndChangesThePseudonym(t *testing.T) {
	ctx := context.Background()
	const sinkID = "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"
	older := keys.SymmetricKey{ID: "k1", Secret: []byte("pseudonym-key-one-pseudonym-key-one-0"), Created: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	newer := keys.SymmetricKey{ID: "k2", Secret: []byte("pseudonym-key-two-pseudonym-key-two-0"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	pk := fixedPseudonymKeys{"siem-eu": {older, newer}}
	db := &fakeIdentityDB{record: SinkRecord{ID: sinkID, Name: "siem-eu", Origin: SinkOriginOperator, Mode: IdentityPseudonymous, KeyID: "k1"}}
	appender := &recordingAppender{}
	admin := &recordingRecorder{}
	svc := mustIdentityService(t, IdentityService{DB: db, Keys: FilePseudonymKeyStore{Keys: pk}, Appender: appender, AdminAudit: admin})

	pseudonymOf := func(keyID string) string {
		inner := &lastBatchSink{}
		sink := NewIdentitySink(inner, "siem-eu",
			fixedModes{"siem-eu": {Mode: IdentityPseudonymous, KeyID: keyID}}, pk, fixedSubjects{plantedUser: plantedSurrogate})
		event := Event{EventID: "e-1", Source: SourceAdminAudit, Actor: Actor{Type: "user", ID: plantedUser.String(), Email: plantedEmail}}
		if err := sink.Send(ctx, []Event{event}); err != nil {
			t.Fatal(err)
		}
		return inner.last[0].Actor.ID
	}
	before := pseudonymOf(db.record.KeyID)

	if _, err := svc.RotatePseudonymKey(ctx, sinkID, IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, ""); !errors.Is(err, ErrRotationNeedsReason) {
		t.Fatalf("a rotation without a reason: %v", err)
	}
	got, err := svc.RotatePseudonymKey(ctx, sinkID, IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, "suspected key exposure")
	if err != nil {
		t.Fatal(err)
	}
	if got.KeyID != "k2" || db.record.KeyID != "k2" || got.Mode != IdentityPseudonymous {
		t.Fatalf("after the rotation: answered %+v, stored %+v", got, db.record)
	}
	if len(appender.events) != 1 {
		t.Fatalf("%d audit events, want 1", len(appender.events))
	}
	e := appender.events[0]
	if e.Type != securityaudit.TypeConfigChanged || e.Action != ActionSinkPseudonymKeyRotated ||
		e.ResourceID != sinkID || e.PrincipalRef != "user:00000000-0000-0000-0000-000000000007" ||
		!slices.Contains(e.Reasons, "key:k2") || !slices.Contains(e.Reasons, "previous_key:k1") {
		t.Fatalf("the audit event: %+v", e)
	}
	for _, r := range e.Reasons {
		if strings.Contains(r, "exposure") {
			t.Fatalf("the security audit event carries the reason text: %q", r)
		}
	}
	if len(admin.events) != 1 || !strings.Contains(admin.events[0].Action, "suspected key exposure") ||
		admin.events[0].EntityType != sinkResourceType || admin.events[0].UserGUID == nil || *admin.events[0].UserGUID != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("the admin audit row: %+v", admin.events)
	}

	after := pseudonymOf(db.record.KeyID)
	if !strings.HasPrefix(before, "k1:") || !strings.HasPrefix(after, "k2:") {
		t.Fatalf("pseudonym prefixes %q -> %q, want k1: -> k2:", before, after)
	}
	if strings.TrimPrefix(before, "k1:") == strings.TrimPrefix(after, "k2:") {
		t.Fatal("the rotation kept the pseudonym's value for the same user")
	}

	// No newer key left: refused, nothing changes and nothing is audited.
	if _, err := svc.RotatePseudonymKey(ctx, sinkID, IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, "again"); !errors.Is(err, ErrNoNewerPseudonymKey) {
		t.Fatalf("a rotation with no newer key: %v", err)
	}
	if len(appender.events) != 1 || db.record.KeyID != "k2" {
		t.Fatalf("a refused rotation changed something: %d events, key %q", len(appender.events), db.record.KeyID)
	}
}

func TestKeyRotationNeedsAPseudonymousSink(t *testing.T) {
	db := &fakeIdentityDB{record: SinkRecord{ID: "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e51", Name: "siem-eu", Origin: SinkOriginOperator, Mode: IdentityIdentified}}
	svc := mustIdentityService(t, IdentityService{DB: db, Keys: FilePseudonymKeyStore{Keys: fixedPseudonymKeys{}}, Appender: &recordingAppender{}, AdminAudit: &recordingRecorder{}})
	if _, err := svc.RotatePseudonymKey(context.Background(), "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e51", IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, "why"); !errors.Is(err, ErrNotPseudonymous) {
		t.Fatalf("rotating an identified sink: %v", err)
	}
	if db.committed {
		t.Fatal("a refused rotation committed")
	}
}

func TestFileKeyStoreFromAnUnpinnedSink(t *testing.T) {
	k1 := keys.SymmetricKey{ID: "k1", Created: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	k2 := keys.SymmetricKey{ID: "k2", Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	store := FilePseudonymKeyStore{Keys: fixedPseudonymKeys{"siem-eu": {k1, k2}}}
	// Unpinned, the newest key is already in effect: nothing newer.
	if _, err := store.NextKey(context.Background(), nil, SinkRecord{Name: "siem-eu"}); !errors.Is(err, ErrNoNewerPseudonymKey) {
		t.Fatalf("unpinned with the newest in effect: %v", err)
	}
	// A pinned key no longer in the file: any held key moves it on.
	if got, err := store.NextKey(context.Background(), nil, SinkRecord{Name: "siem-eu", KeyID: "k0"}); err != nil || got != "k2" {
		t.Fatalf("a pin no longer held: %q, %v", got, err)
	}
	if _, err := store.NextKey(context.Background(), nil, SinkRecord{Name: "other"}); !errors.Is(err, ErrPseudonymKeyUnavailable) {
		t.Fatalf("a sink without keys: %v", err)
	}
}

func TestIdentityModeChangeRefusesBadInput(t *testing.T) {
	db := &fakeIdentityDB{record: SinkRecord{ID: "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e51", Name: "siem-eu", Origin: SinkOriginOperator, Mode: IdentityIdentified}}
	svc := mustIdentityService(t, IdentityService{DB: db, Appender: &recordingAppender{}, AdminAudit: &recordingRecorder{}})
	ctx := context.Background()
	if _, err := svc.SetIdentityMode(ctx, "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e51", "anonymous", IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, ""); !errors.Is(err, ErrInvalidIdentityMode) {
		t.Fatalf("a mode outside the set: %v", err)
	}
	if _, err := svc.SetIdentityMode(ctx, "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e51", IdentityPseudonymous, IdentityActor{}, ""); !errors.Is(err, ErrNoActor) {
		t.Fatalf("no actor: %v", err)
	}
	if _, err := svc.SetIdentityMode(ctx, "nope", IdentityPseudonymous, IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, ""); !errors.Is(err, ErrSinkNotFound) {
		t.Fatalf("an unknown sink: %v", err)
	}
	// A project sink above its default ceiling is refused.
	db.record = SinkRecord{ID: "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e52", Name: "team_siem", Origin: SinkOriginProject, ProjectID: sinkProject, Mode: IdentityPseudonymous}
	if _, err := svc.SetIdentityMode(ctx, "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e52", IdentityIdentified, IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, "needed"); !errors.Is(err, ErrAboveProjectCeiling) {
		t.Fatalf("a project sink above its ceiling: %v", err)
	}
	if db.committed {
		t.Fatal("a refused change committed")
	}
}

func mustIdentityService(t *testing.T, cfg IdentityService) *IdentityService {
	t.Helper()
	svc, err := NewIdentityService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// A service without its admin audit Recorder cannot be built, and a change
// on one built by hand is refused before anything is written.
func TestIdentityServiceRequiresTheAdminAuditRecorder(t *testing.T) {
	db := &fakeIdentityDB{record: SinkRecord{ID: "6b0f3c2e-1a2b-4c3d-8e9f-0a1b2c3d4e5f", Name: "siem-eu", Origin: SinkOriginOperator, Mode: IdentityPseudonymous}}
	if _, err := NewIdentityService(IdentityService{DB: db}); !errors.Is(err, ErrIdentityServiceIncomplete) {
		t.Fatalf("built without a Recorder: %v", err)
	}
	if _, err := NewIdentityService(IdentityService{AdminAudit: &recordingRecorder{}}); !errors.Is(err, ErrIdentityServiceIncomplete) {
		t.Fatalf("built without a database: %v", err)
	}
	bare := &IdentityService{DB: db, Appender: &recordingAppender{}}
	if _, err := bare.SetIdentityMode(context.Background(), db.record.ID, IdentityIdentified, IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, "r"); !errors.Is(err, ErrIdentityServiceIncomplete) {
		t.Fatalf("a mode change without a Recorder: %v", err)
	}
	if _, err := bare.RotatePseudonymKey(context.Background(), db.record.ID, IdentityActor{UserID: objectids.UserIDFromTestNumber(7)}, "r"); !errors.Is(err, ErrIdentityServiceIncomplete) {
		t.Fatalf("a rotation without a Recorder: %v", err)
	}
	if db.committed || len(db.updates) != 0 {
		t.Fatalf("a refused change wrote: %+v", db.updates)
	}
}
