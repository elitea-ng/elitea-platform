package repos

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	"github.com/jackc/pgx/v5"
)

// The diagnostic that runs after ResolveCurrentApplicationTurn finds no row
// must name the FIRST condition that failed (#2020). Each case breaks exactly
// one thing in an otherwise healthy fixture and reads the refusal the sender
// would get; the last case is the healthy fixture itself, which has no failing
// condition and must fall back to the generic sentence rather than guess.
func TestPostgresDiagnoseCurrentApplicationTurnNamesTheFailedCondition(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	const (
		healthyConversation = "10000000-0000-4000-8000-000000000031"
		toolkitConversation = "10000000-0000-4000-8000-000000000032"
		unknownConversation = "10000000-0000-4000-8000-0000000000ff"
		question            = "20000000-0000-4000-8000-000000000031"
	)
	cases := []struct {
		name         string
		mutate       string
		conversation string
		actor        objectids.UserID
		target       objectids.ParticipantID
		want         string
	}{
		{name: "conversation missing", conversation: unknownConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(21), want: "does not exist in this project"},
		{name: "caller not in conversation", conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(999), target: objectids.ParticipantIDFromTestNumber(21), want: "this conversation does not exist in this project"},
		{name: "agent not in conversation", conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(999), want: "is not part of this conversation"},
		{name: "participant is not an agent", conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(20), want: "is not an agent"},
		{
			name:         "agent of another project",
			mutate:       tq(`UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000031","project_id":"00000000-0000-0000-0000-000000000007"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000021'`),
			conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(21), want: "belongs to another project",
		},
		{
			name:         "saved version gone",
			mutate:       tq(`UPDATE p_00000000000000000000000000000001.chat_participant_mapping SET entity_settings = '{"version_id":"00000000-0000-0000-0000-000000000999"}'::jsonb WHERE participant_id = '00000000-0000-0000-0000-000000000021'`),
			conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(21), want: "no longer exists",
		},
		{
			name:         "conversation internal tool unknown",
			mutate:       tq(`UPDATE p_00000000000000000000000000000001.chat_conversations SET meta = '{"internal_tools":["bogus"]}'::jsonb WHERE id = '10000000-0000-4000-8000-000000000031'`),
			conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(21), want: "this conversation enables an internal tool",
		},
		{
			name:         "agent internal tool unknown",
			mutate:       tq(`UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"internal_tools":["bogus"]}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000041'`),
			conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(21), want: "the agent enables an internal tool",
		},
		{
			name:         "conversation summarized",
			mutate:       tq(`UPDATE p_00000000000000000000000000000001.chat_conversations SET meta = '{"context_analytics":{"last_summarization":{"summary_content":"earlier"}}}'::jsonb WHERE id = '10000000-0000-4000-8000-000000000031'`),
			conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(21), want: "was summarized",
		},
		// #3535: a toolkit participant no longer refuses an agent turn; one
		// of another project does, by name. A deleted toolkit refuses nothing
		// (#4081), so the diagnosis must not blame it.
		{
			name:         "toolkit participant whose toolkit is gone",
			mutate:       tq(`DELETE FROM p_00000000000000000000000000000001.elitea_tools WHERE id = '00000000-0000-0000-0000-000000000051'`),
			conversation: toolkitConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(30), want: "could not be matched",
		},
		{
			name:         "toolkit participant of another project",
			mutate:       tq(`UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000051","project_id":"00000000-0000-0000-0000-000000000007"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`),
			conversation: toolkitConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(30), want: "is not a toolkit of this project",
		},
		{name: "nothing failing", conversation: healthyConversation, actor: objectids.UserIDFromTestNumber(11), target: objectids.ParticipantIDFromTestNumber(21), want: "could not be matched"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
				t.Fatal(err)
			}
			if tc.mutate != "" {
				if _, err := tx.Exec(t.Context(), tc.mutate); err != nil {
					t.Fatal(err)
				}
			}
			refusal := currentApplicationTurnRefusal(
				t.Context(), pgxExecutor{queryer: tx},
				mustCurrentPGUUID(t, tc.conversation), tc.actor, tc.target, objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2),
				mustCurrentPGUUID(t, question),
			)
			if !errors.Is(refusal, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
				t.Fatalf("refusal = %v, want an unsupported start", refusal)
			}
			reasons := agentexecutionapp.UnsupportedReasons(refusal)
			if len(reasons) != 1 || !strings.Contains(reasons[0], tc.want) {
				t.Fatalf("reasons = %q, want one containing %q", reasons, tc.want)
			}
		})
	}
}

// brokenDiagnosis runs a statement that fails in place of the diagnostic.
type brokenDiagnosis struct{ sqlExecutor }

func (b brokenDiagnosis) QueryRow(ctx context.Context, _ string, _ ...any) sqlRow {
	return b.sqlExecutor.QueryRow(ctx, "SELECT 1/0")
}

// A diagnostic that fails must not abort the caller's transaction (SQLSTATE
// 25P02 on every later statement): it runs in a savepoint and the refusal
// falls back to the generic sentence.
func TestPostgresDiagnoseFailureLeavesTheTransactionUsable(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	refusal := currentApplicationTurnRefusal(
		t.Context(), brokenDiagnosis{pgxExecutor{queryer: tx}},
		mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031"), objectids.UserIDFromTestNumber(11), objectids.ParticipantIDFromTestNumber(21), objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2),
		mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000031"),
	)
	reasons := agentexecutionapp.UnsupportedReasons(refusal)
	if len(reasons) != 1 || !strings.Contains(reasons[0], "could not be matched") {
		t.Fatalf("reasons = %q", reasons)
	}
	if _, err := tx.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatalf("the transaction is aborted after a failed diagnosis: %v", err)
	}
}

func TestPostgresDiagnoseAdhocAndRegenerationNonEnumeration(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	const (
		adhocConversation   = "10000000-0000-4000-8000-000000000032"
		unknownConversation = "10000000-0000-4000-8000-0000000000fe"
		questionID          = "20000000-0000-4000-8000-000000000041"
		responseID          = "40000000-0000-4000-8000-000000000041"
		unknownResponse     = "40000000-0000-4000-8000-0000000000fe"
	)

	t.Run("adhoc non-participant matches missing conversation refusal", func(t *testing.T) {
		tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
			t.Fatal(err)
		}

		missingRefusal := diagnoseAdhocNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, unknownConversation), objectids.UserIDFromTestNumber(999), objectids.ParticipantIDFromTestNumber(23), objectids.ProjectIDFromTestNumber(1), mustCurrentPGUUID(t, questionID),
		)
		nonParticipantRefusal := diagnoseAdhocNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, adhocConversation), objectids.UserIDFromTestNumber(999), objectids.ParticipantIDFromTestNumber(23), objectids.ProjectIDFromTestNumber(1), mustCurrentPGUUID(t, questionID),
		)
		if missingRefusal.Error() != nonParticipantRefusal.Error() {
			t.Fatalf("non-participant refusal %q differs from missing refusal %q", nonParticipantRefusal, missingRefusal)
		}
		reasons := agentexecutionapp.UnsupportedReasons(nonParticipantRefusal)
		if len(reasons) != 1 || !strings.Contains(reasons[0], "does not exist in this project") {
			t.Fatalf("reasons = %q, want one containing %q", reasons, "does not exist in this project")
		}
	})

	t.Run("adhoc support_assistant_context exempted from context_message refusal", func(t *testing.T) {
		tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.chat_conversations SET meta = '{}'::jsonb WHERE id = '10000000-0000-4000-8000-000000000032'`)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, conversation_id, author_participant_id, created_at)
			VALUES ($1::uuid, '10000000-0000-4000-8000-000000000032', '00000000-0000-0000-0000-000000000020', now() AT TIME ZONE 'UTC')
		`), questionID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_message_items (id, message_group_id, item_type, order_index, created_at)
			VALUES ('00000000-0000-0000-0000-000000000601', $1::uuid, 'context_message', 0, now() AT TIME ZONE 'UTC')
		`), questionID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_messages_context (id, context_type, context_data)
			VALUES ('00000000-0000-0000-0000-000000000601', 'support_assistant_context', '{"user_id":"00000000-0000-0000-0000-000000000011","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb)
		`)); err != nil {
			t.Fatal(err)
		}

		refusal := diagnoseAdhocNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, adhocConversation), objectids.UserIDFromTestNumber(11), objectids.ParticipantIDFromTestNumber(23), objectids.ProjectIDFromTestNumber(1), mustCurrentPGUUID(t, questionID),
		)
		if strings.Contains(strings.Join(agentexecutionapp.UnsupportedReasons(refusal), " "), "context message") {
			t.Fatalf("support_assistant_context should be exempted, got %v", refusal)
		}

		if _, err := tx.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.chat_messages_context SET context_type = 'other_context' WHERE id = '00000000-0000-0000-0000-000000000601'`)); err != nil {
			t.Fatal(err)
		}
		nonExemptRefusal := diagnoseAdhocNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, adhocConversation), objectids.UserIDFromTestNumber(11), objectids.ParticipantIDFromTestNumber(23), objectids.ProjectIDFromTestNumber(1), mustCurrentPGUUID(t, questionID),
		)
		if !strings.Contains(strings.Join(agentexecutionapp.UnsupportedReasons(nonExemptRefusal), " "), "context message") {
			t.Fatalf("non-exempt context_message should report context_message refusal, got %v", nonExemptRefusal)
		}
	})

	// Issue 3360: a "Try it" chat created its model as an `llm` participant,
	// which the ad-hoc resolver never admits. The refusal used to read as
	// "the participant that should answer is not an agent", which named
	// nothing the sender could act on.
	t.Run("adhoc llm participant names the model participant", func(t *testing.T) {
		tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.chat_conversations SET meta = '{}'::jsonb WHERE id = '10000000-0000-4000-8000-000000000032'`)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta)
			VALUES ('00000000-0000-0000-0000-000000000090', 'llm', '{"model_name":"gpt-main"}'::jsonb)
		`)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
			VALUES ('10000000-0000-4000-8000-000000000032', '00000000-0000-0000-0000-000000000090', '{"model_project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb, now() AT TIME ZONE 'UTC')
		`)); err != nil {
			t.Fatal(err)
		}

		refusal := diagnoseAdhocNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, adhocConversation), objectids.UserIDFromTestNumber(11), objectids.ParticipantIDFromTestNumber(23), objectids.ProjectIDFromTestNumber(1), mustCurrentPGUUID(t, questionID),
		)
		codes := agentexecutionapp.UnsupportedRefusalCodes(refusal)
		if len(codes) != 1 || codes[0] != agentexecutionapp.RefusalModelParticipant {
			t.Fatalf("codes = %v, want [%s] (refusal %v)", codes, agentexecutionapp.RefusalModelParticipant, refusal)
		}

		// A turn addressed to the llm row itself names it too, on both
		// resolvers, instead of "missing dummy" or "not an agent".
		targeted := map[string]error{
			"adhoc": diagnoseAdhocNoRow(
				t.Context(), pgxExecutor{queryer: tx},
				mustCurrentPGUUID(t, adhocConversation), objectids.UserIDFromTestNumber(11), objectids.ParticipantIDFromTestNumber(90), objectids.ProjectIDFromTestNumber(1), mustCurrentPGUUID(t, questionID),
			),
			"application": currentApplicationTurnRefusal(
				t.Context(), pgxExecutor{queryer: tx},
				mustCurrentPGUUID(t, adhocConversation), objectids.UserIDFromTestNumber(11), objectids.ParticipantIDFromTestNumber(90), objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2), mustCurrentPGUUID(t, questionID),
			),
		}
		for path, targetedRefusal := range targeted {
			codes := agentexecutionapp.UnsupportedRefusalCodes(targetedRefusal)
			if len(codes) != 1 || codes[0] != agentexecutionapp.RefusalModelParticipant {
				t.Fatalf("%s: codes = %v, want [%s] (refusal %v)", path, codes, agentexecutionapp.RefusalModelParticipant, targetedRefusal)
			}
		}
	})

	t.Run("regeneration non-participant matches missing response and malformed project_id does not fail cast", func(t *testing.T) {
		tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
			t.Fatal(err)
		}
		// Seed a response whose question is missing and author is non-numeric foreign project_id,
		// so a non-participant before the fix would have learned question_missing / participant_not_agent.
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, conversation_id, reply_to_id, author_participant_id, created_at)
			VALUES ($1::uuid, '10000000-0000-4000-8000-000000000031', NULL, '00000000-0000-0000-0000-000000000021', now() AT TIME ZONE 'UTC')
		`), responseID); err != nil {
			t.Fatal(err)
		}

		missingRefusal := diagnoseRegenerationNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, unknownResponse), objectids.UserIDFromTestNumber(999), objectids.ProjectIDFromTestNumber(1),
		)
		nonParticipantRefusal := diagnoseRegenerationNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, responseID), objectids.UserIDFromTestNumber(999), objectids.ProjectIDFromTestNumber(1),
		)
		if missingRefusal.Error() != nonParticipantRefusal.Error() {
			t.Fatalf("non-participant regen refusal %q differs from missing refusal %q", nonParticipantRefusal, missingRefusal)
		}

		// Participant calling with question present + non-numeric rp.entity_meta->>'project_id' should yield foreign_project cleanly.
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, conversation_id, author_participant_id, created_at)
			VALUES ($1::uuid, '10000000-0000-4000-8000-000000000031', '00000000-0000-0000-0000-000000000020', now() AT TIME ZONE 'UTC')
		`), questionID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_message_items (id, message_group_id, item_type, order_index, created_at)
			VALUES ('00000000-0000-0000-0000-000000000800', $1::uuid, 'text_message', 0, now() AT TIME ZONE 'UTC')
		`), questionID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`
			INSERT INTO p_00000000000000000000000000000001.chat_messages_text (id, content)
			VALUES ('00000000-0000-0000-0000-000000000800', 'hi')
		`)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.chat_message_group SET reply_to_id = $1::uuid WHERE id = $2::uuid`), questionID, responseID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000031","project_id":"not-a-guid"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000021'`)); err != nil {
			t.Fatal(err)
		}
		foreignRefusal := diagnoseRegenerationNoRow(
			t.Context(), pgxExecutor{queryer: tx},
			mustCurrentPGUUID(t, responseID), objectids.UserIDFromTestNumber(11), objectids.ProjectIDFromTestNumber(1),
		)
		reasons := agentexecutionapp.UnsupportedReasons(foreignRefusal)
		if len(reasons) != 1 || !strings.Contains(reasons[0], "belongs to another project") {
			t.Fatalf("expected foreign_project refusal, got %q", reasons)
		}
	})
}
