package securitysignal

// The break-glass signals of ADR-0059 R2.4 (issue #2518) against a real
// PostgreSQL: each security audit event appended by
// securityaudit.PostgresAppender derives its signal in the same transaction
// (the append observer), and the daily raise of an overdue review is ingested
// in the reconciler's transaction (IngestReviewOverdue). The reconciler's own
// test (internal/adminaccess) proves the pass reaches the hook. The default
// notification route that delivers these signals is ADR-0058 E5.6 (#2408),
// not this story. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// installClockedProducer installs the audit signal producers with an ingest
// clock the test sets.
func installClockedProducer(t *testing.T, clock *testClock) *Ingester {
	t.Helper()
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Now: clock.Now})
	t.Cleanup(InstallAuditSignals(ing))
	return ing
}

// appendEvent appends e, as a writer does, in its own committed transaction
// and answers its audit event id.
func appendEvent(t *testing.T, pool *pgxpool.Pool, e securityaudit.SecurityEvent) string {
	t.Helper()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/test")
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		record, err := appender.AppendRecord(context.Background(), tx, e)
		id = record.EventID
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	return id
}

func appendElevationStep(t *testing.T, pool *pgxpool.Pool, ev adminaccess.ElevationEvent) string {
	t.Helper()
	e, err := adminaccess.NewElevationEvent(ev)
	if err != nil {
		t.Fatal(err)
	}
	return appendEvent(t, pool, e)
}

func elevationRecord(path string) adminaccess.ElevationRecord {
	return adminaccess.ElevationRecord{ID: uuid.New(), UserID: objectids.UserIDFromTestNumber(21), Level: adminaccess.ElevationLevelSuperAdmin, Path: path}
}

func recordSealedRefusal(t *testing.T, pool *pgxpool.Pool, client string, at time.Time) {
	t.Helper()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		return adminaccess.RecordSealedSignInRefusal(context.Background(), tx, appender, adminaccess.SealedSignInRefusal{
			Cause: adminaccess.SealedRefusalMismatch, ClientDigest: client, CredentialID: uuid.New(), At: at,
		})
	}); err != nil {
		t.Fatalf("record the refusal: %v", err)
	}
}

func signalsOf(t *testing.T, pool *pgxpool.Pool, types ...string) []storedSignal {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT canonical FROM elitea_runtime.security_signals WHERE signal_type = ANY($1) ORDER BY id`, types)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	out := make([]storedSignal, 0, len(raw))
	for _, b := range raw {
		c := decodeCanonical(t, b)
		out = append(out, storedSignal{Type: c.Signal.Type, Severity: c.Signal.Severity, ProjectID: numberOfTestGUID(c.ProjectGUID), Labels: c.Signal.Labels})
	}
	return out
}

// windowCounts are the counts of the windows, the lowest first.
func windowCounts(t *testing.T, pool *pgxpool.Pool, signalType string) []int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT count FROM elitea_runtime.security_signal_windows WHERE signal_type = $1 ORDER BY count`, signalType)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

var breakGlassDay = time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

func TestAnActivationGivesOneCriticalSignal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installClockedProducer(t, newTestClock(breakGlassDay.Add(9*time.Hour)))
	elevation := elevationRecord(adminaccess.ElevationPathSelf)
	id := appendElevationStep(t, pool, adminaccess.ElevationEvent{
		Action: securityaudit.ElevationStarted, Source: securityaudit.ElevationSourceConsole,
		Elevation: elevation, ActorUserID: elevation.UserID,
	})
	got := signalsOf(t, pool, TypeBreakGlassActivated)
	if len(got) != 1 || got[0].Severity != SeverityCritical || got[0].ProjectID != 0 {
		t.Fatalf("signals %+v, want one critical activation", got)
	}
	for _, label := range []string{LabelAuditEvent + id, LabelElevation + elevation.ID.String(), LabelApprover + "none", LabelPath + "self"} {
		if !hasLabel(got[0], label) {
			t.Errorf("labels %v lack %s", got[0].Labels, label)
		}
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_windows`); n != 0 {
		t.Fatalf("an activation opened %d windows; it never coalesces", n)
	}
}

func TestFiveRefusedSealedSignInsFromOneClientGiveOneRefusedSignal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(breakGlassDay.Add(9 * time.Hour))
	installClockedProducer(t, clock)
	one, two := strings.Repeat("a", 32), strings.Repeat("b", 32)
	for i := range 5 {
		at := breakGlassDay.Add(9*time.Hour + time.Duration(i)*5*time.Second)
		clock.Set(at)
		recordSealedRefusal(t, pool, one, at)
	}
	got := signalsOf(t, pool, TypeBreakGlassRefused)
	if len(got) != 1 || got[0].Severity != SeverityHigh {
		t.Fatalf("signals %+v, want one high refusal", got)
	}
	// The window counts the signals after its first row: 1 + 4 = 5.
	if counts := windowCounts(t, pool, TypeBreakGlassRefused); len(counts) != 1 || counts[0] != 4 {
		t.Fatalf("window counts %v, want one window with the first row and 4 folded", counts)
	}
	// The signal carries codes only: no text the caller supplied.
	c := decodeCanonical(t, rawCanonical(t, pool, TypeBreakGlassRefused))
	if c.Actor.Type != "unknown" || c.Actor.ID != "unknown" {
		t.Fatalf("a refused sign-in names a person: %+v", c.Actor)
	}
	for _, label := range c.Signal.Labels {
		if !strings.HasPrefix(label, LabelAuditEvent) && !strings.HasPrefix(label, LabelRating) &&
			!strings.HasPrefix(label, LabelCause) && !strings.HasPrefix(label, LabelCredential) {
			t.Errorf("unexpected label %q", label)
		}
	}
	// Another client is another row, in the same window.
	recordSealedRefusal(t, pool, two, breakGlassDay.Add(9*time.Hour+30*time.Second))
	if got := signalsOf(t, pool, TypeBreakGlassRefused); len(got) != 2 {
		t.Fatalf("%d refused signals for two clients, want 2", len(got))
	}
}

func TestADeniedRequestGivesARefusedSignal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installClockedProducer(t, newTestClock(breakGlassDay.Add(9*time.Hour)))
	deny := func(requester objectids.UserID) adminaccess.ElevationRecord {
		elevation := elevationRecord(adminaccess.ElevationPathApproved)
		elevation.UserID = requester
		appendElevationStep(t, pool, adminaccess.ElevationEvent{
			Action: securityaudit.ElevationDenied, Source: securityaudit.ElevationSourceConsole,
			Elevation: elevation, ActorUserID: objectids.UserIDFromTestNumber(22), Reasons: []string{"denial_reason:not_justified"},
		})
		return elevation
	}
	first := deny(objectids.UserIDFromTestNumber(21))
	got := signalsOf(t, pool, TypeBreakGlassRefused)
	if len(got) != 1 || got[0].Severity != SeverityHigh || !hasLabel(got[0], LabelCause+CauseDenied) ||
		!hasLabel(got[0], LabelElevation+first.ID.String()) {
		t.Fatalf("signals %+v", got)
	}
	// A denial is keyed by its requester: one approver denying two people
	// within a minute gives two rows, each with its own elevation.
	second := deny(objectids.UserIDFromTestNumber(23))
	got = signalsOf(t, pool, TypeBreakGlassRefused)
	if len(got) != 2 || !hasLabel(got[1], LabelElevation+second.ID.String()) {
		t.Fatalf("signals %+v after denials of two people, want two rows", got)
	}
	// Two denials of one requester inside one window fold: one row, and
	// the window counts the second (documented on the types page).
	deny(objectids.UserIDFromTestNumber(23))
	if got = signalsOf(t, pool, TypeBreakGlassRefused); len(got) != 2 {
		t.Fatalf("%d rows after a second denial of one requester in a minute, want 2", len(got))
	}
	if counts := windowCounts(t, pool, TypeBreakGlassRefused); len(counts) != 2 || counts[0] != 0 || counts[1] != 1 {
		t.Fatalf("window counts %v, want the second requester's window counting 1", counts)
	}
}

func TestSwitchingApprovalOffGivesOneCriticalControlDisabled(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installClockedProducer(t, newTestClock(breakGlassDay.Add(9*time.Hour)))
	approval := func(reason string, before, after []string) securityaudit.AdminAccessChanged {
		return securityaudit.AdminAccessChanged{
			ActorUserID: objectids.UserIDFromTestNumber(7), SubjectType: "configuration_section", SubjectID: "break_glass",
			Change: securityaudit.AccessChange{
				Kind: securityaudit.AccessBreakGlassApproval, Fields: []string{"approval_required"},
				Before: before, After: after, ReasonCode: reason,
			},
		}
	}
	id := appendAccessChange(t, pool, approval(ReasonApprovalOffRequested, []string{"approval_required"}, nil))
	appendAccessChange(t, pool, approval("approval_on_restored", nil, []string{"approval_required"}))
	got := signalsOf(t, pool, TypeControlDisabled)
	if len(got) != 1 || got[0].Severity != SeverityCritical || !hasLabel(got[0], LabelAuditEvent+id) ||
		!hasLabel(got[0], LabelChange+ChangeBreakGlassApprovalOff) {
		t.Fatalf("signals %+v, want one critical control_disabled with the change kind", got)
	}
}

func localSignin(t *testing.T, pool *pgxpool.Pool, clock *testClock, at time.Time, userID objectids.UserID) {
	t.Helper()
	clock.Set(at)
	appendElevationStep(t, pool, adminaccess.ElevationEvent{
		Action: securityaudit.ElevationLocalAdminSignin, Source: securityaudit.ElevationSourceConsole,
		UserID: userID, ActorUserID: userID,
	})
}

func TestFormSignInsGiveOneLocalSigninPerPersonPerDay(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(breakGlassDay)
	installClockedProducer(t, clock)
	localSignin(t, pool, clock, breakGlassDay.Add(8*time.Hour), objectids.UserIDFromTestNumber(31))
	localSignin(t, pool, clock, breakGlassDay.Add(17*time.Hour), objectids.UserIDFromTestNumber(31))
	if got := signalsOf(t, pool, TypeAdminLocalSignin); len(got) != 1 || got[0].Severity != SeverityHigh {
		t.Fatalf("signals %+v after two sign-ins on one day, want one high", got)
	}
	localSignin(t, pool, clock, breakGlassDay.Add(25*time.Hour), objectids.UserIDFromTestNumber(31))
	if got := signalsOf(t, pool, TypeAdminLocalSignin); len(got) != 2 {
		t.Fatalf("%d signals after a sign-in the next day, want 2", len(got))
	}
	// Every sign-in keeps its audit event.
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_type = $1`,
		string(securityaudit.TypeAdminElevation)); n != 3 {
		t.Fatalf("%d audit events, want 3", n)
	}
}

// A sealed break-glass sign-in after a Form sign-in on the same UTC day is
// its own critical row; the daily row of the Form sign-in is untouched.
func TestASealedSignInIsNeverFoldedIntoTheDailyLocalSignin(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(breakGlassDay)
	installClockedProducer(t, clock)
	localSignin(t, pool, clock, breakGlassDay.Add(8*time.Hour), objectids.UserIDFromTestNumber(21))
	clock.Set(breakGlassDay.Add(10 * time.Hour))
	credential := uuid.NewString()
	elevation := elevationRecord(adminaccess.ElevationPathSealed)
	appendElevationStep(t, pool, adminaccess.ElevationEvent{
		Action: securityaudit.ElevationCredentialUsed, Source: securityaudit.ElevationSourceConsole,
		Elevation:   adminaccess.ElevationRecord{UserID: objectids.UserIDFromTestNumber(21), Level: elevation.Level, Path: elevation.Path},
		ActorUserID: objectids.UserIDFromTestNumber(21), CredentialID: credential,
	})
	appendElevationStep(t, pool, adminaccess.ElevationEvent{
		Action: securityaudit.ElevationStarted, Source: securityaudit.ElevationSourceConsole,
		Elevation: elevation, ActorUserID: objectids.UserIDFromTestNumber(21),
	})
	activated := signalsOf(t, pool, TypeBreakGlassActivated)
	if len(activated) != 1 || activated[0].Severity != SeverityCritical || !hasLabel(activated[0], LabelPath+"sealed") {
		t.Fatalf("activations %+v, want one critical sealed activation", activated)
	}
	if got := signalsOf(t, pool, TypeAdminLocalSignin); len(got) != 1 {
		t.Fatalf("%d local sign-in signals, want 1", len(got))
	}
	// The daily window holds the Form sign-in only: nothing folded into it.
	if counts := windowCounts(t, pool, TypeAdminLocalSignin); len(counts) != 1 || counts[0] != 0 {
		t.Fatalf("daily window counts %v, want one window with nothing folded", counts)
	}
}

func TestTheMoveToUnreviewedNoReviewerIsTerminal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installClockedProducer(t, newTestClock(breakGlassDay.Add(9*time.Hour)))
	elevation := elevationRecord(adminaccess.ElevationPathSealed)
	appendElevationStep(t, pool, adminaccess.ElevationEvent{
		Action: securityaudit.ElevationUnreviewed, Source: securityaudit.ElevationSourceSystem, Elevation: elevation,
	})
	got := signalsOf(t, pool, TypeBreakGlassReviewOverdue)
	if len(got) != 1 || got[0].Severity != SeverityCritical || !hasLabel(got[0], LabelRating+RatingTerminal) ||
		!hasLabel(got[0], LabelElevation+elevation.ID.String()) {
		t.Fatalf("signals %+v, want one critical terminal review_overdue", got)
	}
}

// The daily raise: one row per elevation per day, a replay of the day is
// stored once.
func TestTheDailyOverdueRaiseIsOneRowPerDay(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Now: newTestClock(breakGlassDay).Now})
	raise := ReviewOverdue{ElevationID: uuid.New(), UserID: objectids.UserIDFromTestNumber(21), Level: "admin", Path: "self"}
	ingestRaise := func(at time.Time) {
		raise.At = at
		if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
			return ing.IngestReviewOverdue(context.Background(), tx, raise)
		}); err != nil {
			t.Fatalf("raise: %v", err)
		}
	}
	ingestRaise(breakGlassDay.Add(2 * time.Hour))
	ingestRaise(breakGlassDay.Add(3 * time.Hour))
	ingestRaise(breakGlassDay.Add(26 * time.Hour))
	got := signalsOf(t, pool, TypeBreakGlassReviewOverdue)
	if len(got) != 2 {
		t.Fatalf("%d rows, want one per day (2)", len(got))
	}
	for _, s := range got {
		if s.Severity != SeverityHigh || !hasLabel(s, LabelRating+RatingDefault) {
			t.Errorf("signal %+v", s)
		}
	}
}

func TestAProviderChangeUnderAnElevationIsCriticalWithTheElevation(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installClockedProducer(t, newTestClock(breakGlassDay.Add(9*time.Hour)))
	const elevation = "0193a3f1-0000-7000-8000-0000000000e2"
	appendAccessChange(t, pool, providerRoute(objectids.UserIDFromTestNumber(7), elevation))
	got := signalsOf(t, pool, TypeLLMRouteChanged)
	if len(got) != 1 || got[0].Severity != SeverityCritical || !hasLabel(got[0], LabelElevation+elevation) ||
		!hasLabel(got[0], LabelRating+RatingBreakGlass) {
		t.Fatalf("signals %+v", got)
	}
}

// Without a deployment key every break-glass signal is refused and counted;
// the elevation step and its audit event commit as before.
func TestARefusedBreakGlassSignalNeverFailsTheStep(t *testing.T) {
	pool := newLedgerPool(t, 4)
	t.Cleanup(InstallAuditSignals(NewIngester(IngesterConfig{})))
	elevation := elevationRecord(adminaccess.ElevationPathSelf)
	appendElevationStep(t, pool, adminaccess.ElevationEvent{
		Action: securityaudit.ElevationStarted, Source: securityaudit.ElevationSourceConsole,
		Elevation: elevation, ActorUserID: elevation.UserID,
	})
	recordSealedRefusal(t, pool, strings.Repeat("c", 32), breakGlassDay)
	if got := signalsOf(t, pool, TypeBreakGlassActivated, TypeBreakGlassRefused); len(got) != 0 {
		t.Fatalf("signals %+v without a key", got)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox`); n != 2 {
		t.Fatalf("%d audit events, want 2", n)
	}
}

func decodeCanonical(t *testing.T, b []byte) Canonical {
	t.Helper()
	var c Canonical
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func rawCanonical(t *testing.T, pool *pgxpool.Pool, signalType string) []byte {
	t.Helper()
	var b []byte
	if err := pool.QueryRow(context.Background(), `
SELECT canonical FROM elitea_runtime.security_signals WHERE signal_type = $1 ORDER BY id LIMIT 1`, signalType).Scan(&b); err != nil {
		t.Fatal(err)
	}
	return b
}
