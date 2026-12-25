package main

import (
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	v2evaluation "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scheduledeval"
)

type fakeSuites struct {
	suites   []releasegate.SuiteConfig
	versions map[objectids.ApplicationID]scheduledeval.Version
}

func (f fakeSuites) ListSuites(context.Context, objectids.ProjectID, objectids.ApplicationID) ([]releasegate.SuiteConfig, error) {
	return f.suites, nil
}
func (f fakeSuites) DefaultVersions(context.Context, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]scheduledeval.Version, error) {
	return f.versions, nil
}

type fakeStarters []string

func (f fakeStarters) ConversationStarters(context.Context, objectids.ProjectID, objectids.ApplicationVersionID) ([]string, error) {
	return f, nil
}

type fakeDatasets struct {
	v2evaluation.DatasetRepository
	list     []v2evaluation.Dataset
	cases    []v2evaluation.DatasetCase
	created  []v2evaluation.DatasetWriteInput
	added    []string
	deleted  []string
	excluded map[string]bool
}

func (f *fakeDatasets) ListDatasets(context.Context, string, v2evaluation.DatasetListFilter) ([]v2evaluation.Dataset, error) {
	return f.list, nil
}
func (f *fakeDatasets) CreateDataset(_ context.Context, _ string, in v2evaluation.DatasetWriteInput) (v2evaluation.Dataset, error) {
	f.created = append(f.created, in)
	return v2evaluation.Dataset{ID: "30", Name: in.Name}, nil
}
func (f *fakeDatasets) GetDataset(context.Context, string, string, v2evaluation.CasePage) (v2evaluation.DatasetDetail, error) {
	return v2evaluation.DatasetDetail{Cases: f.cases}, nil
}
func (f *fakeDatasets) AddCase(_ context.Context, _, _ string, in v2evaluation.CaseWriteInput) (v2evaluation.DatasetCase, error) {
	f.added = append(f.added, in.Input)
	return v2evaluation.DatasetCase{}, nil
}
func (f *fakeDatasets) DeleteCase(_ context.Context, _, _, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}
func (f *fakeDatasets) SetCaseExcluded(_ context.Context, _, _, id string, excluded bool) (v2evaluation.DatasetCase, error) {
	if f.excluded == nil {
		f.excluded = map[string]bool{}
	}
	f.excluded[id] = excluded
	return v2evaluation.DatasetCase{}, nil
}

type fakeStart struct {
	inputs []v2evaluation.RunStartInput
	agents []*v2evaluation.SnapshotAgent
}

func (f *fakeStart) Start(_ context.Context, _ string, in v2evaluation.RunStartInput, _ *objectids.UserID, agent *v2evaluation.SnapshotAgent) (v2evaluation.Run, error) {
	f.inputs = append(f.inputs, in)
	f.agents = append(f.agents, agent)
	return v2evaluation.Run{ID: "77"}, nil
}

// The agent's Live run uses its own gate suite's dataset when it has one, else
// its own copy of the health check made of the probes and its starters; stale
// cases go and missing ones come.
func TestTheLiveSourceIsTheAgentsDatasetElseItsOwnHealthCheck(t *testing.T) {
	probes := agentmonitoring.DefaultHealthProbes()
	datasets := &fakeDatasets{}
	evals := monitoringEvaluations{suites: fakeSuites{}, runStore: fakeStarters{"What is the capital of France?"}, datasets: datasets}
	id, err := evals.Source(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(9), probes)
	if err != nil || id != "30" || len(datasets.created) != 1 || datasets.created[0].Name != agentmonitoring.HealthDatasetName ||
		datasets.created[0].ApplicationID == nil || *datasets.created[0].ApplicationID != objectids.ApplicationIDFromTestNumber(3) {
		t.Fatalf("id %q created %+v err = %v", id, datasets.created, err)
	}
	if len(datasets.added) != 5 || datasets.added[4] != "What is the capital of France?" {
		t.Fatalf("added = %v", datasets.added)
	}

	// A later pass: the dataset exists, one probe is already there, one case is stale, one is excluded but wanted.
	again := &fakeDatasets{
		list: []v2evaluation.Dataset{{ID: "30", Name: agentmonitoring.HealthDatasetName}},
		cases: []v2evaluation.DatasetCase{
			{ID: "a", Input: probes[0]}, {ID: "b", Input: "an old starter"}, {ID: "c", Input: probes[1], Excluded: true},
		},
	}
	evals.datasets = again
	if _, err := evals.Source(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(9), probes); err != nil {
		t.Fatal(err)
	}
	if len(again.created) != 0 || strings.Join(again.deleted, ",") != "b" || again.excluded["c"] != false || len(again.added) != 3 {
		t.Fatalf("created %v deleted %v excluded %v added %v", again.created, again.deleted, again.excluded, again.added)
	}

	// A dataset of the agent's suite is used as it is, and a deleted one is not.
	suite := releasegate.SuiteConfig{ApplicationID: objectids.ApplicationIDFromTestNumber(3), DatasetID: 12}
	evals = monitoringEvaluations{suites: fakeSuites{suites: []releasegate.SuiteConfig{{DatasetID: 5, DatasetMissing: true}, suite}}, runStore: fakeStarters{}, datasets: &fakeDatasets{}}
	if got, err := evals.Source(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(9), probes); err != nil || got != "12" {
		t.Fatalf("suite dataset = %q err = %v", got, err)
	}
	// No probe and no starter is no source.
	evals = monitoringEvaluations{suites: fakeSuites{}, runStore: fakeStarters{}, datasets: &fakeDatasets{}}
	if _, err := evals.Source(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(9), nil); err != agentmonitoring.ErrNoLiveSource {
		t.Fatalf("err = %v", err)
	}
}

// The evaluation run of a Live run is offline_batch, one blocking model call
// with no tools whatever the suite asks, made for the actor, under the monitoring
// run's own uuid.
func TestALiveEvaluationRunHasNoToolsAndIsMadeForTheActor(t *testing.T) {
	start := &fakeStart{}
	evals := monitoringEvaluations{
		suites:  fakeSuites{versions: map[objectids.ApplicationID]scheduledeval.Version{objectids.ApplicationIDFromTestNumber(3): {ID: objectids.ApplicationVersionIDFromTestNumber(9), Instructions: "Be brief.", ModelName: "m"}}},
		starter: start,
	}
	id, err := evals.Start(t.Context(), agentmonitoring.LiveStart{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), DatasetID: "30", DimensionIDs: []string{"1", "2", "3", "4", "5", "6"}, Actor: objectids.UserIDFromTestNumber(7), UUID: "2b1f2a3c-0000-4000-8000-000000000001",
	})
	if err != nil || id != "77" || len(start.inputs) != 1 {
		t.Fatalf("id %q err = %v", id, err)
	}
	in := start.inputs[0]
	if in.ExecutionMode != v2evaluation.ExecutionModePredictBlocking || in.TriggerType != v2evaluation.RunTriggerOfflineBatch ||
		in.UUID != "2b1f2a3c-0000-4000-8000-000000000001" || len(in.DimensionIDs) != v2evaluation.MaxDimensionsPerRun || in.SuiteID != nil {
		t.Fatalf("input = %+v", in)
	}
	if start.agents[0].Instructions != "Be brief." || start.agents[0].ModelName != "m" {
		t.Fatalf("agent = %+v", start.agents[0])
	}
	// A default version that changed since the plan stops the start.
	evals.suites = fakeSuites{versions: map[objectids.ApplicationID]scheduledeval.Version{objectids.ApplicationIDFromTestNumber(3): {ID: objectids.ApplicationVersionIDFromTestNumber(10)}}}
	if _, err := evals.Start(t.Context(), agentmonitoring.LiveStart{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), DatasetID: "30", DimensionIDs: []string{"1"}, Actor: objectids.UserIDFromTestNumber(7)}); err == nil {
		t.Fatal("a stale version started")
	}
}

// An id outside the 32-bit id columns is refused, never cut to another row's id.
func TestALiveRunRefusesAnIDOutsideTheColumn(t *testing.T) {
	for _, id := range []int64{0, -3, 1 << 31, 1<<32 + 3} {
		if got, err := rowID("agent", id); err == nil {
			t.Errorf("rowID(%d) = %d, want an error", id, got)
		}
	}
	if got, err := rowID("agent", 1<<31-1); err != nil || got != 1<<31-1 {
		t.Fatalf("the largest id = %d, err = %v", got, err)
	}
	start := &fakeStart{}
	version := scheduledeval.Version{ID: objectids.ApplicationVersionIDFromTestNumber(9)}
	evals := monitoringEvaluations{suites: fakeSuites{versions: map[objectids.ApplicationID]scheduledeval.Version{objectids.ApplicationIDFromTestNumber(3): version}}, starter: start}
	if _, err := evals.Start(t.Context(), agentmonitoring.LiveStart{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), DatasetID: "30", DimensionIDs: []string{"1"}, Actor: objectids.UserIDFromTestNumber(uint64(1<<32 + 7)),
	}); err == nil || len(start.inputs) != 0 {
		t.Fatalf("started %d runs for an actor that does not exist, err = %v", len(start.inputs), err)
	}
}
