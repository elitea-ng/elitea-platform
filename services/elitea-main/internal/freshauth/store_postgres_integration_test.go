package freshauth_test

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth/freshauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// The rules hold on the real statements and the real table, the one the
// in-memory store imitates.
func TestTheRulesOfThePrimitiveOnPostgreSQL(t *testing.T) {
	pool := dbtest.New(t).Pool
	freshauthtest.Run(t, func(t *testing.T) freshauth.Store {
		_, err := pool.Exec(context.Background(), `TRUNCATE elitea_auth.fresh_authentications`)
		require.NoError(t, err)
		store, err := freshauth.NewPostgresStore(pool)
		require.NoError(t, err)
		return store
	})
}

// A flow that ended a day ago goes with the next start.
func TestAFlowThatEndedADayAgoIsRemovedByTheNextStart(t *testing.T) {
	pool := dbtest.New(t).Pool
	store, err := freshauth.NewPostgresStore(pool)
	require.NoError(t, err)
	clock := freshauthtest.NewClock()
	service, err := freshauth.New(store, freshauth.WithClock(clock.Now),
		freshauth.WithOffered(func(context.Context, freshauth.Method) bool { return true }))
	require.NoError(t, err)
	in := freshauth.BeginInput{UserID: freshauthtest.Person(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"}
	old, err := service.Begin(context.Background(), in)
	require.NoError(t, err)
	clock.Advance(26 * 60 * 60 * 1e9)
	_, err = service.Begin(context.Background(), in)
	require.NoError(t, err)
	_, err = store.Get(context.Background(), old.ID)
	require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
}
