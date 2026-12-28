package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

// RunReadEvent is what the audit of a run's read names: ids and codes, never
// content (ADR-0040 A1.7).
type RunReadEvent struct {
	ProjectID objectids.ProjectID
	RunID     objectids.ObjectID
	Actor     objectids.UserID
	ConsentID objectids.ObjectID
	Mode      string
}

// TurnViewEvent is what the audit of a person opening a cited turn names.
type TurnViewEvent struct {
	ProjectID        objectids.ProjectID
	RunID            objectids.ObjectID
	Viewer           objectids.UserID
	ConversationUUID string
}

// Auditor records the reads of real chat turns. A run reads nothing unless its
// read event was written first.
type Auditor interface {
	RunRead(ctx context.Context, event RunReadEvent) error
	TurnViewed(ctx context.Context, event TurnViewEvent) error
}

// EvidenceStore is where the sweeper erases chat-derived text.
type EvidenceStore interface {
	// Projects lists the projects that hold monitoring results.
	Projects(ctx context.Context) ([]objectids.ProjectID, error)
	// EraseText erases the rationale of every result of the project that no
	// legal hold covers, except the results of runs made under the consent
	// keepConsentID (0 keeps none), and returns how many rows it erased. A
	// result of an older consent is chat-derived text that the project took
	// back: a consent granted again does not bring it back.
	EraseText(ctx context.Context, projectID objectids.ProjectID, keepConsentID objectids.ObjectID) (int, error)
	// DeleteOlderThan deletes the results created before the cutoff that no
	// legal hold covers, and returns how many rows it deleted.
	DeleteOlderThan(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time) (int, error)
}

// RetentionPolicies is the retention policy of the monitoring_evidence class.
type RetentionPolicies interface {
	PlatformPolicy(ctx context.Context, class retention.DataClass) (retention.Policy, error)
	ProjectOverrides(ctx context.Context, class retention.DataClass) (map[objectids.ProjectID]retention.Policy, error)
}

// SweepResult is what a pass did, in counts.
type SweepResult struct {
	Projects int
	Erased   int
	Expired  int
	// Skipped is the projects whose consent could not be read: nothing is
	// erased on a failed read (the next pass tries again), and nothing is read
	// either, because the run path fails closed on the same error.
	Skipped int
}

// EvidenceSweeper erases the chat-derived text that monitoring kept, when its
// reason to keep it is gone (ADR-0040 A1.7): the consent was withdrawn or the
// platform switch went off, and the age sweep. It runs every few minutes, so a
// withdrawal is erased within the hour; what a legal hold covers is kept and
// erased by the pass after the hold is released, since every pass asks again.
type EvidenceSweeper struct {
	gate     *Gate
	store    EvidenceStore
	policies RetentionPolicies
	paused   func(context.Context) (bool, error)
	drain    func(context.Context) (int, error)
	now      func() time.Time
	log      *slog.Logger
}

// NewEvidenceSweeper returns a sweeper.
func NewEvidenceSweeper(gate *Gate, store EvidenceStore, policies RetentionPolicies, log *slog.Logger) (*EvidenceSweeper, error) {
	if gate == nil || store == nil || policies == nil {
		return nil, errors.New("agent monitoring: a sweeper needs a gate, a store and a retention policy")
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &EvidenceSweeper{gate: gate, store: store, policies: policies, now: time.Now, log: log}, nil
}

// WithPause makes a pass in a maintenance window do nothing. Erasure is not a
// start of work, but it deletes, and every deleting loop here waits for a
// window to end.
func (s *EvidenceSweeper) WithPause(paused func(context.Context) (bool, error)) *EvidenceSweeper {
	s.paused = paused
	return s
}

// WithDrain makes every pass also write the audit events of withdrawals that
// could not be appended with the withdrawal.
func (s *EvidenceSweeper) WithDrain(drain func(context.Context) (int, error)) *EvidenceSweeper {
	s.drain = drain
	return s
}

// Pass makes one pass over the projects.
func (s *EvidenceSweeper) Pass(ctx context.Context) (SweepResult, error) {
	var result SweepResult
	if s.paused != nil {
		paused, err := s.paused(ctx)
		if err != nil || paused {
			return result, err
		}
	}
	if s.drain != nil {
		if _, err := s.drain(ctx); err != nil {
			s.log.Warn("monitoring evidence sweep: a withdrawal's audit event is still pending", "err", err)
		}
	}
	platform, err := s.policies.PlatformPolicy(ctx, retention.ClassMonitoringEvidence)
	if err != nil {
		return result, err
	}
	overrides, err := s.policies.ProjectOverrides(ctx, retention.ClassMonitoringEvidence)
	if err != nil {
		return result, err
	}
	projects, err := s.store.Projects(ctx)
	if err != nil {
		return result, err
	}
	for _, project := range projects {
		result.Projects++
		consent, _, err := s.gate.Open(ctx, project)
		switch {
		case err != nil:
			result.Skipped++
			s.log.Warn("monitoring evidence sweep: the consent could not be read", "project", project)
		default:
			// With no consent that allows reading, all text goes. With one,
			// the text of runs made under an earlier consent still goes: a
			// consent withdrawn and granted again between two passes took that
			// text back, and nothing else would ever erase it.
			var keep objectids.ObjectID
			if consent.Allows() == nil {
				keep = consent.ID
			}
			erased, err := s.store.EraseText(ctx, project, keep)
			if err != nil {
				return result, err
			}
			result.Erased += erased
		}
		var override *retention.Policy
		if o, ok := overrides[project]; ok {
			override = &o
		}
		if days := retention.Effective(platform, override); days != nil {
			cutoff := s.now().UTC().Add(-time.Duration(*days) * 24 * time.Hour)
			expired, err := s.store.DeleteOlderThan(ctx, project, cutoff)
			if err != nil {
				return result, err
			}
			result.Expired += expired
		}
	}
	return result, nil
}
