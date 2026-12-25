package vectorguids

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

/* ── a vector store in memory ──────────────────────────────────────────── */

// point is what the move can see of a stored point. A point of the release
// before the switch holds number; a copy holds guid and no number.
type point struct {
	id      string
	number  string // the project number, "" for a copy
	guid    string // the project GUID, "" before the move
	source  vectorv1.Source
	ns      string
	toolkit string // memory: the toolkit number of an old point
	tkGUID  string // memory: the toolkit GUID of a copy
	owner   string // memory: `project`, `user:<number>` before the move, `user:<guid>` in a copy
	vector  []float32
}

// store follows the rules of the service (services/elitea-vector/src/guid_keys.rs
// and service/guid_move.rs): a group is chosen by the project NUMBER, the source
// the old namespace and, for memory, the owner; a toolkit index is stamped where it is; any other source
// is copied with its vector, and the old point stays.
type store struct {
	mu     sync.Mutex
	points []*point
	// before runs at the start of every RewriteKeys call that writes.
	before func(call int)
	writes int
	// cut makes ListOldKeyProjects answer as if it had stopped at its bound.
	cut bool
	// calls counts RewriteKeys calls by whether they only compare.
	checks, pages int
	purges        int
}

func (s *store) add(p point) *point {
	s.mu.Lock()
	defer s.mu.Unlock()
	one := p
	if one.id == "" {
		one.id = uuid.NewString()
	}
	if one.vector == nil {
		one.vector = []float32{1, 2, 3, 4}
	}
	s.points = append(s.points, &one)
	return &one
}

func (s *store) snapshot() []point {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]point, len(s.points))
	for i, p := range s.points {
		out[i] = *p
	}
	return out
}

func (s *store) ListOldKeyProjects(context.Context, *vectorv1.ListOldKeyProjectsRequest, ...grpc.CallOption) (*vectorv1.ListOldKeyProjectsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := map[string]uint64{}
	for _, p := range s.points {
		if p.number != "" {
			counts[p.number]++
		}
	}
	var projects []*vectorv1.OldKeyProject
	for number, n := range counts {
		projects = append(projects, &vectorv1.OldKeyProject{ProjectNumber: number, Points: n})
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ProjectNumber < projects[j].ProjectNumber })
	return &vectorv1.ListOldKeyProjectsResponse{Projects: projects, Truncated: s.cut}, nil
}

func (s *store) ListOldKeyGroups(_ context.Context, in *vectorv1.ListOldKeyGroupsRequest, _ ...grpc.CallOption) (*vectorv1.ListOldKeyGroupsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	type key struct {
		source vectorv1.Source
		ns     string
		owner  string
	}
	counts := map[key]uint64{}
	for _, p := range s.points {
		if p.number == in.GetProjectNumber() {
			counts[key{p.source, p.ns, p.owner}]++
		}
	}
	var groups []*vectorv1.OldKeyGroup
	for k, n := range counts {
		groups = append(groups, &vectorv1.OldKeyGroup{Source: k.source, NamespaceId: k.ns, Owner: k.owner, Points: n})
	}
	sort.Slice(groups, func(i, j int) bool {
		return fmt.Sprint(groups[i].Source, groups[i].NamespaceId, groups[i].Owner) < fmt.Sprint(groups[j].Source, groups[j].NamespaceId, groups[j].Owner)
	})
	return &vectorv1.ListOldKeyGroupsResponse{Groups: groups}, nil
}

func isOld(p *point, in *vectorv1.RewriteKeysRequest) bool {
	g := in.GetGroup()
	return p.number == in.GetProjectNumber() && p.source == g.GetSource() && p.ns == g.GetNamespaceId() && p.owner == g.GetOwner() &&
		(in.GetToolkitNumber() == "" || p.toolkit == in.GetToolkitNumber())
}

// newOwner is the owner of the copies of a group, or an error like the service's
// for an owner that was not mapped.
func newOwner(in *vectorv1.RewriteKeysRequest) (string, error) {
	owner, user := in.GetGroup().GetOwner(), in.GetUserGuid()
	switch {
	case in.GetGroup().GetSource() != sourceMemory && owner == "" && user == "":
		return "", nil
	case in.GetGroup().GetSource() == sourceMemory && owner == "project" && user == "":
		return owner, nil
	case in.GetGroup().GetSource() == sourceMemory && strings.HasPrefix(owner, "user:") && uuid.Validate(user) == nil:
		return "user:" + user, nil
	}
	return "", status.Error(codes.InvalidArgument, "the owner was not mapped")
}

func isDone(p *point, in *vectorv1.RewriteKeysRequest) bool {
	if in.GetNewNamespaceId() == "" { // a toolkit index, moved in place
		return isOld(p, in) && p.guid == in.GetProjectGuid()
	}
	owner, _ := newOwner(in)
	return p.guid == in.GetProjectGuid() && p.number == "" && p.source == in.GetGroup().GetSource() && p.owner == owner &&
		p.ns == in.GetNewNamespaceId() && (in.GetToolkitGuid() == "" || p.tkGUID == in.GetToolkitGuid())
}

func (s *store) RewriteKeys(_ context.Context, in *vectorv1.RewriteKeysRequest, _ ...grpc.CallOption) (*vectorv1.RewriteKeysResponse, error) {
	owner, err := newOwner(in)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if in.GetCheckOnly() {
		s.checks++
		defer s.mu.Unlock()
		out := &vectorv1.RewriteKeysResponse{}
		for _, p := range s.points {
			if isOld(p, in) {
				out.OldPoints++
			}
			if isDone(p, in) {
				out.DonePoints++
			}
		}
		return out, nil
	}
	s.pages++
	call, before := s.pages, s.before
	s.mu.Unlock()
	if before != nil {
		before(call)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var group []*point
	for _, p := range s.points {
		if isOld(p, in) {
			group = append(group, p)
		}
	}
	sort.Slice(group, func(i, j int) bool { return group[i].id < group[j].id })
	start := 0
	if in.GetCursor() != "" {
		start, _ = strconv.Atoi(in.GetCursor())
	}
	limit := int(in.GetLimit())
	if limit == 0 || limit > 512 {
		limit = 512
	}
	end := min(start+limit, len(group))
	out := &vectorv1.RewriteKeysResponse{}
	for _, p := range group[start:end] {
		s.writes++
		out.Written++
		if in.GetNewNamespaceId() == "" {
			p.guid = in.GetProjectGuid()
			continue
		}
		// A copy has an id that follows from the old one, so a repeat writes it again.
		copyID := "copy:" + in.GetNewNamespaceId() + ":" + p.id
		if i := slices.IndexFunc(s.points, func(q *point) bool { return q.id == copyID }); i >= 0 {
			continue
		}
		s.points = append(s.points, &point{id: copyID, guid: in.GetProjectGuid(), source: p.source,
			ns: in.GetNewNamespaceId(), tkGUID: in.GetToolkitGuid(), owner: owner, vector: slices.Clone(p.vector)})
	}
	if end < len(group) {
		out.NextCursor = strconv.Itoa(end)
	}
	return out, nil
}

func (s *store) PurgeKeyCopies(_ context.Context, in *vectorv1.PurgeKeyCopiesRequest, _ ...grpc.CallOption) (*vectorv1.PurgeKeyCopiesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purges++
	s.points = slices.DeleteFunc(s.points, func(p *point) bool { return p.guid == in.GetProjectGuid() && p.number == "" })
	return &vectorv1.PurgeKeyCopiesResponse{}, nil
}

func (s *store) DropOldKeys(_ context.Context, in *vectorv1.DropOldKeysRequest, _ ...grpc.CallOption) (*vectorv1.DropOldKeysResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := in.GetGroup()
	old := func(p *point) bool {
		return p.number == in.GetProjectNumber() && p.source == g.GetSource() && p.ns == g.GetNamespaceId() && p.owner == g.GetOwner()
	}
	if g.GetSource() == vectorv1.Source_SOURCE_TOOLKIT_INDEX {
		s.points = slices.DeleteFunc(s.points, func(p *point) bool { return old(p) && p.guid == "" })
		for _, p := range s.points {
			if old(p) {
				p.number = ""
			}
		}
		return &vectorv1.DropOldKeysResponse{Collections: 1}, nil
	}
	if in.GetProjectGuid() != "" && !slices.ContainsFunc(s.points, func(p *point) bool {
		return p.guid == in.GetProjectGuid() && p.number == "" && p.source == g.GetSource()
	}) {
		return nil, status.Error(codes.FailedPrecondition, "no copy")
	}
	s.points = slices.DeleteFunc(s.points, old)
	return &vectorv1.DropOldKeysResponse{Collections: 1}, nil
}

/* ── the database ──────────────────────────────────────────────────────── */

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
CREATE TABLE public.auth_core__user (id integer PRIMARY KEY, uuid uuid NOT NULL UNIQUE);
CREATE TABLE public.wikis (project_id integer NOT NULL, wiki_id text NOT NULL, PRIMARY KEY (project_id, wiki_id));`+string(migration))
	require.NoError(t, err)
	return pool
}

type world struct {
	pool  *pgxpool.Pool
	guid  map[int64]string
	store *store
	job   *Job
	// the objects of project 7
	toolkit11, toolkit12, agent21 string
	index                         string
	// the people with the numbers 5 and 6
	user5, user6 string
}

// newWorld has projects 7 and 8. Project 7 has toolkits 11 (a memory toolkit with
// the label "team") and 12 (an Inventory graph and a memory toolkit with the
// default label), agent 21 and the wiki "octo-repo". Project 8 has a toolkit 12
// and an agent 21 of its own: a number is only unique in its project.
func newWorld(t *testing.T) *world {
	t.Helper()
	pool := database(t)
	ctx := context.Background()
	w := &world{pool: pool, guid: map[int64]string{}, store: &store{},
		toolkit11: uuid.NewString(), toolkit12: uuid.NewString(), agent21: uuid.NewString(), index: uuid.NewString(),
		user5: uuid.NewString(), user6: uuid.NewString()}
	for _, id := range []int64{7, 8} {
		w.guid[id] = uuid.NewString()
		_, err := pool.Exec(ctx, `INSERT INTO centry.project (id, uuid) VALUES ($1, $2)`, id, w.guid[id])
		require.NoError(t, err)
		_, err = pool.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA p_%d; CREATE TABLE p_%d.elitea_tools (id integer PRIMARY KEY, uuid uuid NOT NULL, settings jsonb);
CREATE TABLE p_%d.applications (id integer PRIMARY KEY, uuid uuid NOT NULL);`, id, id, id))
		require.NoError(t, err)
	}
	for _, row := range []struct {
		project  int
		id       int
		uuid     string
		settings string
	}{{7, 11, w.toolkit11, `{"namespace": "team"}`}, {7, 12, w.toolkit12, `{}`}, {8, 12, uuid.NewString(), `{"namespace": 5}`}} {
		_, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO p_%d.elitea_tools (id, uuid, settings) VALUES ($1, $2, $3::jsonb)`, row.project), row.id, row.uuid, row.settings)
		require.NoError(t, err)
	}
	for _, row := range []struct {
		project int
		uuid    string
	}{{7, w.agent21}, {8, uuid.NewString()}} {
		_, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO p_%d.applications (id, uuid) VALUES (21, $1)`, row.project), row.uuid)
		require.NoError(t, err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, uuid) VALUES ('00000000-0000-0000-0000-000000000005', $1), ('00000000-0000-0000-0000-000000000006', $2)`, w.user5, w.user6)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO public.wikis (project_id, wiki_id) VALUES (7, 'octo-repo')`)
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
	for i := range perGroup {
		vector := []float32{float32(i), 1, 0, 0}
		w.store.add(point{number: "7", source: sourceIndex, ns: w.index, vector: vector})
		w.store.add(point{number: "7", source: sourceWiki, ns: legacyDeepWikiNamespace(7, "octo-repo"), vector: vector})
		w.store.add(point{number: "7", source: sourceInventory, ns: legacyInventoryNamespace(7, 12), vector: vector})
		w.store.add(point{number: "7", source: sourceMemory, ns: legacyMemoryNamespace(11, "team"), toolkit: "11", owner: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005", vector: vector})
		w.store.add(point{number: "7", source: sourceMemory, ns: legacyMemoryNamespace(12, "default"), toolkit: "12", owner: "project", vector: vector})
		w.store.add(point{number: "7", source: sourceAgent, ns: legacyAgentMemoryNamespace(7, 21), vector: vector})
		// Project 8 holds points of the same numbers: they repeat in every project.
		w.store.add(point{number: "8", source: sourceInventory, ns: legacyInventoryNamespace(8, 12), vector: vector})
		w.store.add(point{number: "8", source: sourceAgent, ns: legacyAgentMemoryNamespace(8, 21), vector: vector})
	}
}

func (w *world) status(t *testing.T) Status {
	t.Helper()
	s, err := ReadStatus(context.Background(), w.pool)
	require.NoError(t, err)
	return s
}

func copiesOf(points []point, guid string, source vectorv1.Source) []point {
	var out []point
	for _, p := range points {
		if p.guid == guid && p.number == "" && p.source == source {
			out = append(out, p)
		}
	}
	return out
}

/* ── tests ─────────────────────────────────────────────────────────────── */

func TestAPassMovesEveryPointWithItsVectorAndLeavesTheOldOnesAlone(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	before := w.store.snapshot()
	require.False(t, w.status(t).Equal, "before the first pass nothing is equal")

	require.NoError(t, w.job.Pass(context.Background()))

	status := w.status(t)
	require.True(t, status.Equal, "%+v", status)
	require.Zero(t, status.UnresolvedPoints)
	// 8 groups, 5 points each: the toolkit index of project 7 is stamped in place,
	// every other group is copied.
	require.EqualValues(t, 40, status.Stamped)

	after := w.store.snapshot()
	for _, old := range before { // the old points are as they were, but the index
		i := slices.IndexFunc(after, func(p point) bool { return p.id == old.id })
		require.GreaterOrEqual(t, i, 0, "an old point was removed")
		moved := after[i]
		if old.source == sourceIndex {
			require.Equal(t, w.guid[7], moved.guid)
			moved.guid = ""
		}
		require.Equal(t, old, moved)
	}
	p7, p8 := w.guid[7], w.guid[8]
	require.Len(t, copiesOf(after, p7, sourceWiki), 5)
	for _, c := range copiesOf(after, p7, sourceWiki) {
		require.Equal(t, deepWikiNamespace(p7, "octo-repo"), c.ns)
		require.NotEmpty(t, c.vector, "the vector is kept")
	}
	for _, c := range copiesOf(after, p7, sourceInventory) {
		require.Equal(t, inventoryNamespace(p7, w.toolkit12), c.ns)
	}
	for _, c := range copiesOf(after, p7, sourceAgent) {
		require.Equal(t, agentMemoryNamespace(p7, w.agent21), c.ns)
	}
	memory := copiesOf(after, p7, sourceMemory)
	require.Len(t, memory, 10)
	got := map[string]string{}
	for _, c := range memory {
		got[c.ns] = c.tkGUID
	}
	require.Equal(t, map[string]string{
		memoryNamespaceNow(w.toolkit11, "team"):    w.toolkit11,
		memoryNamespaceNow(w.toolkit12, "default"): w.toolkit12,
	}, got)
	// Project 8's graph and agent memory moved under project 8, and to nothing of project 7.
	require.Len(t, copiesOf(after, p8, sourceInventory), 5)
	require.Len(t, copiesOf(after, p8, sourceAgent), 5)
	for _, c := range copiesOf(after, p8, sourceInventory) {
		require.NotEqual(t, inventoryNamespace(p7, w.toolkit12), c.ns)
	}
}

func TestARepeatedPassFindsTheSameResultAndWritesNothingNew(t *testing.T) {
	w := newWorld(t)
	w.seed(3)
	require.NoError(t, w.job.Pass(context.Background()))
	first := w.store.snapshot()
	writes := w.store.writes

	// Asked again (a later --since), every project is compared and found equal.
	require.NoError(t, w.job.PassWith(context.Background(), Options{Since: time.Now().Add(time.Hour)}))
	require.Equal(t, writes, w.store.writes, "a project that is equal is not written again")
	require.ElementsMatch(t, first, w.store.snapshot())
	require.True(t, w.status(t).Equal)
}

func TestAnAttemptThatStoppedHalfwayIsFinishedAndLeavesNoStrayCopy(t *testing.T) {
	w := newWorld(t)
	w.seed(5)
	// The first attempt stops after two pages: the vector service goes away.
	stopped := &stopAfter{store: w.store, pages: 2}
	first := New(w.pool, stopped, slog.New(slog.DiscardHandler))
	first.batch, first.wait = 2, time.Millisecond
	require.Error(t, first.Pass(context.Background()))
	require.False(t, w.status(t).Equal)
	partial := len(w.store.snapshot())

	// A point of the old platform was deleted after the attempt: its copy must not survive.
	w.store.mu.Lock()
	var gone *point
	for _, p := range w.store.points {
		if p.number == "7" && p.source == sourceWiki {
			gone = p
			break
		}
	}
	require.NotNil(t, gone)
	w.store.points = slices.DeleteFunc(w.store.points, func(p *point) bool { return p == gone })
	w.store.mu.Unlock()

	require.NoError(t, w.job.Pass(context.Background()))
	require.True(t, w.status(t).Equal)
	after := w.store.snapshot()
	for _, c := range after {
		require.NotEqual(t, "copy:"+deepWikiNamespace(w.guid[7], "octo-repo")+":"+gone.id, c.id, "a copy of a deleted point came back")
	}
	require.Len(t, copiesOf(after, w.guid[7], sourceWiki), 4)
	require.Greater(t, len(after), partial-1)
}

// stopAfter fails every write after n pages.
type stopAfter struct {
	*store
	pages int
	n     int
}

func (s *stopAfter) RewriteKeys(ctx context.Context, in *vectorv1.RewriteKeysRequest, opts ...grpc.CallOption) (*vectorv1.RewriteKeysResponse, error) {
	if !in.GetCheckOnly() {
		s.n++
		if s.n > s.pages {
			return nil, status.Error(codes.Unavailable, "gone")
		}
	}
	return s.store.RewriteKeys(ctx, in, opts...)
}

func TestAPointWrittenByTheOldPlatformDuringThePassIsFoundByTheNextRound(t *testing.T) {
	w := newWorld(t)
	w.seed(2)
	var once sync.Once
	w.store.before = func(int) {
		once.Do(func() {
			// A server of the previous release writes while the pass moves.
			w.store.add(point{number: "7", source: sourceWiki, ns: legacyDeepWikiNamespace(7, "octo-repo")})
		})
	}
	require.NoError(t, w.job.Pass(context.Background()))
	require.True(t, w.status(t).Equal)
	require.Len(t, copiesOf(w.store.snapshot(), w.guid[7], sourceWiki), 3)
}

func TestAGroupOfAnObjectThatIsGoneIsNotMovedAndIsCounted(t *testing.T) {
	w := newWorld(t)
	w.seed(2)
	w.store.add(point{number: "7", source: sourceInventory, ns: legacyInventoryNamespace(7, 99)})
	w.store.add(point{number: "7", source: sourceWiki, ns: legacyDeepWikiNamespace(7, "deleted-wiki")})
	w.store.add(point{number: "7", source: sourceMemory, ns: legacyMemoryNamespace(11, "old-label"), toolkit: "11", owner: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005"})
	require.NoError(t, w.job.Pass(context.Background()))
	status := w.status(t)
	require.True(t, status.Equal)
	require.EqualValues(t, 3, status.UnresolvedPoints)
	for _, p := range w.store.snapshot() {
		if p.ns == legacyInventoryNamespace(7, 99) {
			require.Empty(t, p.guid)
		}
	}
}

func TestAProjectThatIsGoneIsCountedAndItsPointsAreNotMoved(t *testing.T) {
	w := newWorld(t)
	w.seed(1)
	w.store.add(point{number: "99", source: sourceWiki, ns: legacyDeepWikiNamespace(99, "w")})
	w.store.add(point{number: "99", source: sourceIndex, ns: uuid.NewString()})
	require.NoError(t, w.job.Pass(context.Background()))
	status := w.status(t)
	require.EqualValues(t, 1, status.OrphanProjects)
	require.EqualValues(t, 2, status.OrphanPoints)
	for _, p := range w.store.snapshot() {
		if p.number == "99" {
			require.Empty(t, p.guid)
		}
	}
}

func TestANumberWhoseDeletionIsOwedIsNotMoved(t *testing.T) {
	w := newWorld(t)
	w.seed(1)
	_, err := w.pool.Exec(context.Background(), `INSERT INTO centry.project_deletions (project_id, completed_at) VALUES (8, NULL)`)
	require.NoError(t, err)
	err = w.job.Pass(context.Background())
	require.ErrorIs(t, err, ErrConflict)
	for _, p := range w.store.snapshot() {
		if p.number == "8" {
			require.Empty(t, p.guid)
		}
	}
	require.Empty(t, copiesOf(w.store.snapshot(), w.guid[8], sourceInventory))
	// Project 7 is moved all the same.
	require.NotEmpty(t, copiesOf(w.store.snapshot(), w.guid[7], sourceWiki))
	require.False(t, w.status(t).Equal)
}

func TestACutProjectListMovesEveryProject(t *testing.T) {
	w := newWorld(t)
	w.seed(1)
	w.store.cut = true
	require.NoError(t, w.job.Pass(context.Background()))
	require.True(t, w.status(t).Equal)
	require.NotEmpty(t, copiesOf(w.store.snapshot(), w.guid[8], sourceAgent))
}

func TestAProjectWithNoOldPointsCostsNoCall(t *testing.T) {
	w := newWorld(t)
	w.store.add(point{number: "7", source: sourceWiki, ns: legacyDeepWikiNamespace(7, "octo-repo")})
	require.NoError(t, w.job.Pass(context.Background()))
	require.Equal(t, 1, w.store.purges, "only project 7 was looked at")
	require.True(t, w.status(t).Equal)
}

func TestCountPointsCountsTheOldPointsOfTheGivenProjects(t *testing.T) {
	w := newWorld(t)
	w.seed(3)
	n, err := CountPoints(context.Background(), w.store, []int64{7, 8, 99})
	require.NoError(t, err)
	require.EqualValues(t, 6*3+2*3, n)
}

/* ── the owner of a memory ─────────────────────────────────────────────── */

// memory adds one memory of toolkit 12 with the owner that the previous release
// wrote.
func (w *world) memory(id, owner string) {
	w.store.add(point{id: id, number: "7", source: sourceMemory, ns: legacyMemoryNamespace(12, "default"), toolkit: "12", owner: owner})
}

// readBy is what a reader with this owner finds after the upgrade: the ids of the
// old points whose copies it reads.
func (w *world) readBy(owner string) []string {
	namespace := memoryNamespaceNow(w.toolkit12, "default")
	var ids []string
	for _, c := range copiesOf(w.store.snapshot(), w.guid[7], sourceMemory) {
		if c.ns == namespace && c.tkGUID == w.toolkit12 && c.owner == owner {
			ids = append(ids, strings.TrimPrefix(c.id, "copy:"+namespace+":"))
		}
	}
	slices.Sort(ids)
	return ids
}

func TestAPersonFindsTheirPersonalMemoryAfterTheMoveAndNobodyElseDoes(t *testing.T) {
	w := newWorld(t)
	w.memory("a1", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005")
	w.memory("a2", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005")
	w.memory("b1", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000006")
	w.memory("shared", "project")
	require.NoError(t, w.job.Pass(context.Background()))
	require.True(t, w.status(t).Equal)
	require.Zero(t, w.status(t).UnresolvedPoints)
	require.Equal(t, []string{"a1", "a2"}, w.readBy("user:"+w.user5))
	require.Equal(t, []string{"b1"}, w.readBy("user:"+w.user6))
	require.Equal(t, []string{"shared"}, w.readBy("project"))
	require.Len(t, copiesOf(w.store.snapshot(), w.guid[7], sourceMemory), 4, "no copy has another owner")

	// Running twice changes nothing.
	writes, first := w.store.writes, w.store.snapshot()
	require.NoError(t, w.job.PassWith(context.Background(), Options{Since: time.Now().Add(time.Hour)}))
	require.Equal(t, writes, w.store.writes)
	require.ElementsMatch(t, first, w.store.snapshot())

	// The clean-up takes the old points of every owner and no copy.
	w.mapTable(t)
	require.NoError(t, NewCleaner(w.pool, w.store, nil).RemoveNumberKeys(context.Background()))
	require.Len(t, w.store.snapshot(), 4)
	require.Equal(t, []string{"a1", "a2"}, w.readBy("user:"+w.user5))
}

func TestAMemoryWhoseOwnerIsNobodyIsCountedAndNotMoved(t *testing.T) {
	w := newWorld(t)
	w.memory("a1", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005")
	w.memory("gone", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000404")
	w.memory("none", "")
	w.memory("unreadable", "user:five")
	require.NoError(t, w.job.Pass(context.Background()))
	status := w.status(t)
	require.True(t, status.Equal)
	require.EqualValues(t, 3, status.UnresolvedPoints)
	copies := copiesOf(w.store.snapshot(), w.guid[7], sourceMemory)
	require.Len(t, copies, 1)
	require.Equal(t, "user:"+w.user5, copies[0].owner)
}

func TestPersonalMemoriesWithoutATableOfUsersAreAnError(t *testing.T) {
	w := newWorld(t)
	w.memory("a1", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005")
	_, err := w.pool.Exec(context.Background(), `DROP TABLE public.auth_core__user`)
	require.NoError(t, err)
	require.ErrorIs(t, w.job.Pass(context.Background()), ErrNoUserTable)
	require.Empty(t, copiesOf(w.store.snapshot(), w.guid[7], sourceMemory))
	require.False(t, w.status(t).Equal)
}

/* ── the clean-up ──────────────────────────────────────────────────────── */

func (w *world) mapTable(t *testing.T) {
	t.Helper()
	_, err := w.pool.Exec(context.Background(), `CREATE SCHEMA elitea_audit;
CREATE TABLE elitea_audit.guid_number_map (kind text NOT NULL, old_project_number bigint NOT NULL, old_number bigint NOT NULL, guid uuid NOT NULL, PRIMARY KEY (kind, old_project_number, old_number))`)
	require.NoError(t, err)
	for number, guid := range w.guid {
		_, err := w.pool.Exec(context.Background(), `INSERT INTO elitea_audit.guid_number_map VALUES ('project', $1, $1, $2)`, number, guid)
		require.NoError(t, err)
	}
}

func TestTheCleanUpDeletesTheOldPointsAndKeepsEverythingThePlatformReads(t *testing.T) {
	w := newWorld(t)
	w.seed(3)
	w.store.add(point{number: "99", source: sourceWiki, ns: legacyDeepWikiNamespace(99, "w")}) // a project gone before the upgrade
	require.NoError(t, w.job.Pass(context.Background()))
	w.mapTable(t)
	live := w.store.snapshot()
	var read int
	for _, p := range live {
		if p.guid != "" {
			read++
		}
	}

	require.NoError(t, NewCleaner(w.pool, w.store, nil).RemoveNumberKeys(context.Background()))

	after := w.store.snapshot()
	var reading int
	for _, p := range after {
		require.False(t, p.number != "" && p.source != sourceIndex, "an old point stays: %+v", p)
		require.NotEqual(t, "99", p.number)
		if p.guid != "" {
			reading++
		}
		if p.source == sourceIndex {
			require.Empty(t, p.number, "the number key of a toolkit index point goes")
		}
	}
	require.Equal(t, read, reading, "every point that the platform reads is still there")
	require.Len(t, copiesOf(after, w.guid[7], sourceWiki), 3)
}

func TestTheCleanUpKeepsTheOldPointsOfASourceWithNoCopy(t *testing.T) {
	w := newWorld(t)
	w.seed(2)
	w.mapTable(t)
	// Nothing was moved: the old points are the only ones, and must stay.
	err := NewCleaner(w.pool, w.store, nil).RemoveNumberKeys(context.Background())
	require.ErrorIs(t, err, ErrKept)
	old := 0
	for _, p := range w.store.snapshot() {
		if p.number != "" && p.source != sourceIndex {
			old++
		}
	}
	require.Equal(t, 14, old)
}

func TestTheCleanUpDeletesNothingWithoutTheMap(t *testing.T) {
	w := newWorld(t)
	w.seed(1)
	n := len(w.store.snapshot())
	require.ErrorIs(t, NewCleaner(w.pool, w.store, nil).RemoveNumberKeys(context.Background()), ErrKept)
	w.mapTable(t)
	_, err := w.pool.Exec(context.Background(), `DELETE FROM elitea_audit.guid_number_map`)
	require.NoError(t, err)
	require.ErrorIs(t, NewCleaner(w.pool, w.store, nil).RemoveNumberKeys(context.Background()), ErrKept)
	require.Len(t, w.store.snapshot(), n)
}

func TestAPointDeletedFromTheOldPlatformAfterAPassLosesItsCopyInTheNextOne(t *testing.T) {
	w := newWorld(t)
	w.seed(3)
	require.NoError(t, w.job.Pass(context.Background()))
	w.store.mu.Lock()
	for i, p := range w.store.points {
		if p.number == "7" && p.source == sourceWiki {
			w.store.points = slices.Delete(w.store.points, i, i+1)
			break
		}
	}
	w.store.mu.Unlock()
	require.Len(t, copiesOf(w.store.snapshot(), w.guid[7], sourceWiki), 3)

	require.NoError(t, w.job.PassWith(context.Background(), Options{Since: time.Now().Add(time.Hour)}))
	require.Len(t, copiesOf(w.store.snapshot(), w.guid[7], sourceWiki), 2)
	require.True(t, w.status(t).Equal)
}

func TestTheCleanUpFallsBackToTheRecordOfThePassWhenThereIsNoMap(t *testing.T) {
	w := newWorld(t)
	w.seed(2)
	require.NoError(t, w.job.Pass(context.Background()))
	// No map table (or one this role may not read): the record of the pass has
	// the number and the GUID of each project.
	require.NoError(t, NewCleaner(w.pool, w.store, nil).RemoveNumberKeys(context.Background()))
	for _, p := range w.store.snapshot() {
		require.False(t, p.number != "" && p.source != sourceIndex, "%+v", p)
	}
	require.Len(t, copiesOf(w.store.snapshot(), w.guid[7], sourceInventory), 2)
}

/* ── DeepWiki with a database of its own ───────────────────────────────── */

// A DeepWiki that keeps its tables in a database of its own has no table of
// wikis in the platform database. The pass reads the wiki ids from the database
// it is given, so the points of the wikis are copied and not lost.
func TestTheWikisOfADeepWikiDatabaseOfItsOwnAreFound(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	_, err := w.pool.Exec(ctx, `DROP TABLE public.wikis`)
	require.NoError(t, err)
	wikiDatabase := database(t)
	_, err = wikiDatabase.Exec(ctx, `INSERT INTO public.wikis (project_id, wiki_id) VALUES (7, 'octo-repo')`)
	require.NoError(t, err)
	w.seed(3)

	// Without the database of DeepWiki the points of the wiki cannot be placed.
	require.NoError(t, w.job.Pass(ctx))
	require.NotZero(t, w.status(t).UnresolvedPoints, "the wiki id is not known here")
	require.Empty(t, copiesOf(w.store.snapshot(), w.guid[7], sourceWiki))

	w = newWorld(t)
	_, err = w.pool.Exec(ctx, `DROP TABLE public.wikis`)
	require.NoError(t, err)
	w.seed(3)
	w.job.WithWikiPool(wikiDatabase)
	require.NoError(t, w.job.Pass(ctx))
	status := w.status(t)
	require.True(t, status.Equal, "%+v", status)
	require.Zero(t, status.UnresolvedPoints)
	copies := copiesOf(w.store.snapshot(), w.guid[7], sourceWiki)
	require.Len(t, copies, 3)
	for _, c := range copies {
		require.Equal(t, deepWikiNamespace(w.guid[7], "octo-repo"), c.ns)
		require.NotEmpty(t, c.vector, "the vector is kept")
	}
}

// A database that is named and has no table of wikis is a mistake in the set-up,
// and the pass says so instead of counting every wiki as lost.
func TestADeepWikiDatabaseWithoutTheTableOfWikisStopsThePass(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	wikiDatabase := database(t)
	_, err := wikiDatabase.Exec(ctx, `DROP TABLE public.wikis`)
	require.NoError(t, err)
	w.seed(2)
	w.job.WithWikiPool(wikiDatabase)
	require.ErrorIs(t, w.job.Pass(ctx), ErrNoWikiTable)
	require.Empty(t, copiesOf(w.store.snapshot(), w.guid[7], sourceWiki))
}

// After the swap the copies are the points that the platform reads, and the pass
// would remove them as the copies of an earlier attempt. It stops before it
// calls the store.
func TestAPassOnAConvertedDatabaseStopsBeforeItTouchesAPoint(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.seed(2)
	require.NoError(t, w.job.Pass(ctx))
	// The copies, and a point that the new platform wrote after the swap.
	w.store.add(point{guid: w.guid[7], source: sourceWiki, ns: deepWikiNamespace(w.guid[7], "octo-repo"), vector: []float32{1, 0, 0, 0}})
	before := w.store.snapshot()

	_, err := w.pool.Exec(ctx, `DROP TABLE elitea_runtime.vector_guid_projects; ALTER TABLE centry.project DROP COLUMN uuid; ALTER TABLE centry.project ALTER COLUMN id DROP DEFAULT; ALTER TABLE centry.project ALTER COLUMN id TYPE uuid USING gen_random_uuid()`)
	require.NoError(t, err)
	require.ErrorIs(t, w.job.Pass(ctx), ErrConverted)
	require.Equal(t, before, w.store.snapshot(), "no point was removed or written")
}
