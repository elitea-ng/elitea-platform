package repos

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestApplicationsRepoCachesSchemaProbesOnlyAfterPositiveResult(t *testing.T) {
	repo := &ApplicationsRepo{}
	dbErr := errors.New("connection lost")

	exec := &scriptedExecutor{
		rowResults: []scriptedRow{
			// Marketplace probe: error -> false (uncached) -> true (cached)
			{err: dbErr},
			{values: []any{false}},
			{values: []any{true}},
			// Registry probe: error -> false (uncached) -> true (cached)
			{err: dbErr},
			{values: []any{false}},
			{values: []any{true}},
		},
	}

	// Marketplace probe
	_, err := repo.hasMarketplaceListings(context.Background(), exec)
	require.ErrorIs(t, err, dbErr)
	ready, err := repo.hasMarketplaceListings(context.Background(), exec)
	require.NoError(t, err)
	require.False(t, ready)
	ready, err = repo.hasMarketplaceListings(context.Background(), exec)
	require.NoError(t, err)
	require.True(t, ready)

	// Subsequent calls perform 0 DB queries.
	for range 10 {
		ready, err = repo.hasMarketplaceListings(context.Background(), exec)
		require.NoError(t, err)
		require.True(t, ready)
	}
	require.Len(t, exec.rowCalls, 3)

	// Registry probe
	_, err = repo.hasLifecycleRegistry(context.Background(), exec)
	require.ErrorIs(t, err, dbErr)
	ready, err = repo.hasLifecycleRegistry(context.Background(), exec)
	require.NoError(t, err)
	require.False(t, ready)
	ready, err = repo.hasLifecycleRegistry(context.Background(), exec)
	require.NoError(t, err)
	require.True(t, ready)

	for range 10 {
		ready, err = repo.hasLifecycleRegistry(context.Background(), exec)
		require.NoError(t, err)
		require.True(t, ready)
	}
	require.Len(t, exec.rowCalls, 6)
}

func TestApplicationsRepoCachesTenantSchemaProbesPerSchema(t *testing.T) {
	repo := &ApplicationsRepo{}
	// The entity_id probe gets the QUOTED identifier, as CreateVersion passes
	// it (tenantSchema); the bound value must be the bare name
	// information_schema stores (#2927).
	p1, err := tenantSchema(objectids.ProjectIDFromTestNumber(1).String())
	require.NoError(t, err)
	p2, err := tenantSchema(objectids.ProjectIDFromTestNumber(2).String())
	require.NoError(t, err)
	require.Equal(t, `"p_00000000000000000000000000000001"`, p1)
	orphansTable := "p_00000000000000000000000000000001.agent_memory_orphans"
	exec := &scriptedExecutor{
		rowResults: []scriptedRow{
			{values: []any{false}},         // p_1 entity_id = false (not cached)
			{values: []any{true}},          // p_1 entity_id = true (cached)
			{values: []any{true}},          // p_2 entity_id = true (independent schema)
			{values: []any{nil}},           // p_1 orphans = nil (not cached)
			{values: []any{&orphansTable}}, // p_1 orphans = non-nil (cached)
		},
	}

	ok, err := repo.hasEntityToolID(context.Background(), exec, p1)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, []any{"p_00000000000000000000000000000001"}, exec.rowCalls[0].args)

	ok, err = repo.hasEntityToolID(context.Background(), exec, p1)
	require.NoError(t, err)
	require.True(t, ok)

	// Cached hit for p_1 does not skip p_2.
	ok, err = repo.hasEntityToolID(context.Background(), exec, p1)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = repo.hasEntityToolID(context.Background(), exec, p2)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []any{"p_00000000000000000000000000000002"}, exec.rowCalls[2].args)

	ok, err = repo.hasMemoryOrphans(context.Background(), exec, "p_00000000000000000000000000000001")
	require.NoError(t, err)
	require.False(t, ok)

	ok, err = repo.hasMemoryOrphans(context.Background(), exec, "p_00000000000000000000000000000001")
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = repo.hasMemoryOrphans(context.Background(), exec, "p_00000000000000000000000000000001")
	require.NoError(t, err)
	require.True(t, ok)

	require.Len(t, exec.rowCalls, 5)
}

func BenchmarkApplicationsRepoCachedSchemaProbes(b *testing.B) {
	repo := &ApplicationsRepo{}
	repo.marketplaceListingsReady.Store(true)
	repo.lifecycleRegistryReady.Store(true)
	exec := &scriptedExecutor{}
	b.ReportAllocs()
	for range b.N {
		ok1, err := repo.hasMarketplaceListings(b.Context(), exec)
		if err != nil || !ok1 {
			b.Fatal(err)
		}
		ok2, err := repo.hasLifecycleRegistry(b.Context(), exec)
		if err != nil || !ok2 {
			b.Fatal(err)
		}
	}
}
