package inventoryrefresh

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

const (
	sha1Head = "1111111111111111111111111111111111111111"
	sha2Head = "2222222222222222222222222222222222222222"
	sha3Head = "3333333333333333333333333333333333333333"
	sha0Old  = "0000000000000000000000000000000000000000"
)

var testKey = Key{ProjectID: pid(7), ToolkitID: tid(40), SourceID: tid(41)}

// pid and tid are the project and toolkit ids of a test number.
func pid(n int) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(uint64(n)) }
func tid(n int) objectids.ToolkitID { return objectids.ToolkitIDFromTestNumber(uint64(n)) }

// world is everything the poller talks to, in memory.
type world struct {
	mu  sync.Mutex
	now time.Time

	// the Inventory toolkit's entry for the source
	enabled     bool
	minInterval time.Duration
	actor       objectids.UserID
	// unconfirmed: no person confirmed the source as it is now.
	unconfirmed bool
	// fingerprint is what the source toolkit read at confirmation; the
	// toolkit now reads fingerprintNow.
	fingerprint    string
	fingerprintNow string
	hostRefused    bool
	// the scan
	cursor       objectids.ProjectID
	scanFinished int
	projectsFail map[objectids.ProjectID]bool

	// the state rows
	rows   map[Key]State
	leased map[Key]time.Time
	budget externalwait.Budget
	notes  []string
	scans  int

	// GitHub: the branch head, and what the poller asked
	head             string
	etag             string
	headReads        int
	conditionalReads int
	notModified      int
	rateLimit        *time.Time
	githubErr        error

	// the toolkit and its credential
	toolkitErr  error
	toolkitType string

	// the Inventory route
	indexed   string
	running   bool
	statusErr error
	admitErr  error
	admits    int
	nextID    int
	runs      map[string]Run
	pollErr   error
}

func newWorld() *world {
	return &world{projectsFail: map[objectids.ProjectID]bool{},
		now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), enabled: true, minInterval: time.Hour, actor: objectids.UserIDFromTestNumber(9),
		rows: map[Key]State{}, leased: map[Key]time.Time{}, head: sha1Head, etag: `"e1"`,
		indexed: sha0Old, toolkitType: "github", runs: map[string]Run{},
	}
}

func (w *world) advance(d time.Duration) { w.mu.Lock(); w.now = w.now.Add(d); w.mu.Unlock() }
func (w *world) clock() time.Time        { w.mu.Lock(); defer w.mu.Unlock(); return w.now }

func (w *world) service(t *testing.T) *Service {
	t.Helper()
	service, err := NewService(Config{Catalog: (*worldCatalog)(w), Store: (*worldStore)(w), Toolkits: (*worldToolkits)(w),
		GitHub: (*worldGitHub)(w), Inventory: (*worldInventory)(w),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: w.clock, Draw: func() float64 { return 0 }})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// pass runs one pass; the test fails on an error of the pass.
func (w *world) pass(t *testing.T, service *Service) PassResult {
	t.Helper()
	result, err := service.Pass(context.Background())
	if err != nil {
		t.Fatalf("a pass must not fail: %v", err)
	}
	return result
}

type worldCatalog world

func (c *worldCatalog) Projects(_ context.Context, after objectids.ProjectID, _ int) ([]objectids.ProjectID, error) {
	if after.Compare(testKey.ProjectID) < 0 {
		return []objectids.ProjectID{testKey.ProjectID}, nil
	}
	return nil, nil
}
func (c *worldCatalog) Enabled(_ context.Context, project objectids.ProjectID) ([]Key, error) {
	if project == testKey.ProjectID && c.enabled {
		return []Key{testKey}, nil
	}
	return nil, nil
}
func (c *worldCatalog) Source(_ context.Context, key Key) (Source, bool, error) {
	if key != testKey {
		return Source{}, false, nil
	}
	return Source{Key: key, Enabled: c.enabled, ActorUserID: c.actor, MinInterval: c.minInterval,
		Confirmed: !c.unconfirmed, Fingerprint: c.fingerprint,
		Settings: map[string]any{"llm_model": "m"}}, true, nil
}
func (c *worldCatalog) Note(_ context.Context, _ Key, outcome string, _ time.Time) error {
	c.notes = append(c.notes, outcome)
	return nil
}

type worldStore world

func (s *worldStore) ScanDue(_ context.Context, now time.Time, _ time.Duration) (ScanClaim, error) {
	s.scans++
	return ScanClaim{Due: s.scans == 1 || !s.cursor.IsZero(), Cursor: s.cursor}, nil
}
func (s *worldStore) ScanAdvance(_ context.Context, cursor objectids.ProjectID, finished bool) error {
	s.cursor = cursor
	if finished {
		s.cursor = objectids.ProjectID{}
		s.scanFinished++
	}
	return nil
}
func (s *worldStore) Ensure(_ context.Context, keys []Key, now time.Time) error {
	for _, key := range keys {
		if _, ok := s.rows[key]; !ok {
			s.rows[key] = State{Key: key, NextPollAt: now}
		}
	}
	return nil
}
func (s *worldStore) Claim(_ context.Context, now time.Time, limit int, lease time.Duration) ([]State, error) {
	var keys []Key
	for key, state := range s.rows {
		if !state.NextPollAt.After(now) && !s.leased[key].After(now) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].SourceID.Compare(keys[j].SourceID) < 0 })
	var out []State
	for _, key := range keys {
		if len(out) == limit {
			break
		}
		s.leased[key] = now.Add(lease)
		out = append(out, s.rows[key])
	}
	return out, nil
}
func (s *worldStore) Save(_ context.Context, state State) error {
	s.budget = mergeBudget(s.budget, state)
	state.Charged, state.Budget, state.CredentialKey = 0, externalwait.Budget{}, ""
	s.rows[state.Key] = state
	delete(s.leased, state.Key)
	return nil
}
func (s *worldStore) Delete(_ context.Context, key Key) error {
	delete(s.rows, key)
	delete(s.leased, key)
	return nil
}
func (s *worldStore) ReadBudget(context.Context, string) (externalwait.Budget, error) {
	return s.budget, nil
}

// mergeBudget keeps what the pass learned of the credential's budget.
func mergeBudget(stored externalwait.Budget, state State) externalwait.Budget {
	if state.CredentialKey == "" {
		return stored
	}
	return state.Budget
}

type worldToolkits world

func (t *worldToolkits) Toolkit(_ context.Context, key Key, actor objectids.UserID, fingerprint string) (SourceToolkit, error) {
	if t.toolkitErr != nil {
		return SourceToolkit{}, t.toolkitErr
	}
	if t.hostRefused {
		return SourceToolkit{}, ErrHostNotAllowed
	}
	if fingerprint != t.fingerprintNow {
		return SourceToolkit{}, ErrSourceChanged
	}
	if actor != t.actor {
		return SourceToolkit{}, errors.New("the person is not the actor")
	}
	source, err := githubci.SourceFromSettings(map[string]any{"repository": "owner/name",
		"github_configuration": map[string]any{"access_token": "secret"}})
	if err != nil {
		return SourceToolkit{}, err
	}
	return SourceToolkit{Type: t.toolkitType, ActiveBranch: "main", Source: source}, nil
}

type worldGitHub world
type worldSession world

func (g *worldGitHub) Open(context.Context, objectids.ProjectID, githubci.Source, string) (Session, error) {
	if g.githubErr != nil {
		return nil, g.githubErr
	}
	return (*worldSession)(g), nil
}
func (s *worldSession) Close() {}
func (s *worldSession) Head(_ context.Context, ref, etag string) (string, githubci.Answer, error) {
	s.headReads++
	if ref != "main" {
		return "", githubci.Answer{}, errors.New("unexpected branch " + ref)
	}
	if s.rateLimit != nil {
		return "", githubci.Answer{}, &githubci.RateLimitError{Until: *s.rateLimit}
	}
	if etag != "" {
		s.conditionalReads++
	}
	if etag == s.etag {
		s.notModified++
		return "", githubci.Answer{NotModified: true, ETag: etag}, nil
	}
	return s.head, githubci.Answer{ETag: s.etag}, nil
}

type worldInventory world

func (i *worldInventory) Status(context.Context, Source) (IndexStatus, error) {
	return IndexStatus{Commit: i.indexed, Running: i.running}, i.statusErr
}
func (i *worldInventory) Admit(context.Context, Source) (string, error) {
	if i.admitErr != nil {
		return "", i.admitErr
	}
	i.admits++
	i.nextID++
	id := "run-" + string(rune('a'+i.nextID))
	i.runs[id] = Run{}
	return id, nil
}
func (i *worldInventory) Poll(_ context.Context, _ Source, id string) (Run, error) {
	return i.runs[id], i.pollErr
}

// merge lands a commit on the branch.
func (w *world) merge(sha, etag string) { w.mu.Lock(); w.head, w.etag = sha, etag; w.mu.Unlock() }

// finish ends a run the poller admitted, leaving the graph at commit.
func (w *world) finish(id string, run Run, commit string) {
	w.runs[id] = run
	if run.OK {
		w.indexed = commit
	}
}

func lastRunID(w *world) string { return "run-" + string(rune('a'+w.nextID)) }

// Acceptance: an unchanged head (304) admits nothing.
func TestAnUnchangedHeadAdmitsNothing(t *testing.T) {
	w := newWorld()
	w.indexed = sha1Head // the graph is at the head
	service := w.service(t)
	w.pass(t, service) // scan, claim, first read: 200, up to date
	for range 3 {
		w.advance(PollEvery + time.Minute)
		w.pass(t, service)
	}
	if w.admits != 0 {
		t.Fatalf("admitted %d runs for a head the graph already holds", w.admits)
	}
	if w.notModified != 3 {
		t.Fatalf("the later reads were conditional and answered 304 %d times, want 3", w.notModified)
	}
	if got := w.rows[testKey].Outcome; got != OutcomeUpToDate {
		t.Fatalf("outcome = %q", got)
	}
}

// Acceptance: a changed head admits one run; two passes admit one while it runs.
func TestAChangedHeadAdmitsOneRunAndTwoPassesAdmitOneWhileItRuns(t *testing.T) {
	w := newWorld()
	service := w.service(t)
	if result := w.pass(t, service); result.Admitted != 1 {
		t.Fatalf("first pass admitted %d, want 1", result.Admitted)
	}
	for range 5 {
		w.advance(RunWatchEvery + time.Second)
		w.pass(t, service)
	}
	if w.admits != 1 {
		t.Fatalf("admitted %d runs while one was running, want 1", w.admits)
	}
	if got := w.rows[testKey].Outcome; got != OutcomeRunning {
		t.Fatalf("outcome while running = %q", got)
	}
	// The run ends at the head: nothing is owed.
	w.finish(lastRunID(w), Run{Terminal: true, OK: true}, sha1Head)
	w.advance(RunWatchEvery + time.Second)
	w.pass(t, service)
	if w.admits != 1 || w.rows[testKey].Outcome != OutcomeUpToDate || w.rows[testKey].Pending {
		t.Fatalf("after the run: admits %d, state %+v", w.admits, w.rows[testKey])
	}
}

// Acceptance: the minimum interval coalesces two merges into one run.
func TestTheMinimumIntervalCoalescesTwoMergesIntoOneRun(t *testing.T) {
	w := newWorld()
	service := w.service(t)
	w.pass(t, service) // admits run 1 for sha1
	w.finish(lastRunID(w), Run{Terminal: true, OK: true}, sha1Head)
	w.advance(RunWatchEvery + time.Second)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("admits = %d", w.admits)
	}
	// Two merges land inside the interval.
	w.advance(10 * time.Minute)
	w.merge(sha2Head, `"e2"`)
	w.advance(PollEvery)
	w.pass(t, service)
	w.advance(10 * time.Minute)
	w.merge(sha3Head, `"e3"`)
	w.advance(PollEvery)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("merges inside the interval admitted %d runs, want none beyond the first", w.admits)
	}
	// The interval ends: one run, for the latest head.
	w.advance(time.Hour)
	if result := w.pass(t, service); result.Admitted != 1 {
		t.Fatalf("after the interval admitted %d, want 1", result.Admitted)
	}
	if w.admits != 2 || w.rows[testKey].AdmittedHead != sha3Head {
		t.Fatalf("admits %d for head %s", w.admits, w.rows[testKey].AdmittedHead)
	}
}

// Acceptance: a source with auto-refresh off is never polled, and a source
// switched off after it was claimed is dropped before its next poll.
func TestASourceWithAutoRefreshOffIsNeverPolled(t *testing.T) {
	w := newWorld()
	w.enabled = false
	service := w.service(t)
	for range 3 {
		w.pass(t, service)
		w.advance(PollEvery)
	}
	if w.headReads != 0 || len(w.rows) != 0 {
		t.Fatalf("a source with auto_refresh off was read %d times, rows %v", w.headReads, w.rows)
	}
	// On, polled; then off again: the row is parked, not dropped, before
	// the next read, so what it remembers survives.
	w.enabled = true
	w.scans = 0
	w.pass(t, service)
	reads := w.headReads
	if reads == 0 {
		t.Fatal("an enabled source was never read")
	}
	w.enabled = false
	w.advance(PollEvery + time.Minute)
	w.pass(t, service)
	if w.headReads != reads {
		t.Fatalf("a source switched off was read again (%d reads)", w.headReads)
	}
	if row, ok := w.rows[testKey]; !ok || row.Outcome != OutcomeOff {
		t.Fatalf("a source switched off must keep its row, parked: %+v", row)
	}
}

// Review point 6: switching off and on again must not reset the minimum
// interval or the attempts per commit.
func TestSwitchingOffAndOnKeepsTheIntervalAndTheAttempts(t *testing.T) {
	w := newWorld()
	service := w.service(t)
	w.pass(t, service) // admits one run
	admittedAt := w.rows[testKey].AdmittedAt
	attempts := w.rows[testKey].Attempts
	if admittedAt.IsZero() || attempts != 1 {
		t.Fatalf("setup: %+v", w.rows[testKey])
	}
	w.finish(lastRunID(w), Run{Terminal: true, OK: true}, sha0Old) // ends without reaching the head
	w.enabled = false
	w.advance(RunWatchEvery + time.Second)
	w.pass(t, service)
	w.enabled = true
	// The scan finds it switched on again and wakes the parked row.
	w.rows[testKey] = func() State { r := w.rows[testKey]; r.NextPollAt = w.now; return r }()
	w.advance(PollEvery)
	admits := w.admits
	w.pass(t, service)
	if got := w.rows[testKey]; !got.AdmittedAt.Equal(admittedAt) || got.Attempts != 1 {
		t.Fatalf("off and on reset the counters: %+v", got)
	}
	if w.admits != admits {
		t.Fatal("off and on admitted a run inside the minimum interval")
	}
}

// Review point 1: nobody confirmed the source as it is now: no run, no
// credential read, no request leaves.
func TestAnUnconfirmedSourceIsRefusedWithoutReadingAnything(t *testing.T) {
	w := newWorld()
	w.unconfirmed = true
	service := w.service(t)
	w.pass(t, service)
	if w.headReads != 0 || w.admits != 0 {
		t.Fatalf("an unconfirmed source was read %d times and admitted %d", w.headReads, w.admits)
	}
	if got := w.rows[testKey].Outcome; got != faults.InventoryRefreshNotConfirmed.String() {
		t.Fatalf("outcome %q", got)
	}
}

// Review point 1: the source toolkit reads from somewhere else than when a
// person confirmed: stop with a registered reason.
func TestASourceToolkitThatChangedStopsTheRefresh(t *testing.T) {
	w := newWorld()
	w.fingerprint, w.fingerprintNow = "fp-at-confirmation", "fp-now"
	service := w.service(t)
	w.pass(t, service)
	if w.headReads != 0 || w.admits != 0 {
		t.Fatalf("a changed source was read %d times and admitted %d", w.headReads, w.admits)
	}
	if got := w.rows[testKey].Outcome; got != faults.InventoryRefreshSourceChanged.String() {
		t.Fatalf("outcome %q", got)
	}
}

// Review point 2: the deployment's own git allowlist refuses the host.
func TestAHostTheDeploymentRefusesIsARegisteredReason(t *testing.T) {
	w := newWorld()
	w.hostRefused = true
	service := w.service(t)
	w.pass(t, service)
	if w.headReads != 0 || w.admits != 0 {
		t.Fatalf("a refused host was read %d times", w.headReads)
	}
	if got := w.rows[testKey].Outcome; got != faults.InventoryRefreshHostNotAllowed.String() {
		t.Fatalf("outcome %q", got)
	}
}

// Review point 9: a run that holds the graph for longer than a run takes is
// shown as stuck, and the source goes on by itself when the graph is free.
func TestAStuckRunIsShownAndTheSourceRecovers(t *testing.T) {
	w := newWorld()
	w.running = true
	service := w.service(t)
	w.pass(t, service)
	if got := w.rows[testKey].Outcome; got != OutcomeRunning {
		t.Fatalf("outcome %q", got)
	}
	w.advance(StuckAfter + time.Minute)
	w.pass(t, service)
	if got := w.rows[testKey].Outcome; got != faults.InventoryRefreshRunStuck.String() {
		t.Fatalf("outcome after %v: %q", StuckAfter, got)
	}
	w.running = false
	w.advance(10 * time.Minute)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("the source did not go on when the graph was free: %d admissions", w.admits)
	}
}

// Review point 5: a page of failing projects does not hold the scan, and a
// scan that ran out of time goes on after the project it stopped at.
func TestTheScanAdvancesPastAFailingProjectAndKeepsItsCursor(t *testing.T) {
	w := newWorld()
	w.projectsFail[pid(6)] = true
	catalog := &pagedCatalog{worldCatalog: (*worldCatalog)(w), failing: w.projectsFail, pages: [][]objectids.ProjectID{{pid(3), pid(6)}, {testKey.ProjectID}}}
	service, err := NewService(Config{Catalog: catalog, Store: (*worldStore)(w), Toolkits: (*worldToolkits)(w),
		GitHub: (*worldGitHub)(w), Inventory: (*worldInventory)(w),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: w.clock, Draw: func() float64 { return 0 }})
	if err != nil {
		t.Fatal(err)
	}
	w.pass(t, service)
	if w.scanFinished != 1 || !w.cursor.IsZero() {
		t.Fatalf("the scan did not finish its round: finished %d cursor %s", w.scanFinished, w.cursor)
	}
	if _, ok := w.rows[testKey]; !ok {
		t.Fatal("a failing project before it stopped the scan from reaching the source")
	}
}

// pagedCatalog pages projects one page per call and fails the listed ones.
type pagedCatalog struct {
	*worldCatalog
	failing map[objectids.ProjectID]bool
	pages   [][]objectids.ProjectID
}

func (c *pagedCatalog) Projects(_ context.Context, after objectids.ProjectID, _ int) ([]objectids.ProjectID, error) {
	var all []objectids.ProjectID
	for _, page := range c.pages {
		all = append(all, page...)
	}
	var out []objectids.ProjectID
	for _, id := range all {
		if id.Compare(after) > 0 {
			out = append(out, id)
		}
	}
	return out, nil
}

func (c *pagedCatalog) Enabled(ctx context.Context, project objectids.ProjectID) ([]Key, error) {
	if project == pid(3) || project == pid(6) {
		return nil, errors.New("this project cannot be read")
	}
	return c.worldCatalog.Enabled(ctx, project)
}

// Review point 10: the poller reads the branch the engine will index.
func TestTheBranchDefaultIsTheEnginesAndTheEngineSourceSaysSo(t *testing.T) {
	cases := []struct{ stored, active, base, want string }{
		{"dev", "act", "base", "dev"},
		{"", "act", "base", "act"},
		{"", "", "base", "base"},
		{"", "", "", "main"},
	}
	for _, tc := range cases {
		if got := Branch(tc.stored, tc.active, tc.base); got != tc.want {
			t.Fatalf("Branch(%q,%q,%q) = %q, want %q", tc.stored, tc.active, tc.base, got, tc.want)
		}
	}
	raw, err := os.ReadFile("../../../../elitea-inventory-engine/src/ingest/source.rs")
	if err != nil {
		t.Fatal(err)
	}
	engine := string(raw)
	order := []string{`self.branch`, `self.settings.get("active_branch")`, `self.settings.get("base_branch")`, `DEFAULT_BRANCH.to_owned()`}
	at := strings.Index(engine, "pub fn active_branch(&self)")
	if at < 0 {
		t.Fatal("the engine's active_branch is gone: re-check the branch order")
	}
	for _, part := range order {
		next := strings.Index(engine[at:], part)
		if next < 0 {
			t.Fatalf("the engine no longer reads %s: re-check the branch order", part)
		}
		at += next
	}
	if !strings.Contains(engine, `pub const DEFAULT_BRANCH: &str = "main";`) {
		t.Fatal("the engine's default branch is no longer main")
	}
}

// Acceptance: a limited credential delays, never errors the pass.
func TestARateLimitedCredentialDelaysAndNeverFailsThePass(t *testing.T) {
	w := newWorld()
	until := w.now.Add(20 * time.Minute)
	w.rateLimit = &until
	service := w.service(t)
	w.pass(t, service) // the pass returns no error (pass fails the test on one)
	row := w.rows[testKey]
	if row.NextPollAt.Before(until) || w.admits != 0 {
		t.Fatalf("a rate limit must delay the source to its reset: next %v, admits %d", row.NextPollAt, w.admits)
	}
	reads := w.headReads
	w.advance(5 * time.Minute)
	w.pass(t, service)
	if w.headReads != reads {
		t.Fatal("the source was read again inside the block")
	}
	// The block is over: it polls and admits.
	w.rateLimit = nil
	w.advance(20 * time.Minute)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("admits = %d after the block", w.admits)
	}
}

// A source that has never completed a run is not built by the poller.
func TestASourceNeverIndexedIsLeftToAPerson(t *testing.T) {
	w := newWorld()
	w.indexed = ""
	service := w.service(t)
	w.pass(t, service)
	if w.admits != 0 || w.rows[testKey].Outcome != faults.InventoryRefreshNotIndexed.String() {
		t.Fatalf("admits %d, outcome %q", w.admits, w.rows[testKey].Outcome)
	}
	// After the person's first run it follows the branch.
	w.indexed = sha0Old
	w.advance(PollEvery + time.Minute)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("admits = %d after the first run", w.admits)
	}
}

// A run refused for size is recorded and never forced.
func TestARunRefusedForSizeIsRecordedNotForced(t *testing.T) {
	w := newWorld()
	service := w.service(t)
	w.pass(t, service)
	w.finish(lastRunID(w), Run{Terminal: true, NeedsConfirmation: true}, "")
	w.advance(RunWatchEvery + time.Second)
	w.pass(t, service)
	row := w.rows[testKey]
	if row.Outcome != faults.InventoryRefreshConfirmationRequired.String() || row.Pending {
		t.Fatalf("state %+v", row)
	}
	// It is not tried again for this head, however long it waits.
	for range 4 {
		w.advance(2 * time.Hour)
		w.pass(t, service)
	}
	if w.admits != 1 {
		t.Fatalf("a refused head was run again: %d admissions", w.admits)
	}
	// The branch moves: the source is looked at again.
	w.merge(sha2Head, `"e2"`)
	w.advance(PollEvery + time.Minute)
	w.pass(t, service)
	if w.admits != 2 {
		t.Fatalf("a new head after a recorded refusal admitted %d total, want 2", w.admits)
	}
}

// The refusals the sources page shows are registered codes.
func TestRefusalsAreRegisteredReasons(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*world)
		want  faults.Code
	}{
		{"person lost access to the route", func(w *world) { w.statusErr = ErrActorLostAccess }, faults.InventoryRefreshActorLostAccess},
		{"credential not usable by the person", func(w *world) { w.toolkitErr = ErrCredentialUnavailable }, faults.InventoryRefreshCredentialUnavailable},
		{"anonymous credential", func(w *world) { w.toolkitErr = githubci.ErrCredentialUnsupported }, faults.InventoryRefreshCredentialUnavailable},
		{"source toolkit gone", func(w *world) { w.toolkitErr = ErrToolkitNotFound }, faults.InventoryRefreshSourceMissing},
		{"not a GitHub source", func(w *world) { w.toolkitType = "ado_repos" }, faults.InventoryRefreshSourceUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			tc.setup(w)
			service := w.service(t)
			w.pass(t, service)
			if got := w.rows[testKey].Outcome; got != tc.want.String() {
				t.Fatalf("outcome %q, want %q", got, tc.want)
			}
			if w.admits != 0 {
				t.Fatalf("a refused source admitted %d runs", w.admits)
			}
			if len(w.notes) == 0 || w.notes[len(w.notes)-1] != tc.want.String() {
				t.Fatalf("the sources page was told %v", w.notes)
			}
		})
	}
}

// A row changed between the poll and the invoke is refused by the facade: the
// source shows the registered reason and no run is counted.
func TestARowChangedBetweenThePollAndTheInvokeIsARegisteredRefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want faults.Code
	}{
		"the source toolkit": {ErrSourceChanged, faults.InventoryRefreshSourceChanged},
		"the source's entry": {ErrNotConfirmed, faults.InventoryRefreshNotConfirmed},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			service := w.service(t)
			w.admitErr = tc.err
			w.pass(t, service)
			if w.rows[testKey].Outcome != tc.want.String() || w.admits != 0 || w.rows[testKey].InvocationID != "" {
				t.Fatalf("state %+v admits %d", w.rows[testKey], w.admits)
			}
		})
	}
}

// A person who lost access is checked at each run, and a run another person's
// admission holds is not a failure.
func TestTheRunnerIsCheckedAtEachAdmission(t *testing.T) {
	w := newWorld()
	service := w.service(t)
	w.admitErr = ErrActorLostAccess
	w.pass(t, service)
	if w.rows[testKey].Outcome != faults.InventoryRefreshActorLostAccess.String() || w.admits != 0 {
		t.Fatalf("state %+v admits %d", w.rows[testKey], w.admits)
	}
	// Access is back: the next look admits.
	w.admitErr = nil
	w.advance(PollEvery + time.Minute)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("admits = %d", w.admits)
	}
	// The engine's lease is held by another run: that is running, not failed.
	w2 := newWorld()
	w2.admitErr = ErrBusy
	service2 := w2.service(t)
	w2.pass(t, service2)
	if w2.rows[testKey].Outcome != OutcomeRunning {
		t.Fatalf("busy outcome %q", w2.rows[testKey].Outcome)
	}
}

// A server that stopped after the run was admitted and before it was written:
// the graph says a run is going, so the next pass admits nothing.
func TestAServerThatStoppedMidAdmissionDoesNotAdmitAgain(t *testing.T) {
	w := newWorld()
	w.running = true // the run the stopped server admitted
	service := w.service(t)
	w.pass(t, service)
	if w.admits != 0 || w.rows[testKey].Outcome != OutcomeRunning {
		t.Fatalf("admits %d, outcome %q", w.admits, w.rows[testKey].Outcome)
	}
	// Its lease is still held by the stopped server: another replica waits
	// for it, and takes the source when it ends.
	w.leased[testKey] = w.now.Add(ClaimLease)
	w.advance(RunWatchEvery + time.Second)
	if result := w.pass(t, service); result.Worked != 0 {
		t.Fatalf("a source leased to another pass was worked on")
	}
	w.advance(ClaimLease)
	w.running, w.indexed = false, sha1Head
	w.pass(t, service)
	if w.admits != 0 {
		t.Fatalf("admitted %d runs for a graph already at the head", w.admits)
	}
}

func TestIntervalSettingIsClamped(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want time.Duration
	}{
		{nil, DefaultMinInterval}, {"x", DefaultMinInterval}, {1.0, MinMinInterval}, {float64(30), 30 * time.Minute},
		{"45", 45 * time.Minute}, {float64(100000), MaxMinInterval}, {1.5, DefaultMinInterval},
	} {
		if got := ClampInterval(tc.in); got != tc.want {
			t.Errorf("ClampInterval(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestOnlyTrueTurnsAutoRefreshOnAndOnlyForListedSources(t *testing.T) {
	settings := map[string]any{
		"sources": []any{tid(41).String(), tid(42).String(), tid(43).String(), tid(44).String(), float64(46), "47"},
		"source_configs": map[string]any{
			tid(41).String(): map[string]any{"auto_refresh": true, "min_interval_minutes": float64(30), "branch": " dev "},
			tid(42).String(): map[string]any{"auto_refresh": "true"},
			tid(43).String(): map[string]any{"auto_refresh": false},
			tid(45).String(): map[string]any{"auto_refresh": true}, // not in sources
		},
	}
	got := ParseSettings(settings)
	if len(got) != 1 || got[0].SourceID != tid(41) || got[0].Branch != "dev" || got[0].MinInterval != 30*time.Minute {
		t.Fatalf("parsed %+v", got)
	}
	// The legacy alias is read when the bare key is empty.
	legacy := map[string]any{"toolkit_configuration_sources": []any{tid(5).String()},
		"toolkit_configuration_source_configs": map[string]any{tid(5).String(): map[string]any{"auto_refresh": true}}}
	if got := ParseSettings(legacy); len(got) != 1 || got[0].SourceID != tid(5) || got[0].MinInterval != DefaultMinInterval {
		t.Fatalf("legacy %+v", got)
	}
	if got := ParseSettings(map[string]any{}); len(got) != 0 {
		t.Fatalf("default is off, got %+v", got)
	}
}

// Acceptance: merges that land during a run lead to ONE following run.
func TestMergesDuringARunLeadToOneFollowingRun(t *testing.T) {
	w := newWorld()
	service := w.service(t)
	w.pass(t, service) // admits run 1 for sha1
	// Two merges land while it runs.
	w.advance(10 * time.Minute)
	w.merge(sha2Head, `"e2"`)
	w.advance(PollEvery)
	w.pass(t, service)
	w.merge(sha3Head, `"e3"`)
	w.advance(PollEvery)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("admitted %d runs while one was running, want 1", w.admits)
	}
	// The run ends at sha1; the graph is behind the branch by two merges.
	w.finish(lastRunID(w), Run{Terminal: true, OK: true}, sha1Head)
	w.advance(RunWatchEvery + time.Second)
	w.pass(t, service)
	if w.admits != 1 {
		t.Fatalf("a following run was admitted inside the minimum interval: %d", w.admits)
	}
	// After the interval: one run, for the latest head, not one per merge.
	w.advance(time.Hour)
	w.pass(t, service)
	w.advance(PollEvery)
	w.pass(t, service)
	if w.admits != 2 || w.rows[testKey].AdmittedHead != sha3Head {
		t.Fatalf("admits %d for %s, want 2 for the latest head", w.admits, w.rows[testKey].AdmittedHead)
	}
}
