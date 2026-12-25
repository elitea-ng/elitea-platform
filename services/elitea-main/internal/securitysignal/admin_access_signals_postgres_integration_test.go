package securitysignal

// The R1.6 producer (issue #2510) against a real PostgreSQL: the
// admin.access.changed event appended by securityaudit.PostgresAppender
// derives its signal in the same transaction. The writers' own tests (admin
// routes, bootstrap, SCIM, provisional grants, review confirmation,
// operator command) prove each path reaches the appender with the producer
// installed. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

type storedSignal struct {
	Type      string
	Severity  Severity
	ProjectID int64
	Labels    []string
	Target    *Target
}

func adminSignals(t *testing.T, pool *pgxpool.Pool) []storedSignal {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT canonical FROM elitea_runtime.security_signals WHERE signal_type = ANY($1) ORDER BY id`,
		[]string{TypeAdminRoleChanged, TypeAdminMembershipGranted, TypeLLMRouteChanged})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	var out []storedSignal
	for _, b := range raw {
		var c Canonical
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, storedSignal{Type: c.Signal.Type, Severity: c.Signal.Severity, ProjectID: numberOfTestGUID(c.ProjectGUID), Labels: c.Signal.Labels, Target: c.Target})
	}
	return out
}

func installTestProducer(t *testing.T) {
	t.Helper()
	t.Cleanup(InstallAuditSignals(newTestIngester()))
}

// appendAccessChange appends one admin.access.changed event, as a writer
// does, in its own committed transaction, and answers its audit event id.
func appendAccessChange(t *testing.T, pool *pgxpool.Pool, c securityaudit.AdminAccessChanged) string {
	t.Helper()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/test")
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		record, err := appender.AppendRecord(context.Background(), tx, securityaudit.NewAdminAccessChanged(c))
		id = record.EventID
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	return id
}

func countAuditEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_type = $1`,
		string(securityaudit.TypeAdminAccessChanged)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func hasLabel(s storedSignal, label string) bool {
	for _, l := range s.Labels {
		if l == label {
			return true
		}
	}
	return false
}

func roleAssignment(actor objectids.UserID, roles []string, elevation string) securityaudit.AdminAccessChanged {
	return securityaudit.AdminAccessChanged{
		ActorUserID: actor, SubjectType: "user", SubjectID: "00000000-0000-0000-0000-000000000009",
		Change: securityaudit.AccessChange{
			Kind: securityaudit.AccessRoleAssignment, Mode: "administration", Source: "console",
			After: roles, LockedRoles: roles, ElevationID: elevation,
		},
	}
}

func membership(actor objectids.UserID, project int64, facts securityaudit.MembershipFacts, elevation string) securityaudit.AdminAccessChanged {
	return securityaudit.AdminAccessChanged{
		ActorUserID: actor, SubjectType: "user", SubjectID: "00000000-0000-0000-0000-000000000009", TenantProjectID: objectids.V4FromTestNumber[objectids.ProjectID](uint64(project)),
		Change: securityaudit.AccessChange{
			Kind: securityaudit.AccessProjectMembership, After: []string{"viewer"}, Membership: &facts, ElevationID: elevation,
		},
	}
}

func providerRoute(actor objectids.UserID, elevation string) securityaudit.AdminAccessChanged {
	return securityaudit.AdminAccessChanged{
		ActorUserID: actor, SubjectType: "global_provider", SubjectID: "5",
		Change: securityaudit.AccessChange{
			Kind: securityaudit.AccessGlobalProviderRoute, Fields: []string{"data.base_url"}, ElevationID: elevation,
		},
	}
}

func reidentifyAdded(actor objectids.UserID, elevation string) securityaudit.AdminAccessChanged {
	return securityaudit.AdminAccessChanged{
		ActorUserID: actor, SubjectType: "role", SubjectID: "administration:investigators",
		Change: securityaudit.AccessChange{
			Kind: securityaudit.AccessRolePermissions, Mode: "administration",
			Before: []string{"security.signals.view"}, After: []string{PermissionReidentify, "security.signals.view"},
			ElevationID: elevation,
		},
	}
}

func TestAssigningAdminGivesOneHighSignalThatNamesTheAuditEvent(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installTestProducer(t)
	id := appendAccessChange(t, pool, roleAssignment(objectids.UserIDFromTestNumber(7), []string{"admin"}, ""))
	got := adminSignals(t, pool)
	if len(got) != 1 {
		t.Fatalf("%d signals, want 1", len(got))
	}
	s := got[0]
	if s.Type != TypeAdminRoleChanged || s.Severity != SeverityHigh || s.ProjectID != 0 {
		t.Fatalf("signal %+v", s)
	}
	if !hasLabel(s, LabelAuditEvent+id) || !hasLabel(s, LabelRating+RatingRaised) {
		t.Fatalf("labels %v do not name audit event %s", s.Labels, id)
	}
}

func TestCentralMembershipSignals(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installTestProducer(t)

	appendAccessChange(t, pool, membership(objectids.UserIDFromTestNumber(7), 42, securityaudit.MembershipFacts{}, ""))
	got := adminSignals(t, pool)
	if len(got) != 1 || got[0].Type != TypeAdminMembershipGranted || got[0].Severity != SeverityMedium || got[0].ProjectID != 42 {
		t.Fatalf("a non-member adding a person with no administration role: %+v", got)
	}
	// The signal names the account that received the membership, by its
	// surrogate, never its user id (#2578).
	var member string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		member, err = SurrogateFor(context.Background(), tx, objectids.UserIDFromTestNumber(9))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if tg := got[0].Target; tg == nil || *tg != (Target{Type: "user", ID: member}) {
		t.Fatalf("membership target %+v, want the member's surrogate", tg)
	}

	appendAccessChange(t, pool, membership(objectids.UserIDFromTestNumber(7), 42, securityaudit.MembershipFacts{MemberHoldsAdminRole: true}, ""))
	got = adminSignals(t, pool)
	if len(got) != 2 || got[1].Severity != SeverityHigh {
		t.Fatalf("adding a holder of an administration role: %+v", got)
	}

	appendAccessChange(t, pool, membership(objectids.UserIDFromTestNumber(7), 42, securityaudit.MembershipFacts{ActorIsMember: true, MemberHoldsAdminRole: true}, ""))
	if got = adminSignals(t, pool); len(got) != 2 {
		t.Fatalf("a member of the project adding someone gave a signal: %+v", got)
	}
	if n := countAuditEvents(t, pool); n != 3 {
		t.Fatalf("%d audit events, want 3", n)
	}
}

func TestProviderRouteChangeGivesOneSignal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installTestProducer(t)
	appendAccessChange(t, pool, providerRoute(objectids.UserIDFromTestNumber(7), ""))
	got := adminSignals(t, pool)
	if len(got) != 1 || got[0].Type != TypeLLMRouteChanged || got[0].Severity != SeverityHigh || got[0].ProjectID != 0 {
		t.Fatalf("signals %+v", got)
	}
}

func TestAddingReidentifyToACustomRoleIsHigh(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installTestProducer(t)
	appendAccessChange(t, pool, reidentifyAdded(objectids.UserIDFromTestNumber(7), ""))
	got := adminSignals(t, pool)
	if len(got) != 1 || got[0].Type != TypeAdminRoleChanged || got[0].Severity != SeverityHigh {
		t.Fatalf("signals %+v", got)
	}
}

func TestChangesUnderAnElevationAreCritical(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installTestProducer(t)
	const elevation = "0193a3f1-0000-7000-8000-000000000001"
	appendAccessChange(t, pool, roleAssignment(objectids.UserIDFromTestNumber(7), []string{"helpdesk"}, elevation))
	appendAccessChange(t, pool, membership(objectids.UserIDFromTestNumber(7), 42, securityaudit.MembershipFacts{}, elevation))
	appendAccessChange(t, pool, providerRoute(objectids.UserIDFromTestNumber(7), elevation))
	appendAccessChange(t, pool, reidentifyAdded(objectids.UserIDFromTestNumber(7), elevation))
	got := adminSignals(t, pool)
	if len(got) != 4 {
		t.Fatalf("%d signals, want 4", len(got))
	}
	for _, s := range got {
		if s.Severity != SeverityCritical || !hasLabel(s, LabelRating+RatingBreakGlass) || !hasLabel(s, LabelElevation+elevation) {
			t.Errorf("signal %+v under an elevation", s)
		}
	}
}

// A refused, failing or panicking producer never fails the append or rolls
// back the change; without a producer the append works as before.
func TestAProducerFailureNeverFailsTheAdminChange(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"no deployment key": func(t *testing.T) {
			t.Cleanup(InstallAuditSignals(NewIngester(IngesterConfig{})))
		},
		"observer error after a failed statement": func(t *testing.T) {
			t.Cleanup(securityaudit.InstallAppendObserver(func(ctx context.Context, tx pgx.Tx, _ securityaudit.SecurityEvent) error {
				_, err := tx.Exec(ctx, `SELECT 1/0`)
				return err
			}, securityaudit.TypeAdminAccessChanged))
		},
		"observer panic": func(t *testing.T) {
			t.Cleanup(securityaudit.InstallAppendObserver(func(context.Context, pgx.Tx, securityaudit.SecurityEvent) error {
				panic("producer bug")
			}, securityaudit.TypeAdminAccessChanged))
		},
		"observer error": func(t *testing.T) {
			t.Cleanup(securityaudit.InstallAppendObserver(func(context.Context, pgx.Tx, securityaudit.SecurityEvent) error {
				return errors.New("refused")
			}, securityaudit.TypeAdminAccessChanged))
		},
		"no observer installed": func(t *testing.T) {
			t.Cleanup(securityaudit.InstallAppendObserver(nil))
		},
	}
	for name, install := range cases {
		t.Run(name, func(t *testing.T) {
			pool := newLedgerPool(t, 4)
			install(t)
			appender, err := securityaudit.NewPostgresAppender("elitea-main/test")
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			// The change and its event share the transaction; a row written
			// after the append must commit too, so the transaction is usable.
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if err := appender.Append(ctx, tx, securityaudit.NewAdminAccessChanged(roleAssignment(objectids.UserIDFromTestNumber(7), []string{"admin"}, ""))); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `CREATE TABLE public.r16_after_append (id int)`)
				return err
			}); err != nil {
				t.Fatalf("the admin change failed: %v", err)
			}
			if n := countAuditEvents(t, pool); n != 1 {
				t.Fatalf("%d audit events, want 1", n)
			}
			if got := adminSignals(t, pool); len(got) != 0 {
				t.Fatalf("signals %+v", got)
			}
			var exists bool
			if err := pool.QueryRow(ctx, `SELECT to_regclass('public.r16_after_append') IS NOT NULL`).Scan(&exists); err != nil || !exists {
				t.Fatalf("the write after the append did not commit: %v", err)
			}
		})
	}
}

// A rolled-back admin change leaves neither its event nor its signal.
func TestARolledBackChangeLeavesNoSignal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	installTestProducer(t)
	appender, err := securityaudit.NewPostgresAppender("elitea-main/test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rollback := errors.New("rollback")
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := appender.Append(ctx, tx, securityaudit.NewAdminAccessChanged(providerRoute(objectids.UserIDFromTestNumber(7), ""))); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if got := adminSignals(t, pool); len(got) != 0 || countAuditEvents(t, pool) != 0 {
		t.Fatalf("signals %+v after a rollback", got)
	}
}

// An observer sees only the event types it named: an append of another type
// does not call it (and opens no savepoint).
func TestAnObserverSeesOnlyTheTypesItNamed(t *testing.T) {
	pool := newLedgerPool(t, 4)
	var seen []securityaudit.EventType
	t.Cleanup(securityaudit.InstallAppendObserver(func(_ context.Context, _ pgx.Tx, e securityaudit.SecurityEvent) error {
		seen = append(seen, e.Type)
		return nil
	}, securityaudit.TypeAdminAccessChanged))
	appendAccessChange(t, pool, providerRoute(objectids.UserIDFromTestNumber(7), ""))
	appender, err := securityaudit.NewPostgresAppender("elitea-main/test")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		return appender.Append(context.Background(), tx, securityaudit.SecurityEvent{
			Type: securityaudit.TypeGrantChanged, Action: "grant.changed", Effect: securityaudit.EffectAllow,
			Reasons: []string{"source:operator"}, ResourceType: "user", ResourceID: "9",
		})
	}); err != nil {
		t.Fatalf("append grant.changed: %v", err)
	}
	if len(seen) != 1 || seen[0] != securityaudit.TypeAdminAccessChanged {
		t.Fatalf("the observer saw %v, want the admin.access.changed event only", seen)
	}
}

// A panic of the observer, which it cannot count itself, is logged.
func TestAnObserverPanicIsLogged(t *testing.T) {
	pool := newLedgerPool(t, 4)
	out := captureDefaultLog(t)
	t.Cleanup(securityaudit.InstallAppendObserver(func(context.Context, pgx.Tx, securityaudit.SecurityEvent) error {
		panic("producer bug")
	}, securityaudit.TypeAdminAccessChanged))
	id := appendAccessChange(t, pool, providerRoute(objectids.UserIDFromTestNumber(7), ""))
	if got := out.String(); !strings.Contains(got, "append observer failed") || !strings.Contains(got, "panicked") || !strings.Contains(got, id) {
		t.Fatalf("log %q does not report the panic of event %s", got, id)
	}
}
