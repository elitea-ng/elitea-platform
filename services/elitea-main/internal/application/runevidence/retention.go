package runevidence

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

// The retention routines (libs/go/routines registry rows), one per data
// class, both in elitea-main because only elitea-main holds the object store
// (the reason conversationretention gives).
const (
	ContentRoutineID = "main.step_content_retention"
	RecordRoutineID  = "main.step_record_retention"
	// AnchorRoutineID anchors the runs whose settlement asked for it, every
	// minute, off the settlement path.
	AnchorRoutineID = "main.run_step_anchor"
)

// Retention defaults bounding one pass.
const (
	DefaultRetentionBatch      = 200
	DefaultRetentionMaxPerPass = 5000
	DefaultPurgeBatch          = 200
	DefaultAnchorBatch         = 500
	// DefaultOrphanAge is how old a content journal entry must be before
	// its object counts as orphaned: well past any persist's retries.
	DefaultOrphanAge   = time.Hour
	defaultPassTimeout = 30 * time.Minute
)

// PolicyConversationDeleted is the content expiry policy of a step whose
// conversation was deleted.
const PolicyConversationDeleted = "conversation_deleted"

// ExpiryPolicy names a retention expiry: "retention.<class>:<days>d".
func ExpiryPolicy(class retention.DataClass, days int) string {
	return "retention." + string(class) + ":" + strconv.Itoa(days) + "d"
}

// Purge is one step whose expired content objects are still stored.
type Purge struct {
	ID   int64
	Keys []string
}

// Policies is where a pass reads the policy (repos.RetentionPolicyRepo).
type Policies interface {
	PlatformPolicy(ctx context.Context, class retention.DataClass) (retention.Policy, error)
	ProjectOverrides(ctx context.Context, class retention.DataClass) (map[int64]retention.Policy, error)
}

// RetentionStore is the run_steps side of the sweeps (repos.RunSteps).
type RetentionStore interface {
	// EvidenceProjects lists the projects that have runs, in id order.
	EvidenceProjects(ctx context.Context) ([]int64, error)
	// ExpireContent marks up to limit of the project's steps recorded
	// before cutoff whose content is stored and that no active legal hold
	// covers as expired under policy (row first). It returns how many.
	ExpireContent(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time, policy string, limit int) (int, error)
	// HeldContent counts the project's steps a hold keeps past cutoff.
	HeldContent(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time) (int64, error)
	// ClaimPurges returns up to limit steps with expired content whose
	// objects are still stored.
	ClaimPurges(ctx context.Context, limit int) ([]Purge, error)
	// CompletePurges clears the object keys of purged steps.
	CompletePurges(ctx context.Context, ids []int64) error
	// ExpiredRuns returns up to limit runs of the project whose last step is
	// before cutoff, that no active legal hold covers and that the export
	// does not wait for (wait).
	ExpiredRuns(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time, wait ExportWait, limit int) ([]string, error)
	// HeldRuns counts the project's runs a hold keeps past cutoff.
	HeldRuns(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time) (int64, error)
	// ExpireRunContent marks every stored content side of the run expired
	// under policy (row first, before the run's rows are deleted).
	ExpireRunContent(ctx context.Context, runID, policy string) error
	// DeleteRun deletes the run's head and steps when it is still expired,
	// unheld, not waited for by the export (wait) and holds no stored content
	// object. deleted is false otherwise. Steps an enabled sink in wait had
	// not received are recorded, per sink, in the expiry loss table in the
	// same transaction.
	DeleteRun(ctx context.Context, runID string, cutoff time.Time, wait ExportWait) (deleted bool, err error)
	// AnchorPending anchors up to limit settled runs (latest generation
	// terminal) whose head moved since the last anchor: the backstop for a
	// settlement whose anchor request was missed.
	AnchorPending(ctx context.Context, limit int) (int, error)
	// AnchorRequested anchors up to limit runs whose settlement asked for it.
	AnchorRequested(ctx context.Context, limit int) (int, error)
	// PurgeOrphanContent deletes, through remove, the objects of up to limit
	// content journal entries older than olderThan that no step row names,
	// then the entries. It returns how many entries it took and how many
	// objects it deleted.
	PurgeOrphanContent(ctx context.Context, olderThan time.Time, limit int, remove func(context.Context, []string) error) (claimed, deleted int, err error)
}

// AgentMemoryStore is the agent memory side of the step_record sweep
// (repos.AgentMemory, ADR-0042, issue 1658): the run data of a deleted agent
// includes what the agent remembered.
type AgentMemoryStore interface {
	// PurgeDeletedAgents deletes the memory of up to limit agents of the
	// project that were deleted before cutoff and that no active legal hold
	// covers, one audit event per agent. It returns how many agents.
	PurgeDeletedAgents(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time, limit int) (int, error)
	// BackfillDeletedAgents records up to limit agents deleted before the
	// orphan record existed, with a full scan of the project's memory. It
	// answers how many it recorded (limit means more may remain).
	BackfillDeletedAgents(ctx context.Context, projectID objectids.ProjectID, limit int) (int, error)
}

// SandboxStateStore is the sandbox side of the step_record sweep
// (repos.SandboxRunState, #2241): the Rust worker's per-run rows in the
// AgentState database follow the run retention window.
type SandboxStateStore interface {
	// PurgeSettledRuns deletes the dispatch journal and failure-detail rows of
	// up to limit runs of the project with no sandbox activity since cutoff,
	// except the runs in held (an active legal hold covers them). It returns
	// how many runs.
	PurgeSettledRuns(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time, held []string, limit int) (int, error)
}

// DeletedProjectApprovalPurger is the approval-ledger side of the
// step_record sweep (repos.RunSteps, issue 2484): a project deletion keeps
// the ledger rows a legal hold covers, and this deletes them once no active
// hold covers them any more. The store implements it; a store that does not
// leaves it off.
type DeletedProjectApprovalPurger interface {
	PurgeDeletedProjectApprovals(ctx context.Context, limit int) (int, error)
}

// ReleasedApprovalActorEraser erases from the approval ledger deleted
// people whose erasure a `user` legal hold deferred, once the last such
// hold is released (repos.RunSteps, issue 2484).
type ReleasedApprovalActorEraser interface {
	EraseReleasedApprovalActors(ctx context.Context, limit int) (int, error)
}

// HeldRunLister names the runs of a project older than cutoff that an active
// legal hold covers (repos.RunSteps). The sandbox purge needs it: the
// AgentState database cannot see holds, so without it the purge does not run.
type HeldRunLister interface {
	HeldRunIDs(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time) ([]string, error)
}

// memoryBackfillEvery is how often the full-scan backfill runs per project:
// the hourly purge is driven by the orphan rows a delete records, and only
// agents deleted before that record existed need the scan.
const memoryBackfillEvery = 24 * time.Hour

// Gate reports whether a maintenance window is open. An error stops the pass.
type Gate func(ctx context.Context) (bool, error)

// ExportWait is how the SIEM export holds an expired run back (ADR-0058
// "Expiry before export", E4.9, issue 2396). A run is held while an
// ENABLED record of a sink in Sinks has a run_steps position behind one of
// its steps, but only until its last step is older than Until: after that
// it is deleted, and the steps each such sink had not received are counted
// in elitea_runtime.audit_export_expiry_losses in the delete's transaction
// (elitea-main raises platform.export_degraded from that row). A disabled
// or deleted sink record never holds. A zero Until holds without limit.
type ExportWait struct {
	// Sinks names the audit export sinks that export run_steps now
	// (auditexport.Config.RunStepsSinks); only their cursors hold.
	Sinks []string
	// Until is the step record cutoff minus the export grace.
	Until time.Time
}

// RetentionConfig bounds one pass. Zero fields take the defaults.
type RetentionConfig struct {
	BatchSize  int
	MaxPerPass int
	PurgeBatch int
	// OrphanAge is how old a content journal entry is before its object is
	// an orphan (DefaultOrphanAge).
	OrphanAge time.Duration
	// ExportSinks names the audit export sinks that export run_steps now
	// (auditexport.Config.RunStepsSinks); only their cursors hold a run's
	// deletion.
	ExportSinks []string
	// ExportGrace is how long past its expiry a run waits for an enabled
	// export sink that has not received it (auditexport.Config.ExpiryGrace,
	// main.auditExport.expiryGrace). Zero waits without limit.
	ExportGrace time.Duration
	Meter       metric.Meter
}

// RetentionStats is what one pass did.
type RetentionStats struct {
	Suppressed  bool
	Projects    int
	Expired     int64
	Purged      int64
	DeletedRuns int64
	SkippedHold int64
	Anchored    int64
	Orphans     int64
	// MemoryAgents is how many deleted agents' memory the pass cleared.
	MemoryAgents int64
	// SandboxRuns is how many runs' sandbox rows the pass cleared.
	SandboxRuns int64
	// ApprovalRows is how many approval ledger rows of deleted projects,
	// kept by a hold that is released now, the pass deleted.
	ApprovalRows int64
	// ApprovalErased is how many approval ledger rows of deleted people,
	// whose erasure a released user hold deferred, the pass erased.
	ApprovalErased int64
	Errors         int64
	Truncated      bool
}

// Sweeper enforces step_content (Content) and step_record (Records).
type Sweeper struct {
	policies Policies
	store    RetentionStore
	content  ContentStore
	gate     Gate
	cfg      RetentionConfig
	logger   *slog.Logger
	now      func() time.Time

	// memory purges a deleted agent's memory in the step_record pass; nil
	// when no store is composed.
	memory AgentMemoryStore
	// sandbox clears the worker's per-run sandbox rows in the step_record
	// pass; nil when the AgentState database is not composed.
	sandbox SandboxStateStore
	// backfilled is when each project's memory backfill last finished.
	backfilled map[int64]time.Time

	expired     metric.Int64Counter
	purged      metric.Int64Counter
	deletedRuns metric.Int64Counter
	skippedHold metric.Int64Counter
	errors      metric.Int64Counter
	anchored    metric.Int64Counter
	orphans     metric.Int64Counter
}

// NewSweeper builds both sweeps. content may be nil when no object store is
// composed: nothing is stored, so a purge only clears keys.
func NewSweeper(policies Policies, store RetentionStore, content ContentStore, gate Gate, cfg RetentionConfig, logger *slog.Logger) (*Sweeper, error) {
	if policies == nil || store == nil || gate == nil {
		return nil, errors.New("run evidence retention: policies, store and gate are required")
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultRetentionBatch
	}
	if cfg.MaxPerPass <= 0 {
		cfg.MaxPerPass = DefaultRetentionMaxPerPass
	}
	if cfg.PurgeBatch <= 0 {
		cfg.PurgeBatch = DefaultPurgeBatch
	}
	if cfg.OrphanAge <= 0 {
		cfg.OrphanAge = DefaultOrphanAge
	}
	if cfg.Meter == nil {
		cfg.Meter = otel.Meter("elitea-main")
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Sweeper{policies: policies, store: store, content: content, gate: gate, cfg: cfg, logger: logger, now: time.Now}
	var err error
	for _, instrument := range []struct {
		target *metric.Int64Counter
		name   string
		help   string
	}{
		{&s.expired, "retention.step_content.expired", "Step content sides marked expired by the retention sweeps, by class."},
		{&s.purged, "retention.step_content.purged", "Steps whose expired content objects were deleted."},
		{&s.deletedRuns, "retention.step_record.deleted_runs", "Runs whose step records the retention sweep deleted."},
		{&s.skippedHold, "retention.steps.skipped_hold", "Expired steps or runs kept because a legal hold covers them, by class."},
		{&s.errors, "retention.steps.errors", "Step retention failures, by class and stage."},
		{&s.anchored, "run_steps.anchored", "Run step chains anchored into the security audit chain."},
		{&s.orphans, "retention.step_content.orphans", "Step content objects deleted because no step row names them."},
	} {
		if *instrument.target, err = cfg.Meter.Int64Counter(instrument.name, metric.WithDescription(instrument.help)); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// WithAgentMemory makes the step_record pass also delete the memory of an
// agent deleted longer ago than the project's step_record maximum (issue
// 1658). A nil store leaves it off.
func (s *Sweeper) WithAgentMemory(store AgentMemoryStore) *Sweeper {
	s.memory = store
	return s
}

// WithSandboxState makes the step_record pass also delete the sandbox rows of
// runs idle past the project's step_record maximum (#2241). A nil store leaves
// it off.
func (s *Sweeper) WithSandboxState(store SandboxStateStore) *Sweeper {
	s.sandbox = store
	return s
}

// sweepDeletedProjectApprovals deletes the released approval ledger rows of
// deleted projects, within its own bound (MaxPerPass) like the memory purge.
// It does not depend on the project's step_record maximum: the project is
// gone, and only the hold kept the rows.
func (s *Sweeper) sweepDeletedProjectApprovals(ctx context.Context, stats *RetentionStats) {
	purger, ok := s.store.(DeletedProjectApprovalPurger)
	if !ok {
		return
	}
	deleted, err := purger.PurgeDeletedProjectApprovals(ctx, s.cfg.MaxPerPass)
	stats.ApprovalRows += int64(deleted)
	if err != nil {
		s.fail(ctx, stats, attribute.String("class", string(retention.ClassStepRecord)), "approval_ledger", 0, err)
	}
	if eraser, ok := s.store.(ReleasedApprovalActorEraser); ok {
		erased, err := eraser.EraseReleasedApprovalActors(ctx, s.cfg.MaxPerPass)
		stats.ApprovalErased += int64(erased)
		if err != nil {
			s.fail(ctx, stats, attribute.String("class", string(retention.ClassStepRecord)), "approval_ledger_erasure", 0, err)
		}
	}
}

// sweepSandboxState clears, per project, the sandbox rows of runs past the
// step_record cutoff, within its own budget like the memory purge.
func (s *Sweeper) sweepSandboxState(ctx context.Context, maxima map[int64]int, stats *RetentionStats) {
	if s.sandbox == nil {
		return
	}
	holds, ok := s.store.(HeldRunLister)
	if !ok {
		return
	}
	class := attribute.String("class", string(retention.ClassStepRecord))
	now := s.now().UTC()
	budget := s.cfg.MaxPerPass
	for _, projectID := range sortedKeys(maxima) {
		cutoff := now.Add(-time.Duration(maxima[projectID]) * 24 * time.Hour)
		held, err := holds.HeldRunIDs(ctx, objectids.ProjectIDFromInt64(projectID), cutoff)
		if err != nil {
			s.fail(ctx, stats, class, "sandbox_state", objectids.ProjectIDFromInt64(projectID), err)
			continue
		}
		for budget > 0 && ctx.Err() == nil {
			limit := min(s.cfg.BatchSize, budget)
			cleared, err := s.sandbox.PurgeSettledRuns(ctx, objectids.ProjectIDFromInt64(projectID), cutoff, held, limit)
			budget -= cleared
			stats.SandboxRuns += int64(cleared)
			if err != nil {
				s.fail(ctx, stats, class, "sandbox_state", objectids.ProjectIDFromInt64(projectID), err)
				break
			}
			if cleared < limit {
				break
			}
		}
	}
}

// sweepAgentMemory deletes, per project, the memory of agents deleted before
// the project's step_record cutoff, within its own budget: it does not
// depend on how far the run-record pass got. The full-scan backfill of
// agents deleted before the orphan record runs once a day per project (and
// at the first pass after a start), bounded by the batch size; a batch that
// came back full is repeated on the next pass.
func (s *Sweeper) sweepAgentMemory(ctx context.Context, maxima map[int64]int, stats *RetentionStats) {
	if s.memory == nil {
		return
	}
	class := attribute.String("class", string(retention.ClassStepRecord))
	now := s.now().UTC()
	budget := s.cfg.MaxPerPass
	for _, projectID := range sortedKeys(maxima) {
		if ctx.Err() != nil || budget <= 0 {
			return
		}
		if last, ok := s.backfilled[projectID]; !ok || now.Sub(last) >= memoryBackfillEvery {
			recorded, err := s.memory.BackfillDeletedAgents(ctx, objectids.ProjectIDFromInt64(projectID), s.cfg.BatchSize)
			if err != nil {
				s.fail(ctx, stats, class, "agent_memory", objectids.ProjectIDFromInt64(projectID), err)
			} else if recorded < s.cfg.BatchSize {
				if s.backfilled == nil {
					s.backfilled = map[int64]time.Time{}
				}
				s.backfilled[projectID] = now
			}
		}
		cutoff := now.Add(-time.Duration(maxima[projectID]) * 24 * time.Hour)
		cleared, err := s.memory.PurgeDeletedAgents(ctx, objectids.ProjectIDFromInt64(projectID), cutoff, min(s.cfg.BatchSize, budget))
		budget -= cleared
		stats.MemoryAgents += int64(cleared)
		if err != nil {
			s.fail(ctx, stats, class, "agent_memory", objectids.ProjectIDFromInt64(projectID), err)
		}
	}
}

// ContentPass is the step_content routine's pass.
func (s *Sweeper) ContentPass(ctx context.Context) (string, error) {
	return s.pass(ctx, retention.ClassStepContent, s.SweepContent)
}

// AnchorPass is main.run_step_anchor's pass: it anchors up to
// DefaultAnchorBatch runs whose settlement asked for it. It pauses in
// maintenance like the sweeps.
func (s *Sweeper) AnchorPass(ctx context.Context) (string, error) {
	paused, err := s.paused(ctx)
	if err != nil {
		s.errors.Add(ctx, 1, metric.WithAttributes(attribute.String("stage", "anchor")))
		return routines.OutcomeError, err
	}
	if paused {
		return routines.OutcomeMaintenance, nil
	}
	n, err := s.store.AnchorRequested(ctx, DefaultAnchorBatch)
	s.anchored.Add(ctx, int64(n))
	if err != nil {
		s.errors.Add(ctx, 1, metric.WithAttributes(attribute.String("stage", "anchor")))
		s.logger.Error("run step anchor: pass failed", "anchored", n, "err", err)
		return routines.OutcomeError, err
	}
	return routines.OutcomeOK, nil
}

// RecordPass is the step_record routine's pass.
func (s *Sweeper) RecordPass(ctx context.Context) (string, error) {
	return s.pass(ctx, retention.ClassStepRecord, s.SweepRecords)
}

func (s *Sweeper) pass(ctx context.Context, class retention.DataClass, sweep func(context.Context) (RetentionStats, error)) (string, error) {
	passCtx, cancel := context.WithTimeout(ctx, defaultPassTimeout)
	defer cancel()
	stats, err := sweep(passCtx)
	if err != nil {
		s.errors.Add(ctx, 1, metric.WithAttributes(attribute.String("class", string(class)), attribute.String("stage", "pass")))
		s.logger.Error("step retention: pass failed", "class", class, "err", err)
		return routines.OutcomeError, err
	}
	if stats.Suppressed {
		s.logger.Info("step retention: maintenance mode is active; not sweeping", "class", class)
		return routines.OutcomeMaintenance, nil
	}
	s.logger.Info("step retention: pass complete", "class", class, "projects", stats.Projects,
		"expired", stats.Expired, "purged", stats.Purged, "deleted_runs", stats.DeletedRuns,
		"skipped_hold", stats.SkippedHold, "anchored", stats.Anchored, "memory_agents", stats.MemoryAgents, "sandbox_runs", stats.SandboxRuns, "approval_rows", stats.ApprovalRows, "approval_erased", stats.ApprovalErased, "errors", stats.Errors, "truncated", stats.Truncated)
	return routines.OutcomeOK, nil
}

// projectMaxima resolves each project's effective maximum for class; nil
// when nothing can expire.
func (s *Sweeper) projectMaxima(ctx context.Context, class retention.DataClass) (map[int64]int, error) {
	platform, err := s.policies.PlatformPolicy(ctx, class)
	if err != nil {
		return nil, fmt.Errorf("read %s policy: %w", class, err)
	}
	var overrides map[int64]retention.Policy
	if platform.AllowProjectOverride {
		if overrides, err = s.policies.ProjectOverrides(ctx, class); err != nil {
			return nil, fmt.Errorf("read %s overrides: %w", class, err)
		}
	}
	var projects []int64
	if platform.MaxAgeDays == nil {
		for id := range overrides {
			projects = append(projects, id)
		}
		slices.Sort(projects)
	} else if projects, err = s.store.EvidenceProjects(ctx); err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	maxima := make(map[int64]int, len(projects))
	for _, id := range projects {
		var override *retention.Policy
		if o, ok := overrides[id]; ok {
			override = &o
		}
		if days := retention.Effective(platform, override); days != nil {
			maxima[id] = *days
		}
	}
	return maxima, nil
}

func (s *Sweeper) paused(ctx context.Context) (bool, error) {
	paused, err := s.gate(ctx)
	if err != nil {
		return false, fmt.Errorf("maintenance switch unreadable, not deleting: %w", err)
	}
	return paused, nil
}

// SweepContent expires stored content past the step_content maximum (rows
// first), then deletes the objects of every expired side, including those a
// conversation deletion or the step_record sweep expired.
func (s *Sweeper) SweepContent(ctx context.Context) (RetentionStats, error) {
	var stats RetentionStats
	if paused, err := s.paused(ctx); err != nil || paused {
		stats.Suppressed = paused
		return stats, err
	}
	maxima, err := s.projectMaxima(ctx, retention.ClassStepContent)
	if err != nil {
		return stats, err
	}
	class := attribute.String("class", string(retention.ClassStepContent))
	now := s.now().UTC()
	budget := s.cfg.MaxPerPass
	for _, projectID := range sortedKeys(maxima) {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		days := maxima[projectID]
		stats.Projects++
		cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
		if held, err := s.store.HeldContent(ctx, objectids.ProjectIDFromInt64(projectID), cutoff); err == nil {
			stats.SkippedHold += held
			s.skippedHold.Add(ctx, held, metric.WithAttributes(class))
		} else {
			s.fail(ctx, &stats, class, "select", objectids.ProjectIDFromInt64(projectID), err)
		}
		for budget > 0 {
			limit := min(s.cfg.BatchSize, budget)
			n, err := s.store.ExpireContent(ctx, objectids.ProjectIDFromInt64(projectID), cutoff, ExpiryPolicy(retention.ClassStepContent, days), limit)
			if err != nil {
				s.fail(ctx, &stats, class, "expire", objectids.ProjectIDFromInt64(projectID), err)
				break
			}
			budget -= n
			stats.Expired += int64(n)
			s.expired.Add(ctx, int64(n), metric.WithAttributes(class))
			if n < limit {
				break
			}
		}
		if budget <= 0 {
			stats.Truncated = true
			break
		}
	}
	if err := s.drain(ctx, &stats); err != nil {
		return stats, err
	}
	return stats, s.purgeOrphans(ctx, &stats)
}

// purgeOrphans deletes the objects of content journal entries older than
// OrphanAge that no step row names (a persist that never landed), within
// the pass's budget.
func (s *Sweeper) purgeOrphans(ctx context.Context, stats *RetentionStats) error {
	var remove func(context.Context, []string) error
	if s.content != nil {
		remove = s.content.Delete
	}
	olderThan := s.now().Add(-s.cfg.OrphanAge)
	for budget := s.cfg.MaxPerPass; budget > 0; {
		limit := min(s.cfg.PurgeBatch, budget)
		claimed, deleted, err := s.store.PurgeOrphanContent(ctx, olderThan, limit, remove)
		if err != nil {
			return fmt.Errorf("purge orphan content: %w", err)
		}
		stats.Orphans += int64(deleted)
		s.orphans.Add(ctx, int64(deleted))
		budget -= claimed
		if claimed < limit {
			return nil
		}
	}
	return nil
}

// SweepRecords anchors pending runs, then deletes whole runs past the
// step_record maximum: their content first (expired, then purged), then the
// rows, so no object outlives its row.
func (s *Sweeper) SweepRecords(ctx context.Context) (RetentionStats, error) {
	var stats RetentionStats
	if paused, err := s.paused(ctx); err != nil || paused {
		stats.Suppressed = paused
		return stats, err
	}
	class := attribute.String("class", string(retention.ClassStepRecord))
	if anchored, err := s.store.AnchorPending(ctx, DefaultAnchorBatch); err != nil {
		s.fail(ctx, &stats, class, "anchor", 0, err)
	} else {
		stats.Anchored = int64(anchored)
	}
	maxima, err := s.projectMaxima(ctx, retention.ClassStepRecord)
	if err != nil {
		return stats, err
	}
	// A deleted agent's memory is purged first and within its own bound, so a
	// run-record pass that truncates, fails or is cancelled does not starve
	// it; the stats it counted are returned either way.
	s.sweepAgentMemory(ctx, maxima, &stats)
	s.sweepSandboxState(ctx, maxima, &stats)
	s.sweepDeletedProjectApprovals(ctx, &stats)
	now := s.now().UTC()
	budget := s.cfg.MaxPerPass
	for _, projectID := range sortedKeys(maxima) {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		days := maxima[projectID]
		stats.Projects++
		cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
		wait := ExportWait{Sinks: s.cfg.ExportSinks}
		if s.cfg.ExportGrace > 0 {
			wait.Until = cutoff.Add(-s.cfg.ExportGrace)
		}
		if held, err := s.store.HeldRuns(ctx, objectids.ProjectIDFromInt64(projectID), cutoff); err == nil {
			stats.SkippedHold += held
			s.skippedHold.Add(ctx, held, metric.WithAttributes(class))
		} else {
			s.fail(ctx, &stats, class, "select", objectids.ProjectIDFromInt64(projectID), err)
		}
		for budget > 0 {
			limit := min(s.cfg.BatchSize, budget)
			runs, err := s.store.ExpiredRuns(ctx, objectids.ProjectIDFromInt64(projectID), cutoff, wait, limit)
			if err != nil {
				s.fail(ctx, &stats, class, "select", objectids.ProjectIDFromInt64(projectID), err)
				break
			}
			budget -= len(runs)
			expired := make([]string, 0, len(runs))
			for _, runID := range runs {
				if err := s.store.ExpireRunContent(ctx, runID, ExpiryPolicy(retention.ClassStepRecord, days)); err != nil {
					s.fail(ctx, &stats, class, "expire", objectids.ProjectIDFromInt64(projectID), err)
					continue
				}
				expired = append(expired, runID)
			}
			if err := s.drain(ctx, &stats); err != nil {
				s.fail(ctx, &stats, class, "purge", objectids.ProjectIDFromInt64(projectID), err)
				break
			}
			progressed := false
			for _, runID := range expired {
				deleted, err := s.store.DeleteRun(ctx, runID, cutoff, wait)
				if err != nil {
					s.fail(ctx, &stats, class, "delete", objectids.ProjectIDFromInt64(projectID), err)
					continue
				}
				if deleted {
					progressed = true
					stats.DeletedRuns++
					s.deletedRuns.Add(ctx, 1)
				}
			}
			if len(runs) < limit || !progressed {
				break
			}
		}
		if budget <= 0 {
			stats.Truncated = true
			break
		}
	}
	return stats, nil
}

// drain deletes the objects of expired content and clears their keys. A
// failed object delete leaves the key, and the next pass retries.
func (s *Sweeper) drain(ctx context.Context, stats *RetentionStats) error {
	for {
		claimed, err := s.store.ClaimPurges(ctx, s.cfg.PurgeBatch)
		if err != nil {
			return fmt.Errorf("claim content purges: %w", err)
		}
		if len(claimed) == 0 {
			return nil
		}
		var done []int64
		for _, purge := range claimed {
			if s.content != nil && len(purge.Keys) > 0 {
				if err := s.content.Delete(ctx, purge.Keys); err != nil {
					stats.Errors++
					s.errors.Add(ctx, 1, metric.WithAttributes(attribute.String("stage", "purge")))
					s.logger.Error("step retention: content delete failed", "step_row", purge.ID, "err", err)
					continue
				}
			}
			done = append(done, purge.ID)
		}
		if err := s.store.CompletePurges(ctx, done); err != nil {
			return fmt.Errorf("complete content purges: %w", err)
		}
		stats.Purged += int64(len(done))
		s.purged.Add(ctx, int64(len(done)))
		if len(done) < len(claimed) || len(claimed) < s.cfg.PurgeBatch {
			// A failure stays for the next pass rather than spinning here.
			return nil
		}
	}
}

func (s *Sweeper) fail(ctx context.Context, stats *RetentionStats, class attribute.KeyValue, stage string, projectID objectids.ProjectID, err error) {
	stats.Errors++
	s.errors.Add(ctx, 1, metric.WithAttributes(class, attribute.String("stage", stage)))
	s.logger.Error("step retention: "+stage+" failed", "class", class.Value.AsString(), "project_id", projectID, "err", err)
}

func sortedKeys(m map[int64]int) []int64 {
	keys := make([]int64, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
