package guidswitch_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

type memStable struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memStable) SaveOnce(_ context.Context, key, value string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	if have, ok := s.m[key]; ok {
		return have, nil
	}
	s.m[key] = value
	return value, nil
}

// A copy that is made again after a failure gets other GUIDs for the projects and
// the teams that the first copy did not have. The saved ones are put back, so the
// files that the first attempt stored under them are still found.
func TestTheGUIDsOfProjectsAndTeamsAreTheSameInTheNextAttempt(t *testing.T) {
	ctx := context.Background()
	store := &memStable{}

	first, _ := newDatabase(t, true)
	got, err := guidswitch.AdoptStableGUIDs(ctx, first, store)
	require.NoError(t, err)
	require.Positive(t, got.Kept)
	require.Zero(t, got.Restored, "a first attempt saves and changes nothing")
	before := scalar[string](t, first, `SELECT string_agg(uuid::text, ',' ORDER BY id) FROM centry.project`)
	teams := scalar[string](t, first, `SELECT string_agg(uuid::text, ',' ORDER BY id) FROM elitea_chat.agent_teams`)

	// The second copy: the same rows, other GUIDs.
	second, _ := newDatabase(t, true)
	require.NotEqual(t, before, scalar[string](t, second, `SELECT string_agg(uuid::text, ',' ORDER BY id) FROM centry.project`))
	got, err = guidswitch.AdoptStableGUIDs(ctx, second, store)
	require.NoError(t, err)
	require.Equal(t, 4, got.Restored, "two projects and two teams")
	require.Equal(t, before, scalar[string](t, second, `SELECT string_agg(uuid::text, ',' ORDER BY id) FROM centry.project`))
	require.Equal(t, teams, scalar[string](t, second, `SELECT string_agg(uuid::text, ',' ORDER BY id) FROM elitea_chat.agent_teams`))

	// A third time changes nothing.
	got, err = guidswitch.AdoptStableGUIDs(ctx, second, store)
	require.NoError(t, err)
	require.Zero(t, got.Restored)
}
