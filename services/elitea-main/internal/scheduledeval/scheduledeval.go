// Package scheduledeval keeps the default version of an agent scored without
// a person starting a run (issue 4162).
//
// The release gate's scheduled re-evaluation (internal/releasegate) measures
// the published release and is evidence for certification. This package
// measures the default version, published or not. It writes no gate, so its
// score cannot change a verdict, a certification or a publish.
//
// An agent takes part when at least one of its gate suites has a
// re-evaluation period, and only those suites run. A pass starts an agent
// whose default version has no scheduled score (new), changed since that
// score (changed), or was scored longer ago than the shortest period
// (stale). Every other score is carried forward. So is a default version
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
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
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
	ID           int64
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

// Mark is a version and its digest at a point in time.
type Mark struct {
	VersionID int64
	Digest    [sha256.Size]byte
	At        time.Time
}

func (m *Mark) matches(version Version) bool {
	return m != nil && m.VersionID == version.ID && m.Digest == version.Digest()
}

// Agent names an agent of a project.
type Agent struct {
	TenantProjectID int64
	ApplicationID   int64
}

// Candidate is an agent that takes part and may be attempted again.
type Candidate struct {
	Agent
	// Days is the shortest period of the agent's suites.
	Days int
	// ActorID is the user who last saved a suite with a period.
	ActorID *int64
	// Attempt is the number of attempts so far: what a claim must still find.
	Attempt int64
	// Seen is the version last seen and since when; Scored the version last
	// scored and when. Nil when there is none.
	Seen, Scored *Mark
	// Release is the published release's definition, or nil.
	Release *Version
}

// OpenAttempt is an attempt that has not ended.
type OpenAttempt struct {
	Agent
	Attempt   int64
	StartedAt time.Time
	RunIDs    []int64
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
	// Candidates answers the agents that take part and whose last attempt
	// ended and is not newer than attemptedBefore: the ones checked longest
	// ago, in the order in which they get the free slots. Every project's
	// first agent comes before any project's second one, and the project that
	// was served longest ago comes first.
	Candidates(ctx context.Context, attemptedBefore time.Time, limit int) ([]Candidate, error)
	// DefaultVersions answers the default version of each agent that still
	// exists.
	DefaultVersions(ctx context.Context, tenantProjectID int64, applicationIDs []int64) (map[int64]Version, error)
	// Observe stores that the pass looked at the agent, and the version it
	// saw (nil when the agent does not exist).
	Observe(ctx context.Context, agent Agent, seen *Mark, now time.Time) error
	// Claim starts an attempt if candidate.Attempt is still the last one and
	// a slot is free. It answers the new attempt, or ErrTaken, ErrFull or
	// ErrProjectFull.
	Claim(ctx context.Context, candidate Candidate, reason faults.Code, now time.Time) (int64, error)
	// RecordRun adds a run to the attempt and records the version as scored.
	RecordRun(ctx context.Context, agent Agent, attempt, runID int64, scored Mark) error
	// End ends the attempt. refusal is empty when it started a run.
	End(ctx context.Context, agent Agent, attempt int64, refusal faults.Code, now time.Time) error
	// OpenAttempts answers the attempts that have not ended.
	OpenAttempts(ctx context.Context) ([]OpenAttempt, error)
	// UnfinishedRuns counts the runs that are not terminal. A deleted run, or
	// one of a deleted project, is finished.
	UnfinishedRuns(ctx context.Context, tenantProjectID int64, runIDs []int64) (int, error)
	// ListSuites answers the agent's gate suites.
	ListSuites(ctx context.Context, tenantProjectID, applicationID int64) ([]releasegate.SuiteConfig, error)
}

// Scheduler runs the passes.
type Scheduler struct {
	store      Store
	starter    releasegate.Starter
	actorCheck releasegate.ActorCheck
	logger     *slog.Logger
	now        func() time.Time
}

// New builds the scheduler. Every dependency is required: without the actor
// check nobody would confirm that the user may still start runs.
func New(store Store, starter releasegate.Starter, actorCheck releasegate.ActorCheck, logger *slog.Logger) (*Scheduler, error) {
	if store == nil || starter == nil || actorCheck == nil {
		return nil, errors.New("scheduled evaluation: a store, a run starter and an actor check are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{store: store, starter: starter, actorCheck: actorCheck, logger: logger, now: time.Now}, nil
}

// WithClock replaces time.Now, for tests.
func (s *Scheduler) WithClock(now func() time.Time) *Scheduler {
	s.now = now
	return s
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
	if err := s.endFinished(ctx); err != nil {
		return result, err
	}
	candidates, err := s.store.Candidates(ctx, s.now().Add(-AttemptInterval), maxChecked)
	if err != nil {
		return result, err
	}
	versions := s.defaultVersions(ctx, candidates)
	full := false
	fullProjects := map[int64]bool{}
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
			s.observe(ctx, candidate, nil)
			continue
		}
		now := s.now()
		seen := &Mark{VersionID: version.ID, Digest: version.Digest(), At: now}
		if candidate.Seen.matches(version) {
			seen.At = candidate.Seen.At
		}
		// The row must exist before the claim, which updates it.
		if !s.observe(ctx, candidate, seen) {
			continue
		}
		reason := dueReason(candidate, version, now)
		if reason == "" {
			result.CarriedForward++
			continue
		}
		editing := reason != faults.EvaluationScheduleStale && now.Sub(seen.At) < QuietPeriod
		if editing || full || fullProjects[candidate.TenantProjectID] {
			result.Waiting++
			continue
		}
		started, err := s.start(ctx, candidate, version, reason)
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

// dueReason answers why the agent is due, or "" when its score is carried
// forward.
func dueReason(candidate Candidate, version Version, now time.Time) faults.Code {
	if candidate.Release != nil && candidate.Release.Digest() == version.Digest() {
		return ""
	}
	switch {
	case candidate.Scored == nil && candidate.Release == nil:
		return faults.EvaluationScheduleNew
	case !candidate.Scored.matches(version):
		return faults.EvaluationScheduleChanged
	case !candidate.Scored.At.After(now.AddDate(0, 0, -candidate.Days)):
		return faults.EvaluationScheduleStale
	}
	return ""
}

// defaultVersions reads the default versions project by project. A project
// that cannot be read is logged and left out.
func (s *Scheduler) defaultVersions(ctx context.Context, candidates []Candidate) map[int64]map[int64]Version {
	applications := map[int64][]int64{}
	for _, candidate := range candidates {
		applications[candidate.TenantProjectID] = append(applications[candidate.TenantProjectID], candidate.ApplicationID)
	}
	versions := make(map[int64]map[int64]Version, len(applications))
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

func (s *Scheduler) observe(ctx context.Context, candidate Candidate, seen *Mark) bool {
	if err := s.store.Observe(ctx, candidate.Agent, seen, s.now()); err != nil {
		s.logger.Error("scheduled evaluation: could not store what the pass saw",
			"project_id", candidate.TenantProjectID, "application_id", candidate.ApplicationID, "error", err)
		return false
	}
	return true
}

// start claims the agent and starts one run per scheduled suite. It answers
// whether a run started. The attempt is stored before the first run, so an
// agent whose start fails, or whose process stops, waits AttemptInterval like
// any other and is not tried on every pass.
func (s *Scheduler) start(ctx context.Context, candidate Candidate, version Version, reason faults.Code) (bool, error) {
	attempt, err := s.store.Claim(ctx, candidate, reason, s.now())
	if err != nil {
		return false, err
	}
	started, refusal, cause := s.startRuns(ctx, candidate, attempt, version)
	log := s.logger.With("project_id", candidate.TenantProjectID, "application_id", candidate.ApplicationID,
		"application_version_id", version.ID, "attempt", attempt, "reason", string(reason))
	if started > 0 {
		// The attempt stays open until its runs finish (endFinished).
		log.Info("scheduled evaluation: started", "runs", started)
		return true, nil
	}
	log.Warn("scheduled evaluation: not started", "code", string(refusal), "error", cause)
	endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	return false, s.store.End(endCtx, candidate.Agent, attempt, refusal, s.now())
}

// startRuns starts the runs of an attempt and answers how many started. With
// none, it answers the refusal and its cause. A suite that cannot run does
// not stop the others: each score stands alone.
func (s *Scheduler) startRuns(ctx context.Context, candidate Candidate, attempt int64, version Version) (int, faults.Code, error) {
	if candidate.ActorID == nil {
		return 0, faults.EvaluationScheduleActorRefused, errors.New("no user is recorded on the schedule")
	}
	allowed, err := s.actorCheck(ctx, candidate.TenantProjectID, *candidate.ActorID)
	if err != nil {
		return 0, faults.EvaluationScheduleStartFailed, err
	}
	if !allowed {
		return 0, faults.EvaluationScheduleActorRefused, fmt.Errorf("user %d may not start evaluation runs", *candidate.ActorID)
	}
	suites, err := s.store.ListSuites(ctx, candidate.TenantProjectID, candidate.ApplicationID)
	if err != nil {
		return 0, faults.EvaluationScheduleStartFailed, err
	}
	started := 0
	refusal, cause := faults.EvaluationScheduleNotRunnable, errors.New("no scheduled suite has a dataset")
	for _, suite := range suites {
		if suite.ReevaluateEveryDays == nil || suite.DatasetMissing {
			continue
		}
		runID, err := s.startRun(ctx, candidate, version, suite)
		if err == nil {
			started++
			err = s.recordRun(ctx, candidate.Agent, attempt, runID, version)
			if err != nil {
				// The run executes, but the attempt does not name it. Starting
				// more runs that nobody can count would break the bounds.
				return started, "", s.logSuite(candidate, suite, err)
			}
			continue
		}
		cause = s.logSuite(candidate, suite, err)
		refusal = refusalCode(err)
		if refusal != faults.EvaluationScheduleNotRunnable {
			break // the budget or the store refuses the next suite too
		}
	}
	return started, refusal, cause
}

func (s *Scheduler) logSuite(candidate Candidate, suite releasegate.SuiteConfig, err error) error {
	s.logger.Warn("scheduled evaluation: a suite was not started or not recorded",
		"project_id", candidate.TenantProjectID, "application_id", candidate.ApplicationID,
		"dataset_id", suite.DatasetID, "error", err)
	return err
}

func (s *Scheduler) recordRun(ctx context.Context, agent Agent, attempt, runID int64, version Version) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	return s.store.RecordRun(recordCtx, agent, attempt, runID,
		Mark{VersionID: version.ID, Digest: version.Digest(), At: s.now()})
}

// startRun starts one run through the starter that the run route and the
// release gate use, so the budget check and the run bounds are the same. The
// definition is frozen: an edit after this moment changes nothing in the run.
func (s *Scheduler) startRun(ctx context.Context, candidate Candidate, version Version, suite releasegate.SuiteConfig) (int64, error) {
	application, versionID, actor := int(candidate.ApplicationID), int(version.ID), int(*candidate.ActorID)
	input := evaluation.RunStartInput{
		DatasetID: strconv.FormatInt(suite.DatasetID, 10), ApplicationID: &application,
		ApplicationVersionID: &versionID, DimensionIDs: suite.DimensionIDs(),
		TriggerType: evaluation.RunTriggerOfflineBatch,
	}
	input.Normalize()
	if err := input.Validate(); err != nil {
		return 0, err
	}
	run, err := s.starter.Start(ctx, strconv.FormatInt(candidate.TenantProjectID, 10), input, &actor,
		&evaluation.SnapshotAgent{Instructions: version.Instructions, ModelName: version.ModelName})
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(run.ID, 10, 64)
}

// refusalCode maps a refused run start to its registered code.
func refusalCode(err error) faults.Code {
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
func (s *Scheduler) endFinished(ctx context.Context) error {
	open, err := s.store.OpenAttempts(ctx)
	if err != nil {
		return err
	}
	for _, attempt := range open {
		var refusal faults.Code
		if len(attempt.RunIDs) == 0 {
			if s.now().Sub(attempt.StartedAt) < startTimeout {
				continue
			}
			refusal = faults.EvaluationScheduleInterrupted
		} else {
			unfinished, err := s.store.UnfinishedRuns(ctx, attempt.TenantProjectID, attempt.RunIDs)
			if err != nil {
				s.logger.Error("scheduled evaluation: could not read the runs of an attempt",
					"project_id", attempt.TenantProjectID, "application_id", attempt.ApplicationID, "error", err)
				continue
			}
			if unfinished > 0 {
				continue
			}
		}
		if err := s.store.End(ctx, attempt.Agent, attempt.Attempt, refusal, s.now()); err != nil {
			return err
		}
	}
	return nil
}
