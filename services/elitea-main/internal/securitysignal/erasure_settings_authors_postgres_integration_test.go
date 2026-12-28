package securitysignal_test

// The account delete clears a deleted person as the author of the security
// signal settings (issue 3346, shared 0363): the project severity overrides
// of shared 0303 (by user id) and the platform security_signals section of
// centry.platform_config and, since issue 3436, every other section of it (by
// e-mail, by decimal id or as user:<id>). The settings stay in force and
// every other author is untouched. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestDeletingAUserClearsThemAsSecuritySignalSettingsAuthor(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	caller := createUser(t, pool, "settings-author-caller@example.com")
	victim := createUser(t, pool, "settings-author-victim@example.com")
	other := createUser(t, pool, "settings-author-other@example.com")

	for _, row := range []struct {
		project int64
		signal  string
		author  objectids.UserID
	}{{61, "access.authz_denied", victim}, {61, "access.authn_failed", other}, {62, "access.authz_denied", victim}} {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_project_settings (project_id, signal_type, row_key, severity, updated_by)
VALUES ($1, $2, '', 'critical', $3)`, testProjectOf(row.project), row.signal, row.author); err != nil {
			t.Fatalf("seed a project override: %v", err)
		}
	}
	// The platform section: one key saved by the victim through the admin
	// form (the e-mail, in another case), one by the victim without an
	// e-mail (the decimal id), one by another person.
	for key, author := range map[string]string{
		"fixture_by_email": "Settings-Author-Victim@example.com",
		"fixture_by_id":    victim.String(),
		"fixture_other":    "settings-author-other@example.com",
	} {
		if _, err := pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ('security_signals', $1, 'true'::jsonb, now() AT TIME ZONE 'UTC', $2)`, key, author); err != nil {
			t.Fatalf("seed the platform section: %v", err)
		}
	}
	// Every other section loses the author too (issue 3436): one saved
	// through an admin form (the e-mail), one by the Microsoft apps
	// settings (user:<id>), and one written by the platform itself, which
	// names no person and keeps its author.
	for _, row := range [][3]string{
		{"fixture_other_section", "k", "settings-author-victim@example.com"},
		{"fixture_microsoft_section", "k", userref.Ref(victim)},
		{"fixture_system_section", "k", "elitea-main"},
	} {
		if _, err := pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, '{"kept": true}'::jsonb, now() AT TIME ZONE 'UTC', $3)`, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}

	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusOK {
		t.Fatalf("bulk delete status %d", code)
	}
	if userExists(t, pool, victim) {
		t.Fatal("the account was not deleted")
	}

	rows, err := pool.Query(ctx, `
SELECT right(project_id::text, 12)::bigint, signal_type, severity, updated_by FROM elitea_runtime.security_signal_project_settings
 WHERE project_id IN ($1, $2) ORDER BY project_id, signal_type`, testProjectOf(61), testProjectOf(62))
	if err != nil {
		t.Fatal(err)
	}
	type override struct {
		severity string
		author   *objectids.UserID
	}
	got := map[string]override{}
	for rows.Next() {
		var (
			project  int64
			signal   string
			severity string
			author   *objectids.UserID
		)
		if err := rows.Scan(&project, &signal, &severity, &author); err != nil {
			t.Fatal(err)
		}
		got[strconv.FormatInt(project, 10)+"/"+signal] = override{severity: severity, author: author}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("overrides after the delete: %v, want all three kept", got)
	}
	for _, key := range []string{"61/access.authz_denied", "62/access.authz_denied"} {
		if o := got[key]; o.author != nil || o.severity != "critical" {
			t.Fatalf("%s: author %v severity %s, want no author and the override kept", key, o.author, o.severity)
		}
	}
	if o := got["61/access.authn_failed"]; o.author == nil || *o.author != other {
		t.Fatalf("another author's override changed: %v", o.author)
	}

	authors := map[string]*string{}
	cfg, err := pool.Query(ctx, `SELECT section || '/' || key, updated_by FROM centry.platform_config
 WHERE section IN ('security_signals', 'fixture_other_section', 'fixture_microsoft_section', 'fixture_system_section')`)
	if err != nil {
		t.Fatal(err)
	}
	for cfg.Next() {
		var (
			key    string
			author *string
		)
		if err := cfg.Scan(&key, &author); err != nil {
			t.Fatal(err)
		}
		authors[key] = author
	}
	if err := cfg.Err(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"security_signals/fixture_by_email", "security_signals/fixture_by_id"} {
		if a, ok := authors[key]; !ok || a != nil {
			t.Fatalf("%s: the deleted author is still named (%v, present %v)", key, a, ok)
		}
	}
	if a := authors["security_signals/fixture_other"]; a == nil || *a != "settings-author-other@example.com" {
		t.Fatalf("another author of the platform section changed: %v", a)
	}
	for _, key := range []string{"fixture_other_section/k", "fixture_microsoft_section/k"} {
		if a, ok := authors[key]; !ok || a != nil {
			t.Fatalf("%s: the deleted author is still named in another section (%v, present %v)", key, a, ok)
		}
	}
	if a := authors["fixture_system_section/k"]; a == nil || *a != "elitea-main" {
		t.Fatalf("a system author was cleared: %v", a)
	}
	// The values are untouched.
	var kept int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.platform_config
 WHERE section IN ('fixture_other_section', 'fixture_microsoft_section', 'fixture_system_section') AND value = '{"kept": true}'::jsonb`).Scan(&kept); err != nil || kept != 3 {
		t.Fatalf("section values after the delete: %d kept (%v), want 3", kept, err)
	}

	// The settings themselves read as before, with no author (the store's
	// reader accepts the NULL).
	var n int
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_project_settings
 WHERE project_id = $1 AND updated_by IS NULL`, testProjectOf(61)).Scan(&n)
	}); err != nil || n != 1 {
		t.Fatalf("project 61 rows without an author = %d (%v), want 1", n, err)
	}
}

// Without the signal erasure wired (no eraser), the account delete still
// clears the person as the author of a project override.
func TestDeletingAUserClearsTheOverrideAuthorWithoutTheSignalEraser(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	caller := createUser(t, pool, "settings-noeraser-caller@example.com")
	victim := createUser(t, pool, "settings-noeraser-victim@example.com")
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_project_settings (project_id, signal_type, row_key, severity, updated_by)
VALUES ($2, 'access.authz_denied', '', 'critical', $1)`, victim, testProjectOf(63)); err != nil {
		t.Fatalf("seed a project override: %v", err)
	}
	if code := deleteThroughAdmin(t, pool, nil, caller, victim); code != http.StatusOK {
		t.Fatalf("bulk delete status %d", code)
	}
	var author *objectids.UserID
	var severity string
	if err := pool.QueryRow(ctx, `SELECT severity, updated_by FROM elitea_runtime.security_signal_project_settings
 WHERE project_id = $1 AND signal_type = 'access.authz_denied'`, testProjectOf(63)).Scan(&severity, &author); err != nil {
		t.Fatal(err)
	}
	if author != nil || severity != "critical" {
		t.Fatalf("override after the delete: author %v severity %s, want no author and the override kept", author, severity)
	}
}

// An address another living account holds is not the deleted person's: the
// platform section keeps it as the author.
func TestPlatformSettingsAuthorErasureNeverMatchesALivingAccount(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	victim := createUser(t, pool, "settings-shared-victim@example.com")
	// A second account with the same address in another case.
	living := createUser(t, pool, "SETTINGS-SHARED-VICTIM@example.com")
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ('security_signals', 'fixture_shared', 'true'::jsonb, now() AT TIME ZONE 'UTC', 'settings-shared-victim@example.com')`); err != nil {
		t.Fatal(err)
	}
	var cleared int64
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		cleared, err = securitysignal.ClearSettingsAuthors(ctx, tx, []objectids.UserID{victim})
		return err
	}); err != nil {
		t.Fatalf("ClearSettingsAuthors: %v", err)
	}
	if cleared != 0 {
		t.Fatalf("cleared %d rows of an address account %s still holds", cleared, living)
	}
	if _, err := securitysignal.ClearSettingsAuthors(ctx, nil, []objectids.UserID{victim}); err == nil {
		t.Fatal("no transaction was accepted")
	}
}

// The account delete clears a deleted person as the author of a project's
// excerpt switch (shared 0383, ADR-0058 E7.2a); the switch stays as it is
// and another author is untouched.
func TestDeletingAUserClearsThemAsExcerptSwitchAuthor(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	caller := createUser(t, pool, "excerpt-author-caller@example.com")
	victim := createUser(t, pool, "excerpt-author-victim@example.com")
	other := createUser(t, pool, "excerpt-author-other@example.com")
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_project_content (project_id, excerpt_enabled, updated_by)
VALUES ($3, true, $1), ($4, false, $2)`, victim, other, testProjectOf(71), testProjectOf(72)); err != nil {
		t.Fatalf("seed the switches: %v", err)
	}
	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusOK {
		t.Fatalf("bulk delete status %d", code)
	}
	for project, want := range map[int64]struct {
		enabled bool
		author  *objectids.UserID
	}{71: {true, nil}, 72: {false, &other}} {
		var (
			enabled bool
			author  *objectids.UserID
		)
		if err := pool.QueryRow(ctx, `SELECT excerpt_enabled, updated_by FROM elitea_runtime.security_signal_project_content WHERE project_id = $1`, testProjectOf(project)).Scan(&enabled, &author); err != nil {
			t.Fatal(err)
		}
		if enabled != want.enabled || (author == nil) != (want.author == nil) || (author != nil && *author != *want.author) {
			t.Errorf("project %d: enabled %v author %v, want %v %v", project, enabled, author, want.enabled, want.author)
		}
	}
}
