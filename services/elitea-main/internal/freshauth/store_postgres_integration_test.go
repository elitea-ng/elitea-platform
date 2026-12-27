package freshauth_test

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

func postgresService(t *testing.T) (*freshauth.Service, *freshauth.PostgresStore, *freshauthtest.Clock, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.New(t).Pool
	_, err := pool.Exec(context.Background(), `TRUNCATE elitea_auth.fresh_authentications`)
	require.NoError(t, err)
	store, err := freshauth.NewPostgresStore(pool)
	require.NoError(t, err)
	clock := freshauthtest.NewClock()
	service, err := freshauth.New(store, freshauth.WithClock(clock.Now),
		freshauth.WithOffered(func(context.Context, freshauth.Method) bool { return true }))
	require.NoError(t, err)
	return service, store, clock, pool
}

func beginFor(t *testing.T, service *freshauth.Service, person objectids.UserID) freshauth.Flow {
	t.Helper()
	flow, err := service.Begin(context.Background(), freshauth.BeginInput{
		UserID: person, SessionDigest: freshauthtest.Session(1), RequestID: "r", Method: freshauth.MethodOIDC, ReturnTo: "/x"})
	require.NoError(t, err)
	return flow
}

// The clean-up routine removes a flow that ended a day ago, and only that.
func TestTheCleanUpRemovesAFlowThatEndedADayAgo(t *testing.T) {
	service, store, clock, _ := postgresService(t)
	ctx := context.Background()
	old := beginFor(t, service, freshauthtest.Person(1))
	clock.Advance(26 * time.Hour)
	recent := beginFor(t, service, freshauthtest.Person(1))
	removed, err := service.Housekeep(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	_, err = store.Get(ctx, old.ID)
	require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
	_, err = store.Get(ctx, recent.ID)
	require.NoError(t, err)
}

// Deleting people removes their flows, in the transaction of the deletion,
// and nobody else's.
func TestErasingPeopleRemovesTheirFlows(t *testing.T) {
	service, store, _, pool := postgresService(t)
	ctx := context.Background()
	gone, kept := freshauthtest.Person(1), freshauthtest.Person(2)
	first, second, other := beginFor(t, service, gone), beginFor(t, service, gone), beginFor(t, service, kept)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	removed, err := freshauth.EraseUsers(ctx, tx, []objectids.UserID{gone})
	require.NoError(t, err)
	require.EqualValues(t, 2, removed)
	require.NoError(t, tx.Rollback(ctx), "a rolled-back deletion keeps them")
	_, err = store.Get(ctx, first.ID)
	require.NoError(t, err)

	tx, err = pool.Begin(ctx)
	require.NoError(t, err)
	_, err = freshauth.EraseUsers(ctx, tx, []objectids.UserID{gone})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	for _, id := range []objectids.ObjectID{first.ID, second.ID} {
		_, err = store.Get(ctx, id)
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
	}
	_, err = store.Get(ctx, other.ID)
	require.NoError(t, err)

	none, err := freshauth.EraseUsers(ctx, pool, nil)
	require.NoError(t, err)
	require.Zero(t, none)
}
