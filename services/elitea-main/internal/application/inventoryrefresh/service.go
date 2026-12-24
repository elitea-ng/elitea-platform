package inventoryrefresh

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// defaultBranch is the branch the engine reads when nothing names one
// (DEFAULT_BRANCH of services/elitea-inventory-engine/src/ingest/source.rs).
const defaultBranch = "main"

// parked is how long a switched-off row sleeps; a scan that finds the source
// switched on wakes it.
const parked = 10 * 365 * 24 * time.Hour

// Branch is the branch a run of the source reads, in the engine's order: the
// call's (the source's own `branch` setting, which the facade passes), then
// the source toolkit's active branch, then its base branch, then main. The
// poller reads the head of the same branch the run will index; a test pins
// the order to the engine's source.
func Branch(stored, active, base string) string {
	return firstNonEmpty(stored, active, base, defaultBranch)
}

// busy records that a run holds the graph, and, when it has held it for
// StuckAfter, says so instead: the engine has no deadline on a run, so a hung
// one would otherwise hold the source without a word. The source is looked
// at again, and goes on by itself when the graph is free.
func (s *Service) busy(state State, now time.Time) State {
	if state.BusySince.IsZero() {
		state.BusySince = now
	}
	if now.Sub(state.BusySince) >= StuckAfter {
		return s.refuse(state, faults.InventoryRefreshRunStuck.String(), now, RunWatchEvery*5)
	}
	return s.settle(state, OutcomeRunning, now, RunWatchEvery)
}

// Service is the poller.
type Service struct {
	catalog   Catalog
	store     Store
	toolkits  Toolkits
	github    GitHub
	inventory Inventory
	metrics   *Metrics
	logger    *slog.Logger
	now       func() time.Time
	draw      func() float64
}

// Config is the service's dependencies.
type Config struct {
	Catalog   Catalog
	Store     Store
	Toolkits  Toolkits
	GitHub    GitHub
	Inventory Inventory
	Metrics   *Metrics
	Logger    *slog.Logger
	// Now and Draw are the clock and the jitter draw in [0, 1); tests fix them.
	Now  func() time.Time
	Draw func() float64
}

// NewService builds the service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Catalog == nil || cfg.Store == nil || cfg.Toolkits == nil || cfg.GitHub == nil ||
		cfg.Inventory == nil || cfg.Logger == nil {
		return nil, errors.New("inventory refresh dependencies are required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Draw == nil {
		cfg.Draw = rand.Float64
	}
	return &Service{catalog: cfg.Catalog, store: cfg.Store, toolkits: cfg.Toolkits, github: cfg.GitHub,
		inventory: cfg.Inventory, metrics: cfg.Metrics, logger: cfg.Logger, now: cfg.Now, draw: cfg.Draw}, nil
}

// PassResult counts one pass.
type PassResult struct {
	Worked   int
	Admitted int
	Dropped  int
}

// Pass runs one poller pass: the scan for newly switched-on sources when it
// is due, then one step for each source that is due.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	var result PassResult
	now := s.now()
	if claim, err := s.store.ScanDue(ctx, now, ScanEvery); err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		s.logger.WarnContext(ctx, "inventory refresh scan deferred", "reason", "unavailable")
	} else if claim.Due {
		s.scan(ctx, now, claim.Cursor)
	}
	claimed, err := s.store.Claim(ctx, now, SourcesPerPass, ClaimLease)
	if err != nil {
		return result, err
	}
	for index, state := range claimed {
		if ctx.Err() != nil || outOfTime(ctx) {
			// Give the rest back unworked: they stay due for the next pass.
			s.release(context.WithoutCancel(ctx), claimed[index:])
			return result, ctx.Err()
		}
		before := state
		sourceCtx, cancel := context.WithTimeout(ctx, sourceTimeout)
		next, drop, admitted := s.step(sourceCtx, state)
		cancel()
		// The toolkit's row is told the decision when it changed, and now and
		// then when it did not, so the page can tell a fresh "up to date"
		// from one that nobody has checked for a while.
		note := !drop && next.Outcome != OutcomeOff &&
			(next.Outcome != before.Outcome || now.Sub(before.NotedAt) >= NoteEvery)
		if note {
			next.NotedAt = now
		}
		// The shared rate budget is written only by a pass that spent from it
		// or that learned a block, never as a side effect of a deferral.
		if next.Charged == 0 && next.Budget.BlockedUntil.IsZero() {
			next.CredentialKey = ""
		}
		result.Worked++
		if admitted {
			result.Admitted++
		}
		// The write must not die with the pass: the lease is held until it.
		writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if drop {
			result.Dropped++
			if err := s.store.Delete(writeCtx, state.Key); err != nil {
				s.logger.WarnContext(ctx, "inventory refresh row drop deferred", "reason", "unavailable")
			}
		} else {
			if err := s.store.Save(writeCtx, next); err != nil {
				s.logger.WarnContext(ctx, "inventory refresh state write deferred", "reason", "unavailable")
			} else if note {
				if err := s.catalog.Note(writeCtx, next.Key, next.Outcome, now); err != nil {
					s.logger.WarnContext(ctx, "inventory refresh note deferred", "reason", "unavailable")
				}
			}
		}
		stop()
	}
	return result, nil
}

// passReserve is the time a pass keeps before its deadline: one source's work
// fits in it.
const passReserve = sourceTimeout

func outOfTime(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < passReserve
}

func (s *Service) release(ctx context.Context, states []State) {
	for _, state := range states {
		if err := s.store.Save(ctx, state); err != nil {
			s.logger.WarnContext(ctx, "inventory refresh release deferred", "reason", "unavailable")
		}
	}
}

// scan looks for sources switched on, in every project, and gives each a
// row. It goes on after the project the last pass stopped at, takes the time
// of its pass and no more, and records the cursor after every page, so the
// projects at the end of the list are reached on a later pass. A project that
// fails does not hold the cursor: it is passed over and tried again in the
// next round. A project has at most MaxSourcesPerProject sources followed.
func (s *Service) scan(ctx context.Context, now time.Time, after objectids.ProjectID) {
	for {
		if ctx.Err() != nil || outOfTime(ctx) {
			s.logger.WarnContext(ctx, "inventory refresh scan goes on later", "after", after)
			return
		}
		projects, err := s.catalog.Projects(ctx, after, ScanProjectsPerPage)
		if err != nil {
			s.logger.WarnContext(ctx, "inventory refresh scan deferred", "reason", "unavailable")
			return
		}
		for _, project := range projects {
			after = project
			keys, err := s.catalog.Enabled(ctx, project)
			if err != nil {
				continue
			}
			if len(keys) > 0 {
				if err := s.store.Ensure(ctx, keys, now); err != nil {
					s.logger.WarnContext(ctx, "inventory refresh row write deferred", "reason", "unavailable")
					return
				}
			}
		}
		finished := len(projects) < ScanProjectsPerPage
		writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err = s.store.ScanAdvance(writeCtx, after, finished)
		stop()
		if err != nil {
			s.logger.WarnContext(ctx, "inventory refresh scan cursor deferred", "reason", "unavailable")
			return
		}
		if finished {
			return
		}
	}
}

// step is one source's turn. It answers the state to save, whether the row
// is to be dropped instead, and whether it admitted a run.
func (s *Service) step(ctx context.Context, state State) (State, bool, bool) {
	now := s.now()
	source, found, err := s.catalog.Source(ctx, state.Key)
	switch {
	case err != nil:
		return s.later(state, now, RunWatchEvery), false, false
	case !found:
		// The source or its toolkit is gone: never polled again.
		return state, true, false
	case !source.Enabled:
		// Switched off: the row is kept, parked, so the minimum interval and
		// the attempts per commit survive switching it off and on (a scan
		// that finds it switched on again wakes it).
		state.Outcome, state.OutcomeAt = OutcomeOff, now
		state.NextPollAt = now.Add(parked)
		return state, false, false
	case !source.Confirmed:
		// Nobody confirmed the source as it is now: no run, no credential read.
		return s.refuse(state, faults.InventoryRefreshNotConfirmed.String(), now, PollEvery), false, false
	}
	if state.InvocationID != "" {
		next, done := s.watchRun(ctx, state, source, now)
		if done {
			return next, false, false
		}
		state = next
	}
	// One run of a source at a time (the graph's lease and the Running check
	// below), and a minimum interval between two admissions: merges that land
	// meanwhile are one run when the interval is over.
	window := state.AdmittedAt.Add(source.MinInterval)
	// The graph first, through the route a person's run goes through: every
	// gate of that route (the person is active, may use the project, may run
	// Inventory) is checked here, before any credential is read or any
	// request leaves for GitHub.
	index, err := s.inventory.Status(ctx, source)
	switch {
	case errors.Is(err, ErrActorLostAccess):
		return s.refuse(state, faults.InventoryRefreshActorLostAccess.String(), now, PollEvery), false, false
	case err != nil:
		return s.later(state, now, RunWatchEvery), false, false
	case index.Running:
		// A run holds the graph, ours or a person's: nothing is polled or
		// admitted until it ends.
		return s.busy(state, now), false, false
	case index.Commit == "":
		// The first build is a person's decision (the estimate and the
		// confirmation of a large one are theirs), never the poller's.
		return s.refuse(state, faults.InventoryRefreshNotIndexed.String(), now, PollEvery), false, false
	}
	state.BusySince = time.Time{}
	toolkit, reason, retry := s.resolve(ctx, state.Key, source)
	switch {
	case reason != "":
		return s.refuse(state, reason, now, PollEvery), false, false
	case retry:
		return s.later(state, now, RunWatchEvery), false, false
	}
	state.CredentialKey = credentialKey(state.Key, toolkit.Source)
	if budget, err := s.store.ReadBudget(ctx, state.CredentialKey); err == nil {
		state.Budget = budget
	}
	// A rate limit only delays a source: it is never an error of the pass.
	if ok, again := state.Budget.Admit(now); !ok {
		s.metrics.delay(ctx)
		state.NextPollAt = again.Add(time.Duration(s.draw() * float64(30*time.Second)))
		return state, false, false
	}
	head, reason, retry := s.readHead(ctx, &state, source, toolkit, now)
	switch {
	case reason != "":
		return s.refuse(state, reason, now, 6*PollEvery), false, false
	case retry:
		return s.later(state, now, PollEvery), false, false
	}
	if index.Commit == head {
		state.Pending = false
		return s.settle(state, OutcomeUpToDate, now, PollEvery), false, false
	}
	state.Pending = true
	if state.BlockedHead != "" {
		// A refusal was recorded for this head (readHead clears it when the
		// branch moves): it is shown as it is, and nothing is run.
		state.NextPollAt = now.Add(PollEvery)
		return state, false, false
	}
	if !state.AdmittedAt.IsZero() && now.Before(window) {
		state.NextPollAt = window
		return state, false, false
	}
	return s.admit(ctx, state, source, head, now)
}

// admit runs when the branch moved past what the graph holds and the minimum
// interval is over: one run.
func (s *Service) admit(ctx context.Context, state State, source Source, head string, now time.Time) (State, bool, bool) {
	if state.AdmittedHead == head && state.Attempts >= MaxAttempts {
		state.BlockedHead, state.Pending = head, false
		return s.refuse(state, faults.InventoryRefreshRunFailed.String(), now, PollEvery), false, false
	}
	invocation, err := s.inventory.Admit(ctx, source)
	switch {
	case errors.Is(err, ErrActorLostAccess):
		return s.refuse(state, faults.InventoryRefreshActorLostAccess.String(), now, PollEvery), false, false
	case errors.Is(err, ErrSourceChanged):
		return s.refuse(state, faults.InventoryRefreshSourceChanged.String(), now, PollEvery), false, false
	case errors.Is(err, ErrNotConfirmed):
		return s.refuse(state, faults.InventoryRefreshNotConfirmed.String(), now, PollEvery), false, false
	case errors.Is(err, ErrBusy):
		return s.busy(state, now), false, false
	case err != nil:
		return s.later(state, now, RunWatchEvery), false, false
	}
	if state.AdmittedHead != head {
		state.Attempts = 0
	}
	state.InvocationID, state.AdmittedHead, state.AdmittedAt = invocation, head, now
	state.Attempts++
	s.metrics.admission(ctx, "admitted")
	return s.settle(state, OutcomeAdmitted, now, RunWatchEvery), false, true
}

// watchRun looks at the run this poller admitted. done is true when the
// source's turn ends here.
func (s *Service) watchRun(ctx context.Context, state State, source Source, now time.Time) (State, bool) {
	run, err := s.inventory.Poll(ctx, source, state.InvocationID)
	switch {
	case errors.Is(err, ErrActorLostAccess):
		state.InvocationID = ""
		return s.refuse(state, faults.InventoryRefreshActorLostAccess.String(), now, PollEvery), true
	case err != nil:
		return s.later(state, now, RunWatchEvery), true
	case !run.Terminal:
		return s.busy(state, now), true
	}
	state.InvocationID = ""
	switch {
	case run.OK:
		// The graph's own indexed commit says, in the step that follows,
		// whether the head was reached: a merge that landed during the run
		// is one following run, after the minimum interval.
		return state, false
	case run.Busy:
		// Another run holds the graph, possibly one whose admission was
		// recorded by no one. It is not a failure of this one.
		state.Attempts = max(state.Attempts-1, 0)
		return s.busy(state, now), true
	case run.NeedsConfirmation:
		// Recorded, not forced: the run is above the size threshold and the
		// confirmation is a person's.
		state.BlockedHead, state.Pending = state.AdmittedHead, false
		return s.refuse(state, faults.InventoryRefreshConfirmationRequired.String(), now, PollEvery), true
	default:
		if state.Attempts >= MaxAttempts {
			state.BlockedHead, state.Pending = state.AdmittedHead, false
		}
		next := s.refuse(state, faults.InventoryRefreshRunFailed.String(), now, PollEvery)
		// A failed run is tried again only after the minimum interval.
		if retryAt := state.AdmittedAt.Add(source.MinInterval); retryAt.After(next.NextPollAt) {
			next.NextPollAt = retryAt
		}
		return next, true
	}
}

// resolve reads the source toolkit as the person. reason is a registered
// refusal; retry is a failure to try again.
func (s *Service) resolve(ctx context.Context, key Key, source Source) (SourceToolkit, string, bool) {
	toolkit, err := s.toolkits.Toolkit(ctx, key, source.ActorUserID, source.Fingerprint)
	switch {
	case err == nil:
	case errors.Is(err, ErrHostNotAllowed):
		return SourceToolkit{}, faults.InventoryRefreshHostNotAllowed.String(), false
	case errors.Is(err, ErrSourceChanged):
		return SourceToolkit{}, faults.InventoryRefreshSourceChanged.String(), false
	case errors.Is(err, ErrToolkitNotFound):
		return SourceToolkit{}, faults.InventoryRefreshSourceMissing.String(), false
	case errors.Is(err, ErrCredentialUnavailable), errors.Is(err, githubci.ErrCredentialUnsupported):
		return SourceToolkit{}, faults.InventoryRefreshCredentialUnavailable.String(), false
	case errors.Is(err, githubci.ErrInvalid):
		return SourceToolkit{}, faults.InventoryRefreshSourceUnsupported.String(), false
	default:
		return SourceToolkit{}, "", true
	}
	if toolkit.Type != "github" || toolkit.Source.Repository == "" {
		return SourceToolkit{}, faults.InventoryRefreshSourceUnsupported.String(), false
	}
	return toolkit, "", false
}

// readHead reads the branch head with the conditional request and records
// what it learned in state. It answers the head, a registered refusal or
// retry.
func (s *Service) readHead(ctx context.Context, state *State, source Source, toolkit SourceToolkit,
	now time.Time) (string, string, bool) {
	ref := Branch(source.Branch, toolkit.ActiveBranch, toolkit.BaseBranch)
	session, err := s.github.Open(ctx, state.Key.ProjectID, toolkit.Source, toolkit.Source.Repository)
	var denied *githubci.HTTPError
	if errors.Is(err, githubci.ErrEgressRefused) || errors.As(err, &denied) {
		// The host is not on the poller's allowlist, or the GitHub App is not
		// installed on the repository or lacks the permission.
		return "", faults.InventoryRefreshBranchUnavailable.String(), false
	}
	if err != nil {
		return "", "", true
	}
	defer session.Close()
	head, answer, err := session.Head(ctx, ref, state.ETag)
	state.Budget = observe(state.Budget, answer).Charge(now)
	state.Charged = 1
	state.LastPolledAt = now
	var limited *githubci.RateLimitError
	var refusal *githubci.HTTPError
	switch {
	case errors.As(err, &limited):
		until := limited.Until.Add(time.Duration(s.draw() * float64(30*time.Second)))
		state.Budget = state.Budget.Block(until)
		state.NextPollAt = until
		s.metrics.poll(ctx, "rate_limited", false)
		// Delayed, not failed: the same state is kept and written back.
		return state.HeadSHA, "", true
	case errors.As(err, &refusal), errors.Is(err, githubci.ErrEgressRefused), errors.Is(err, githubci.ErrInvalid):
		s.metrics.poll(ctx, "refused", false)
		return "", faults.InventoryRefreshBranchUnavailable.String(), false
	case err != nil:
		s.metrics.poll(ctx, "transient", false)
		return "", "", true
	}
	s.metrics.poll(ctx, "ok", answer.NotModified)
	if answer.NotModified {
		// 304: the head is the one read before; nothing is owed that was not.
		return state.HeadSHA, "", false
	}
	if head != state.HeadSHA {
		state.HeadSHA, state.Pending, state.Attempts, state.BlockedHead = head, true, 0, ""
	}
	state.ETag = answer.ETag
	return head, "", false
}

// refuse records a registered reason and when to look again.
func (s *Service) refuse(state State, reason string, now time.Time, after time.Duration) State {
	return s.settle(state, reason, now, after)
}

// settle records an outcome and the next poll, with jitter.
func (s *Service) settle(state State, outcome string, now time.Time, after time.Duration) State {
	if state.Outcome != outcome {
		state.Outcome, state.OutcomeAt = outcome, now
	}
	state.NextPollAt = now.Add(after + time.Duration(s.draw()*float64(after)/10))
	return state
}

// later keeps the outcome and tries again after a pause.
func (s *Service) later(state State, now time.Time, after time.Duration) State {
	if state.NextPollAt.Before(now) || state.NextPollAt.Equal(now) {
		state.NextPollAt = now.Add(after + time.Duration(s.draw()*float64(after)/10))
	}
	return state
}

func observe(budget externalwait.Budget, answer githubci.Answer) externalwait.Budget {
	if answer.Rate.Known {
		return budget.Observe(answer.Rate.Limit, answer.Rate.Remaining, answer.Rate.Reset)
	}
	return budget
}

// credentialKey keys the rate budget the way the CI poller does, so one
// credential has one budget: the toolkit for a token, the App and repository
// for a GitHub App.
func credentialKey(key Key, source githubci.Source) string {
	if source.Credential.IsApp() {
		return "app:" + source.Host() + ":" + source.Credential.AppID() + ":" + strings.ToLower(source.Repository)
	}
	return "toolkit:" + key.ProjectID.String() + ":" + key.SourceID.String()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
