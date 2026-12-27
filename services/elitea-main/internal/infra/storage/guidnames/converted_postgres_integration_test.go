package guidnames

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// converted turns the schema of database into the one after the switch to GUIDs
// (issue 4765): centry.project has no column uuid and its id is a uuid. The three
// state tables stay, with the numbers of the old names.
func converted(t *testing.T, pool *pgxpool.Pool, guids ...uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DROP TABLE centry.project; CREATE TABLE centry.project (id uuid PRIMARY KEY)`)
	require.NoError(t, err)
	for i, guid := range guids {
		_, err = pool.Exec(ctx, `INSERT INTO centry.project (id) VALUES ($1)`, guid)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO elitea_storage.guid_projects (store, project_id, guid, clean_started_at) VALUES ($1, $2, $3, now())`,
			"s3:bucket/", i+1, guid)
		require.NoError(t, err)
	}
}

// The documentation tells an operator to set copy before the upgrade, so the
// upgraded server starts with the setting that it must now ignore.
func TestAfterTheSwitchTheStoreIsNotWrappedWhateverTheSettingAndDeletesWorkWhateverTheGUIDBeginsWith(t *testing.T) {
	digit, letter := uuid.MustParse("31c3ce65-0000-4000-8000-000000000001"), uuid.MustParse("a1c3ce65-0000-4000-8000-000000000002")
	for _, mode := range []Mode{ModeOff, ModeCopy, ModeRemove} {
		t.Run(string(mode), func(t *testing.T) {
			pool, m := database(t), newMemory()
			converted(t, pool, digit, letter)

			var logs bytes.Buffer
			set := NewSet(pool, mode, slog.New(slog.NewTextHandler(&logs, nil)))
			cfg := storage.Config{Backend: "s3", Container: "bucket"}
			s, err := set.Wrap(context.Background(), m, cfg)
			require.NoError(t, err)
			require.Same(t, m, s)
			_, err = set.Wrap(context.Background(), m, cfg) // the workspace store
			require.NoError(t, err)
			require.Equal(t, ModeOff, set.Mode(), "no background pass starts")
			require.NoError(t, set.Pass(context.Background()), "a pass of a set without stores does nothing")
			require.NotContains(t, logs.String(), "copies exist")
			if mode == ModeOff {
				require.NotContains(t, logs.String(), "ignored")
			} else {
				require.Equal(t, 1, strings.Count(logs.String(), "the setting is ignored"), "one warning for all stores")
			}

			ctx := context.Background()
			for _, guid := range []uuid.UUID{digit, letter} {
				for _, name := range []string{"one", "two", "three"} {
					r, err := storage.NewObjectRef(guid.String(), "docs", name)
					require.NoError(t, err)
					put(t, s, r, name)
				}
				one, _ := storage.NewObjectRef(guid.String(), "docs", "one")
				require.NoError(t, s.Delete(ctx, one))
				two, _ := storage.NewObjectRef(guid.String(), "docs", "two")
				three, _ := storage.NewObjectRef(guid.String(), "docs", "three")
				result, err := s.DeleteBatch(ctx, []storage.ObjectRef{two, three})
				require.NoError(t, err)
				require.Empty(t, result.Failed)
				require.Len(t, result.Deleted, 2)
			}
			require.Empty(t, m.objects)
		})
	}
}

func TestTheStatusAfterTheSwitchReadsWithoutComparingNumbersToGUIDs(t *testing.T) {
	pool := database(t)
	converted(t, pool, uuid.New(), uuid.New())
	_, err := pool.Exec(context.Background(), `INSERT INTO elitea_storage.guid_stores (store, mode) VALUES ('s3:bucket/', 'copy')`)
	require.NoError(t, err)
	s, err := ReadStatus(context.Background(), pool)
	require.NoError(t, err)
	require.True(t, s.Converted)
	require.False(t, s.Equal)
	require.Len(t, s.Stores, 1)
	require.EqualValues(t, 2, s.Stores[0].Projects, "the projects whose old names are not removed yet")

	require.NoError(t, DropState(context.Background(), pool))
	s, err = ReadStatus(context.Background(), pool)
	require.NoError(t, err)
	require.True(t, s.Converted)
	require.Empty(t, s.Stores)
}

func TestBeforeTheSwitchTheDatabaseIsNotConverted(t *testing.T) {
	pool := database(t)
	done, err := Converted(context.Background(), pool)
	require.NoError(t, err)
	require.False(t, done)
	converted(t, pool)
	done, err = Converted(context.Background(), pool)
	require.NoError(t, err)
	require.True(t, done)
}

func TestTheCleanUpAfterTheSwitchStillRemovesTheOldNames(t *testing.T) {
	pool, m := database(t), newMemory()
	guid := uuid.New()
	converted(t, pool, guid)
	put(t, m, ref(t, "1", "docs", "old"), "old")
	live, err := storage.NewObjectRef(guid.String(), "docs", "live")
	require.NoError(t, err)
	put(t, m, live, "live")

	done, err := RemoveOldNames(context.Background(), pool, m, storage.Config{Backend: "s3", Container: "bucket"}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Equal(t, 1, done.Projects)
	require.EqualValues(t, 1, done.Objects)
	require.Len(t, m.objects, 1)
	for name := range m.objects {
		require.True(t, strings.HasPrefix(name, "p/"+guid.String()+"/"), name)
	}
}

func TestProjectOfReadsAWholeNumberOnly(t *testing.T) {
	for _, tc := range []struct {
		id string
		n  int64
		ok bool
	}{
		{"31", 31, true},
		{"7", 7, true},
		{"31c3ce65-0000-4000-8000-000000000001", 0, false},
		{"a1c3ce65-0000-4000-8000-000000000001", 0, false},
		{"31 x", 0, false},
	} {
		r, err := storage.NewProjectRef(tc.id)
		if err != nil {
			continue // the ref refuses it before projectOf does
		}
		n, ok := projectOf(r)
		require.Equal(t, tc.ok, ok, tc.id)
		require.Equal(t, tc.n, n, tc.id)
	}
}
