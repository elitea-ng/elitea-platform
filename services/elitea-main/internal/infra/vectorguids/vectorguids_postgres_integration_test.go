package vectorguids

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

/* ── a vector store in memory ──────────────────────────────────────────── */

// point is what the pass can see of a stored point: the keys, never the text.
type point struct {
	project     int64
	source      vectorv1.Source
	namespace   string // every source but memory
	toolkit     int64  // memory only
	projectGUID string
	ownerGUID   string
}

// store answers the three calls the pass makes, with the rules of the real
// service (services/elitea-vector/src/guid_keys.rs): a group is chosen by the
// project NUMBER and the namespace, and a point needs a write when its project
// key is not the one sent or, for a source with an owner, its owner key is
// empty.
type store struct {
	mu     sync.Mutex
	points []*point
	// before runs at the start of every StampGuidKeys call, with its number.
	before func(call int)
	calls  int
	lists  map[int64]int // ListGuidKeyWork calls per project
	stamps int
	// checks counts the calls that write nothing, cheap counts the calls of
	// the one cheap check per pass.
	checks, cheap int
	// truncList and truncCheap make the store answer as if it had stopped at
	// its bound.
	truncList, truncCheap bool
}

func newStore() *store { return &store{lists: map[int64]int{}} }

func (s *store) add(p point) *point {
	s.mu.Lock()
	defer s.mu.Unlock()
	one := p
	s.points = append(s.points, &one)
	return &one
}

func (s *store) remove(match func(*point) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.points = slices.DeleteFunc(s.points, match)
}

type groupKey struct {
	source    vectorv1.Source
	namespace string
	toolkit   int64
}

func keyOf(p *point) groupKey { return groupKey{p.source, p.namespace, p.toolkit} }

func (s *store) ListGuidKeyWork(_ context.Context, in *vectorv1.ListGuidKeyWorkRequest, _ ...grpc.CallOption) (*vectorv1.ListGuidKeyWorkResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists[wireNumber(in.GetProjectId())]++
	counts := map[groupKey]uint64{}
	for _, p := range s.points {
		if p.project == wireNumber(in.GetProjectId()) {
			counts[keyOf(p)]++
		}
	}
	var groups []*vectorv1.GuidKeyGroup
	for k, n := range counts {
		groups = append(groups, &vectorv1.GuidKeyGroup{Source: k.source, NamespaceId: k.namespace, ToolkitId: wireText(k.toolkit), Points: n})
	}
	sort.Slice(groups, func(i, j int) bool {
		return fmt.Sprint(groups[i].GetSource(), groups[i].GetNamespaceId(), groups[i].GetToolkitId()) <
			fmt.Sprint(groups[j].GetSource(), groups[j].GetNamespaceId(), groups[j].GetToolkitId())
	})
	return &vectorv1.ListGuidKeyWorkResponse{Groups: groups, Truncated: s.truncList}, nil
}

// StampGuidKeys follows the service: a point needs a write when it does not
// hold exactly the GUIDs sent, and may be written when it holds no project
// GUID or this one. A point with another project GUID is a conflict, and is
// never written.
func (s *store) StampGuidKeys(_ context.Context, in *vectorv1.StampGuidKeysRequest, _ ...grpc.CallOption) (*vectorv1.StampGuidKeysResponse, error) {
	s.mu.Lock()
	s.calls++
	call, before := s.calls, s.before
	if in.GetCheckOnly() {
		s.checks++
	}
	s.mu.Unlock()
	if before != nil {
		before(call)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := in.GetGroup()
	inGroup := func(p *point) bool {
		return p.project == wireNumber(in.GetProjectId()) && p.source == g.GetSource() && p.namespace == g.GetNamespaceId() && p.toolkit == wireNumber(g.GetToolkitId())
	}
	needs := func(p *point) bool {
		if !inGroup(p) || (p.projectGUID != "" && p.projectGUID != in.GetProjectGuid()) {
			return false
		}
		return p.projectGUID != in.GetProjectGuid() || (in.GetOwnerGuid() != "" && p.ownerGUID != in.GetOwnerGuid())
	}
	var done uint64
	limit := uint64(in.GetLimit())
	if limit == 0 {
		limit = 1000
	}
	for _, p := range s.points {
		if !in.GetCheckOnly() && done < limit && needs(p) {
			p.projectGUID = in.GetProjectGuid()
			if in.GetOwnerGuid() != "" {
				p.ownerGUID = in.GetOwnerGuid()
			}
			done++
			s.stamps++
		}
	}
	var remaining, conflicts uint64
	for _, p := range s.points {
		if needs(p) {
			remaining++
		}
		if inGroup(p) && p.projectGUID != "" && p.projectGUID != in.GetProjectGuid() {
			conflicts++
		}
	}
	return &vectorv1.StampGuidKeysResponse{Stamped: done, Remaining: remaining, Conflicts: conflicts}, nil
}

func (s *store) ListUnstampedProjects(context.Context, *vectorv1.ListUnstampedProjectsRequest, ...grpc.CallOption) (*vectorv1.ListUnstampedProjectsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cheap++
	counts := map[int64]uint64{}
	for _, p := range s.points {
		if p.projectGUID == "" {
			counts[p.project]++
		}
	}
	var out []*vectorv1.UnstampedProject
	for id, n := range counts {
		out = append(out, &vectorv1.UnstampedProject{ProjectId: wireText(id), Points: n})
	}
	return &vectorv1.ListUnstampedProjectsResponse{Projects: out, Truncated: s.truncCheap}, nil
}

/* ── the database ──────────────────────────────────────────────────────── */

type world struct {
	pool           *pgxpool.Pool
	guid           map[int64]string // project
	toolkit, agent map[[2]int64]string
	indexID        string // the registry's index of toolkit 11 of project 7
	store          *store
	job            *Job
}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the vector GUID tests")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	name := fmt.Sprintf("elitea_vectorguids_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	config.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	migration, err := platformmigrations.Files.ReadFile("shared/0416_vector_guid_keys.sql")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `CREATE SCHEMA centry; CREATE SCHEMA elitea_runtime;
CREATE TABLE centry.project (id serial PRIMARY KEY, uuid uuid NOT NULL UNIQUE DEFAULT gen_random_uuid());
CREATE TABLE centry.project_deletions (project_id bigint PRIMARY KEY, completed_at timestamptz);
CREATE TABLE elitea_runtime.index_registry (index_id uuid PRIMARY KEY DEFAULT gen_random_uuid(), project_id integer NOT NULL, toolkit_id integer NOT NULL);`+string(migration))
	require.NoError(t, err)
	return pool
}

// newWorld has projects 7 and 8. Project 7 has toolkits 11 (a registry index,
// an Inventory graph and a memory toolkit) and 12, and agent 21. Project 8 has
// a toolkit 11 of its own: a number is only unique in its project.
func newWorld(t *testing.T) *world {
	t.Helper()
	pool := database(t)
	ctx := context.Background()
	w := &world{pool: pool, guid: map[int64]string{}, toolkit: map[[2]int64]string{}, agent: map[[2]int64]string{}, store: newStore()}
	for _, id := range []int64{7, 8} {
		w.guid[id] = uuid.NewString()
		_, err := pool.Exec(ctx, `INSERT INTO centry.project (id, uuid) VALUES ($1, $2)`, id, w.guid[id])
		require.NoError(t, err)
		_, err = pool.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA p_%d; CREATE TABLE p_%d.elitea_tools (id integer PRIMARY KEY, uuid uuid NOT NULL);
CREATE TABLE p_%d.applications (id integer PRIMARY KEY, uuid uuid NOT NULL);`, id, id, id))
		require.NoError(t, err)
	}
	for _, row := range [][2]int64{{7, 11}, {7, 12}, {8, 11}} {
		w.toolkit[row] = uuid.NewString()
		_, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO p_%d.elitea_tools (id, uuid) VALUES ($1, $2)`, row[0]), row[1], w.toolkit[row])
		require.NoError(t, err)
	}
	for _, row := range [][2]int64{{7, 21}, {8, 21}} {
		w.agent[row] = uuid.NewString()
		_, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO p_%d.applications (id, uuid) VALUES ($1, $2)`, row[0]), row[1], w.agent[row])
		require.NoError(t, err)
	}
	w.indexID = uuid.NewString()
	_, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.index_registry (index_id, project_id, toolkit_id) VALUES ($1, 7, 11)`, w.indexID)
	require.NoError(t, err)
	w.job = New(pool, w.store, slog.New(slog.DiscardHandler))
	w.job.batch = 2 // several calls per group
	w.job.wait = time.Millisecond
	return w
}

const (
	sourceIndex     = vectorv1.Source_SOURCE_TOOLKIT_INDEX
	sourceWiki      = vectorv1.Source_SOURCE_DEEPWIKI
	sourceInventory = vectorv1.Source_SOURCE_INVENTORY
	sourceMemory    = vectorv1.Source_SOURCE_MEMORY
	sourceAgent     = vectorv1.Source_SOURCE_AGENT_MEMORY
)

// seed writes points like the previous release does: with the numbers only.
func (w *world) seed(perGroup int) {
	for range perGroup {
		w.store.add(point{project: 7, source: sourceIndex, namespace: w.indexID})
		w.store.add(point{project: 7, source: sourceWiki, namespace: uuid.NewString()})
		w.store.add(point{project: 7, source: sourceInventory, namespace: vectorclient.LegacyInventoryGraphNamespace(7, 12)})
		w.store.add(point{project: 7, source: sourceMemory, toolkit: 11})
		w.store.add(point{project: 7, source: sourceAgent, namespace: vectorclient.LegacyAgentMemoryNamespace(7, 21)})
		// Project 8 holds points under the very same namespace of toolkit 11
		// and agent 21: the numbers repeat in every project.
		w.store.add(point{project: 8, source: sourceInventory, namespace: vectorclient.LegacyInventoryGraphNamespace(8, 11)})
		w.store.add(point{project: 8, source: sourceAgent, namespace: vectorclient.LegacyAgentMemoryNamespace(8, 21)})
	}
}

func (w *world) status(t *testing.T) Status {
	t.Helper()
	s, err := ReadStatus(context.Background(), w.pool)
	require.NoError(t, err)
	return s
}

/* ── tests ─────────────────────────────────────────────────────────────── */

func TestAPassGivesEveryPointItsKeysAndASearchByGUIDFindsWhatTheNumberFinds(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	require.False(t, w.status(t).Equal, "before the first pass nothing is equal")

	require.NoError(t, w.job.Pass(context.Background()))

	status := w.status(t)
	require.True(t, status.Equal, "%+v", status)
	require.EqualValues(t, 35, status.Stamped)
	require.Zero(t, status.UnresolvedPoints)
	for _, p := range w.store.points {
		require.Equal(t, w.guid[p.project], p.projectGUID, "%+v", p)
		switch p.source {
		case sourceWiki:
			require.Empty(t, p.ownerGUID, "a wiki has no owner object")
		case sourceIndex, sourceMemory:
			require.Equal(t, w.toolkit[[2]int64{p.project, 11}], p.ownerGUID)
		case sourceInventory:
			require.Equal(t, w.toolkit[[2]int64{p.project, map[int64]int64{7: 12, 8: 11}[p.project]}], p.ownerGUID)
		case sourceAgent:
			require.Equal(t, w.agent[[2]int64{p.project, 21}], p.ownerGUID)
		}
	}
	// The same points by number and by GUID, project by project.
	for number, guid := range w.guid {
		var byNumber, byGUID []*point
		for _, p := range w.store.points {
			if p.project == number {
				byNumber = append(byNumber, p)
			}
			if p.projectGUID == guid {
				byGUID = append(byGUID, p)
			}
		}
		require.NotEmpty(t, byNumber)
		require.Equal(t, byNumber, byGUID, "project %d", number)
	}
}

func TestAWrongOwnerKeyIsReplacedFromTheDatabaseAndAGhostProjectGetsNothing(t *testing.T) {
	w := newWorld(t)
	// A point of project 7 with project 8's toolkit GUID in its owner key,
	// right project key; and points of a project that does not exist.
	wrong := w.store.add(point{project: 7, source: sourceIndex, namespace: w.indexID,
		projectGUID: w.guid[7], ownerGUID: w.toolkit[[2]int64{8, 11}]})
	ghost := w.store.add(point{project: 99, source: sourceWiki, namespace: uuid.NewString()})
	w.store.add(point{project: 99, source: sourceWiki, namespace: uuid.NewString()})

	require.NoError(t, w.job.Pass(context.Background()))

	require.Equal(t, w.toolkit[[2]int64{7, 11}], wrong.ownerGUID, "a key that is present is not a key that is right")
	require.Empty(t, ghost.projectGUID, "a project that does not exist gets no GUID")
	status := w.status(t)
	require.True(t, status.Equal, "a project that is gone is reported, and does not block")
	require.EqualValues(t, 1, status.OrphanProjects)
	require.EqualValues(t, 2, status.OrphanPoints)
}

func TestAPointWithAnotherProjectsGUIDIsNeverOverwrittenAndBlocksComplete(t *testing.T) {
	w := newWorld(t)
	// The number 7 was another project's: its points hold that project's GUID.
	stale := w.store.add(point{project: 7, source: sourceWiki, namespace: uuid.NewString(), projectGUID: uuid.NewString()})
	w.store.add(point{project: 7, source: sourceWiki, namespace: stale.namespace})

	err := w.job.Pass(context.Background())

	require.Error(t, err)
	require.NotEqual(t, w.guid[7], stale.projectGUID, "the other GUID stays")
	status := w.status(t)
	require.False(t, status.Equal)
	require.Len(t, status.Errors, 1)
	require.Contains(t, status.Errors[0].Error, "another project")
}

func TestAProjectNumberWithAnUnfinishedDeletionGetsNoGUIDOnItsPoints(t *testing.T) {
	w := newWorld(t)
	w.seed(1)
	_, err := w.pool.Exec(context.Background(), `INSERT INTO centry.project_deletions (project_id) VALUES (8)`)
	require.NoError(t, err)

	require.Error(t, w.job.Pass(context.Background()))

	for _, p := range w.store.points {
		if p.project == 8 {
			require.Empty(t, p.projectGUID, "points of a number whose deletion is owed are not stamped")
		} else {
			require.Equal(t, w.guid[7], p.projectGUID)
		}
	}
	require.False(t, w.status(t).Equal)
	// Once the deletion is done, the project is compared.
	_, err = w.pool.Exec(context.Background(), `UPDATE centry.project_deletions SET completed_at = now()`)
	require.NoError(t, err)
	require.NoError(t, w.job.Pass(context.Background()))
	require.True(t, w.status(t).Equal)
}

func TestAListThatWasCutIsNeverTakenForClean(t *testing.T) {
	w := newWorld(t)
	w.seed(1)
	w.store.truncList = true
	require.Error(t, w.job.Pass(context.Background()))
	status := w.status(t)
	require.False(t, status.Equal)
	require.Contains(t, status.Errors[0].Error, "more groups")
	w.store.truncList = false
	require.NoError(t, w.job.Pass(context.Background()))
	require.True(t, w.status(t).Equal)
}

func TestAToolkitCreatedDuringThePassIsNotCountedAsGone(t *testing.T) {
	w := newWorld(t)
	// Toolkit 13 does not exist when the pass starts; it is created while the
	// pass works on its points.
	w.store.add(point{project: 7, source: sourceInventory, namespace: vectorclient.LegacyInventoryGraphNamespace(7, 13)})
	toolkit := uuid.NewString()
	var once sync.Once
	w.store.before = func(int) {
		once.Do(func() {
			_, err := w.pool.Exec(context.Background(), `INSERT INTO p_7.elitea_tools (id, uuid) VALUES (13, $1)`, toolkit)
			require.NoError(t, err)
		})
	}
	require.NoError(t, w.job.Pass(context.Background()))
	require.Equal(t, toolkit, w.store.points[0].ownerGUID)
	status := w.status(t)
	require.True(t, status.Equal)
	require.Zero(t, status.UnresolvedPoints)
}

func TestAnOwnerThatAppearsAfterTheLastComparisonIsFoundByTheNextOne(t *testing.T) {
	w := newWorld(t)
	gone := w.store.add(point{project: 7, source: sourceInventory, namespace: vectorclient.LegacyInventoryGraphNamespace(7, 13)})
	require.NoError(t, w.job.Pass(context.Background()))
	require.Empty(t, gone.ownerGUID)
	require.EqualValues(t, 1, w.status(t).UnresolvedPoints)

	toolkit := uuid.NewString()
	_, err := w.pool.Exec(context.Background(), `INSERT INTO p_7.elitea_tools (id, uuid) VALUES (13, $1)`, toolkit)
	require.NoError(t, err)
	// The idle pass does not look: a comparison is asked for.
	require.NoError(t, w.job.PassWith(context.Background(), Options{Since: time.Now()}))
	require.Equal(t, toolkit, gone.ownerGUID)
	require.Zero(t, w.status(t).UnresolvedPoints)
}

func TestAnIdlePassMakesOneCheapCallAndComparesNothing(t *testing.T) {
	w := newWorld(t)
	w.seed(3)
	require.NoError(t, w.job.Pass(context.Background()))
	listsBefore, callsBefore, cheapBefore := total(w.store.lists), w.store.calls, w.store.cheap
	require.Positive(t, listsBefore)

	// Nothing changed: no listing, no comparison, one cheap call.
	require.NoError(t, w.job.Pass(context.Background()))
	require.Equal(t, listsBefore, total(w.store.lists))
	require.Equal(t, callsBefore, w.store.calls)
	require.Equal(t, cheapBefore+1, w.store.cheap)

	// A point of an older server has no project key: the cheap call finds it,
	// and only its project is compared.
	w.store.add(point{project: 8, source: sourceAgent, namespace: vectorclient.LegacyAgentMemoryNamespace(8, 21)})
	require.NoError(t, w.job.Pass(context.Background()))
	require.Positive(t, w.store.lists[8])
	require.Equal(t, w.store.lists[8], total(w.store.lists)-w.store.lists[7], "project 7 was not compared again")

	// A comparison a day old is made again, and so is one the caller asks for.
	_, err := w.pool.Exec(context.Background(), `UPDATE elitea_runtime.vector_guid_projects SET verified_started_at = now() - interval '3 days' WHERE project_id = 7`)
	require.NoError(t, err)
	seven := w.store.lists[7]
	require.NoError(t, w.job.Pass(context.Background()))
	require.Greater(t, w.store.lists[7], seven)
	seven = w.store.lists[7]
	require.NoError(t, w.job.PassWith(context.Background(), Options{Since: time.Now()}))
	require.Greater(t, w.store.lists[7], seven)

	// A cut answer of the cheap call means every project is compared.
	w.store.truncCheap = true
	seven = w.store.lists[7]
	require.NoError(t, w.job.Pass(context.Background()))
	require.Greater(t, w.store.lists[7], seven)
}

func total(m map[int64]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func TestAPointOfADeletedToolkitHoldsTheProjectGUIDAndIsCounted(t *testing.T) {
	w := newWorld(t)
	gone := w.store.add(point{project: 7, source: sourceMemory, toolkit: 99})
	w.store.add(point{project: 7, source: sourceMemory, toolkit: 99})
	goneAgent := w.store.add(point{project: 7, source: sourceAgent, namespace: vectorclient.LegacyAgentMemoryNamespace(7, 77)})
	w.seed(1)

	require.NoError(t, w.job.Pass(context.Background()))

	require.Equal(t, w.guid[7], gone.projectGUID)
	require.Empty(t, gone.ownerGUID)
	require.Equal(t, w.guid[7], goneAgent.projectGUID)
	require.Empty(t, goneAgent.ownerGUID)
	status := w.status(t)
	require.True(t, status.Equal, "%+v", status)
	require.EqualValues(t, 3, status.UnresolvedPoints)

	// Another pass changes nothing and still counts them.
	stamped := w.store.stamps
	require.NoError(t, w.job.Pass(context.Background()))
	require.Equal(t, stamped, w.store.stamps, "nothing is written twice")
	require.EqualValues(t, 3, w.status(t).UnresolvedPoints)
}

func TestARestartInTheMiddleContinuesWhereItStopped(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	// The process is stopped in the middle of project 8, after project 7 was
	// finished.
	ctx, kill := context.WithCancel(context.Background())
	defer kill()
	var seen8 bool
	w.store.before = func(int) {
		w.store.mu.Lock()
		defer w.store.mu.Unlock()
		for _, p := range w.store.points {
			if p.project == 8 && p.projectGUID != "" {
				seen8 = true
			}
		}
		if seen8 {
			kill()
		}
	}
	require.Error(t, w.job.Pass(ctx))
	w.store.before = nil
	first := w.status(t)
	require.False(t, first.Equal)
	require.Equal(t, int64(2), first.Projects)
	require.EqualValues(t, 1, first.EqualProjects, "project 7 was finished before the stop: %+v", first)
	listsOfSeven := w.store.lists[7]

	require.NoError(t, w.job.Pass(context.Background()))

	require.Equal(t, listsOfSeven, w.store.lists[7], "the finished project is not checked again")
	require.True(t, w.status(t).Equal)
	for _, p := range w.store.points {
		require.Equal(t, w.guid[p.project], p.projectGUID)
	}
}

func TestADeleteAndANewPointDuringThePassAreBothSettled(t *testing.T) {
	w := newWorld(t)
	w.seed(4)
	var once sync.Once
	var late *point
	w.store.before = func(int) {
		once.Do(func() {
			// A toolkit index is deleted, and a server of the previous
			// release writes a point without keys, in the middle of the pass.
			w.store.remove(func(p *point) bool { return p.project == 7 && p.source == sourceIndex })
			late = w.store.add(point{project: 7, source: sourceInventory, namespace: vectorclient.LegacyInventoryGraphNamespace(7, 12)})
		})
	}
	require.NoError(t, w.job.Pass(context.Background()))
	require.NotNil(t, late)
	require.Equal(t, w.guid[7], late.projectGUID)
	require.Equal(t, w.toolkit[[2]int64{7, 12}], late.ownerGUID)
	require.True(t, w.status(t).Equal)
	for _, p := range w.store.points {
		require.NotEqual(t, sourceIndex, p.source, "the deleted points are not brought back")
	}
}

func TestAPointFromAnOlderServerAfterTheLastPassIsFoundByTheNextOne(t *testing.T) {
	w := newWorld(t)
	w.seed(1)
	require.NoError(t, w.job.Pass(context.Background()))
	first := w.status(t)
	require.True(t, first.Equal)

	late := w.store.add(point{project: 8, source: sourceAgent, namespace: vectorclient.LegacyAgentMemoryNamespace(8, 21)})
	require.NoError(t, w.job.Pass(context.Background()))

	require.Equal(t, w.guid[8], late.projectGUID)
	require.Equal(t, w.agent[[2]int64{8, 21}], late.ownerGUID)
	second := w.status(t)
	require.True(t, second.Equal)
	require.True(t, second.EqualSince(first.VerifiedSince.Add(-time.Second)))
	require.False(t, second.EqualSince(time.Now().Add(time.Hour)), "a write after the comparison is not covered")
}

func TestTwoPassesNeverRunAtOnceAndAFailedProjectDoesNotStopTheOthers(t *testing.T) {
	w := newWorld(t)
	w.seed(2)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.store.before = func(int) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	done := make(chan error, 1)
	go func() { done <- w.job.Pass(context.Background()) }()
	<-entered
	require.ErrorIs(t, w.job.Pass(context.Background()), ErrPassRunning)
	close(release)
	require.NoError(t, <-done)

	// A store that refuses one project fails that project only.
	other := newWorld(t)
	other.seed(1)
	failing := &refusing{store: other.store, project: 7}
	other.job.vectors = failing
	err := other.job.Pass(context.Background())
	require.Error(t, err)
	status := other.status(t)
	require.False(t, status.Equal)
	require.EqualValues(t, 1, status.EqualProjects, "project 8 was done")
	require.Len(t, status.Errors, 1)
	require.EqualValues(t, 7, status.Errors[0].ProjectID)

	failing.project = 0
	require.NoError(t, other.job.Pass(context.Background()))
	require.True(t, other.status(t).Equal)
}

type refusing struct {
	*store
	project int64
}

func (r *refusing) StampGuidKeys(ctx context.Context, in *vectorv1.StampGuidKeysRequest, opts ...grpc.CallOption) (*vectorv1.StampGuidKeysResponse, error) {
	if wireNumber(in.GetProjectId()) == r.project {
		return nil, errors.New("the vector store is unavailable")
	}
	return r.store.StampGuidKeys(ctx, in, opts...)
}

func TestTheResolverReadsEveryOwnerFromTheDatabaseOnly(t *testing.T) {
	w := newWorld(t)
	r := NewResolver(w.pool)
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		project   int64
		source    vectorv1.Source
		namespace string
		toolkit   int64
		owner     string
	}{
		{"an index of the registry", 7, sourceIndex, w.indexID, 0, w.toolkit[[2]int64{7, 11}]},
		{"an index of another project is not found", 8, sourceIndex, w.indexID, 0, ""},
		{"an inventory graph", 7, sourceInventory, vectorclient.LegacyInventoryGraphNamespace(7, 12), 0, w.toolkit[[2]int64{7, 12}]},
		{"a graph of a toolkit that is gone", 7, sourceInventory, vectorclient.LegacyInventoryGraphNamespace(7, 13), 0, ""},
		{"a memory toolkit", 8, sourceMemory, "", 11, w.toolkit[[2]int64{8, 11}]},
		{"a memory toolkit of another project", 8, sourceMemory, "", 12, ""},
		{"an agent", 7, sourceAgent, vectorclient.LegacyAgentMemoryNamespace(7, 21), 0, w.agent[[2]int64{7, 21}]},
		{"a wiki", 7, sourceWiki, uuid.NewString(), 0, ""},
		{"a namespace that is no UUID", 7, sourceIndex, "x", 0, ""},
	} {
		project, owner, err := r.Resolve(ctx, tc.project, tc.source, tc.namespace, tc.toolkit)
		require.NoError(t, err, tc.name)
		require.Equal(t, w.guid[tc.project], project, tc.name)
		require.Equal(t, tc.owner, owner, tc.name)
	}
	project, owner, err := r.Resolve(ctx, 99, sourceWiki, uuid.NewString(), 0)
	require.NoError(t, err)
	require.Empty(t, project+owner, "a project that does not exist has no GUID")
}
