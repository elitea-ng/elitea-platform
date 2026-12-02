package main

// The admin.access.changed events of `elitea-main admin-role` (ADR-0059 R1.5,
// the prerequisite of R1.6): each of grant, revoke and reset appends one
// with the source `operator` beside its grant_changed event, in the same
// transaction, and a failure of either append rolls the change and both
// events back. CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// operatorEvent is one outbox row of the command: its type, the transaction
// that wrote it, and the access change of an admin.access.changed event.
type operatorEvent struct {
	eventType string
	xmin      string
	subject   string
	principal string
	access    struct {
		Kind        string   `json:"kind"`
		Mode        string   `json:"mode"`
		Source      string   `json:"source"`
		Before      []string `json:"before"`
		After       []string `json:"after"`
		Fields      []string `json:"fields"`
		LockedRoles []string `json:"locked_roles"`
	}
}

// keepAnAdministrator gives another account super_admin, so a revoke of the
// account under test is not the last administrator's; it returns the number
// of events that wrote.
func keepAnAdministrator(t *testing.T, pool *pgxpool.Pool, dsn string) int {
	t.Helper()
	other := adminRoleAccount(t, pool, "operator-keeper@corp.example")
	runAdminRoleAgainst(t, dsn, "grant", strconv.FormatInt(other, 10), "super_admin").
		expect(t, adminRoleExitOK, "granted super_admin")
	return len(operatorEvents(t, pool))
}

func operatorEvents(t *testing.T, pool *pgxpool.Pool) []operatorEvent {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
SELECT event_type, xmin::text, COALESCE(event->>'subject', ''),
       COALESCE(event->'data'->>'principal_ref', ''), COALESCE(event->'data'->'access', 'null'::jsonb)
FROM elitea_runtime.security_audit_outbox
WHERE event_type IN ($1, $2) ORDER BY seq`,
		string(securityaudit.TypeGrantChanged), string(securityaudit.TypeAdminAccessChanged))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []operatorEvent
	for rows.Next() {
		var event operatorEvent
		var access []byte
		if err := rows.Scan(&event.eventType, &event.xmin, &event.subject, &event.principal, &access); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(access, &event.access); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

// requirePair asserts that the last two events are one grant_changed and one
// admin.access.changed written by the same transaction, and returns the
// latter.
func requirePair(t *testing.T, events []operatorEvent) operatorEvent {
	t.Helper()
	if len(events) < 2 {
		t.Fatalf("events = %+v, want a grant_changed and an admin.access.changed", events)
	}
	legacy, access := events[len(events)-2], events[len(events)-1]
	if legacy.eventType != string(securityaudit.TypeGrantChanged) ||
		access.eventType != string(securityaudit.TypeAdminAccessChanged) {
		t.Fatalf("event types = %s, %s; want grant_changed then admin.access.changed", legacy.eventType, access.eventType)
	}
	if legacy.xmin != access.xmin {
		t.Fatalf("the two events were written by transactions %s and %s, want one", legacy.xmin, access.xmin)
	}
	if access.principal != "" || access.access.Source != "operator" || access.access.Mode != adminaccess.ModeAdministration {
		t.Fatalf("admin.access.changed = %+v, want no actor, source operator, mode administration", access)
	}
	return access
}

func requireOutboxVerifies(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	report, err := securityaudit.Verify(t.Context(), pool, securityaudit.SourceOutbox, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if report.Break != nil || report.Checked == 0 {
		t.Fatalf("verify: %+v, want an unbroken non-empty chain", report)
	}
}

// grant and revoke append a role_assignment, reset a role_permissions, each
// beside its grant_changed event in the same transaction, naming the locked
// role it touched; the chain verifies.
func TestAdminRoleAppendsAnOperatorAccessChangedEventPerChange(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	kept := keepAnAdministrator(t, pool, dsn)
	id := adminRoleAccount(t, pool, "operator-events@corp.example")
	subject := "user/" + strconv.FormatInt(id, 10)

	runAdminRoleAgainst(t, dsn, "grant", strconv.FormatInt(id, 10), "admin").expect(t, adminRoleExitOK, "granted admin")
	granted := requirePair(t, operatorEvents(t, pool))
	if len(granted.access.Fields) != 0 {
		t.Fatalf("a grant without the override carries fields %v", granted.access.Fields)
	}
	if granted.subject != subject || granted.access.Kind != "role_assignment" ||
		len(granted.access.Before) != 0 || !slices.Equal(granted.access.After, []string{"admin"}) ||
		!slices.Equal(granted.access.LockedRoles, []string{"admin"}) {
		t.Fatalf("grant: %+v", granted)
	}

	runAdminRoleAgainst(t, dsn, "revoke", strconv.FormatInt(id, 10), "admin").expect(t, adminRoleExitOK, "revoked admin")
	revoked := requirePair(t, operatorEvents(t, pool))
	if revoked.subject != subject || revoked.access.Kind != "role_assignment" ||
		!slices.Equal(revoked.access.Before, []string{"admin"}) || len(revoked.access.After) != 0 ||
		!slices.Equal(revoked.access.LockedRoles, []string{"admin"}) {
		t.Fatalf("revoke: %+v", revoked)
	}

	extra := adminaccess.ConfigurationServiceDescriptors
	if _, err := pool.Exec(t.Context(), `
INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT id, $1 FROM public.auth_core__role WHERE mode = 'administration' AND name = 'admin'`, extra); err != nil {
		t.Fatal(err)
	}
	runAdminRoleAgainst(t, dsn, "reset", "admin").expect(t, adminRoleExitOK, "admin: removed "+extra)
	reset := requirePair(t, operatorEvents(t, pool))
	declared, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleAdmin)
	if reset.subject != "role/administration:admin" || reset.access.Kind != "role_permissions" ||
		!slices.Contains(reset.access.Before, extra) || !slices.Equal(reset.access.After, declared.Set()) ||
		!slices.Equal(reset.access.LockedRoles, []string{"admin"}) {
		t.Fatalf("reset: kind %s subject %s locked %v", reset.access.Kind, reset.subject, reset.access.LockedRoles)
	}

	if events := operatorEvents(t, pool); len(events) != kept+6 {
		t.Fatalf("events = %d, want three pairs", len(events))
	}
	requireOutboxVerifies(t, pool)
}

// A failed admin.access.changed append fails the command and rolls back the
// change and its grant_changed event, for each sub-command.
func TestAdminRoleRollsBackWhenTheAccessChangedAppendFails(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	keepAnAdministrator(t, pool, dsn)
	id := adminRoleAccount(t, pool, "operator-fault@corp.example")
	user := strconv.FormatInt(id, 10)
	runAdminRoleAgainst(t, dsn, "grant", user, "admin").expect(t, adminRoleExitOK, "granted admin")
	if _, err := pool.Exec(t.Context(), `
INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT id, $1 FROM public.auth_core__role WHERE mode = 'administration' AND name = 'admin'`,
		adminaccess.ConfigurationServiceDescriptors); err != nil {
		t.Fatal(err)
	}
	before := len(operatorEvents(t, pool))

	original := adminRoleAccessAppender
	t.Cleanup(func() { adminRoleAccessAppender = original })
	adminRoleAccessAppender = func() (securityaudit.Appender, error) {
		return securityaudit.FailingAppender{Err: errors.New("injected")}, nil
	}

	second := adminRoleAccount(t, pool, "operator-fault-2@corp.example")
	for _, args := range [][]string{
		{"grant", strconv.FormatInt(second, 10), "admin"},
		{"revoke", user, "admin"},
		{"reset", "admin"},
	} {
		run := runAdminRoleAgainst(t, dsn, args...)
		run.expect(t, adminRoleExitFailed, "nothing was changed")
		run.expect(t, adminRoleExitFailed, "injected")
	}
	requireNothingChanged(t, pool, id, second, before)
}

// A failed grant_changed append (the outbox refuses that type) fails the
// command before the admin.access.changed event, and rolls everything back.
func TestAdminRoleRollsBackWhenTheGrantChangedAppendFails(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	keepAnAdministrator(t, pool, dsn)
	id := adminRoleAccount(t, pool, "operator-legacy-fault@corp.example")
	user := strconv.FormatInt(id, 10)
	runAdminRoleAgainst(t, dsn, "grant", user, "admin").expect(t, adminRoleExitOK, "granted admin")
	if _, err := pool.Exec(t.Context(), `
INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT id, $1 FROM public.auth_core__role WHERE mode = 'administration' AND name = 'admin'`,
		adminaccess.ConfigurationServiceDescriptors); err != nil {
		t.Fatal(err)
	}
	before := len(operatorEvents(t, pool))
	if _, err := pool.Exec(t.Context(), `
CREATE FUNCTION pg_temp_refuse_grant_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.event_type = '`+string(securityaudit.TypeGrantChanged)+`' THEN
    RAISE EXCEPTION 'injected';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER refuse_grant_changed BEFORE INSERT ON elitea_runtime.security_audit_outbox
FOR EACH ROW EXECUTE FUNCTION pg_temp_refuse_grant_changed();`); err != nil {
		t.Fatal(err)
	}

	second := adminRoleAccount(t, pool, "operator-legacy-fault-2@corp.example")
	for _, args := range [][]string{
		{"grant", strconv.FormatInt(second, 10), "admin"},
		{"revoke", user, "admin"},
		{"reset", "admin"},
	} {
		run := runAdminRoleAgainst(t, dsn, args...)
		run.expect(t, adminRoleExitFailed, "nothing was changed")
		run.expect(t, adminRoleExitFailed, "injected")
	}
	requireNothingChanged(t, pool, id, second, before)
}

// requireNothingChanged: holder still holds admin, second holds nothing, the
// extra permission is still on admin, and no event was added.
func requireNothingChanged(t *testing.T, pool *pgxpool.Pool, holder, second int64, events int) {
	t.Helper()
	if got := heldAdministrationRoles(t, pool, holder); !slices.Equal(got, []string{"admin"}) {
		t.Fatalf("a failed revoke changed the roles: %v", got)
	}
	if got := heldAdministrationRoles(t, pool, second); len(got) != 0 {
		t.Fatalf("a failed grant left %v", got)
	}
	got, err := adminaccess.CentralRolePermissions(t.Context(), pool, adminaccess.ModeAdministration, []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, adminaccess.ConfigurationServiceDescriptors) {
		t.Fatal("a failed reset changed the set")
	}
	if after := len(operatorEvents(t, pool)); after != events {
		t.Fatalf("a failed command left %d events, want %d", after, events)
	}
	if history := operatorHistory(t, pool, second); len(history) != 0 {
		t.Fatalf("a failed grant left history: %v", history)
	}
}
