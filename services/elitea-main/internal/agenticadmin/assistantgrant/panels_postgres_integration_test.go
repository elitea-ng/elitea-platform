package assistantgrant_test

// CI-only: skipped without ELITEA_TEST_DATABASE_URL (migration 0450 included).

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
)

func TestAReclaimedTurnHasOneLiveGrant(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	session := w.session(person)
	panel, err := assistantgrant.OpenPanel(t.Context(), w.pool, person, session)
	require.NoError(t, err)
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	execution := "exec-" + uuid.NewString()
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn, execution))

	first, g1, err := assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.NoError(t, err)
	require.True(t, w.live(first))

	second, g2, err := assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.NoError(t, err)
	require.Equal(t, g1.ID, g2.ID, "a re-claim replaces the credential of the one grant")
	require.False(t, w.live(first), "the replaced credential is refused")
	require.True(t, w.live(second))
	// The end does not move, however often the turn is claimed.
	require.True(t, g2.ExpiresAt.Equal(g1.ExpiresAt))
	require.False(t, g2.ExpiresAt.After(panel.Deadline().Add(0)))
}

func TestAClosedPanelIssuesNothingMore(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	session := w.session(person)
	panel, err := assistantgrant.OpenPanel(t.Context(), w.pool, person, session)
	require.NoError(t, err)
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	execution := "exec-" + uuid.NewString()
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn, execution))
	credential, _, err := assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.NoError(t, err)

	require.NoError(t, assistantgrant.ClosePanel(t.Context(), w.pool, panel.ID, person, assistantgrant.PanelClose))
	require.False(t, w.live(credential))
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.True(t, errors.Is(err, assistantgrant.ErrPanelClosed), "got %v", err)
	_, err = assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.True(t, errors.Is(err, assistantgrant.ErrPanelClosed))
}

func TestAPanelEndsItsGrantsFifteenMinutesAfterItOpened(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	session := w.session(person)
	panel, err := assistantgrant.OpenPanel(t.Context(), w.pool, person, session)
	require.NoError(t, err)
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	execution := "exec-" + uuid.NewString()
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn, execution))
	// The panel was opened fourteen minutes ago.
	_, err = w.pool.Exec(t.Context(),
		`UPDATE elitea_auth.admin_assistant_panels SET opened_at = now() - interval '14 minutes' WHERE id = $1::uuid`, panel.ID)
	require.NoError(t, err)
	_, g, err := assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.NoError(t, err)
	require.Less(t, g.ExpiresAt.Sub(g.CreatedAt).Minutes(), 2.0, "the grant ends with the panel's fifteen minutes")
	// Sixteen minutes: nothing is issued.
	_, err = w.pool.Exec(t.Context(),
		`UPDATE elitea_auth.admin_assistant_panels SET opened_at = now() - interval '16 minutes' WHERE id = $1::uuid`, panel.ID)
	require.NoError(t, err)
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.True(t, errors.Is(err, assistantgrant.ErrPanelClosed))
}

func TestATurnReadsOnlyForItsPerson(t *testing.T) {
	w := newWorld(t)
	person, other := w.person(""), w.person("")
	panel, err := assistantgrant.OpenPanel(t.Context(), w.pool, person, w.session(person))
	require.NoError(t, err)
	_, err = assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, other)
	require.True(t, errors.Is(err, assistantgrant.ErrPanelClosed), "another person's panel takes no turn")
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	execution := "exec-" + uuid.NewString()
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn, execution))
	owner, ok, err := assistantgrant.TurnOwner(t.Context(), w.pool, execution)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, person, owner)
}

// A worker may redeem the run before the start route has bound the turn: the
// redemption takes the person's own unbound turn, so nothing is retried.
func TestARedemptionBeforeTheBindTakesTheOwnUnboundTurn(t *testing.T) {
	w := newWorld(t)
	person, other := w.person(""), w.person("")
	panel, err := assistantgrant.OpenPanel(t.Context(), w.pool, person, w.session(person))
	require.NoError(t, err)
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	execution := "exec-" + uuid.NewString()

	// Another person's run takes nothing.
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, "exec-"+uuid.NewString(), other)
	require.True(t, errors.Is(err, assistantgrant.ErrNoTurn), "got %v", err)

	credential, _, err := assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.NoError(t, err)
	require.True(t, w.live(credential))
	// The bind that follows finds the turn bound to the same execution.
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn, execution))
	// A run of the same person that is bound already takes no other turn.
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, execution, person)
	require.NoError(t, err)
}

// The bind failed after the run started: the turn is dropped, and the run's
// redemption is refused, so it ends with no grant.
func TestADroppedTurnIssuesNoGrant(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	panel, err := assistantgrant.OpenPanel(t.Context(), w.pool, person, w.session(person))
	require.NoError(t, err)
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	require.NoError(t, assistantgrant.DropTurn(t.Context(), w.pool, turn))
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, "exec-"+uuid.NewString(), person)
	require.True(t, errors.Is(err, assistantgrant.ErrNoTurn), "got %v", err)
}

// A turn that waited longer than the window is not taken.
func TestAnOldUnboundTurnIsNotTaken(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	panel, err := assistantgrant.OpenPanel(t.Context(), w.pool, person, w.session(person))
	require.NoError(t, err)
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	_, err = w.pool.Exec(t.Context(),
		`UPDATE elitea_auth.admin_assistant_turns SET created_at = now() - interval '5 minutes' WHERE turn_id = $1::uuid`, turn)
	require.NoError(t, err)
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, "exec-"+uuid.NewString(), person)
	require.True(t, errors.Is(err, assistantgrant.ErrNoTurn), "got %v", err)
}
