// Package scheduledeval keeps the default version of an agent scored without
// a person starting a run (issue 4162).
//
// The release gate's scheduled re-evaluation (internal/releasegate) measures
// the published release and is evidence for certification. This package
// measures the default version, published or not. It writes no gate, so its
// score cannot change a verdict, a certification or a publish.
//
// An agent takes part when at least one of its gate suites has a
// re-evaluation period. A pass starts an agent whose default version has no
// scheduled score (new) or changed since that score (changed): every suite with
// a period runs. When a score is older than the period of its suite (stale),
// that suite runs. Every other score is carried forward. So is a default version
// with the same instructions and model as the current release: the release's
// own scheduled gate measures it.
//
// The runs spend the project's money with nobody watching, so every bound is
// a constant here: see Limits.
package scheduledeval

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Limits. Together with the 10 suites of an agent, the 10 cases of a dataset
// and the 5 dimensions of a run they bound the spend: at most one attempt per
// agent in AttemptInterval, whatever made it due.
const (
	// AttemptInterval is the shortest time between two attempts of one agent.
	// It caps an agent that is edited all day, and it is the retry delay of
	// an attempt that was refused.
	AttemptInterval = 24 * time.Hour
	// QuietPeriod is how long a new or changed version must stay the same
	// before it is scored, so an author who is still editing starts no run.
	QuietPeriod = 15 * time.Minute
	// MaxOpen is the most agents with unfinished scheduled runs in the
	// deployment, and MaxOpenPerProject the most in one project. The runs
	// share the evaluation workers with the runs that people start.
	MaxOpen           = 4
	MaxOpenPerProject = 1
	// maxChecked is the most agents one pass looks at.
	maxChecked = 200
	// startTimeout is how long an attempt may have no run before it counts as
	// interrupted: the process that claimed it stopped.
	startTimeout = 15 * time.Minute
	// settleTimeout bounds a write that must land after ctx ended.
	settleTimeout = 5 * time.Second
)

// Version is the default version of an agent as a run would measure it.
type Version struct {
	ID           objectids.ApplicationVersionID
	Instructions string
	ModelName    string
}

// Digest identifies what an evaluation run measures of the version: its
// instructions and its model.
func (v Version) Digest() [sha256.Size]byte {
	hash := sha256.New()
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(v.Instructions)))
	hash.Write(length[:])
	hash.Write([]byte(v.Instructions))
	hash.Write([]byte(v.ModelName))
	var digest [sha256.Size]byte
	hash.Sum(digest[:0])
	return digest
}

// Mark is a version and its digest at some time.
type Mark struct {
	VersionID objectids.ApplicationVersionID
	Digest    [sha256.Size]byte
}

// Run is one evaluation run of an attempt and what it measures.
type Run struct {
	ID         objectids.ObjectID
	DatasetID  objectids.ObjectID
	Version    Version
	Unfinished bool
}

func (m *Mark) matches(version Version) bool {
	return m != nil && m.VersionID == version.ID && m.Digest == version.Digest()
}

// Agent names an agent of a project.
type Agent struct {
	TenantProjectID objectids.ProjectID
	ApplicationID   objectids.ApplicationID
}

// Candidate is an agent that takes part and may be attempted again.
type Candidate struct {
	Agent
	// Periods are the days of each suite that has a period, by dataset.
	Periods map[objectids.ObjectID]int
	// Attempt is the number of attempts so far: what a claim must still find.
	Attempt int64
	// Seen is the version last seen, unchanged since SeenSince. Scored is the
	// version last scored, and SuiteScores when each suite scored it, by
	// dataset. A mark is nil when there is none.
	Seen, Scored *Mark
	SeenSince    time.Time
	SuiteScores  map[objectids.ObjectID]time.Time
	// Release is the published release's definition, or nil.
	Release *Version
}

// OpenAttempt is an attempt that has not ended.
type OpenAttempt struct {
	Agent
	Attempt   int64
	StartedAt time.Time
	RunIDs    []objectids.ObjectID
}

// Claim errors.
var (
	// ErrTaken: another replica attempted the agent first.
	ErrTaken = errors.New("scheduled evaluation: the agent was attempted by another pass")
	// ErrFull: the deployment has MaxOpen agents in progress.
	ErrFull = errors.New("scheduled evaluation: no free slot in the deployment")
	// ErrProjectFull: the project has MaxOpenPerProject agents in progress.
	ErrProjectFull = errors.New("scheduled evaluation: no free slot in the project")
)

// Store is the scheduler's storage (*repos.ScheduledEvaluations).
type Store interface {
	// Now answers the database's clock. The bounds must hold when the clocks
	// of two replicas differ, so no time comes from the process.
	Now(ctx context.Context) (time.Time, error)
	// Candidates answers the agents that take part and whose last attempt
	// ended and is not newer than attemptedBefore: the ones checked longest
	// ago, in the order in which they get the free slots. Every project's
	// first agent comes before any project's second one, and the project that
	// was served longest ago comes first.
	Candidates(ctx context.Context, attemptedBefore time.Time, limit int) ([]Candidate, error)
	// DefaultVersions answers the default version of each agent that still
	// exists.
	DefaultVersions(ctx context.Context, tenantProjectID objectids.ProjectID, applicationIDs []objectids.ApplicationID) (map[objectids.ApplicationID]Version, error)
	// Observe stores that the pass looked at the agent, and the version it
	// saw (nil when the agent does not exist).
	Observe(ctx context.Context, agent Agent, seen *Mark, seenSince, now time.Time) error
	// Claim starts an attempt if candidate.Attempt is still the last one and
	// a slot is free. It answers the new attempt, or ErrTaken, ErrFull or
	// ErrProjectFull.
	Claim(ctx context.Context, candidate Candidate, reason faults.Code, now time.Time) (int64, error)
	// RecordRun adds a run to the attempt and records its suite as scored.
	RecordRun(ctx context.Context, agent Agent, attempt int64, run Run, now time.Time) error
	// End ends the attempt. refusal is empty when it started a run.
	End(ctx context.Context, agent Agent, attempt int64, refusal faults.Code, now time.Time) error
	// OpenAttempts answers the attempts that have not ended.
	OpenAttempts(ctx context.Context) ([]OpenAttempt, error)
	// AttemptRuns finds the runs with these uuids that still exist.
	AttemptRuns(ctx context.Context, tenantProjectID objectids.ProjectID, uuids []string) ([]Run, error)
	// ListSuites answers the agent's gate suites.
	ListSuites(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]releasegate.SuiteConfig, error)
}

// Scheduler runs the passes.
type Scheduler struct {
	store      Store
	starter    releasegate.Starter
	budget     evaluation.BudgetReader
	actorCheck releasegate.ActorCheck
	logger     *slog.Logger
}

// New builds the scheduler. Every dependency is required: without the actor
// check nobody would confirm that the user may still start runs. The starter
// also reads the budget, but it starts a run whose budget it cannot read. That
// is right for a person who waits, not for a run that nobody watches.
func New(store Store, starter releasegate.Starter, budget evaluation.BudgetReader, actorCheck releasegate.ActorCheck, logger *slog.Logger) (*Scheduler, error) {
	if store == nil || starter == nil || budget == nil || actorCheck == nil {
		return nil, errors.New("scheduled evaluation: a store, a run starter, a budget reader and an actor check are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{store: store, starter: starter, budget: budget, actorCheck: actorCheck, logger: logger}, nil
}

// Result counts what one pass did.
type Result struct {
	// Started agents have at least one new run; Refused agents have none.
	Started, Refused int
	// CarriedForward agents keep a score that is still fresh.
	CarriedForward int
	// Waiting agents are due, but are still edited or have no free slot.
	Waiting int
}

// Pass ends the attempts whose runs finished and starts the agents that are
// due, as far as slots are free. A failure of one agent is logged and the
// pass continues.
func (s *Scheduler) Pass(ctx context.Context) (Result, error) {
	var result Result
	now, err := s.store.Now(ctx)
	if err != nil {
		return result, err
	}
	if err := s.endFinished(ctx, now); err != nil {
		return result, err
	}
	candidates, err := s.store.Candidates(ctx, now.Add(-AttemptInterval), maxChecked)
	if err != nil {
		return result, err
	}
	versions := s.defaultVersions(ctx, candidates)
	full := false
	fullProjects := map[objectids.ProjectID]bool{}
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		found, read := versions[candidate.TenantProjectID]
		if !read {
			continue // the project's versions could not be read; logged
		}
		version, exists := found[candidate.ApplicationID]
		if !exists {
			s.observe(ctx, candidate, nil, now, now)
			continue
		}
		seen, seenSince := &Mark{VersionID: version.ID, Digest: version.Digest()}, now
		if candidate.Seen.matches(version) {
			seenSince = candidate.SeenSince
		}
		// The row must exist before the claim, which updates it.
		if !s.observe(ctx, candidate, seen, seenSince, now) {
			continue
		}
		reason, datasets := due(candidate, version, now)
		if reason == "" {
			result.CarriedForward++
			continue
		}
		editing := reason != faults.EvaluationScheduleStale && now.Sub(seenSince) < QuietPeriod
		if editing || full || fullProjects[candidate.TenantProjectID] {
			result.Waiting++
			continue
		}
		started, err := s.start(ctx, candidate, version, reason, datasets)
		switch {
		case errors.Is(err, ErrTaken):
		case errors.Is(err, ErrFull):
			full = true
			result.Waiting++
		case errors.Is(err, ErrProjectFull):
			fullProjects[candidate.TenantProjectID] = true
			result.Waiting++
		case err != nil:
			s.logger.Error("scheduled evaluation: could not attempt an agent",
				"project_id", candidate.TenantProjectID, "application_id", candidate.ApplicationID, "error", err)
		case started:
			result.Started++
		default:
			result.Refused++
		}
	}
	return result, nil
}

// due answers why the agent is due and the datasets of the suites to run, or
// "" when its scores are carried forward.
func due(candidate Candidate, version Version, now time.Time) (faults.Code, map[objectids.ObjectID]bool) {
	if candidate.Release != nil && candidate.Release.Digest() == version.Digest() {
		return "", nil
	}
	datasets := make(map[objectids.ObjectID]bool, len(candidate.Periods))
	if !candidate.Scored.matches(version) {
		for dataset := range candidate.Periods {
			datasets[dataset] = true
		}
		if candidate.Scored == nil && candidate.Release == nil {
			return faults.EvaluationScheduleNew, datasets
		}
		return faults.EvaluationScheduleChanged, datasets
	}
	var reason faults.Code
	for dataset, days := range candidate.Periods {
		scored, found := candidate.SuiteScores[dataset]
		switch {
		case !found:
			// A suite that was added later, or that was refused before.
			if reason == "" {
				reason = faults.EvaluationScheduleNew
			}
		case !scored.After(now.Add(-time.Duration(days) * 24 * time.Hour)):
			reason = faults.EvaluationScheduleStale
		default:
			continue
		}
		datasets[dataset] = true
	}
	return reason, datasets
}

// defaultVersions reads the default versions project by project. A project
// that cannot be read is logged and left out.
func (s *Scheduler) defaultVersions(ctx context.Context, candidates []Candidate) map[objectids.ProjectID]map[objectids.ApplicationID]Version {
	applications := map[objectids.ProjectID][]objectids.ApplicationID{}
	for _, candidate := range candidates {
		applications[candidate.TenantProjectID] = append(applications[candidate.TenantProjectID], candidate.ApplicationID)
	}
	versions := make(map[objectids.ProjectID]map[objectids.ApplicationID]Version, len(applications))
	for project, ids := range applications {
		found, err := s.store.DefaultVersions(ctx, project, ids)
		if err != nil {
			s.logger.Error("scheduled evaluation: could not read the default versions", "project_id", project, "error", err)
			continue
		}
		versions[project] = found
	}
	return versions
}

func (s *Scheduler) observe(ctx context.Context, candidate Candidate, seen *Mark, seenSince, now time.Time) bool {
	if err := s.store.Observe(ctx, candidate.Agent, seen, seenSince, now); err != nil {
		s.logger.Error("scheduled evaluation: could not store what the pass saw",
			"project_id", candidate.TenantProjectID, "application_id", candidate.ApplicationID, "error", err)
		return false
	}
	return true
}

// start claims the agent and starts one run per due suite. It answers whether
// a run started. The attempt is stored before the first run, so an agent whose
// start fails, or whose process stops, waits AttemptInterval like any other and
// is not tried on every pass.
func (s *Scheduler) start(ctx context.Context, candidate Candidate, version Version, reason faults.Code, datasets map[objectids.ObjectID]bool) (bool, error) {
	// Read again: a pass can be long, and the next attempt counts from here.
	now, err := s.store.Now(ctx)
	if err != nil {
		return false, err
	}
	attempt, err := s.store.Claim(ctx, candidate, reason, now)
	if err != nil {
		return false, err
	}
	started, refusal, cause := s.startRuns(ctx, candidate.Agent, attempt, version, datasets, now)
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	if refusal == faults.EvaluationScheduleStartFailed {
		// A start that failed can still have stored its run (a lost answer).
		// When that cannot be read, the attempt stays open for endFinished.
		runs, err := s.adopt(settleCtx, OpenAttempt{Agent: candidate.Agent, Attempt: attempt, StartedAt: now})
		if err != nil {
			return false, err
		}
		started = len(runs)
	}
	log := s.logger.With("project_id", candidate.TenantProjectID, "application_id", candidate.ApplicationID,
		"application_version_id", version.ID, "attempt", attempt, "reason", string(reason))
	if started > 0 {
		// The attempt stays open until its runs finish (endFinished).
		log.Info("scheduled evaluation: started", "runs", started)
		return true, nil
	}
	log.Warn("scheduled evaluation: not started", "code", string(refusal), "error", cause)
	return false, s.store.End(settleCtx, candidate.Agent, attempt, refusal, now)
}

// startRuns starts the runs of an attempt and answers how many started, and
// the refusal of the last suite that did not start, with its cause. A suite
// that cannot run does not stop the others: each score stands alone, and a
// suite with no score is due again after AttemptInterval.
func (s *Scheduler) startRuns(ctx context.Context, agent Agent, attempt int64, version Version, datasets map[objectids.ObjectID]bool, now time.Time) (int, faults.Code, error) {
	// The suites are read again, so a period that was cleared, or saved by
	// another user, counts from this attempt.
	suites, err := s.store.ListSuites(ctx, agent.TenantProjectID, agent.ApplicationID)
	if err != nil {
		return 0, faults.EvaluationScheduleStartFailed, err
	}
	actor := scheduleActor(suites)
	if actor == nil {
		return 0, faults.EvaluationScheduleActorRefused, errors.New("no user is recorded on the schedule")
	}
	allowed, err := s.actorCheck(ctx, agent.TenantProjectID, *actor)
	if err != nil {
		return 0, faults.EvaluationScheduleStartFailed, err
	}
	if !allowed {
		return 0, faults.EvaluationScheduleActorRefused, fmt.Errorf("user %s may not start evaluation runs", *actor)
	}
	started, tried := 0, 0
	refusal, cause := faults.EvaluationScheduleNotRunnable, errors.New("no scheduled suite has a dataset")
	for _, suite := range suites {
		if suite.ReevaluateEveryDays == nil || suite.DatasetMissing || !datasets[suite.DatasetID] {
			continue
		}
		if tried == releasegate.MaxSuites {
			break
		}
		runID, err := s.startRun(ctx, agent, *actor, version, suite, runUUID(agent, attempt, tried))
		tried++
		if err == nil {
			started++
			run := Run{ID: runID, DatasetID: suite.DatasetID, Version: version}
			if err = s.recordRun(ctx, agent, attempt, run, now); err == nil {
				continue
			}
			// The run executes. endFinished finds it by its id.
			err = fmt.Errorf("record run %s: %w", runID, err)
		}
		s.logger.Warn("scheduled evaluation: a suite was not started or not recorded",
			"project_id", agent.TenantProjectID, "application_id", agent.ApplicationID,
			"dataset_id", suite.DatasetID, "error", err)
		refusal, cause = refusalCode(err), err
		if refusal != faults.EvaluationScheduleNotRunnable {
			break // the budget or the store refuses the next suite too
		}
	}
	return started, refusal, cause
}

// scheduleActor answers the user who last saved a suite with a period.
func scheduleActor(suites []releasegate.SuiteConfig) *objectids.UserID {
	var newest *releasegate.SuiteConfig
	for index, suite := range suites {
		if suite.ReevaluateEveryDays != nil && (newest == nil || suite.UpdatedAt.After(newest.UpdatedAt)) {
			newest = &suites[index]
		}
	}
	if newest == nil {
		return nil
	}
	return newest.UpdatedBy
}

// runSpace is the namespace of the run ids.
var runSpace = uuid.MustParse("0b6b9c0e-6f0b-4d53-9b6e-3f8a5b4c4162")

// runUUID is the id of the n-th run of an attempt. It is made from the
// attempt, so a process that finds an open attempt finds its runs too, and the
// primary key refuses a second copy of a run.
func runUUID(agent Agent, attempt int64, n int) string {
	return uuid.NewSHA1(runSpace, fmt.Appendf(nil, "%s:%s:%d:%d",
		agent.TenantProjectID, agent.ApplicationID, attempt, n)).String()
}

// adopt reads the runs of an attempt and records the ones that it does not
// name yet.
func (s *Scheduler) adopt(ctx context.Context, attempt OpenAttempt) ([]Run, error) {
	uuids := make([]string, releasegate.MaxSuites)
	for n := range uuids {
		uuids[n] = runUUID(attempt.Agent, attempt.Attempt, n)
	}
	runs, err := s.store.AttemptRuns(ctx, attempt.TenantProjectID, uuids)
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		if slices.Contains(attempt.RunIDs, run.ID) {
			continue
		}
		if err := s.store.RecordRun(ctx, attempt.Agent, attempt.Attempt, run, attempt.StartedAt); err != nil {
			return nil, err
		}
	}
	return runs, nil
}

func (s *Scheduler) recordRun(ctx context.Context, agent Agent, attempt int64, run Run, now time.Time) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	return s.store.RecordRun(recordCtx, agent, attempt, run, now)
}

// startRun starts one run through the starter that the run route and the
// release gate use, so the budget check and the run bounds are the same. The
// definition is frozen: an edit after this moment changes nothing in the run.
func (s *Scheduler) startRun(ctx context.Context, agent Agent, actorID objectids.UserID, version Version, suite releasegate.SuiteConfig, runUUID string) (objectids.ObjectID, error) {
	project := agent.TenantProjectID.String()
	exhausted, err := s.budget.ProjectBudgetExhausted(ctx, project)
	if err != nil {
		return objectids.ObjectID{}, fmt.Errorf("read the project's budget: %w", err)
	}
	if exhausted {
		return objectids.ObjectID{}, errBudget
	}
	application, versionID, actor := agent.ApplicationID, version.ID, actorID
	input := evaluation.RunStartInput{
		DatasetID: suite.DatasetID.String(), ApplicationID: new(application),
		ApplicationVersionID: new(versionID), DimensionIDs: suite.DimensionIDs(),
		TriggerType: evaluation.RunTriggerOfflineBatch, RunID: runUUID,
	}
	input.Normalize()
	if err := input.Validate(); err != nil {
		return objectids.ObjectID{}, err
	}
	run, err := s.starter.Start(ctx, project, input, &actor,
		&evaluation.SnapshotAgent{Instructions: version.Instructions, ModelName: version.ModelName})
	if err != nil {
		return objectids.ObjectID{}, err
	}
	return objectids.ParseObjectID(run.ID)
}

// errBudget is a project whose enforced budget is used up.
var errBudget error = &apierr.APIError{Status: http.StatusPaymentRequired, Code: "payment_required",
	Message: evaluation.BudgetExhaustedMessage}

// refusalCode maps a refused run start to its registered code.
func refusalCode(err error) faults.Code {
	var fault *faults.Error
	if errors.As(err, &fault) && evaluation.IsPairRefusal(fault) {
		return faults.EvaluationScheduleNotRunnable
	}
	var refused *apierr.APIError
	if !errors.As(err, &refused) {
		return faults.EvaluationScheduleStartFailed
	}
	switch {
	case refused.Status == http.StatusPaymentRequired:
		return faults.EvaluationScheduleBudgetExhausted
	case refused.Status < http.StatusInternalServerError, refused.Status == http.StatusNotImplemented:
		return faults.EvaluationScheduleNotRunnable
	}
	return faults.EvaluationScheduleStartFailed
}

// endFinished frees the slots of the attempts whose runs are terminal, and of
// those whose process stopped before it recorded a run.
func (s *Scheduler) endFinished(ctx context.Context, now time.Time) error {
	open, err := s.store.OpenAttempts(ctx)
	if err != nil {
		return err
	}
	for _, attempt := range open {
		runs, err := s.adopt(ctx, attempt)
		if err != nil {
			s.logger.Error("scheduled evaluation: could not read the runs of an attempt",
				"project_id", attempt.TenantProjectID, "application_id", attempt.ApplicationID, "error", err)
			continue
		}
		if slices.ContainsFunc(runs, func(run Run) bool { return run.Unfinished }) {
			continue
		}
		var refusal faults.Code
		if len(runs) == 0 && len(attempt.RunIDs) == 0 {
			if now.Sub(attempt.StartedAt) < startTimeout {
				continue
			}
			refusal = faults.EvaluationScheduleInterrupted
		}
		if err := s.store.End(ctx, attempt.Agent, attempt.Attempt, refusal, now); err != nil {
			return err
		}
	}
	return nil
}
