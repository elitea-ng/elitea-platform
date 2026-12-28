package assistantgrant_test

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
)

func (w *world) liveGrants(panel string) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.pool.QueryRow(w.t.Context(),
		`SELECT count(*) FROM elitea_auth.admin_assistant_grants WHERE panel_id = $1::uuid AND revoked_at IS NULL`, panel).Scan(&n))
	return n
}

// A redemption and the close of the panel at the same time never leave a live
// grant of a closed panel, whichever commits first. Each order is made
// deterministic with two transactions: the one that goes second waits for the
// panel row the first holds.
func TestARedemptionAndTheCloseOfThePanelLeaveNoLiveGrant(t *testing.T) {
	setup := func(t *testing.T) (w *world, panel assistantgrant.Panel, run string) {
		w = newWorld(t)
		p := w.person("")
		session := w.session(p)
		pn, conversation := w.panelOf(p, session)
		_, err := assistantgrant.AddTurn(t.Context(), w.pool, pn.ID, p)
		require.NoError(t, err)
		return w, pn, w.run(conversation)
	}

	t.Run("the close commits first, the redemption waits for it and finds the panel closed", func(t *testing.T) {
		w, panel, run := setup(t)
		person := panel.Person
		closing, err := w.pool.Begin(t.Context())
		require.NoError(t, err)
		require.NoError(t, assistantgrant.ClosePanel(t.Context(), closing, panel.ID, person, assistantgrant.PanelClose))

		redeeming, err := w.pool.Begin(t.Context())
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() {
			_, _, err := assistantgrant.IssueForExecution(t.Context(), redeeming, run, person)
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("the redemption did not wait for the close: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
		require.NoError(t, closing.Commit(t.Context()))
		require.ErrorIs(t, <-done, assistantgrant.ErrPanelClosed)
		require.NoError(t, redeeming.Rollback(t.Context()))
		require.Zero(t, w.liveGrants(panel.ID))
	})

	t.Run("the redemption holds the panel first, the close waits and revokes the grant it made", func(t *testing.T) {
		w, panel, run := setup(t)
		person := panel.Person
		redeeming, err := w.pool.Begin(t.Context())
		require.NoError(t, err)
		_, _, err = assistantgrant.IssueForExecution(t.Context(), redeeming, run, person)
		require.NoError(t, err)

		done := make(chan error, 1)
		go func() {
			done <- assistantgrant.ClosePanel(t.Context(), w.pool, panel.ID, person, assistantgrant.PanelClose)
		}()
		select {
		case err := <-done:
			t.Fatalf("the close did not wait for the redemption: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
		require.NoError(t, redeeming.Commit(t.Context()))
		require.NoError(t, <-done)
		require.Zero(t, w.liveGrants(panel.ID))
	})
}

// A redemption that arrives while the start route's bind holds the turn row
// waits for it, finds the turn bound to this very run and is issued; it is not
// skipped and refused.
func TestARedemptionWaitsForTheBindOfItsTurn(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	panel, conversation := w.panelOf(person, w.session(person))
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	run := w.run(conversation)

	binding, err := w.pool.Begin(t.Context())
	require.NoError(t, err)
	require.NoError(t, assistantgrant.BindExecution(t.Context(), binding, turn, run))

	type issued struct {
		credential string
		err        error
	}
	done := make(chan issued, 1)
	go func() {
		credential, _, err := assistantgrant.IssueForExecution(t.Context(), w.pool, run, person)
		done <- issued{credential, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("the redemption did not wait for the bind: %v", got.err)
	case <-time.After(500 * time.Millisecond):
	}
	require.NoError(t, binding.Commit(t.Context()))
	got := <-done
	require.NoError(t, got.err)
	require.NotEmpty(t, got.credential)
	require.Equal(t, turn, w.turnOf(run))
}

// A grant whose panel is closed is refused even when its row was never revoked.
func TestAGrantOfAClosedPanelIsNotResolvedWhateverItsRow(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	panel, conversation := w.panelOf(person, w.session(person))
	_, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	credential, _, err := assistantgrant.IssueForExecution(t.Context(), w.pool, w.run(conversation), person)
	require.NoError(t, err)
	_, err = assistantgrant.Resolve(t.Context(), w.pool, credential, time.Time{})
	require.NoError(t, err)
	// The panel closes with no revoke of the grant.
	_, err = w.pool.Exec(t.Context(), `UPDATE elitea_auth.admin_assistant_panels SET closed_at = now() WHERE id = $1::uuid`, panel.ID)
	require.NoError(t, err)
	require.Equal(t, 1, w.liveGrants(panel.ID))
	_, err = assistantgrant.Resolve(t.Context(), w.pool, credential, time.Time{})
	require.ErrorIs(t, err, assistantgrant.ErrInvalid)
}

// The close of a panel names the runs of its turns to stop, the fifteen minutes
// end a panel with its grants, and a person keeps at most five panels open.
func TestThePanelsEndWithTheRunsToStop(t *testing.T) {
	w := newWorld(t)
	person := w.person("")
	session := w.session(person)

	panel, conversation := w.panelOf(person, session)
	turn, err := assistantgrant.AddTurn(t.Context(), w.pool, panel.ID, person)
	require.NoError(t, err)
	run := w.run(conversation)
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.pool, turn, run))
	require.NoError(t, assistantgrant.NoteResponse(t.Context(), w.pool, turn, "response-1"))
	running, err := assistantgrant.RunningOfPanel(t.Context(), w.pool, panel.ID)
	require.NoError(t, err)
	require.Len(t, running, 1)
	require.Equal(t, "response-1", running[0].ResponseMessageID)
	require.Equal(t, person, running[0].Person)

	// The fifteen minutes: the panel ends with its grant, and the run is named.
	_, _, err = assistantgrant.IssueForExecution(t.Context(), w.pool, run, person)
	require.NoError(t, err)
	_, err = w.pool.Exec(t.Context(), `UPDATE elitea_auth.admin_assistant_panels SET opened_at = now() - interval '16 minutes' WHERE id = $1::uuid`, panel.ID)
	require.NoError(t, err)
	ended, err := assistantgrant.EndPanelsOfTime(t.Context(), w.pool)
	require.NoError(t, err)
	require.Len(t, ended, 1)
	require.Zero(t, w.liveGrants(panel.ID))

	// The cap: with seven open, keeping four closes the three oldest.
	var opened []string
	for range 7 {
		p, _ := w.panelOf(person, session)
		opened = append(opened, p.ID)
		time.Sleep(5 * time.Millisecond)
	}
	_, err = assistantgrant.CloseOldest(t.Context(), w.pool, person, assistantgrant.MaxOpenPanels-1)
	require.NoError(t, err)
	var open int
	require.NoError(t, w.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM elitea_auth.admin_assistant_panels WHERE person_id = $1 AND closed_at IS NULL`, person).Scan(&open))
	require.Equal(t, assistantgrant.MaxOpenPanels-1, open)
	var oldestOpen bool
	require.NoError(t, w.pool.QueryRow(t.Context(),
		`SELECT closed_at IS NULL FROM elitea_auth.admin_assistant_panels WHERE id = $1::uuid`, opened[0]).Scan(&oldestOpen))
	require.False(t, oldestOpen, "the oldest panel was kept")
}
