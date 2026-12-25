package indexschedule

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	indexingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate/runmandatetest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/mandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
)

type scheduleMandatesStub map[string]string

func (stub scheduleMandatesStub) IndexScheduleMandate(_ context.Context, _ objectids.ProjectID, _ objectids.ToolkitID, indexName string) (string, error) {
	return stub[indexName], nil
}

// contextStarter records the context the admission runs in.
type contextStarter struct {
	*scheduledStarterStub
	authority securitycontext.RunAuthority
	found     bool
}

func (starter *contextStarter) StartScheduledIndexData(
	ctx context.Context, request indexingapp.ScheduledStartRequest,
) (indexingapp.StartOutcome, error) {
	starter.authority, starter.found = securitycontext.RunAuthorityFrom(ctx)
	return starter.scheduledStarterStub.StartScheduledIndexData(ctx, request)
}

func governedExecutor(t *testing.T, attached string) (*CurrentExecutor, *currentExecutorDependencies, *contextStarter, *runmandatetest.Store) {
	t.Helper()
	candidate := scheduledExecutorCandidate(objectids.UserID{})
	executor, dependencies := validCurrentExecutor(t, candidate)
	starter := &contextStarter{scheduledStarterStub: dependencies.start}
	executor.start = starter
	store := runmandatetest.New()
	store.PutBinding("binding-1", candidate.ProjectID, objectids.ApplicationVersionID{})
	store.PutMandate("auto", candidate.ProjectID, mandate.KindAutonomous, "binding-1", objectids.UserID{})
	executor.WithMandates(scheduleMandatesStub{"docs": attached}, store.Service())
	return executor, dependencies, starter, store
}

func TestGovernedIndexScheduleNeverIssuesTheProjectToken(t *testing.T) {
	executor, dependencies, starter, _ := governedExecutor(t, "auto")
	outcome, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "index-schedule-v1:governed")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Disposition != ExecutionAdmitted || dependencies.start.calls != 1 {
		t.Fatalf("outcome=%+v start calls=%d", outcome, dependencies.start.calls)
	}
	// A governed run never asks for the project-system identity.
	if dependencies.system.calls != 0 {
		t.Fatalf("CheckProjectSystemIdentity called %d times on a governed run", dependencies.system.calls)
	}
	if !starter.found || starter.authority.MandateID != "auto" || !starter.authority.SubjectUserID.IsZero() {
		t.Fatalf("admission context authority=%+v found=%v", starter.authority, starter.found)
	}
}

func TestGovernedIndexScheduleWithoutAMandateIsRefused(t *testing.T) {
	executor, dependencies, _, store := governedExecutor(t, "")
	outcome, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "index-schedule-v1:none")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Disposition != ExecutionInitializationFailed ||
		!strings.HasPrefix(outcome.SafeReason, runmandate.CodeMandateRequired+":") {
		t.Fatalf("outcome=%+v", outcome)
	}
	if dependencies.start.calls != 0 || dependencies.system.calls != 0 || dependencies.settings.calls != nil {
		t.Fatalf("a refused occurrence reached start=%d system=%d settings=%d",
			dependencies.start.calls, dependencies.system.calls, len(dependencies.settings.calls))
	}
	refusals := store.Refusals()
	if len(refusals) != 1 || refusals[0].Code != runmandate.CodeMandateRequired ||
		refusals[0].Target.Origin != runmandate.OriginIndexSchedule || refusals[0].Target.ResourceID != objectids.ToolkitIDFromTestNumber(7).String()+":docs" {
		t.Fatalf("refusals=%+v", refusals)
	}
}

func TestGovernedIndexScheduleRevokedMandateIsRefused(t *testing.T) {
	executor, dependencies, _, store := governedExecutor(t, "auto")
	store.Update("auto", func(m *mandate.Mandate) { m.State = mandate.StateRevoked })
	outcome, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "index-schedule-v1:revoked")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Disposition != ExecutionInitializationFailed ||
		!strings.HasPrefix(outcome.SafeReason, runmandate.CodeMandateNotUsable+":") ||
		dependencies.start.calls != 0 || dependencies.system.calls != 0 {
		t.Fatalf("outcome=%+v start=%d system=%d", outcome, dependencies.start.calls, dependencies.system.calls)
	}
}

func TestWithMandatesNeedsBoth(t *testing.T) {
	executor, dependencies := validCurrentExecutor(t, scheduledExecutorCandidate(objectids.UserID{}))
	executor.WithMandates(scheduleMandatesStub{}, nil)
	if _, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "k"); err != nil {
		t.Fatal(err)
	}
	if dependencies.system.calls != 1 {
		t.Fatalf("an ungoverned executor must keep the system identity check, calls=%d", dependencies.system.calls)
	}
}

type fixedIndexMode profile.Mode

func (m fixedIndexMode) Resolve(context.Context) profile.Resolution {
	return profile.Resolution{Mode: profile.Mode(m), RevisionID: "r1"}
}

func modeExecutor(t *testing.T, mode profile.Mode, attached string) (*CurrentExecutor, *currentExecutorDependencies, *contextStarter, *runmandatetest.Store) {
	t.Helper()
	candidate := scheduledExecutorCandidate(objectids.UserID{})
	executor, dependencies := validCurrentExecutor(t, candidate)
	starter := &contextStarter{scheduledStarterStub: dependencies.start}
	executor.start = starter
	store := runmandatetest.New()
	store.PutBinding("binding-1", candidate.ProjectID, objectids.ApplicationVersionID{})
	store.PutMandate("auto", candidate.ProjectID, mandate.KindAutonomous, "binding-1", objectids.UserID{})
	executor.WithMandates(scheduleMandatesStub{"docs": attached}, store.ServiceWithModes(fixedIndexMode(mode)))
	return executor, dependencies, starter, store
}

// In Off and Audit only an index schedule with no mandate takes the legacy
// path: the project system identity, and no run authority.
func TestIndexScheduleWithoutAMandateIsLegacyInOffAndAuditOnly(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			executor, dependencies, starter, store := modeExecutor(t, mode, "")
			outcome, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "index-schedule-v1:legacy")
			if err != nil {
				t.Fatal(err)
			}
			if outcome.Disposition != ExecutionAdmitted || dependencies.start.calls != 1 || dependencies.system.calls != 1 {
				t.Fatalf("outcome=%+v start=%d system=%d", outcome, dependencies.start.calls, dependencies.system.calls)
			}
			if starter.found {
				t.Fatalf("a legacy run carried an authority: %+v", starter.authority)
			}
			if len(store.Refusals()) != 0 {
				t.Fatalf("refusals = %+v", store.Refusals())
			}
		})
	}
}

// A valid mandate is a stop check only in Off and Audit: its authority is not
// used and the project identity path is the legacy one.
func TestIndexScheduleMandateGrantsNothingInOffAndAuditOnly(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			executor, dependencies, starter, _ := modeExecutor(t, mode, "auto")
			outcome, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "index-schedule-v1:valid")
			if err != nil || outcome.Disposition != ExecutionAdmitted {
				t.Fatalf("outcome=%+v err=%v", outcome, err)
			}
			if starter.found || dependencies.system.calls != 1 {
				t.Fatalf("authority=%+v found=%v system=%d", starter.authority, starter.found, dependencies.system.calls)
			}
		})
	}
}

// A revoked mandate refuses in every mode, before anything starts.
func TestIndexScheduleRevokedMandateRefusesInEveryMode(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit, profile.ModeEnforce} {
		t.Run(string(mode), func(t *testing.T) {
			executor, dependencies, _, store := modeExecutor(t, mode, "auto")
			store.Update("auto", func(m *mandate.Mandate) { m.State = mandate.StateRevoked })
			outcome, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "index-schedule-v1:revoked")
			if err != nil {
				t.Fatal(err)
			}
			if outcome.Disposition != ExecutionInitializationFailed ||
				!strings.HasPrefix(outcome.SafeReason, runmandate.CodeMandateNotUsable+":") || dependencies.start.calls != 0 {
				t.Fatalf("outcome=%+v start=%d", outcome, dependencies.start.calls)
			}
		})
	}
}

// Enforce is today's behaviour: no mandate, no run.
func TestIndexScheduleWithoutAMandateIsRefusedInEnforce(t *testing.T) {
	executor, dependencies, _, _ := modeExecutor(t, profile.ModeEnforce, "")
	outcome, err := executor.ExecuteScheduled(context.Background(), scheduledExecutorCandidate(objectids.UserID{}), time.Now(), "index-schedule-v1:enforce")
	if err != nil || outcome.Disposition != ExecutionInitializationFailed ||
		!strings.HasPrefix(outcome.SafeReason, runmandate.CodeMandateRequired+":") || dependencies.start.calls != 0 {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
}
