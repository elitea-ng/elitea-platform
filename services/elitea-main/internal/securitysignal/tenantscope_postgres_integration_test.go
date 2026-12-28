package securitysignal_test

// The tenant-scope property of ADR-0058 (Verification; story E0.18, issue
// 2644): signals of two projects and of the platform partition, written
// through ingest, are read back through every read route of the production
// router (and, in tenantscope_sinks_postgres_integration_test.go, through
// every sink filter and the composed export; in
// tenantscope_notifications_postgres_integration_test.go, through the
// notification bell and e-mail), and no event crosses a project boundary:
//
//   - a project viewer sees its own project's signals and nothing of another
//     project or of the platform partition: no event id, no notice
//     reference, no person surrogate that only another partition holds, no
//     project_id of another partition;
//   - a platform viewer sees every partition;
//   - a caller with neither permission is refused every route;
//   - no response holds a user id or an e-mail address: a person appears
//     only as the surrogate (the byte search below).
//
// New routes join by enumeration, not by a hand list: the test walks the
// production router (chi.Walk) and every GET route whose pattern names
// /security_signal must have an entry in tenantScopeSurfaces, or the test
// fails naming it. An entry is one line for a route whose answer the generic
// checks already cover (a gate, the token search, the project_id check); a
// route with its own completeness rule (a list must hold every signal of its
// scope) names an expect function; a route that does not end (the live feed
// of E5.12, a server-sent event stream) names a probe that collects its
// frames, which then go through the same checks.
//
// The fixture is drawn from a seed. CI runs the fixed seeds of
// tenantScopeSeeds, so it is deterministic; a failure names its seed, and
// ELITEA_TENANT_SCOPE_SEED=<seed> reruns one. Requires
// ELITEA_TEST_DATABASE_URL, like every *_postgres_integration_test.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	v2security "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	v2telemetry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The three partitions of the fixture. The project ids are distinctive so
// a project_id in a response is never a coincidence.
const (
	tsProjectA int64 = 710001
	tsProjectB int64 = 720002
	tsPlatform int64 = 0
)

// tsPartitions are the partitions every fixture writes to.
var tsPartitions = []int64{tsProjectA, tsProjectB, tsPlatform}

// tsSeedEnv reruns one seed.
const tsSeedEnv = "ELITEA_TENANT_SCOPE_SEED"

// tenantScopeSeeds are the seeds of one run: the fixed table (CI), or the
// one ELITEA_TENANT_SCOPE_SEED names.
func tenantScopeSeeds(t *testing.T) []uint64 {
	t.Helper()
	if v := os.Getenv(tsSeedEnv); v != "" {
		seed, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: %v", tsSeedEnv, v, err)
		}
		return []uint64{seed}
	}
	return []uint64{1, 2644, 20261213}
}

// forEachTenantScopeSeed runs fn once per seed, in its own subtest, and
// names the seed when it fails.
func forEachTenantScopeSeed(t *testing.T, fn func(t *testing.T, seed uint64)) {
	t.Helper()
	for _, seed := range tenantScopeSeeds(t) {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Logf("rerun with %s=%d", tsSeedEnv, seed)
				}
			}()
			fn(t, seed)
		})
	}
}

// tsPerson is an account the fixture names: by user id as an actor, by
// e-mail as a sign-in identifier. Neither may appear in any response.
type tsPerson struct {
	userID    objectids.UserID
	email     string
	surrogate string // the ledger's pseudonym, read back after ingest
}

// tsInput is one signal as a producer reported it, with the partition the
// ownership rule gives it (ADR-0058 section 4, restated here, not read from
// the code under test).
type tsInput struct {
	in        securitysignal.Input
	partition int64
}

// tsRow is one ledger row of the fixture.
type tsRow struct {
	id         int64
	eventID    string
	partition  int64
	epoch, seq int64
	typ        string
	category   string
	severity   string
	canonical  []byte
	prevHash   []byte
	hash       []byte
	surrogates []string
}

// tsFixture is what one seed wrote and what the ledger holds of it.
type tsFixture struct {
	seed   uint64
	pool   *pgxpool.Pool
	people []*tsPerson
	inputs []tsInput
	// rows are the ledger rows of the fixture's inputs (an input folded into
	// a coalescing window has none), by ledger id.
	rows    []tsRow
	byEvent map[string]tsRow
	// references maps each stored notice reference (32 hex characters) to
	// the partition it resolves in.
	references map[string]int64
	// since is before every input's time.
	since time.Time
}

// tsKindCount is the number of signal kinds tsBuild draws from.
const tsKindCount = 7

// tsBuild is one signal of kind k, in project (the project whose control
// fired), naming person p. It returns the input and its owning partition:
// the platform partition for a platform.* type and for a signal with no
// project, else the project.
func tsBuild(k int, project int64, p *tsPerson, r *rand.Rand) tsInput {
	in := securitysignal.Input{EventID: uuid.NewString(), ProjectID: objectids.ProjectIDFromTestNumber(uint64(project))}
	user := securitysignal.InputActor{Type: "user", UserID: p.userID, Role: "subject"}
	switch k {
	case 0:
		in.Type, in.Disposition = "content.prompt_injection", securitysignal.DispositionBlocked
		in.Actor = securitysignal.InputActor{Type: "user", UserID: p.userID, Role: "affected"}
		in.NoticeReference = securitysignal.NewReference()
	case 1:
		in.Type, in.Disposition = "content.prompt_injection", securitysignal.DispositionFlagged
		in.Actor = securitysignal.InputActor{Type: "user", UserID: p.userID, Role: "affected"}
	case 2:
		in.Type, in.Disposition = "access.authz_denied", securitysignal.DispositionRejected
		in.Actor = user
		in.NoticeReference = securitysignal.NewReference()
	case 3:
		in.Type, in.Disposition = "egress.host_refused", securitysignal.DispositionBlocked
		in.Actor = user
	case 4:
		// An opt-in type of the sink filter (auditexport.OptInSignalTypes),
		// severity info.
		in.Type, in.Disposition = "resource.rate_limited", securitysignal.DispositionThrottled
		in.Actor = user
	case 5:
		// A platform.* type raised in a project's context: the ownership rule
		// puts it in the platform partition, whatever project it names.
		in.Type, in.Disposition = "platform.signal_dropped", securitysignal.DispositionObserved
		in.Actor = securitysignal.InputActor{Type: "system", ID: "elitea-main"}
		return tsInput{in: in, partition: tsPlatform}
	default:
		// A failed sign-in: no project, the platform partition. The typed
		// login names the person, as the actor or as the target.
		in.ProjectID = objectids.ProjectIDFromTestNumber(uint64(0))
		in.Type, in.Disposition = "access.authn_failed", securitysignal.DispositionRejected
		in.Actor = securitysignal.InputActor{Type: "unknown", Role: "subject"}
		in.AccountIdentifier, in.AccountIsTarget = p.email, r.IntN(2) == 0
		in.ClientKey = fmt.Sprintf("198.51.100.%d", 1+r.IntN(250))
		return tsInput{in: in, partition: tsPlatform}
	}
	return tsInput{in: in, partition: project}
}

// newTenantScopeFixture writes the seed's signals through ingest into a
// fresh ledger and reads back what the ledger holds of them. The first
// inputs put at least one row in each partition and the same person in
// both projects; the rest are drawn.
func newTenantScopeFixture(t *testing.T, seed uint64) *tsFixture {
	t.Helper()
	return newTenantScopeFixtureWith(t, seed, nil)
}

// newTenantScopeFixtureWith is newTenantScopeFixture with a hook that runs
// on the fresh ledger, its accounts seeded, before the first signal is
// ingested (the sink test starts the export there).
func newTenantScopeFixtureWith(t *testing.T, seed uint64, beforeIngest func(pool *pgxpool.Pool)) *tsFixture {
	t.Helper()
	ctx := context.Background()
	f := &tsFixture{seed: seed, pool: securitysignal.LedgerPoolForTest(t), byEvent: map[string]tsRow{}, references: map[string]int64{}}
	r := rand.New(rand.NewPCG(seed, seed^0x2644))

	// Eight accounts (int32 ids, the account table's key): two only in A,
	// two only in B, two in both, two that only sign in.
	for i := range 8 {
		p := &tsPerson{userID: objectids.UserIDFromTestNumber(uint64(2093010001 + i)), email: fmt.Sprintf("ts-person-%d-%d@tenant-scope.example", seed%100000, i)}
		if _, err := f.pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email) VALUES ($1, $2)`, p.userID, p.email); err != nil {
			t.Fatalf("seed account %s: %v", p.userID, err)
		}
		f.people = append(f.people, p)
	}
	ofProject := map[int64][]*tsPerson{
		tsProjectA: {f.people[0], f.people[1], f.people[4], f.people[5]},
		tsProjectB: {f.people[2], f.people[3], f.people[4], f.people[5]},
	}

	f.since = time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	add := func(in tsInput) {
		in.in.Time = f.since.Add(time.Duration(len(f.inputs)+1) * 7 * time.Second)
		f.inputs = append(f.inputs, in)
	}
	// The fixed head: each partition, a shared person in both projects.
	add(tsBuild(0, tsProjectA, f.people[0], r))
	add(tsBuild(0, tsProjectB, f.people[2], r))
	add(tsBuild(2, tsProjectA, f.people[4], r))
	add(tsBuild(2, tsProjectB, f.people[4], r))
	add(tsBuild(5, tsProjectA, f.people[0], r))
	add(tsBuild(6, 0, f.people[6], r))
	for range 24 + r.IntN(16) {
		k := r.IntN(tsKindCount)
		project := []int64{tsProjectA, tsProjectB}[r.IntN(2)]
		var p *tsPerson
		if k == 6 {
			p = f.people[r.IntN(len(f.people))]
		} else {
			pool := ofProject[project]
			p = pool[r.IntN(len(pool))]
		}
		add(tsBuild(k, project, p, r))
	}

	if beforeIngest != nil {
		beforeIngest(f.pool)
	}
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: securitysignal.KeysForTest(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	for i, in := range f.inputs {
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			_, err := ing.Ingest(ctx, tx, in.in)
			return err
		}); err != nil {
			t.Fatalf("seed %d: ingest input %d (%s in %s): %v", seed, i, in.in.Type, in.in.ProjectID, err)
		}
	}
	f.load(t)
	return f
}

// load reads back the ledger rows, the people's surrogates and the notice
// references of the fixture, and checks the ownership rule on every row.
func (f *tsFixture) load(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	want := map[string]int64{}
	ids := make([]string, 0, len(f.inputs))
	for _, in := range f.inputs {
		want[in.in.EventID] = in.partition
		ids = append(ids, in.in.EventID)
	}
	rows, err := f.pool.Query(ctx, `
SELECT id, event_id::text, partition, epoch, partition_seq, signal_type, category, severity,
       canonical, prev_hash, hash
  FROM elitea_runtime.security_signals
 WHERE event_id::text = ANY($1::text[])
 ORDER BY id`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			row       tsRow
			partition string
		)
		if err := rows.Scan(&row.id, &row.eventID, &partition, &row.epoch, &row.seq, &row.typ, &row.category,
			&row.severity, &row.canonical, &row.prevHash, &row.hash); err != nil {
			t.Fatal(err)
		}
		project := numberOfTestGUID(partition)
		row.partition = project
		if partition != objectids.ProjectIDFromTestNumber(uint64(project)).String() {
			t.Errorf("seed %d: row %s is in chain partition %s but owned by project %d", f.seed, row.eventID, partition, project)
		}
		if project != want[row.eventID] {
			t.Errorf("seed %d: the ownership rule: row %s (%s) is in partition %d, want %d", f.seed, row.eventID, row.typ, project, want[row.eventID])
		}
		var c securitysignal.Canonical
		if err := json.Unmarshal(row.canonical, &c); err != nil {
			t.Fatal(err)
		}
		if c.Actor.Type == "user" && c.Actor.ID != "" {
			row.surrogates = append(row.surrogates, c.Actor.ID)
		}
		if c.Target != nil && c.Target.Type == "user" && c.Target.ID != "" {
			row.surrogates = append(row.surrogates, c.Target.ID)
		}
		f.rows = append(f.rows, row)
		f.byEvent[row.eventID] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, p := range tsPartitions {
		if len(f.rowsIn(&p)) == 0 {
			t.Fatalf("seed %d: the fixture wrote no row in partition %d", f.seed, p)
		}
	}

	for _, p := range f.people {
		err := f.pool.QueryRow(ctx, `SELECT surrogate::text FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, p.userID).Scan(&p.surrogate)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
	}

	refs, err := f.pool.Query(ctx, `
SELECT replace(r.reference::text, '-', ''), coalesce(s.partition, w.partition)
  FROM elitea_runtime.security_signal_references AS r
  LEFT JOIN elitea_runtime.security_signal_windows AS w ON w.id = r.window_id
  LEFT JOIN elitea_runtime.security_signals AS s
         ON s.id = coalesce(r.signal_id, w.summary_signal_id) AND s.signal_type <> 'chain.epoch_link'`)
	if err != nil {
		t.Fatal(err)
	}
	defer refs.Close()
	for refs.Next() {
		var (
			ref       string
			partition *string
		)
		if err := refs.Scan(&ref, &partition); err != nil {
			t.Fatal(err)
		}
		if partition != nil {
			f.references[ref] = numberOfTestGUID(*partition)
		}
	}
	if err := refs.Err(); err != nil {
		t.Fatal(err)
	}
}

// rowsIn are the fixture rows of one partition, or every row for nil.
func (f *tsFixture) rowsIn(partition *int64) []tsRow {
	var out []tsRow
	for _, r := range f.rows {
		if partition == nil || r.partition == *partition {
			out = append(out, r)
		}
	}
	return out
}

// tsPrincipal is one caller of the read routes.
type tsPrincipal struct {
	name   string
	userID objectids.UserID
	// central holds security.signals.view (and .review, for the responses
	// list) in the administration mode: every partition.
	central bool
	// project holds security.signals.project.view in that project only.
	project int64
}

func (p tsPrincipal) token() string { return "tenant-scope-" + p.name }

// sees reports whether the principal may see a signal of the partition.
func (p tsPrincipal) sees(partition int64) bool {
	return p.central || (p.project != 0 && partition == p.project)
}

// tsPrincipals: a platform viewer, a viewer of each project, and a caller
// with neither permission.
var tsPrincipals = []tsPrincipal{
	{name: "platform_viewer", userID: objectids.UserIDFromTestNumber(501), central: true},
	{name: "viewer_a", userID: objectids.UserIDFromTestNumber(502), project: tsProjectA},
	{name: "viewer_b", userID: objectids.UserIDFromTestNumber(503), project: tsProjectB},
	{name: "no_grant", userID: objectids.UserIDFromTestNumber(504)},
}

// tsAuth is the router's credential check and permission resolver: a
// bearer token names a principal, which holds exactly its grants.
type tsAuth struct{}

func (tsAuth) ValidateToken(_ context.Context, token string) (auth.User, error) {
	for _, p := range tsPrincipals {
		if token == p.token() {
			id := p.userID.String()
			return auth.User{ID: id, UserID: id, Email: p.name + "@viewer.tenant-scope.example", AuthType: "token"}, nil
		}
	}
	return auth.User{}, fmt.Errorf("tenant scope: unknown token")
}

func (tsAuth) ValidatePrincipal(_ context.Context, user auth.User) (auth.User, error) {
	return user, nil
}

func (tsAuth) ResolvePermissions(_ context.Context, user auth.User, mode, projectID string) (auth.PermissionResolution, error) {
	for _, p := range tsPrincipals {
		if p.userID.String() != user.ID {
			continue
		}
		res := auth.PermissionResolution{UserID: p.userID, Permissions: []string{}}
		switch {
		case mode == auth.PermissionModeAdministration && p.central:
			res.Permissions = []string{v2security.PermissionView, v2security.PermissionReview}
		case mode == auth.PermissionModeDefault && p.project != 0 && projectID == tsID(p.project).String():
			res.Permissions = []string{v2security.PermissionProjectView}
		}
		return res, nil
	}
	return auth.PermissionResolution{}, fmt.Errorf("tenant scope: unknown user %s", user.ID)
}

// ResolveMembershipPermissions is the union over the principal's projects
// (the live feed's gate, E5.12): a project viewer holds
// security.signals.project.view in some project.
func (a tsAuth) ResolveMembershipPermissions(ctx context.Context, user auth.User, mode string) (auth.PermissionResolution, error) {
	for _, p := range tsPrincipals {
		if p.userID.String() == user.ID && p.project != 0 {
			return a.ResolvePermissions(ctx, user, mode, tsID(p.project).String())
		}
	}
	return a.ResolvePermissions(ctx, user, mode, "")
}

// tenantScopeRouter is the production router over the store.
func tenantScopeRouter(store v2security.Store) chi.Router {
	return api.NewRouter(api.RouterConfig{
		AuthValidator:       tsAuth{},
		PrincipalValidator:  tsAuth{},
		PermissionResolver:  tsAuth{},
		SecuritySignalStore: store,
		// The live feed's bus (tenantscope_stream_postgres_integration_test.go).
		SecuritySignalFeed: tsStreamBus,
	})
}

// tsCall is one request a principal made and what it got back.
type tsCall struct {
	surface   *tsSurface
	principal tsPrincipal
	target    string
	params    map[string]string
	query     url.Values
	// pathProject is the {projectID} of the path, 0 when there is none.
	pathProject int64
	status      int
	body        []byte
}

// scope is the partition the request is narrowed to: the path project, or
// the central project_id filter; nil is every partition.
func (c tsCall) scope() *int64 {
	if c.pathProject != 0 {
		p := c.pathProject
		return &p
	}
	if raw := c.query.Get("project_id"); raw != "" {
		if p, ok := tsProjectNumber(raw); ok {
			return &p
		}
	}
	return nil
}

// allowed reports whether the principal passes the surface's gate.
func (c tsCall) allowed() bool {
	if c.surface.central {
		return c.principal.central
	}
	return c.principal.project != 0 && c.principal.project == c.pathProject
}

func (c tsCall) String() string {
	return fmt.Sprintf("%s GET %s", c.principal.name, c.target)
}

// tsSurface is one read surface: a route of the production router and how
// its answers are checked beyond the generic checks.
type tsSurface struct {
	// route is the chi pattern as chi.Walk names it.
	route string
	// central is the admin surface (security.signals.view in the
	// administration mode); false is the project surface ({projectID},
	// security.signals.project.view in that project).
	central bool
	// queries are the query strings each path is requested with; nil is
	// one request with none.
	queries func(f *tsFixture) []url.Values
	// expect checks a call that passed the gate for what the route must
	// return in full (a list holds every signal of its scope); nil checks
	// nothing beyond the generic checks.
	expect func(f *tsFixture, c tsCall) []string
	// probe replaces the generic GET for a route that does not end (the
	// live feed): it returns the calls whose bodies are what the principal
	// received. nil is the generic GET of every expanded path. A streaming
	// route registers with tsStreamProbe (below).
	probe func(t *testing.T, f *tsFixture, router http.Handler, s *tsSurface, p tsPrincipal) []tsCall
}

// How a streaming route registers (the live feed of E5.12, or any route
// that holds the response open): add its entry to tenantScopeSurfaces with
// probe: tsStreamProbe(window), for example
//
//	{route: adminRoute(v2security.StreamPath), central: true, probe: tsStreamProbe(2 * time.Second)},
//
// The probe requests every expanded path (and every s.queries query) as
// the principal, with a context that ends after window, so the handler
// returns and the recorder holds what was written. A refused or failed
// request is one call (the gate check applies). An accepted one is one
// call per server-sent event: each "data:" payload goes through the same
// token search and project_id check as a read route's body, and an
// empty stream is reported, so the probe cannot pass vacuously. The
// fixture is written before the probe runs. A feed that sends only events
// newer than the connection is either asked for its backlog (a cursor or
// since query in s.queries) or registered with tsStreamProbeWriting, whose
// write runs once the stream has answered (its subscription is open) and
// appends signals during the window.
func tsStreamProbe(window time.Duration) func(t *testing.T, f *tsFixture, router http.Handler, s *tsSurface, p tsPrincipal) []tsCall {
	return tsStreamProbeWriting(window, nil)
}

// tsStreamProbeWriting is tsStreamProbe with write, run while each
// accepted stream is open (nil writes nothing).
func tsStreamProbeWriting(window time.Duration, write func(t *testing.T, f *tsFixture)) func(t *testing.T, f *tsFixture, router http.Handler, s *tsSurface, p tsPrincipal) []tsCall {
	return func(t *testing.T, f *tsFixture, router http.Handler, s *tsSurface, p tsPrincipal) []tsCall {
		t.Helper()
		reqs, err := f.expand(s.route)
		if err != nil {
			t.Fatal(err)
		}
		queries := []url.Values{nil}
		if s.queries != nil {
			queries = s.queries(f)
		}
		var calls []tsCall
		for _, r := range reqs {
			for _, q := range queries {
				calls = append(calls, tsStreamCall(t, f, router, s, p, r, q, window, write)...)
			}
		}
		return calls
	}
}

// tsStreamSetupBound bounds opening the stream and writing its signals, which
// the window does not include.
const tsStreamSetupBound = 2 * time.Minute

// tsStreamCall requests one stream for window: a refusal is one call, an
// accepted stream one call per server-sent event.
func tsStreamCall(t *testing.T, f *tsFixture, router http.Handler, s *tsSurface, p tsPrincipal, r tsRequest, q url.Values,
	window time.Duration, write func(t *testing.T, f *tsFixture)) []tsCall {
	t.Helper()
	target := r.path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	// The window is how long the open stream may take to deliver, so it
	// starts when the stream is open AND the signals are written: the write
	// is database work (three ingests and a feed round) and its duration is
	// the load of the machine, not the property under test. The outer bound
	// only stops a stream that never starts.
	ctx, cancel := context.WithTimeout(context.Background(), window+tsStreamSetupBound)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer "+p.token())
	req.Header.Set("Accept", "text/event-stream")
	rec := newTSStreamRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(rec, req)
	}()
	select {
	case <-rec.started:
		if write != nil && rec.status() == http.StatusOK {
			write(t, f)
		}
		if rec.status() == http.StatusOK {
			// An accepted stream stays open: end it a window after it was
			// written to. A refusal has already returned.
			timer := time.AfterFunc(window, cancel)
			defer timer.Stop()
		}
	case <-done:
	}
	<-done
	status, body := rec.status(), rec.bytes()
	call := tsCall{surface: s, principal: p, target: target, params: r.params, query: q,
		pathProject: r.pathProject, status: status, body: body}
	if status != http.StatusOK {
		return []tsCall{call}
	}
	var calls []tsCall
	for _, line := range strings.Split(string(body), "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		frame := call
		frame.body = []byte(strings.TrimSpace(data))
		calls = append(calls, frame)
	}
	if len(calls) == 0 && p.central {
		t.Errorf("%s: the stream sent no event within %v to a principal that sees every partition", call, window)
	}
	return calls
}

// tsStreamRecorder is a response writer a stream may write to while the
// probe waits: safe for the two goroutines, a Flusher (an SSE writer
// refuses a writer that cannot flush), and started closes at the first
// header or byte.
type tsStreamRecorder struct {
	mu      sync.Mutex
	header  http.Header
	code    int
	buf     bytes.Buffer
	once    sync.Once
	started chan struct{}
}

func newTSStreamRecorder() *tsStreamRecorder {
	return &tsStreamRecorder{header: http.Header{}, started: make(chan struct{})}
}

func (r *tsStreamRecorder) Header() http.Header { return r.header }

func (r *tsStreamRecorder) WriteHeader(code int) {
	r.mu.Lock()
	if r.code == 0 {
		r.code = code
	}
	r.mu.Unlock()
	r.once.Do(func() { close(r.started) })
}

func (r *tsStreamRecorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(b)
}

func (r *tsStreamRecorder) Flush() {}

func (r *tsStreamRecorder) status() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.code == 0 {
		return http.StatusOK
	}
	return r.code
}

func (r *tsStreamRecorder) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Clone(r.buf.Bytes())
}

func adminRoute(path string) string { return "/api/v2/console" + path }
func coreRoute(path string) string  { return "/api/v2/elitea_core" + path }

// tenantScopeSurfaces is the registry of the read surfaces. Every GET route
// of the production router whose pattern names /security_signal must be
// here (TestTenantScopeOverEveryReadRoute fails naming any that is not), and
// every entry must be mounted. A new route joins with one line; one that
// returns signals of a scope also names its expect function.
var tenantScopeSurfaces = []tsSurface{
	// The read API (E5.2a, E5.2b): list, detail, aggregates and the notice
	// reference, on both surfaces. The project security view of E5.11 (the
	// web's Settings > Security) reads the project surface's routes.
	{route: adminRoute(v2security.AdminListPath), central: true, queries: tsListQueries, expect: tsExpectList},
	{route: adminRoute(v2security.AdminDetailPath), central: true, expect: tsExpectDetail},
	// The same detail read at the neutral address native apps use.
	{route: "/api/v2" + v2security.ClientDetailPath, central: true, expect: tsExpectDetail},
	{route: adminRoute(v2security.AdminAggregatePath), central: true, queries: tsAggregateQueries, expect: tsExpectAggregate},
	{route: adminRoute(v2security.AdminReferencePath), central: true, expect: tsExpectReference},
	{route: coreRoute(v2security.ProjectListPath), queries: tsListQueries, expect: tsExpectList},
	{route: coreRoute(v2security.ProjectDetailPath), expect: tsExpectDetail},
	{route: coreRoute(v2security.ProjectAggregatePath), queries: tsAggregateQueries, expect: tsExpectAggregate},
	{route: coreRoute(v2security.ProjectReferencePath), expect: tsExpectReference},
	// Platform-only views: the gate refuses every project viewer; the
	// token search and the project_id check cover what they answer.
	{route: adminRoute(v2security.AdminPosturePath), central: true},
	{route: adminRoute(v2telemetry.HealthPath), central: true},
	{route: adminRoute(v2security.AdminRulesPath), central: true},
	{route: adminRoute(v2security.AdminResponsesPath), central: true},
	// The notification routes (E5.6d): configuration, not signals; the
	// gate admits a central viewer only.
	{route: adminRoute(v2security.AdminRoutesPath), central: true},
	{route: adminRoute(v2security.AdminRoutePath), central: true},
	// The live feed (E5.12): a stream with no backlog, so its probe writes
	// signals in A, B and the platform once each stream is open
	// (tenantscope_stream_postgres_integration_test.go). Its gate admits a
	// central viewer and a project viewer.
	{route: adminRoute(v2security.StreamPath), central: true, probe: tsLiveFeedProbe},
}

// tsListQueries: the whole scope on one page; on the admin surface also
// each partition by project_id; on the project surface a project_id, which
// is refused (it is not a filter there).
func tsListQueries(*tsFixture) []url.Values {
	out := []url.Values{{"limit": {"200"}}}
	for _, p := range tsPartitions {
		out = append(out, url.Values{"limit": {"200"}, "project_id": {tsID(p).String()}})
	}
	return out
}

// tsAggregateQueries: a range that holds every fixture signal, for every
// partition and for each one by project_id.
func tsAggregateQueries(f *tsFixture) []url.Values {
	window := url.Values{
		"since":  {f.since.Add(-time.Minute).Format(time.RFC3339)},
		"until":  {time.Now().UTC().Add(time.Hour).Format(time.RFC3339)},
		"bucket": {"1d"},
	}
	out := []url.Values{window}
	for _, p := range tsPartitions {
		q := url.Values{}
		for k, v := range window {
			q[k] = v
		}
		q.Set("project_id", tsID(p).String())
		out = append(out, q)
	}
	return out
}

// tsRefusedFilter is a project_id on the project surface: 400, never a
// read of another partition.
func tsRefusedFilter(c tsCall) ([]string, bool) {
	if c.surface.central || !c.query.Has("project_id") {
		return nil, false
	}
	if c.status != http.StatusBadRequest {
		return []string{fmt.Sprintf("%s: a project_id on the project surface answered %d, want 400", c, c.status)}, true
	}
	return nil, true
}

// tsExpectList: the list holds every fixture signal of its scope and none
// outside it.
func tsExpectList(f *tsFixture, c tsCall) []string {
	if v, done := tsRefusedFilter(c); done {
		return v
	}
	if c.status != http.StatusOK {
		return []string{fmt.Sprintf("%s: %d, want 200", c, c.status)}
	}
	var list v2security.SignalList
	if err := json.Unmarshal(c.body, &list); err != nil {
		return []string{fmt.Sprintf("%s: not a signal list: %v", c, err)}
	}
	var out []string
	got := map[string]bool{}
	scope := c.scope()
	for _, s := range list.Signals {
		got[s.SignalID] = true
		if row, ok := f.byEvent[s.SignalID]; ok && scope != nil && row.partition != *scope {
			out = append(out, fmt.Sprintf("%s: lists %s of partition %d", c, s.SignalID, row.partition))
		}
	}
	for _, row := range f.rowsIn(scope) {
		if !got[row.eventID] {
			out = append(out, fmt.Sprintf("%s: does not list %s of partition %d", c, row.eventID, row.partition))
		}
	}
	return out
}

// tsExpectDetail: a signal of the scope answers 200 with its id; any other
// id answers 404.
func tsExpectDetail(f *tsFixture, c tsCall) []string {
	id := c.params["signal_id"]
	row, known := f.byEvent[id]
	scope := c.scope()
	if known && (scope == nil || row.partition == *scope) {
		if c.status != http.StatusOK || !bytes.Contains(c.body, []byte(id)) {
			return []string{fmt.Sprintf("%s: %d, want 200 with the signal", c, c.status)}
		}
		return nil
	}
	if c.status != http.StatusNotFound {
		return []string{fmt.Sprintf("%s: %d for a signal outside the scope, want 404", c, c.status)}
	}
	return nil
}

// tsExpectReference: a reference of the scope resolves; any other answers
// 404.
func tsExpectReference(f *tsFixture, c tsCall) []string {
	partition, known := f.references[c.params["reference"]]
	scope := c.scope()
	if known && (scope == nil || partition == *scope) {
		if c.status != http.StatusOK {
			// Name what the ledger holds for the reference, so a miss shows
			// which side of the join lost it.
			var held string
			_ = f.pool.QueryRow(context.Background(), `
SELECT format('signal %s window %s row project %s window project %s partition %s', r.signal_id, r.window_id,
              `+securitysignal.RowProjectSQL("t")+`, w.project_id, t.partition)
  FROM elitea_runtime.security_signal_references AS r
  LEFT JOIN elitea_runtime.security_signal_windows AS w ON w.id = r.window_id
  LEFT JOIN elitea_runtime.security_signals AS t ON t.id = coalesce(r.signal_id, w.summary_signal_id)
 WHERE replace(r.reference::text, '-', '') = $1`, c.params["reference"]).Scan(&held)
			return []string{fmt.Sprintf("%s: %d, want 200 (%s)", c, c.status, held)}
		}
		return nil
	}
	if c.status != http.StatusNotFound {
		return []string{fmt.Sprintf("%s: %d for a reference outside the scope, want 404", c, c.status)}
	}
	return nil
}

// tsExpectAggregate: the counts are the ledger's for the scope (exactly,
// for one partition; at least the fixture's, for every partition) and the
// top projects are of the scope.
func tsExpectAggregate(f *tsFixture, c tsCall) []string {
	if v, done := tsRefusedFilter(c); done {
		return v
	}
	if c.status != http.StatusOK {
		return []string{fmt.Sprintf("%s: %d, want 200", c, c.status)}
	}
	var agg v2security.Aggregates
	if err := json.Unmarshal(c.body, &agg); err != nil {
		return []string{fmt.Sprintf("%s: not aggregates: %v", c, err)}
	}
	var out []string
	var total int64
	for _, s := range agg.Series {
		total += s.Count
	}
	scope := c.scope()
	if scope != nil {
		var want int64
		if err := f.pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signals
 WHERE partition = $1 AND signal_type <> 'chain.epoch_link' AND occurred_at >= $2 AND occurred_at < $3`,
			part(strconv.FormatInt(*scope, 10)), agg.Since, agg.Until).Scan(&want); err != nil {
			return []string{fmt.Sprintf("%s: count the ledger: %v", c, err)}
		}
		if total != want {
			out = append(out, fmt.Sprintf("%s: counts %d signals, the partition holds %d", c, total, want))
		}
		for _, p := range agg.TopProjects {
			// A null project_id is the platform partition, number 0.
			partition := int64(0)
			if p.ProjectID != nil {
				partition = numberOfTestProject(*p.ProjectID)
			}
			if partition != *scope {
				out = append(out, fmt.Sprintf("%s: top projects name partition %d", c, partition))
			}
		}
		return out
	}
	if total < int64(len(f.rows)) {
		out = append(out, fmt.Sprintf("%s: counts %d signals, the fixture wrote %d", c, total, len(f.rows)))
	}
	return out
}

// tsParam is a path parameter of a chi pattern.
var tsParam = regexp.MustCompile(`\{([A-Za-z_]+)\}`)

// tsRequest is one expanded path.
type tsRequest struct {
	path        string
	params      map[string]string
	pathProject int64
}

// expand fills a route's path parameters with every value the fixture
// knows, and one it never issued; a parameter it cannot fill is an error
// that names it (teach values below).
func (f *tsFixture) expand(route string) ([]tsRequest, error) {
	values := func(name string) ([]string, error) {
		switch name {
		case "projectID":
			return []string{tsID(tsProjectA).String(), tsID(tsProjectB).String()}, nil
		case "signal_id":
			out := []string{uuid.NewString()}
			for _, r := range f.rows {
				out = append(out, r.eventID)
			}
			return out, nil
		case "route_id":
			// Every stored route (the migration seeds the default one), and
			// one never issued.
			out := []string{"999999"}
			rows, err := f.pool.Query(context.Background(),
				`SELECT id::text FROM elitea_runtime.security_signal_notification_routes ORDER BY id`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return nil, err
				}
				out = append(out, id)
			}
			return out, rows.Err()
		case v2security.ReferenceParam:
			out := []string{securitysignal.NewReference()}
			for ref := range f.references {
				out = append(out, ref)
			}
			sort.Strings(out)
			return out, nil
		}
		return nil, fmt.Errorf("route %s: the tenant-scope test cannot fill {%s}; give it values in tsFixture.expand", route, name)
	}
	reqs := []tsRequest{{path: route, params: map[string]string{}}}
	for _, m := range tsParam.FindAllStringSubmatch(route, -1) {
		vals, err := values(m[1])
		if err != nil {
			return nil, err
		}
		var next []tsRequest
		for _, r := range reqs {
			for _, v := range vals {
				params := map[string]string{m[1]: v}
				for k, pv := range r.params {
					params[k] = pv
				}
				n := tsRequest{path: strings.Replace(r.path, m[0], url.PathEscape(v), 1), params: params, pathProject: r.pathProject}
				if m[1] == "projectID" {
					n.pathProject, _ = tsProjectNumber(v)
				}
				next = append(next, n)
			}
		}
		reqs = next
	}
	return reqs, nil
}

// get makes one generic call.
func tsGet(router http.Handler, s *tsSurface, p tsPrincipal, r tsRequest, q url.Values) tsCall {
	target := r.path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer "+p.token())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return tsCall{
		surface: s, principal: p, target: target, params: r.params, query: q, pathProject: r.pathProject,
		status: rec.Code, body: rec.Body.Bytes(),
	}
}

// tsToken is a value a principal must never receive, and why.
type tsToken struct{ value, why string }

// forbidden is every value principal p must never receive: every person's
// user id and e-mail (the ledger names a person by surrogate only), and
// the event ids, notice references and surrogates that only partitions p
// does not see hold.
func (f *tsFixture) forbidden(p tsPrincipal) []tsToken {
	var out []tsToken
	for _, person := range f.people {
		out = append(out,
			tsToken{person.userID.String(), "a user id"},
			tsToken{strings.ToLower(person.email), "an e-mail address"})
	}
	for _, in := range f.inputs {
		if !p.sees(in.partition) {
			out = append(out, tsToken{in.in.EventID, fmt.Sprintf("an event id of partition %d", in.partition)})
		}
	}
	for ref, partition := range f.references {
		if !p.sees(partition) {
			id, _ := uuid.Parse(ref)
			out = append(out,
				tsToken{ref, fmt.Sprintf("a notice reference of partition %d", partition)},
				tsToken{id.String(), fmt.Sprintf("a notice reference of partition %d", partition)})
		}
	}
	visible := map[string]bool{}
	for _, r := range f.rows {
		if p.sees(r.partition) {
			for _, s := range r.surrogates {
				visible[s] = true
			}
		}
	}
	for _, r := range f.rows {
		for _, s := range r.surrogates {
			if !visible[s] {
				out = append(out, tsToken{strings.ToLower(s), fmt.Sprintf("a surrogate only partition %d holds", r.partition)})
			}
		}
	}
	return out
}

// checkCall is the generic check of every call: the gate, the token
// search, the project_id check, then the surface's own expectation.
func checkCall(f *tsFixture, forbidden []tsToken, c tsCall) []string {
	var out []string
	switch allowed := c.allowed(); {
	case allowed && (c.status == http.StatusUnauthorized || c.status == http.StatusForbidden):
		out = append(out, fmt.Sprintf("%s: refused %d, the principal holds the surface's permission", c, c.status))
	case !allowed && c.status != http.StatusForbidden:
		out = append(out, fmt.Sprintf("%s: %d, want 403 (the principal does not hold the surface's permission)", c, c.status))
	}
	out = append(out, checkPayload(c.String(), c.principal, forbidden, c.body)...)
	if c.allowed() && c.surface.expect != nil {
		out = append(out, c.surface.expect(f, c)...)
	}
	return out
}

// checkPayload searches one response or frame for every forbidden value
// and checks that every project_id it names is a partition the principal
// sees. It is the check a new surface's probe gets for free.
func checkPayload(what string, p tsPrincipal, forbidden []tsToken, body []byte) []string {
	var out []string
	lower := bytes.ToLower(body)
	for _, tok := range forbidden {
		if bytes.Contains(lower, []byte(tok.value)) {
			out = append(out, fmt.Sprintf("%s: the payload holds %s (%s)", what, tok.why, tok.value))
		}
	}
	var doc any
	if json.Unmarshal(body, &doc) == nil {
		for _, project := range projectIDsIn(doc) {
			if !p.sees(project) {
				out = append(out, fmt.Sprintf("%s: the payload names project_id %d, a partition the principal does not see", what, project))
			}
		}
	}
	return out
}

// projectIDsIn collects every number under a project_id key of a JSON
// document.
func projectIDsIn(doc any) []int64 {
	var out []int64
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				if n, ok := child.(float64); ok && k == "project_id" {
					out = append(out, int64(n))
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	return out
}

// readRoutes are the GET routes of the router whose pattern names
// /security_signal.
func readRoutes(t *testing.T, router chi.Router) []string {
	t.Helper()
	var out []string
	if err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		route = strings.ReplaceAll(route, "/*/", "/")
		if len(route) > 1 {
			route = strings.TrimSuffix(route, "/")
		}
		if method == http.MethodGet && strings.Contains(route, "/security_signal") && !slices.Contains(out, route) {
			out = append(out, route)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// checkReadSurfaces runs the property over every registered surface and
// returns what it found. It first holds the registry to the router: a
// mounted route with no entry, and an entry with no route, are both
// failures.
func checkReadSurfaces(t *testing.T, f *tsFixture, router chi.Router) []string {
	t.Helper()
	var out []string
	mounted := readRoutes(t, router)
	for _, route := range mounted {
		if !slices.ContainsFunc(tenantScopeSurfaces, func(s tsSurface) bool { return s.route == route }) {
			out = append(out, fmt.Sprintf("GET %s is a read route with no entry in tenantScopeSurfaces: register it", route))
		}
	}
	for i := range tenantScopeSurfaces {
		s := &tenantScopeSurfaces[i]
		if !slices.Contains(mounted, s.route) {
			out = append(out, fmt.Sprintf("tenantScopeSurfaces names GET %s, which the router does not mount", s.route))
			continue
		}
		for _, p := range tsPrincipals {
			forbidden := f.forbidden(p)
			var calls []tsCall
			if s.probe != nil {
				calls = s.probe(t, f, router, s, p)
			} else {
				reqs, err := f.expand(s.route)
				if err != nil {
					out = append(out, err.Error())
					break
				}
				queries := []url.Values{nil}
				if s.queries != nil {
					queries = s.queries(f)
				}
				for _, r := range reqs {
					for _, q := range queries {
						calls = append(calls, tsGet(router, s, p, r, q))
					}
				}
			}
			for _, c := range calls {
				out = append(out, checkCall(f, forbidden, c)...)
			}
		}
	}
	return out
}

// reportViolations fails the test with the violations, the first 40 named.
func reportViolations(t *testing.T, what string, violations []string) {
	t.Helper()
	if len(violations) == 0 {
		return
	}
	shown := violations
	if len(shown) > 40 {
		shown = shown[:40]
	}
	t.Fatalf("%s: %d violations:\n  %s", what, len(violations), strings.Join(shown, "\n  "))
}

// The property over every read route of the production router, for each
// seed: the gates, no crossing of a project boundary, no platform-partition
// signal for a project viewer, no user id or e-mail anywhere, and each
// route's own completeness.
func TestTenantScopeOverEveryReadRoute(t *testing.T) {
	forEachTenantScopeSeed(t, func(t *testing.T, seed uint64) {
		f := newTenantScopeFixture(t, seed)
		router := tenantScopeRouter(v2security.NewPostgresStore(f.pool))
		reportViolations(t, fmt.Sprintf("seed %d", seed), checkReadSurfaces(t, f, router))
	})
}

// scopeBlindStore is a deliberately wrong store: it drops the partition
// every read is narrowed to, as a surface that ignored the project would.
type scopeBlindStore struct{ *v2security.PostgresStore }

func (s scopeBlindStore) List(ctx context.Context, q v2security.Query) ([]v2security.Record, error) {
	q.ProjectID = nil
	return s.PostgresStore.List(ctx, q)
}

func (s scopeBlindStore) Get(ctx context.Context, eventID string, _ *objectids.ProjectID) (v2security.Record, error) {
	return s.PostgresStore.Get(ctx, eventID, nil)
}

func (s scopeBlindStore) Aggregate(ctx context.Context, q v2security.AggregateQuery) (v2security.AggregateCounts, error) {
	q.ProjectID = nil
	return s.PostgresStore.Aggregate(ctx, q)
}

func (s scopeBlindStore) ResolveReference(ctx context.Context, reference string, _ *objectids.ProjectID) (v2security.ResolvedReference, error) {
	return s.PostgresStore.ResolveReference(ctx, reference, nil)
}

// tsCallPattern matches a violation of a project viewer's call of route:
// "viewer_a GET <path>[?query]: ...", with each path parameter any one
// segment; the query only when the route is requested with one (so a
// detail's pattern never matches an aggregates call).
func tsCallPattern(route string, query bool) *regexp.Regexp {
	var b strings.Builder
	last := 0
	for _, loc := range tsParam.FindAllStringIndex(route, -1) {
		b.WriteString(regexp.QuoteMeta(route[last:loc[0]]))
		b.WriteString(`[^/?]+`)
		last = loc[1]
	}
	b.WriteString(regexp.QuoteMeta(route[last:]))
	if query {
		b.WriteString(`\?[^ ]*`)
	}
	return regexp.MustCompile(`^viewer_[ab] GET ` + b.String() + `: `)
}

// The mutation check: the same property over a store that ignores the
// project goes red, and it is the project viewers' calls that fail, on
// every read the store serves (list, detail, aggregates, reference).
func TestTenantScopePropertyFailsWhenASurfaceIgnoresTheProject(t *testing.T) {
	f := newTenantScopeFixture(t, tenantScopeSeeds(t)[0])
	violations := checkReadSurfaces(t, f, tenantScopeRouter(scopeBlindStore{v2security.NewPostgresStore(f.pool)}))
	if len(violations) == 0 {
		t.Fatal("the property passed over a store that ignores the project: it proves nothing")
	}
	for route, query := range map[string]bool{
		coreRoute(v2security.ProjectListPath): true, coreRoute(v2security.ProjectDetailPath): false,
		coreRoute(v2security.ProjectAggregatePath): true, coreRoute(v2security.ProjectReferencePath): false,
	} {
		call := tsCallPattern(route, query)
		if !slices.ContainsFunc(violations, call.MatchString) {
			t.Errorf("no project viewer's call of %s failed over the scope-blind store", route)
		}
	}
	// The byte search itself must catch the crossing, not only the
	// completeness checks.
	if !slices.ContainsFunc(violations, func(v string) bool { return strings.Contains(v, "the payload holds an event id of partition") }) {
		t.Error("the byte search found no event id of another partition over the scope-blind store")
	}
}

// tsStreamProbe splits what a stream wrote within its window into one call
// per server-sent event, and a refusal into one call, so a streaming
// route's events go through the read routes' checks.
func TestTenantScopeStreamProbeSplitsEvents(t *testing.T) {
	const route = "/stream"
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tsPrincipals[0].token() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "id: 1\ndata: {\"project_id\": 1}\n\nid: 2\ndata: {\"project_id\": 2}\n\n")
		<-r.Context().Done()
	})
	s := &tsSurface{route: route, central: true}
	probe := tsStreamProbe(100 * time.Millisecond)
	calls := probe(t, &tsFixture{}, router, s, tsPrincipals[0])
	if len(calls) != 2 || string(calls[0].body) != `{"project_id": 1}` || string(calls[1].body) != `{"project_id": 2}` {
		t.Fatalf("calls %+v, want one per event", calls)
	}
	refused := probe(t, &tsFixture{}, router, s, tsPrincipals[1])
	if len(refused) != 1 || refused[0].status != http.StatusForbidden {
		t.Fatalf("a refused stream: %+v, want one 403 call", refused)
	}
}

// tsProjectNumber is the number of a fixture project named by its GUID text;
// a GUID the fixture never issued has none.
func tsProjectNumber(raw string) (int64, bool) {
	const prefix = "00000000-0000-0000-0000-"
	if len(raw) != len(prefix)+12 || raw[:len(prefix)] != prefix {
		return 0, false
	}
	n, err := strconv.ParseInt(raw[len(prefix):], 10, 64)
	return n, err == nil
}
