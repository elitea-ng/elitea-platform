package repos

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

// fixedSuspensions answers the live check from a fixed list.
type fixedSuspensions struct {
	active []safety.Suspension
	err    error
}

func (s fixedSuspensions) Check(_ context.Context, subject safety.Subject) error {
	if s.err != nil {
		return s.err
	}
	return safety.CheckSnapshot(s.active, subject)
}

func (s fixedSuspensions) Active(context.Context) ([]safety.Suspension, error) {
	return s.active, s.err
}

func agentSuspended(project, application uint64, source safety.Source) safety.Suspension {
	return safety.Suspension{
		ID: objectids.ObjectID{15: 9},
		Target: safety.Target{
			Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(project),
			ApplicationID: objectids.ApplicationIDFromTestNumber(application),
		},
		Reason: "private operator note", Source: source,
	}
}

func TestLaunchOfASuspendedAgentIsRefusedInPlainWords(t *testing.T) {
	t.Parallel()
	project := objectids.ProjectIDFromTestNumber(1)
	repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(fixedSuspensions{
		active: []safety.Suspension{agentSuspended(1, 50, safety.SourceManual)},
	})
	refused, err := repo.checkLaunchSuspension(t.Context(), safety.Subject{ProjectID: project, ApplicationID: objectids.ApplicationIDFromTestNumber(50)})
	if err != nil || refused == nil {
		t.Fatalf("refusal = %+v, %v", refused, err)
	}
	if refused.Admitted || refused.RefusalCode != safety.ErrorCode || refused.RefusalMessage != safety.ChildRefusalMessage {
		t.Fatalf("refusal = %+v", refused)
	}
	// Another agent, and the same number in another project, go on.
	for _, subject := range []safety.Subject{
		{ProjectID: project, ApplicationID: objectids.ApplicationIDFromTestNumber(51)},
		{ProjectID: objectids.ProjectIDFromTestNumber(2), ApplicationID: objectids.ApplicationIDFromTestNumber(50)},
	} {
		if refused, err := repo.checkLaunchSuspension(t.Context(), subject); err != nil || refused != nil {
			t.Errorf("%+v: refusal = %+v, %v; want none", subject, refused, err)
		}
	}
}

func TestLaunchOfALapsedCertificationKeepsItsOwnCode(t *testing.T) {
	t.Parallel()
	repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(fixedSuspensions{
		active: []safety.Suspension{agentSuspended(1, 50, safety.SourceCertification)},
	})
	refused, err := repo.checkLaunchSuspension(t.Context(), safety.Subject{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(50)})
	if err != nil || refused == nil || refused.RefusalCode != safety.CertificationLapsedCode {
		t.Fatalf("refusal = %+v, %v; want %s", refused, err, safety.CertificationLapsedCode)
	}
}

func TestLaunchFailsClosedWhenTheStateCannotBeRead(t *testing.T) {
	t.Parallel()
	repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(fixedSuspensions{err: safety.ErrStateUnavailable})
	refused, err := repo.checkLaunchSuspension(t.Context(), safety.Subject{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(50)})
	if refused != nil || !errors.Is(err, safety.ErrStateUnavailable) {
		t.Fatalf("refusal = %+v, err = %v; want the state error", refused, err)
	}
}

func TestEveryScopeCoversALaunch(t *testing.T) {
	t.Parallel()
	subject := safety.Subject{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(50)}
	for name, active := range map[string]safety.Suspension{
		"platform": {Target: safety.Target{Scope: safety.ScopePlatform}},
		"project":  {Target: safety.Target{Scope: safety.ScopeProject, ProjectID: subject.ProjectID}},
		"agent":    agentSuspended(1, 50, safety.SourceManual),
	} {
		repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(fixedSuspensions{active: []safety.Suspension{active}})
		if refused, err := repo.checkLaunchSuspension(t.Context(), subject); err != nil || refused == nil {
			t.Errorf("%s: refusal = %+v, %v", name, refused, err)
		}
	}
}

func TestCapabilityListLeavesOutSuspendedAgentsAndPipelines(t *testing.T) {
	t.Parallel()
	project := objectids.ProjectIDFromTestNumber(1)
	entries := []agentexecutionapp.CapabilityEntry{
		{ID: objectids.ObjectID(objectids.ApplicationIDFromTestNumber(50)), Kind: "agent", Name: "stopped"},
		{ID: objectids.ObjectID(objectids.ApplicationIDFromTestNumber(51)), Kind: "agent", Name: "running"},
		{ID: objectids.ObjectID(objectids.ApplicationIDFromTestNumber(50)), Kind: "pipeline", Name: "stopped pipeline"},
		{ID: objectids.ObjectID(objectids.ApplicationIDFromTestNumber(50)), Kind: "skill", Name: "skill"},
	}
	repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(fixedSuspensions{
		active: []safety.Suspension{agentSuspended(1, 50, safety.SourceBreaker)},
	})
	kept, err := repo.withoutSuspended(t.Context(), project, entries)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range kept {
		names = append(names, entry.Name)
	}
	if got := strings.Join(names, ","); got != "running,skill" {
		t.Fatalf("kept = %s, want running,skill", got)
	}
}

func TestSearchByWordsKnowsTheStoppedApplications(t *testing.T) {
	t.Parallel()
	project := objectids.ProjectIDFromTestNumber(1)
	for name, tt := range map[string]struct {
		gate fixedSuspensions
		all  bool
		ids  int
	}{
		"nothing stopped":       {},
		"one agent":             {gate: fixedSuspensions{active: []safety.Suspension{agentSuspended(1, 50, safety.SourceManual), agentSuspended(2, 51, safety.SourceManual)}}, ids: 1},
		"the project":           {gate: fixedSuspensions{active: []safety.Suspension{{Target: safety.Target{Scope: safety.ScopeProject, ProjectID: project}}}}, all: true},
		"the platform":          {gate: fixedSuspensions{active: []safety.Suspension{{Target: safety.Target{Scope: safety.ScopePlatform}}}}, all: true},
		"another project":       {gate: fixedSuspensions{active: []safety.Suspension{{Target: safety.Target{Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(2)}}}}},
		"a type of toolkit":     {gate: fixedSuspensions{active: []safety.Suspension{{Target: safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: "jira"}}}}},
		"state cannot be read ": {gate: fixedSuspensions{err: safety.ErrStateUnavailable}},
	} {
		repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(tt.gate)
		all, ids, err := repo.stoppedApplications(t.Context(), project)
		if !errors.Is(err, tt.gate.err) || all != tt.all || len(ids) != tt.ids {
			t.Errorf("%s: all=%v ids=%q err=%v", name, all, ids, err)
		}
	}
}

func TestCapabilityListIsRefusedWhenTheStateCannotBeRead(t *testing.T) {
	t.Parallel()
	repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(fixedSuspensions{err: safety.ErrStateUnavailable})
	_, err := repo.withoutSuspended(t.Context(), objectids.ProjectIDFromTestNumber(1),
		[]agentexecutionapp.CapabilityEntry{{Kind: "agent"}})
	if !errors.Is(err, safety.ErrStateUnavailable) {
		t.Fatalf("err = %v, want the state error", err)
	}
}

func TestDescribeOfASuspendedAgentIsTheUniformNotFound(t *testing.T) {
	t.Parallel()
	repo := (&OrchestratorCapabilitiesRepository{}).WithSuspensionGate(fixedSuspensions{
		active: []safety.Suspension{agentSuspended(1, 50, safety.SourceDismissal)},
	})
	request := agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), Kind: "agent",
		ID: objectids.ObjectID(objectids.ApplicationIDFromTestNumber(50)),
	}
	if err := repo.describeSuspended(t.Context(), request); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Fatalf("describe = %v, want not found", err)
	}
	request.ID = objectids.ObjectID(objectids.ApplicationIDFromTestNumber(51))
	if err := repo.describeSuspended(t.Context(), request); err != nil {
		t.Fatalf("describe of another agent = %v", err)
	}
	request.Kind = "skill"
	request.ID = objectids.ObjectID(objectids.ApplicationIDFromTestNumber(50))
	if err := repo.describeSuspended(t.Context(), request); err != nil {
		t.Fatalf("describe of a skill = %v", err)
	}
}
