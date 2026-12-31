package pipelinetriggers_test

// The schedule pass is fair when the platform refuses work (ADR-0078, issue
// 4875): the pass starts after the tenant the last cut-off pass finished, a run
// that the platform refuses for capacity stops the pass without a stamp, and
// every schedule runs once, in the pass after the reason clears.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// capacityStart admits runs until it is told the platform is full, then
// answers the capacity refusal the real start answers, and remembers who got in.
type capacityStart struct {
	mu       sync.Mutex
	full     bool
	admitted []objectids.ProjectID
	refused  int
}

func (s *capacityStart) StartCurrentApplication(
	_ context.Context, request agentexecutionapp.CurrentApplicationStartRequest,
) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := request.Validate(); err != nil {
		return agentexecutionapp.CurrentApplicationStartOutcome{}, err
	}
	if s.full {
		s.refused++
		return agentexecutionapp.CurrentApplicationStartOutcome{},
			&executionapp.AdmissionCapacityError{CapabilityID: "agent_execution", MaxOutstanding: 1}
	}
	s.admitted = append(s.admitted, request.ProjectID)
	return agentexecutionapp.CurrentApplicationStartOutcome{
		ExecutionID: fmt.Sprintf("execution-%d", len(s.admitted)), CommandID: "command", Created: true,
	}, nil
}

func (s *capacityStart) setFull(full bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.full = full
}

func (s *capacityStart) admittedProjects() []objectids.ProjectID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]objectids.ProjectID(nil), s.admitted...)
}

// everywhere grants the run permission to the owner in every project, and to
// nobody else.
type everywhere struct{}

func (everywhere) ResolvePermissions(
	_ context.Context, principal auth.User, _ string, _ string,
) (auth.PermissionResolution, error) {
	if principal.UserID != ownerUserID.String() {
		return auth.PermissionResolution{}, nil
	}
	return auth.PermissionResolution{UserID: ownerUserID, Permissions: []string{pipelinetriggers.RunPermission}}, nil
}

var strangerUserID = objectids.UserIDFromTestNumber(77)

type fairHarness struct {
	seq     int
	pool    *pgxpool.Pool
	start   *capacityStart
	handler *pipelinetriggers.Handler
	schemas []string
}

// newFairHarness makes tenants 1..n (tenant 1 is the default project).
func newFairHarness(t *testing.T, tenants int) *fairHarness {
	t.Helper()
	database := dbtest.New(t)
	h := &fairHarness{pool: database.Pool, start: &capacityStart{}}
	for n := 1; n <= tenants; n++ {
		id := objectids.ProjectIDFromTestNumber(uint64(n))
		database.CreateProject(t, id, fmt.Sprintf("Tenant %d", n))
		h.schemas = append(h.schemas, fmt.Sprintf("p_%032x", n))
	}
	h.handler = pipelinetriggers.NewPlatformHandler(
		database.Pool, h.start, newMemoryVault(), everywhere{}, &recordingRecorder{}, nil, nil, nil,
	)
	return h
}

// schedule writes one active every-minute schedule, never run, authored by author.
func (h *fairHarness) schedule(t *testing.T, tenant int, author objectids.UserID) objectids.ApplicationVersionID {
	t.Helper()
	schema := h.schemas[tenant-1]
	h.seq++
	versionID := seedPipeline(t, h.pool, schema, fmt.Sprintf("Report %d", h.seq), author)
	var applicationID objectids.ApplicationID
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT application_id FROM %s.application_versions WHERE id = $1`, schema), versionID).Scan(&applicationID); err != nil {
		t.Fatalf("read the application: %v", err)
	}
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.pipeline_schedules (application_id, version_id, cron, active, user_input, author_id)
VALUES ($1, $2, '* * * * *', true, 'go', $3)`, schema), applicationID, versionID, author); err != nil {
		t.Fatalf("seed schedule: %v", err)
	}
	return versionID
}

func (h *fairHarness) stamped(t *testing.T, tenant int) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT count(*) FROM %s.pipeline_schedules WHERE last_run IS NOT NULL`, h.schemas[tenant-1])).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (h *fairHarness) cursor(t *testing.T) string {
	t.Helper()
	var after string
	err := h.pool.QueryRow(context.Background(),
		`SELECT coalesce((SELECT after_schema FROM elitea_runtime.schedule_pass_cursors WHERE job_id = $1), '')`,
		pipelinetriggers.ScheduleJobID).Scan(&after)
	if err != nil {
		t.Fatal(err)
	}
	return after
}

func passTime() time.Time { return time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second) }

// Tenants 1 and 2 hold schedules the platform will never run (their author has
// no right to run them): they are refused on every pass, never stamped, and
// stay due. They use the whole budget of a pass. Before the cursor every pass
// started at tenant 1 and tenants 3 to 6 never ran; now three passes in a row
// cover them all.
func TestAPassStartsAfterTheTenantTheLastPassFinished(t *testing.T) {
	defer pipelinetriggers.SetMaxSchedulesPerTickForTest(4)()
	h := newFairHarness(t, 6)
	for tenant := 1; tenant <= 2; tenant++ {
		h.schedule(t, tenant, strangerUserID)
		h.schedule(t, tenant, strangerUserID)
	}
	for tenant := 3; tenant <= 6; tenant++ {
		h.schedule(t, tenant, ownerUserID)
		h.schedule(t, tenant, ownerUserID)
	}
	now := passTime()
	ctx := context.Background()
	for pass := 1; pass <= 3; pass++ {
		if _, err := h.handler.RunDueSchedules(ctx, now); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	for tenant := 3; tenant <= 6; tenant++ {
		if got := h.stamped(t, tenant); got != 2 {
			t.Errorf("tenant %d: %d of 2 schedules ran in three passes; the pass starts at the first tenant again", tenant, got)
		}
	}
	for tenant := 1; tenant <= 2; tenant++ {
		if got := h.stamped(t, tenant); got != 0 {
			t.Errorf("tenant %d: %d refused schedules were stamped; a run nothing performed must not use up its slot", tenant, got)
		}
	}
	if got := len(h.start.admittedProjects()); got != 8 {
		t.Errorf("%d runs were admitted, want 8: each due schedule runs once", got)
	}
	// The third pass ended at the budget in front of tenant 1 (which is still
	// due, being refused): the cursor names the last tenant it finished, and
	// the next pass starts at the tenants after it, wrapping to tenant 1.
	if got := h.cursor(t); got != h.schemas[5] {
		t.Errorf("the cursor is %q, want %q (the last tenant the third pass finished)", got, h.schemas[5])
	}
}

// The platform answers "no capacity": the pass asks for no other run of that
// kind and stamps nothing; the cursor says where to resume;
// when capacity returns every schedule runs once, the refused one first.
func TestACapacityRefusalStopsThePassWithoutAStampAndResumesThere(t *testing.T) {
	h := newFairHarness(t, 6)
	for tenant := 1; tenant <= 6; tenant++ {
		h.schedule(t, tenant, ownerUserID)
	}
	now := passTime()
	ctx := context.Background()

	first, err := h.handler.RunDueSchedules(ctx, now)
	if err != nil || first.Dispatched != 6 {
		t.Fatalf("with capacity: %+v err %v", first, err)
	}
	// Ten minutes later all six are due again, and the platform is full.
	later := now.Add(10 * time.Minute)
	h.start.setFull(true)
	second, err := h.handler.RunDueSchedules(ctx, later)
	if err != nil {
		t.Fatalf("refusal pass: %v", err)
	}
	if !second.CapacityRefused || second.Dispatched != 0 || h.start.refused != 1 {
		t.Fatalf("refusal pass %+v, refusals %d: want one refused run and no more asks of that kind", second, h.start.refused)
	}
	if second.Skipped != 6 {
		t.Fatalf("the pass left %d schedules for the next pass, want all 6 (1 refused, 5 not asked)", second.Skipped)
	}
	// The refused run did not stamp last_run: the schedule is due again at once.
	var stampedAfterRefusal int
	for tenant := 1; tenant <= 6; tenant++ {
		var lastRun time.Time
		if err := h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT last_run FROM %s.pipeline_schedules`, h.schemas[tenant-1])).Scan(&lastRun); err != nil {
			t.Fatal(err)
		}
		if lastRun.Equal(later) {
			stampedAfterRefusal++
		}
	}
	if stampedAfterRefusal != 0 {
		t.Fatalf("%d schedules were stamped by a pass that dispatched nothing", stampedAfterRefusal)
	}

	// Capacity returns: all six are due once, each runs exactly once.
	h.start.setFull(false)
	before := len(h.start.admittedProjects())
	third, err := h.handler.RunDueSchedules(ctx, later)
	if err != nil || third.Dispatched != 6 || third.CapacityRefused {
		t.Fatalf("after capacity returned: %+v err %v", third, err)
	}
	if got := len(h.start.admittedProjects()) - before; got != 6 {
		t.Fatalf("%d runs after capacity returned, want 6: exactly one for each due schedule", got)
	}
	again, err := h.handler.RunDueSchedules(ctx, later)
	if err != nil || again.Dispatched != 0 {
		t.Fatalf("a fourth pass in the same minute: %+v err %v; a slot runs at most once", again, err)
	}
}

// Capacity runs out in the middle of the tenants: the next pass resumes in the
// tenant that was refused, not at the first one.
func TestThePassResumesInTheTenantThatWasRefused(t *testing.T) {
	h := newFairHarness(t, 6)
	for tenant := 1; tenant <= 6; tenant++ {
		h.schedule(t, tenant, ownerUserID)
	}
	now := passTime()
	ctx := context.Background()
	// Admit exactly two runs, then refuse.
	limited := &limitedStart{inner: h.start, left: 2}
	handler := pipelinetriggers.NewPlatformHandler(
		h.pool, limited, newMemoryVault(), everywhere{}, &recordingRecorder{}, nil, nil, nil,
	)
	first, err := handler.RunDueSchedules(ctx, now)
	if err != nil || first.Dispatched != 2 || !first.CapacityRefused {
		t.Fatalf("first pass %+v err %v, want 2 dispatched and a capacity stop", first, err)
	}
	if got := h.cursor(t); got != h.schemas[1] {
		t.Fatalf("cursor %q, want %q (the tenant before the refused one)", got, h.schemas[1])
	}
	limited.setLeft(100)
	second, err := handler.RunDueSchedules(ctx, now)
	if err != nil || second.Dispatched != 4 {
		t.Fatalf("second pass %+v err %v, want the 4 tenants that were not run", second, err)
	}
	admitted := h.start.admittedProjects()
	if len(admitted) != 6 {
		t.Fatalf("%d runs in all, want 6", len(admitted))
	}
	seen := map[objectids.ProjectID]int{}
	for _, project := range admitted {
		seen[project]++
	}
	for project, n := range seen {
		if n != 1 {
			t.Errorf("project %s ran %d times in one slot, want once", project, n)
		}
	}
	if got := admitted[2]; got != objectids.ProjectIDFromTestNumber(3) {
		t.Errorf("the pass after the refusal started with %s, want the refused tenant 3", got)
	}
	if got := h.cursor(t); got != "" {
		t.Errorf("cursor %q after a full pass, want none", got)
	}
}

// One place becomes free for each pass, and every schedule is due again at each
// pass: the tenants take turns. The first tenant does not take every place.
func TestTenantsTakeTurnsWhenOnePlaceIsFreePerPass(t *testing.T) {
	h := newFairHarness(t, 3)
	for tenant := 1; tenant <= 3; tenant++ {
		h.schedule(t, tenant, ownerUserID)
		h.schedule(t, tenant, ownerUserID)
	}
	limited := &limitedStart{inner: h.start}
	handler := pipelinetriggers.NewPlatformHandler(
		h.pool, limited, newMemoryVault(), everywhere{}, &recordingRecorder{}, nil, nil, nil,
	)
	now := passTime()
	for pass := 1; pass <= 3; pass++ {
		limited.setLeft(1)
		result, err := handler.RunDueSchedules(context.Background(), now)
		if err != nil || result.Dispatched != 1 || !result.CapacityRefused {
			t.Fatalf("pass %d: %+v err %v, want one run and a refusal", pass, result, err)
		}
		now = now.Add(10 * time.Minute)
	}
	pass := uint64(0)
	for _, project := range h.start.admittedProjects() {
		pass++
		if want := objectids.ProjectIDFromTestNumber(pass); project != want {
			t.Errorf("pass %d started a run of %s, want %s: the tenants take turns", pass, project, want)
		}
	}
}

// limitedStart admits a number of runs, then answers a capacity refusal.
type limitedStart struct {
	mu    sync.Mutex
	inner *capacityStart
	left  int
}

func (s *limitedStart) setLeft(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.left = n
}

func (s *limitedStart) StartCurrentApplication(
	ctx context.Context, request agentexecutionapp.CurrentApplicationStartRequest,
) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	s.mu.Lock()
	if s.left <= 0 {
		s.mu.Unlock()
		return agentexecutionapp.CurrentApplicationStartOutcome{},
			&executionapp.AdmissionCapacityError{CapabilityID: "agent_execution", MaxOutstanding: 1}
	}
	s.left--
	s.mu.Unlock()
	return s.inner.StartCurrentApplication(ctx, request)
}

// A burst of 500 due schedules while the platform refuses everything: when
// capacity returns, every schedule runs within two passes, and none twice.
func TestABurstOfFiveHundredSchedulesRunsWithinTwoPassesAfterCapacityReturns(t *testing.T) {
	h := newFairHarness(t, 5)
	for tenant := 1; tenant <= 5; tenant++ {
		for i := 0; i < 100; i++ {
			h.schedule(t, tenant, ownerUserID)
		}
	}
	now := passTime()
	ctx := context.Background()
	h.start.setFull(true)
	for pass := 0; pass < 3; pass++ {
		result, err := h.handler.RunDueSchedules(ctx, now)
		if err != nil || !result.CapacityRefused || result.Dispatched != 0 {
			t.Fatalf("pass %d while full: %+v err %v", pass, result, err)
		}
	}
	h.start.setFull(false)
	var dispatched int
	for pass := 1; pass <= 2; pass++ {
		result, err := h.handler.RunDueSchedules(ctx, now)
		if err != nil {
			t.Fatalf("pass %d after capacity returned: %v", pass, err)
		}
		dispatched += result.Dispatched
	}
	if dispatched != 500 {
		t.Fatalf("%d of 500 schedules ran within two passes after capacity returned", dispatched)
	}
	if got := len(h.start.admittedProjects()); got != 500 {
		t.Fatalf("%d runs were admitted, want exactly 500", got)
	}
}

// The job turns a capacity stop into an error that names a retry delay of 5
// seconds plus or minus 20%, which the platform scheduler's runner honours.
func TestTheJobAsksForAJitteredRetryWhenThePlatformIsFull(t *testing.T) {
	h := newFairHarness(t, 2)
	h.schedule(t, 1, ownerUserID)
	h.start.setFull(true)
	job, err := pipelinetriggers.NewScheduleJob(h.handler)
	if err != nil {
		t.Fatal(err)
	}
	_, err = job.Execute(context.Background(), schedulingapp.Occurrence{
		InvocationID: "invocation-1", JobID: pipelinetriggers.ScheduleJobID,
		ScheduleRevision: pipelinetriggers.ScheduleJobRevision, DueAt: passTime(),
		LeaseEpoch: 1, ClaimFence: "fence",
	})
	if !errors.Is(err, pipelinetriggers.ErrScheduleCapacity) {
		t.Fatalf("Execute returned %v, want the capacity error", err)
	}
	var named interface{ RetryAfter() time.Duration }
	if !errors.As(err, &named) {
		t.Fatal("the error names no retry delay: the runner would use its fixed 5s")
	}
	if delay := named.RetryAfter(); delay < 4*time.Second || delay > 6*time.Second {
		t.Fatalf("retry delay %s, want 4s..6s", delay)
	}
}

// Schedules that are skipped for a reason that stays (the author lost the
// right to run them) are due at every pass. Once a pass has seen them they have
// a budget of their own and are examined after the ones that run, from a start
// that moves, so they cannot use up the pass: with more of them than a pass
// examines, the healthy schedules still run, within three passes.
func TestSchedulesSkippedForGoodDoNotUseUpThePass(t *testing.T) {
	defer pipelinetriggers.SetMaxSchedulesPerTickForTest(5)()
	h := newFairHarness(t, 1)
	for i := 0; i < 8; i++ {
		h.schedule(t, 1, strangerUserID)
	}
	for i := 0; i < 6; i++ {
		h.schedule(t, 1, ownerUserID)
	}
	now := passTime()
	ctx := context.Background()
	for pass := 1; pass <= 3; pass++ {
		if _, err := h.handler.RunDueSchedules(ctx, now); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	if got := h.stamped(t, 1); got != 6 {
		t.Fatalf("%d of the 6 healthy schedules ran in three passes; the 8 that are skipped for good used up the pass", got)
	}
}
