package auth

// The first-login bootstrap grant derives access.admin_role_changed at high
// (source bootstrap, an administrator role) from its admin.access.changed
// event, in the sign-in's transaction (ADR-0059 R1.6, issue #2510). The
// actor is the system "bootstrap", never a person.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestAnInitialAdminFirstSignInDerivesOneHighSignal(t *testing.T) {
	pool := newFirstLoginPool(t)
	signaltest.ApplyLedger(t, pool)
	signaltest.Install(t)
	handler := (&OIDCHandler{pool: pool}).WithFirstLoginPolicy(
		FirstLoginPolicy{InitialGlobalAdmins: []string{"email:alice@corp.com"}})
	signInWithVerifiedOIDC(t, handler, "00000000-1111-2222-3333-888888888888", "alice@corp.com", true)

	var eventID string
	require.NoError(t, pool.QueryRow(context.Background(), `
SELECT event_id::text FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.admin.access.changed'`).Scan(&eventID))
	signals := signaltest.ForAuditEvent(t, pool, eventID)
	require.Len(t, signals, 1)
	require.Equal(t, securitysignal.TypeAdminRoleChanged, signals[0].Type)
	require.Equal(t, securitysignal.SeverityHigh, signals[0].Severity)
	require.Equal(t, securitysignal.Actor{Type: "system", ID: "bootstrap", Role: "subject"}, signals[0].Actor)
}
