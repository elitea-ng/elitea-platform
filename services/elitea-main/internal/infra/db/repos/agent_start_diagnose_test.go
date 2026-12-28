package repos

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type stubDiagnoseRow struct {
	code string
	err  error
}

func (r stubDiagnoseRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) > 0 {
		if ptr, ok := dest[0].(*string); ok {
			*ptr = r.code
		}
	}
	return nil
}

type stubDiagnoseExecutor struct {
	codeForCall func(sql string, args []any) (string, error)
}

func (e *stubDiagnoseExecutor) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (e *stubDiagnoseExecutor) QueryRow(_ context.Context, sql string, args ...any) sqlRow {
	code, err := e.codeForCall(sql, args)
	return stubDiagnoseRow{code: code, err: err}
}

func (e *stubDiagnoseExecutor) Query(_ context.Context, _ string, _ ...any) (sqlRows, error) {
	return nil, nil
}

func TestDiagnoseAdhocAndRegenerationSQLInvariants(t *testing.T) {
	t.Parallel()

	if strings.Contains(diagnoseCurrentAdhocTurnSQL, "'caller_not_participant'") {
		t.Fatalf("diagnoseCurrentAdhocTurnSQL must not emit caller_not_participant externally")
	}
	if !strings.Contains(diagnoseCurrentAdhocTurnSQL, "support_assistant_context") {
		t.Fatalf("diagnoseCurrentAdhocTurnSQL must mirror the support_assistant_context exemption")
	}
	if strings.Contains(diagnoseCurrentRegenerationSQL, "'caller_not_participant'") {
		t.Fatalf("diagnoseCurrentRegenerationSQL must not emit caller_not_participant externally")
	}
	if !strings.Contains(diagnoseCurrentRegenerationSQL, `~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'`) {
		t.Fatalf("diagnoseCurrentRegenerationSQL must guard the project_id cast to uuid with the GUID regex")
	}
	notParticipIdx := strings.Index(diagnoseCurrentRegenerationSQL, "THEN 'response_missing'")
	questionMissingIdx := strings.Index(diagnoseCurrentRegenerationSQL, "THEN 'question_missing'")
	if notParticipIdx < 0 || questionMissingIdx < 0 || notParticipIdx > questionMissingIdx {
		t.Fatalf("diagnoseCurrentRegenerationSQL must check participation before question_missing")
	}
}

func TestDiagnoseNonParticipantProducesUniformRefusal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	nonexistentConv := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	otherConv := pgtype.UUID{Bytes: [16]byte{2}, Valid: true}
	questionID := pgtype.UUID{Bytes: [16]byte{3}, Valid: true}

	adhocExec := &stubDiagnoseExecutor{
		codeForCall: func(_ string, args []any) (string, error) {
			// Both nonexistent conversation and same-project non-participant map to conversation_missing.
			conv := args[0].(pgtype.UUID)
			actor := args[1].(objectids.UserID)
			if conv == nonexistentConv || (conv == otherConv && actor == objectids.UserIDFromTestNumber(999)) {
				return string(agentexecutionapp.RefusalConversationMissing), nil
			}
			return "unknown", nil
		},
	}

	missingRefusal := diagnoseAdhocNoRow(ctx, adhocExec, nonexistentConv, objectids.UserIDFromTestNumber(11), objectids.ParticipantIDFromTestNumber(21), objectids.ProjectIDFromTestNumber(1), questionID)
	nonParticipantRefusal := diagnoseAdhocNoRow(ctx, adhocExec, otherConv, objectids.UserIDFromTestNumber(999), objectids.ParticipantIDFromTestNumber(21), objectids.ProjectIDFromTestNumber(1), questionID)
	if !errors.Is(missingRefusal, agentexecutionapp.ErrUnsupportedCurrentAgentStart) ||
		!errors.Is(nonParticipantRefusal, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf("expected ErrUnsupportedCurrentAgentStart for both refusals")
	}
	if missingRefusal.Error() != nonParticipantRefusal.Error() {
		t.Fatalf("non-participant refusal %q differs from missing refusal %q", nonParticipantRefusal.Error(), missingRefusal.Error())
	}

	regenExec := &stubDiagnoseExecutor{
		codeForCall: func(_ string, args []any) (string, error) {
			resp := args[0].(pgtype.UUID)
			actor := args[1].(objectids.UserID)
			if resp == nonexistentConv || (resp == otherConv && actor == objectids.UserIDFromTestNumber(999)) {
				return string(agentexecutionapp.RefusalResponseMissing), nil
			}
			return "unknown", nil
		},
	}
	regenMissing := diagnoseRegenerationNoRow(ctx, regenExec, nonexistentConv, objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(1))
	regenNonPart := diagnoseRegenerationNoRow(ctx, regenExec, otherConv, objectids.UserIDFromTestNumber(999), objectids.ProjectIDFromTestNumber(1))
	if regenMissing.Error() != regenNonPart.Error() {
		t.Fatalf("regeneration non-participant refusal %q differs from missing refusal %q", regenNonPart.Error(), regenMissing.Error())
	}
}
