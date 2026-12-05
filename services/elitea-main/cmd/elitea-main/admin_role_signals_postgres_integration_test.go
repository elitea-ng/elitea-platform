package main

// The operator command derives access.admin_role_changed from its
// admin.access.changed events only, never from its grant.changed events
// (ADR-0059 R1.6, issue #2510): source operator is high, and the actor is
// the system "operator". With the producer main installs and no deployment
// key (no key file configured) the command still succeeds and no signal is stored.
// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"strconv"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestAdminRoleDerivesOneSignalPerAccessChangedEvent(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	signaltest.Install(t)
	keepAnAdministrator(t, pool, dsn)
	id := adminRoleAccount(t, pool, "operator-signals@corp.example")

	runAdminRoleAgainst(t, dsn, "grant", strconv.FormatInt(id, 10), "admin").expect(t, adminRoleExitOK, "granted admin")
	runAdminRoleAgainst(t, dsn, "revoke", strconv.FormatInt(id, 10), "admin").expect(t, adminRoleExitOK, "revoked admin")

	var accessChanged int
	for _, e := range operatorEvents(t, pool) {
		if e.eventType == string(securityaudit.TypeAdminAccessChanged) {
			accessChanged++
		}
	}
	signals := signaltest.Signals(t, pool)
	if len(signals) != accessChanged || accessChanged != 3 {
		t.Fatalf("%d signals for %d admin.access.changed events (grant.changed must derive none)", len(signals), accessChanged)
	}
	for _, s := range signals {
		if s.Type != securitysignal.TypeAdminRoleChanged || s.Severity != securitysignal.SeverityHigh ||
			s.Actor != (securitysignal.Actor{Type: "system", ID: "operator", Role: "subject"}) {
			t.Errorf("signal %+v", s)
		}
	}
}

func TestAdminRoleWorksWithTheProducerMainInstalls(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	t.Cleanup(mustInstallSecuritySignals(t, func(string) (string, bool) { return "", false }, true).uninstall)
	id := adminRoleAccount(t, pool, "operator-nokey@corp.example")
	runAdminRoleAgainst(t, dsn, "grant", strconv.FormatInt(id, 10), "super_admin").expect(t, adminRoleExitOK, "granted super_admin")
	if got := signaltest.Signals(t, pool); len(got) != 0 {
		t.Fatalf("signals without a deployment key: %+v", got)
	}
	if n := len(operatorEvents(t, pool)); n != 2 {
		t.Fatalf("%d events, want the grant.changed and admin.access.changed pair", n)
	}
}
