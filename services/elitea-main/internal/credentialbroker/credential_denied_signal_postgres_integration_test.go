package credentialbroker

// ADR-0058 E2.7 (issue #2366): a credential deny through the broker writes
// exactly one decision event and one access.credential_denied that names
// it, in the same transaction; an allow writes none. CI-only: skipped
// without the integration database.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/mandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestPostgresCredentialDenyDerivesOneSignal(t *testing.T) {
	pool := newBrokerPool(t)
	signaltest.ApplyLedger(t, pool)
	signaltest.Install(t)
	audit, err := securityaudit.NewPostgresAppender("elitea-main/integration-test")
	require.NoError(t, err)

	// An allow writes a decision event and no signal (its own database: the
	// invocation row binds the request).
	allowPool := newBrokerPool(t)
	signaltest.ApplyLedger(t, allowPool)
	w := newWorld().withMandate(mandate.KindDelegatedBackground)
	allowed := redeem(t, brokerOver(t, w, allowPool, audit), w.request(t))
	require.NotNil(t, allowed.Envelope, "%+v", allowed.Denial)
	allowed.Envelope.Destroy()
	require.Equal(t, 1, count(t, allowPool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_type = $1`,
		string(securityaudit.TypeDecision)))
	require.Empty(t, signaltest.SignalsOf(t, allowPool, securitysignal.TypeCredentialDenied))

	// A grant for target A does not release target B's credential: one
	// deny decision event, one signal naming it.
	w = newWorld().withMandate(mandate.KindDelegatedBackground)
	w.context.CredentialReferences[0].CredentialReferenceID = tReferenceB
	w.context.CredentialReferences[0].TargetBindingID = tTargetB
	req := w.request(t)
	req.Invocation.CredentialReferenceID = tReferenceB
	denial := requireDenial(t, redeem(t, brokerOver(t, w, pool, audit), req), CodeDenied)

	var eventID, decisionID string
	require.NoError(t, pool.QueryRow(context.Background(), `
SELECT event_id::text, event->'data'->>'decision_id' FROM elitea_runtime.security_audit_outbox
WHERE event_type = $1 AND event->'data'->>'effect' = 'deny'`, string(securityaudit.TypeDecision)).Scan(&eventID, &decisionID))
	require.Equal(t, denial.DecisionID, decisionID)
	require.Equal(t, 1, count(t, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_type = $1`,
		string(securityaudit.TypeDecision)), "exactly one decision event")

	signals := signaltest.SignalsOf(t, pool, securitysignal.TypeCredentialDenied)
	require.Len(t, signals, 1)
	s := signals[0]
	require.Equal(t, tTenant, testNumber(s.ProjectID))
	named, ok := s.Label(securitysignal.LabelAuditEvent)
	require.True(t, ok)
	require.Equal(t, eventID, named)
	decision, ok := s.Label(securitysignal.LabelDecision)
	require.True(t, ok)
	require.Equal(t, decisionID, decision)
	reason, ok := s.Label(securitysignal.LabelReason)
	require.True(t, ok)
	require.Equal(t, "grant_missing", reason)
	require.Equal(t, "user", s.Actor.Type, "the subject principal is a person")
}
