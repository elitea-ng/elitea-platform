package repos

// Stopping an agent covers its runs as a sub-agent too (ADR-0041 decision 1).
// The orchestrator's capability index, search and describe leave a stopped
// agent out, and a launch of one is refused at the moment of the launch, with
// the live state of the kill switch (safety.Gate) and the admission fence.

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
)

// SuspensionChecker is the kill switch's live check: *safety.Gate.
type SuspensionChecker interface {
	Check(ctx context.Context, subject safety.Subject) error
	Active(ctx context.Context) ([]safety.Suspension, error)
}

// WithSuspensionGate makes the repository refuse the launch of a suspended
// agent and leave it out of the capability index, search and describe. A nil
// gate leaves the repository as it was.
func (r *OrchestratorCapabilitiesRepository) WithSuspensionGate(gate SuspensionChecker) *OrchestratorCapabilitiesRepository {
	if r != nil && gate != nil {
		r.suspensions = gate
	}
	return r
}

// suspendedLaunchOutcome is the refusal a launch answers for a suspended
// agent. It names no scope, no key and no reason.
func suspendedLaunchOutcome(suspended *safety.SuspendedError) agentexecutionapp.AdmitDelegatedLaunchOutcome {
	return agentexecutionapp.AdmitDelegatedLaunchOutcome{
		Admitted:       false,
		RefusalCode:    suspended.Code(),
		RefusalMessage: safety.ChildRefusalMessage,
	}
}

// checkLaunchSuspension is the gate's check before the launch transaction.
// A refusal is the outcome; a state that cannot be read is an error, so the
// launch fails closed.
func (r *OrchestratorCapabilitiesRepository) checkLaunchSuspension(
	ctx context.Context, subject safety.Subject,
) (*agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	if r.suspensions == nil {
		return nil, nil
	}
	err := r.suspensions.Check(ctx, subject)
	if suspended, ok := safety.AsSuspended(err); ok {
		outcome := suspendedLaunchOutcome(suspended)
		return &outcome, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check the suspensions before a delegated launch: %w", err)
	}
	return nil, nil
}

// fenceLaunch is the launch's half of the admission fence: the first
// statement of the launch transaction, as for a root run. It answers the
// refusal of a suspension written since the gate's snapshot.
func (r *OrchestratorCapabilitiesRepository) fenceLaunch(
	ctx context.Context, tx sqlExecutor, subject safety.Subject,
) (*agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	if r.suspensions == nil {
		return nil, nil
	}
	err := fenceSuspendedAdmission(safety.WithAdmissionSubject(ctx, subject), tx)
	if suspended, ok := safety.AsSuspended(err); ok {
		outcome := suspendedLaunchOutcome(suspended)
		return &outcome, nil
	}
	return nil, err
}

// withoutSuspended leaves the stopped agents and pipelines out of entries.
// Skills and toolkits stay. When the state cannot be read the list is
// refused, never shown whole.
func (r *OrchestratorCapabilitiesRepository) withoutSuspended(
	ctx context.Context, projectID objectids.ProjectID, entries []agentexecutionapp.CapabilityEntry,
) ([]agentexecutionapp.CapabilityEntry, error) {
	if r.suspensions == nil || len(entries) == 0 {
		return entries, nil
	}
	active, err := r.suspensions.Active(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the suspensions for the capability list: %w", err)
	}
	if len(active) == 0 {
		return entries, nil
	}
	kept := make([]agentexecutionapp.CapabilityEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Kind == "agent" || entry.Kind == "pipeline" {
			subject := safety.Subject{ProjectID: projectID, ApplicationID: objectids.ApplicationID(entry.ID)}
			if suspended := safety.CheckSnapshot(active, subject); suspended != nil {
				continue
			}
		}
		kept = append(kept, entry)
	}
	return kept, nil
}

// stoppedApplications is withoutSuspended for a statement: whether the whole
// project is stopped, or else the ids of its stopped agents and pipelines.
func (r *OrchestratorCapabilitiesRepository) stoppedApplications(
	ctx context.Context, projectID objectids.ProjectID,
) (all bool, ids []string, err error) {
	return stoppedApplications(ctx, r.suspensions, projectID)
}

func stoppedApplications(
	ctx context.Context, suspensions SuspensionChecker, projectID objectids.ProjectID,
) (all bool, ids []string, err error) {
	ids = []string{}
	if suspensions == nil {
		return false, ids, nil
	}
	active, err := suspensions.Active(ctx)
	if err != nil {
		return false, nil, fmt.Errorf("read the suspensions for the capability search: %w", err)
	}
	if safety.CheckSnapshot(active, safety.Subject{ProjectID: projectID}) != nil {
		return true, ids, nil
	}
	for _, suspension := range active {
		id := suspension.Target.ApplicationID
		if id.Valid() && safety.CheckSnapshot(active, safety.Subject{ProjectID: projectID, ApplicationID: id}) != nil {
			ids = append(ids, id.String())
		}
	}
	return false, ids, nil
}

// describeSuspended is the uniform "not found" of a describe of a stopped
// agent or pipeline.
func (r *OrchestratorCapabilitiesRepository) describeSuspended(
	ctx context.Context, req agentexecutionapp.DescribeCapabilityRequest,
) error {
	if r.suspensions == nil || (req.Kind != "agent" && req.Kind != "pipeline") {
		return nil
	}
	err := r.suspensions.Check(ctx, safety.Subject{
		ProjectID: req.ProjectID, ApplicationID: objectids.ApplicationID(req.ID),
	})
	if _, ok := safety.AsSuspended(err); ok {
		return agentexecutionapp.ErrCapabilityNotFound
	}
	if err != nil && !errors.Is(err, safety.ErrExecutionSuspended) {
		return fmt.Errorf("check the suspensions for a capability description: %w", err)
	}
	return nil
}

// launchNestedAgents is the agent a launch starts and the saved agents
// attached below it, for the run's record (execution_nested_agents). ok is
// false when the tree is larger than the record keeps.
func launchNestedAgents(
	ctx context.Context, source applicationcomposition.Source, root applicationcomposition.Identity,
) (applications []objectids.ApplicationID, ok bool, err error) {
	below, complete, err := applicationcomposition.Descendants(ctx, source, root)
	if err != nil || !complete {
		return nil, false, err
	}
	return append([]objectids.ApplicationID{root.ApplicationID}, below...), true, nil
}
