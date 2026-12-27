package assistantgrant_test

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
)

// panelOf opens a panel of the person with a conversation of its own.
func (w *world) panelOf(person objectids.UserID, session int64) (assistantgrant.Panel, string) {
	w.t.Helper()
	panel, err := assistantgrant.OpenPanel(w.t.Context(), w.pool, person, session)
	require.NoError(w.t, err)
	conversation := uuid.NewString()
	_, err = w.pool.Exec(w.t.Context(),
		`UPDATE elitea_auth.admin_assistant_panels SET conversation_id = $2::uuid WHERE id = $1::uuid`, panel.ID, conversation)
	require.NoError(w.t, err)
	return panel, conversation
}

// run admits an execution of the conversation, as the start route's use case
// does (client_stream_id is the conversation of the chat), and returns its id.
func (w *world) run(conversation string) string {
	w.t.Helper()
	execution := "exec-" + uuid.NewString()
	bundle := "bundle-" + uuid.NewString()
	for _, statement := range []string{`
INSERT INTO elitea_runtime.input_bundles (
    input_bundle_id, immutable_version, media_type, resource_project_id,
    manifest_digest, manifest_size, manifest_bytes, created_by, created_at
) VALUES ($1, '1', 'application/x-protobuf', '00000000-0000-0000-0000-000000000001'::uuid,
    decode(repeat('ab', 32), 'hex'), 2, '{}'::bytea, 'tests', clock_timestamp())`, `
INSERT INTO elitea_runtime.input_bundle_entries (
    input_bundle_id, entry_id, entry_version, semantic_role, media_type,
    content_digest, content_size, content_reference, classification,
    required_grant_audience, content_bytes
) VALUES ($1, 'request', '1', 'request', 'application/json',
    decode(repeat('cd', 32), 'hex'), 2, 'inline://request', 'internal', 'worker', '{}'::bytea)`,
	} {
		_, err := w.pool.Exec(w.t.Context(), statement, bundle)
		require.NoError(w.t, err)
	}
	_, err := w.pool.Exec(w.t.Context(), `
INSERT INTO elitea_runtime.execution_jobs (
    execution_id, generation, command_id, tenant_id, resource_project_id,
    projection_project_id, actor_id, principal_ref, capability_id,
    capability_version, input_bundle_id, request_digest, idempotency_scope,
    idempotency_key, state, desired_state, admitted_at
) VALUES ($1, 1, $2, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001'::uuid,
    '00000000-0000-0000-0000-000000000001'::uuid, '00000000-0000-0000-0000-000000000011',
    'user:00000000-0000-0000-0000-000000000011', 'agent.execute.application.v1',
    '1', $3, decode(repeat('ef', 32), 'hex'), 'console-assistant-test', $4, 'RUNNING', 'RUNNING', clock_timestamp())`,
		execution, "command-"+execution, bundle, "idempotency-"+execution)
	require.NoError(w.t, err)
	_, err = w.pool.Exec(w.t.Context(), `
INSERT INTO elitea_runtime.agent_execution_jobs (
    execution_id, generation, capability_id, input_bundle_id, request_entry_id,
    client_stream_id, client_message_id, client_execution_generation, sio_event
) VALUES ($1, 1, 'agent.execute.application.v1', $2, 'request', $3, $4, $5, 'chat_predict')`,
		execution, bundle, conversation, uuid.NewString(), uuid.NewString())
	require.NoError(w.t, err)
	return execution
}

func (w *world) turnOf(execution string) (turn string) {
	w.t.Helper()
	require.NoError(w.t, w.pool.QueryRow(w.t.Context(),
		`SELECT turn_id::text FROM elitea_auth.admin_assistant_turns WHERE execution_id = $1`, execution).Scan(&turn))
	return turn
}

// Two tabs, two panels, two starts; the second run is redeemed before either
// bind. It gets the grant of its own panel, and closing the first panel leaves
// it alone, closing the second ends it.
func TestTheRedemptionOfARunClaimsTheTurnOfItsOwnPanel(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	session := w.session(person)
	panel1, conversation1 := w.panelOf(person, session)
	panel2, conversation2 := w.panelOf(person, session)
	turn1, err := assistantgrant.AddTurn(t.Context(), w.pool, panel1.ID, person)
	require.NoError(t, err)
	turn2, err := assistantgrant.AddTurn(t.Context(), w.pool, panel2.ID, person)
	require.NoError(t, err)
	run1, run2 := w.run(conversation1), w.run(conversation2)

	// The second run's worker is first, before both binds: the oldest unbound
	// turn of the person is turn 1, which is not its conversation's.
	credential2, grant2, err := assistantgrant.IssueForExecution(t.Context(), w.pool, run2, person)
	require.NoError(t, err)
	require.Equal(t, turn2, grant2.TurnID)
	require.Equal(t, turn2, w.turnOf(run2))
	credential1, grant1, err := assistantgrant.IssueForExecution(t.Context(), w.pool, run1, person)
	require.NoError(t, err)
	require.Equal(t, turn1, grant1.TurnID)
	// The binds that follow find each turn bound to its own run.
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn1, run1))
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn2, run2))

	require.NoError(t, assistantgrant.ClosePanel(t.Context(), w.pool, panel1.ID, person, assistantgrant.PanelClose))
	require.False(t, w.live(credential1))
	require.True(t, w.live(credential2), "closing panel 1 leaves the run of panel 2")
	require.NoError(t, assistantgrant.ClosePanel(t.Context(), w.pool, panel2.ID, person, assistantgrant.PanelClose))
	require.False(t, w.live(credential2), "closing panel 2 ends it")
}

// A run of a conversation that no panel of the person owns takes no turn, even
// when the person has an unbound turn.
func TestARunOfAnotherConversationClaimsNothing(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	panel, _ := w.panelOf(person, w.session(person))
	_, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, w.run(uuid.NewString()), person)
	require.True(t, errors.Is(err, assistantgrant.ErrNoTurn), "got %v", err)
}

// What BindExecution answers: a turn bound to another run, and a run bound to
// another turn, both ErrTurnBound with nothing changed; a dropped turn ErrNoTurn.
func TestBindExecutionRefusesATurnOrRunThatBelongsToAnother(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	session := w.session(person)
	panel1, _ := w.panelOf(person, session)
	panel2, _ := w.panelOf(person, session)
	turn1, err := assistantgrant.AddTurn(t.Context(), w.pool, panel1.ID, person)
	require.NoError(t, err)
	turn2, err := assistantgrant.AddTurn(t.Context(), w.pool, panel2.ID, person)
	require.NoError(t, err)
	runA, runB := "exec-"+uuid.NewString(), "exec-"+uuid.NewString()
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn1, runA))

	err = assistantgrant.BindExecution(t.Context(), w.pool, turn1, runB)
	require.True(t, errors.Is(err, assistantgrant.ErrTurnBound), "a turn of another run: %v", err)
	require.Equal(t, turn1, w.turnOf(runA), "the first bind stands")
	err = assistantgrant.BindExecution(t.Context(), w.pool, turn2, runA)
	require.True(t, errors.Is(err, assistantgrant.ErrTurnBound), "a run of another turn: %v", err)
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn1, runA), "the same bind again is no error")

	require.NoError(t, assistantgrant.DropTurn(t.Context(), w.pool, turn2))
	err = assistantgrant.BindExecution(t.Context(), w.pool, turn2, runB)
	require.True(t, errors.Is(err, assistantgrant.ErrNoTurn), "a dropped turn: %v", err)
}

// A panel holds one unbound turn at most, so a claim by conversation is exact.
func TestAPanelTakesNoSecondTurnBeforeTheFirstIsBound(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	panel, _ := w.panelOf(person, w.session(person))
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	_, err = assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.True(t, errors.Is(err, assistantgrant.ErrTurnPending), "got %v", err)
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn, "exec-"+uuid.NewString()))
	_, err = assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err, "a bound turn does not hold the panel")
}
