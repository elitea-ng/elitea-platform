package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"time"
)

// Target is one watched agent a pass looks at: the project, the agent, its
// mode and the user who last saved its row (the actor of the model calls,
// ADR-0040 A1.8).
type Target struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	Mode          string
	Actor         objectids.UserID
	// Fallbacks are the other people who saved the project's watch list, newest
	// save first: the people the run may act for when Actor may no longer open
	// the agent. The rule that picked Actor picked them.
	Fallbacks []objectids.UserID
}

// Roster lists every watched agent of every project.
type Roster interface {
	Targets(ctx context.Context) ([]Target, error)
}

// Plan is what a run of an agent needs: the version it measures and the
// dimensions with their targets (the agent's release-gate suites, else the
// platform health-check dimensions, A1.6).
type Plan struct {
	VersionID  objectids.ApplicationVersionID
	Dimensions []RunDimension
}

// ErrNoPlan reports an agent with no version or no dimension to score on. The
// agent stays watched and is not evaluated.
var ErrNoPlan = errors.New("agent monitoring: the agent has no version or no dimension to score")

// LastRun is the newest monitoring run of an agent in one mode.
type LastRun struct {
	ID        objectids.ObjectID
	VersionID objectids.ApplicationVersionID
	StartedAt time.Time
}

// Planner resolves what a run needs and when the last one was.
type Planner interface {
	Plan(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (Plan, error)
	// LastRun returns the newest run of the agent in the mode, or nil.
	LastRun(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string) (*LastRun, error)
}

// ActorCheck answers whether the user may still run evaluations and manage
// monitoring in the project. It is asked again on every start, scheduled or
// by hand: a person who lost access neither runs nor is billed.
type ActorCheck func(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (bool, error)

// HiddenAgents answers which of the project's watched agents a person may not
// open, because a folder denies them access (the folder access rule of the
// rest of the platform). One call answers for every agent of the project, so a
// pass asks once per project and person, not once per agent. A project with no
// folder access projection hides nothing.
type HiddenAgents func(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (map[objectids.ApplicationID]bool, error)

// folderKey is one person in one project.
type folderKey struct {
	project objectids.ProjectID
	user    objectids.UserID
}

// folderAccess remembers the answers of one pass or one Run now.
type folderAccess struct {
	hidden HiddenAgents
	seen   map[folderKey]map[objectids.ApplicationID]bool
}

func (f *folderAccess) canOpen(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, applicationID objectids.ApplicationID) (bool, error) {
	key := folderKey{project: projectID, user: userID}
	set, ok := f.seen[key]
	if !ok {
		var err error
		if set, err = f.hidden(ctx, projectID, userID); err != nil {
			return false, err
		}
		f.seen[key] = set
	}
	return !set[applicationID], nil
}

// PassResult is what a pass did, in counts.
type PassResult struct {
	Looked    int
	Started   int
	NotRun    int
	Paused    bool
	SwitchOff bool
}

// Scheduler starts the monitoring runs that are due (A1.8). It starts nothing
// while the platform switch is off, and every start it makes goes through
// Runner.Run, which checks the project's consent again before any read.
type Scheduler struct {
	gate    *Gate
	roster  Roster
	planner Planner
	runner  *Runner
	actor   ActorCheck
	hidden  HiddenAgents
	reason  func(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, reason string) error
	paused  func(context.Context) (bool, error)
	now     func() time.Time
	log     *slog.Logger
	// Settle ends the Live runs whose evaluation run is over, per project.
	settle func(ctx context.Context, projectID objectids.ProjectID) (int, error)
}

// WithLiveSettle makes a pass settle the Live runs of every project it saw.
func (s *Scheduler) WithLiveSettle(settle func(ctx context.Context, projectID objectids.ProjectID) (int, error)) *Scheduler {
	s.settle = settle
	return s
}

// NewScheduler returns a scheduler. Every dependency is required: a scheduler
// without an actor check, a folder check or a gate would start runs nobody vouched for.
func NewScheduler(gate *Gate, roster Roster, planner Planner, runner *Runner, actor ActorCheck,
	hidden HiddenAgents, reason func(context.Context, objectids.ProjectID, objectids.ApplicationID, string) error, log *slog.Logger) (*Scheduler, error) {
	if gate == nil || roster == nil || planner == nil || runner == nil || actor == nil || hidden == nil || reason == nil {
		return nil, errors.New("agent monitoring: a scheduler needs a gate, a roster, a planner, a runner, an actor check, a folder check and a reason store")
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Scheduler{gate: gate, roster: roster, planner: planner, runner: runner, actor: actor, hidden: hidden, reason: reason, now: time.Now, log: log}, nil
}

// WithPause makes a pass in a maintenance window start nothing, and an
// unreadable switch fail the pass (fail closed).
func (s *Scheduler) WithPause(paused func(context.Context) (bool, error)) *Scheduler {
	s.paused = paused
	return s
}

// Pass starts the due runs.
func (s *Scheduler) Pass(ctx context.Context) (PassResult, error) {
	var result PassResult
	if s.paused != nil {
		paused, err := s.paused(ctx)
		if err != nil {
			return result, err
		}
		if paused {
			result.Paused = true
			return result, nil
		}
	}
	targets, err := s.roster.Targets(ctx)
	if err != nil {
		return result, err
	}
	settled := map[objectids.ProjectID]bool{}
	folders := s.newFolderAccess()
	for _, target := range targets {
		if !settled[target.ProjectID] {
			settled[target.ProjectID] = true
			s.settleProject(ctx, target.ProjectID)
		}
		// The switch is read for every target, not once per pass: turning it
		// off stops the very next start. A History agent is then not started at
		// all. A Hybrid agent is, and falls to Live with platform_disabled; a
		// Live agent reads no chat and is unaffected.
		if _, platform, err := s.gate.Open(ctx, target.ProjectID); (err != nil || !platform.Enabled) && target.Mode == ModeHistory {
			result.SwitchOff = true
			continue
		}
		result.Looked++
		started, err := s.start(ctx, folders, target, TriggerScheduled)
		if err != nil {
			s.log.Warn("agent monitoring: a start failed", "project", target.ProjectID, "agent", target.ApplicationID, "err", err)
			continue
		}
		if started {
			result.Started++
		} else {
			result.NotRun++
		}
	}
	return result, nil
}

// RunNow starts one run for a person who pressed Run now. The person is the
// actor: they must hold the permissions, and the judge calls are charged to the
// project on their behalf. A due check does not apply.
func (s *Scheduler) RunNow(ctx context.Context, target Target) (Result, error) {
	// A run whose server died would answer "in progress" for ever: end it first.
	s.settleProject(ctx, target.ProjectID)
	return s.runPlanned(ctx, s.newFolderAccess(), target, TriggerOnDemand, nil)
}

// settleProject ends the runs of the project that nothing will finish: Live
// runs whose evaluation run is over, and History runs abandoned by a server that
// died. A failure is logged and tried again at the next pass.
func (s *Scheduler) settleProject(ctx context.Context, projectID objectids.ProjectID) {
	if s.settle != nil {
		if _, err := s.settle(ctx, projectID); err != nil {
			s.log.Warn("agent monitoring: settling Live runs failed", "project", projectID, "err", err)
		}
	}
	if _, err := s.runner.SettleAbandoned(ctx, projectID); err != nil {
		s.log.Warn("agent monitoring: settling abandoned runs failed", "project", projectID, "err", err)
	}
}

func (s *Scheduler) due(ctx context.Context, target Target, plan Plan, last *LastRun) (bool, error) {
	if last == nil {
		return true, nil
	}
	_, platform, err := s.gate.Open(ctx, target.ProjectID)
	if err != nil {
		return false, err
	}
	days := max(platform.ReevaluateDays, 1)
	return last.VersionID != plan.VersionID || !s.now().Before(last.StartedAt.Add(time.Duration(days)*24*time.Hour)), nil
}

// start runs one target if it is due. It reports whether a run was made or a
// fall back to Live was started. The decision records the newest run it saw, so
// that a run another server made in the meantime stops this start.
func (s *Scheduler) start(ctx context.Context, folders *folderAccess, target Target, trigger string) (bool, error) {
	plan, err := s.planner.Plan(ctx, target.ProjectID, target.ApplicationID)
	if errors.Is(err, ErrNoPlan) {
		return false, s.reason(ctx, target.ProjectID, target.ApplicationID, ReasonNoLiveSource)
	}
	if err != nil {
		return false, err
	}
	last, err := s.planner.LastRun(ctx, target.ProjectID, target.ApplicationID, target.Mode)
	if err != nil {
		return false, err
	}
	due, err := s.due(ctx, target, plan, last)
	if err != nil || !due {
		return false, err
	}
	// The nil GUID is "no run seen": any run that is there now is newer.
	var seen objectids.ObjectID
	if last != nil {
		seen = last.ID
	}
	result, err := s.runPlanned(ctx, folders, target, trigger, &seen)
	if err != nil {
		return false, err
	}
	return result.NotEvaluated == "" && result.Status != RunRunning, nil
}

func (s *Scheduler) newFolderAccess() *folderAccess {
	return &folderAccess{hidden: s.hidden, seen: map[folderKey]map[objectids.ApplicationID]bool{}}
}

// eligibleActor is the person a run starting now acts for: the target's actor
// when they may still run evaluations and open the agent's folder, else the
// next person of the target's fallbacks (the rule that chose the actor chose
// them) who may. Zero means nobody may. It is decided at every start, because
// the actor was chosen when the roster was read and a folder can deny access
// at any time after that.
func (s *Scheduler) eligibleActor(ctx context.Context, folders *folderAccess, target Target) (objectids.UserID, error) {
	candidates := append([]objectids.UserID{target.Actor}, target.Fallbacks...)
	for _, candidate := range candidates {
		if !candidate.Valid() {
			continue
		}
		allowed, err := s.actor(ctx, target.ProjectID, candidate)
		if err != nil {
			return objectids.UserID{}, err
		}
		if !allowed {
			continue
		}
		open, err := folders.canOpen(ctx, target.ProjectID, candidate, target.ApplicationID)
		if err != nil {
			return objectids.UserID{}, err
		}
		if open {
			return candidate, nil
		}
	}
	return objectids.UserID{}, nil
}

func (s *Scheduler) runPlanned(ctx context.Context, folders *folderAccess, target Target, trigger string, after *objectids.ObjectID) (Result, error) {
	actor, err := s.eligibleActor(ctx, folders, target)
	if err != nil {
		return Result{}, err
	}
	target.Actor = actor
	if actor.IsZero() {
		if err := s.reason(ctx, target.ProjectID, target.ApplicationID, ReasonActorLostAccess); err != nil {
			return Result{}, err
		}
		return notEvaluated(ReasonActorLostAccess), nil
	}
	plan, err := s.planner.Plan(ctx, target.ProjectID, target.ApplicationID)
	if errors.Is(err, ErrNoPlan) {
		if err := s.reason(ctx, target.ProjectID, target.ApplicationID, ReasonNoLiveSource); err != nil {
			return Result{}, err
		}
		return notEvaluated(ReasonNoLiveSource), nil
	}
	if err != nil {
		return Result{}, err
	}
	if target.Mode == ModeLive {
		return s.live(ctx, target, plan, trigger, after)
	}
	return s.runner.Run(ctx, RunRequest{
		ProjectID: target.ProjectID, ApplicationID: target.ApplicationID, VersionID: plan.VersionID,
		Mode: target.Mode, Trigger: trigger, Actor: target.Actor, Dimensions: plan.Dimensions, AfterRunID: after,
	})
}

// live starts the Live run of an agent in Live mode. Without a Live source the
// agent is not evaluated with no_live_source, which says so honestly.
func (s *Scheduler) live(ctx context.Context, target Target, plan Plan, trigger string, after *objectids.ObjectID) (Result, error) {
	started, err := s.runner.StartLive(ctx, RunRequest{
		ProjectID: target.ProjectID, ApplicationID: target.ApplicationID, VersionID: plan.VersionID,
		Mode: ModeLive, Trigger: trigger, Actor: target.Actor, Dimensions: plan.Dimensions, AfterRunID: after,
	}, "")
	if err != nil {
		return Result{}, err
	}
	reason := ""
	if !started {
		reason = ReasonNoLiveSource
	}
	if err := s.reason(ctx, target.ProjectID, target.ApplicationID, reason); err != nil {
		return Result{}, err
	}
	if !started {
		return notEvaluated(ReasonNoLiveSource), nil
	}
	return Result{Fallback: "live"}, nil
}
