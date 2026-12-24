package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	v2evaluation "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scheduledeval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// monitoringEvaluations is the evaluation side of a Live run (ADR-0040 A1.6,
// A1.7): the dataset the agent is run on, the evaluation run itself, and its
// outcome. The run is an ordinary evaluation run of trigger offline_batch, and
// its execution mode is pinned to predict_blocking: the agent's turn is ONE
// blocking model call built from the version's instructions and the case
// input. No tool and no toolkit is attached, so a probe or a dataset case can
// never make an effect tool act. (A suite that asks for the runtime plane is
// not followed here.)
type monitoringEvaluations struct {
	suites   monitoringSuites
	runStore monitoringStarters
	datasets v2evaluation.DatasetRepository
	starter  releasegate.Starter
	runs     releasegate.Runs
}

// monitoringSuites is what the adapter reads of the release-gate suites and the
// default versions (*repos.ScheduledEvaluations).
type monitoringSuites interface {
	ListSuites(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]releasegate.SuiteConfig, error)
	DefaultVersions(ctx context.Context, tenantProjectID objectids.ProjectID, applicationIDs []objectids.ApplicationID) (map[objectids.ApplicationID]scheduledeval.Version, error)
}

// monitoringStarters reads the conversation starters of a version
// (*repos.MonitoringRunStore).
type monitoringStarters interface {
	ConversationStarters(ctx context.Context, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID) ([]string, error)
}

var _ monitoringSuites = (*repos.ScheduledEvaluations)(nil)
var _ monitoringStarters = (*repos.MonitoringRunStore)(nil)
var _ agentmonitoring.Evaluations = monitoringEvaluations{}

// rowID narrows an id to the int that the evaluation contract uses. The id
// columns behind it are 32-bit integers, so a larger value names no row.
func rowID(what string, id int64) (int, error) {
	if id < 1 || id > math.MaxInt32 {
		return 0, fmt.Errorf("agent monitoring: the %s id is out of range", what)
	}
	return int(id), nil
}

func (e monitoringEvaluations) Source(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, probes []string) (string, error) {
	suites, err := e.suites.ListSuites(ctx, projectID, applicationID)
	if err != nil {
		return "", err
	}
	for _, suite := range suites {
		if !suite.DatasetMissing && suite.DatasetID > 0 {
			return strconv.FormatInt(suite.DatasetID, 10), nil
		}
	}
	starters, err := e.runStore.ConversationStarters(ctx, projectID, versionID)
	if err != nil {
		return "", err
	}
	wanted := agentmonitoring.HealthCases(probes, starters)
	if len(wanted) == 0 {
		return "", agentmonitoring.ErrNoLiveSource
	}
	project := strconv.FormatInt(projectID.Int64(), 10)
	appRow, err := rowID("agent", applicationID.Int64())
	if err != nil {
		return "", err
	}
	app := appRow
	datasets, err := e.datasets.ListDatasets(ctx, project, v2evaluation.DatasetListFilter{ApplicationID: new(objectids.ApplicationIDFromInt64(int64(app)))})
	if err != nil {
		return "", err
	}
	id := ""
	for _, dataset := range datasets {
		if dataset.Name == agentmonitoring.HealthDatasetName {
			id = dataset.ID
			break
		}
	}
	if id == "" {
		created, err := e.datasets.CreateDataset(ctx, project, v2evaluation.DatasetWriteInput{
			Name: agentmonitoring.HealthDatasetName, ApplicationID: new(objectids.ApplicationIDFromInt64(int64(app))),
			Description: "The agent's own copy of the platform health check: the platform probes and the agent's conversation starters. Kept in step by the monitoring routine.",
		})
		if err != nil {
			return "", err
		}
		id = created.ID
	}
	return id, e.syncCases(ctx, project, id, wanted)
}

// syncCases makes the active cases of the dataset the wanted inputs. A case that
// is no longer wanted is deleted, or excluded when its results keep it.
func (e monitoringEvaluations) syncCases(ctx context.Context, project, datasetID string, wanted []string) error {
	detail, err := e.datasets.GetDataset(ctx, project, datasetID, v2evaluation.CasePage{Limit: v2evaluation.MaxCasePageLimit})
	if err != nil {
		return err
	}
	want := make(map[string]bool, len(wanted))
	for _, input := range wanted {
		want[strings.ToLower(strings.TrimSpace(input))] = true
	}
	have := map[string]bool{}
	for _, c := range detail.Cases {
		key := strings.ToLower(strings.TrimSpace(c.Input))
		switch {
		case !want[key] && !c.Excluded:
			if err := e.datasets.DeleteCase(ctx, project, datasetID, c.ID); err != nil {
				if _, excludeErr := e.datasets.SetCaseExcluded(ctx, project, datasetID, c.ID, true); excludeErr != nil {
					return excludeErr
				}
			}
		case want[key] && c.Excluded:
			if _, err := e.datasets.SetCaseExcluded(ctx, project, datasetID, c.ID, false); err != nil {
				return err
			}
			have[key] = true
		case want[key]:
			have[key] = true
		}
	}
	for _, input := range wanted {
		if have[strings.ToLower(strings.TrimSpace(input))] {
			continue
		}
		if _, err := e.datasets.AddCase(ctx, project, datasetID, v2evaluation.CaseWriteInput{Input: input}); err != nil {
			return err
		}
	}
	return nil
}

func (e monitoringEvaluations) Start(ctx context.Context, start agentmonitoring.LiveStart) (string, error) {
	versions, err := e.suites.DefaultVersions(ctx, start.ProjectID, []objectids.ApplicationID{start.ApplicationID})
	if err != nil {
		return "", err
	}
	version, ok := versions[start.ApplicationID]
	if !ok || version.ID != start.VersionID.Int64() {
		return "", errors.New("agent monitoring: the default version changed before the run started")
	}
	appRow, appErr := rowID("agent", start.ApplicationID.Int64())
	verRow, verErr := rowID("version", start.VersionID.Int64())
	actor, actorErr := rowID("user", start.Actor)
	if err := errors.Join(appErr, verErr, actorErr); err != nil {
		return "", err
	}
	app := appRow
	ver := verRow
	ids := start.DimensionIDs
	if len(ids) > v2evaluation.MaxDimensionsPerRun {
		ids = ids[:v2evaluation.MaxDimensionsPerRun]
	}
	input := v2evaluation.RunStartInput{
		DatasetID: start.DatasetID, ApplicationID: new(objectids.ApplicationIDFromInt64(int64(app))), ApplicationVersionID: new(objectids.ApplicationVersionIDFromInt64(int64(ver))), DimensionIDs: ids,
		TriggerType: v2evaluation.RunTriggerOfflineBatch, ExecutionMode: v2evaluation.ExecutionModePredictBlocking,
		UUID: start.UUID,
	}
	input.Normalize()
	if err := input.Validate(); err != nil {
		return "", err
	}
	run, err := e.starter.Start(ctx, strconv.FormatInt(start.ProjectID.Int64(), 10), input, &actor,
		&v2evaluation.SnapshotAgent{Instructions: version.Instructions, ModelName: version.ModelName})
	var api *apierr.APIError
	if errors.As(err, &api) && api.Status == http.StatusPaymentRequired {
		return "", agentmonitoring.ErrBudgetExhausted
	}
	if err != nil {
		return "", err
	}
	return run.ID, nil
}

func (e monitoringEvaluations) Outcome(ctx context.Context, projectID objectids.ProjectID, evalRunID string) (agentmonitoring.EvalOutcome, error) {
	project := strconv.FormatInt(projectID.Int64(), 10)
	run, err := e.runs.GetRun(ctx, project, evalRunID)
	if err != nil {
		return agentmonitoring.EvalOutcome{}, err
	}
	out := agentmonitoring.EvalOutcome{}
	switch run.Status {
	case v2evaluation.RunStatusFinished:
		out.Terminal = true
	case v2evaluation.RunStatusErrored, v2evaluation.RunStatusCancelled:
		out.Terminal, out.Failed = true, true
		return out, nil
	default:
		return out, nil
	}
	sums, counts := map[int64]float64{}, map[int64]int{}
	for offset := 0; ; {
		page, total, err := e.runs.ListResults(ctx, project, evalRunID, v2evaluation.ResultPage{Limit: 200, Offset: offset})
		if err != nil {
			return agentmonitoring.EvalOutcome{}, err
		}
		for _, result := range page {
			id, err := strconv.ParseInt(result.DimensionID, 10, 64)
			if err != nil || result.Status != v2evaluation.ResultStatusOK || result.NormalizedScore == nil {
				continue
			}
			sums[id] += *result.NormalizedScore
			counts[id]++
		}
		offset += len(page)
		if len(page) == 0 || offset >= total {
			break
		}
	}
	out.Means = make(map[int64]float64, len(sums))
	for id, sum := range sums {
		out.Means[id] = sum / float64(counts[id])
	}
	return out, nil
}

// monitoringLive collects the evaluation plane's parts, or none when the run
// storage or the orchestrator is not composed.
func monitoringLive(pool *pgxpool.Pool, runs v2evaluation.RunRepository, orchestrator v2evaluation.Enqueuer) monitoringLiveDeps {
	if pool == nil || runs == nil || orchestrator == nil {
		return monitoringLiveDeps{}
	}
	return monitoringLiveDeps{
		datasets: evalDatasetsRepository(pool),
		starter:  v2evaluation.NewRunStarter(runs, evalDimensionsRepository(pool), orchestrator),
		runs:     runs,
	}
}
