package mcp

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinedraft"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// The pure half of pipeline validation lives in internal/domain/pipelinedraft,
// where the AI draft routes use it too. These names keep the builder's call
// sites and tests as they were.
type (
	// PipelineDraftDoc is the canonical document of a pipeline draft.
	PipelineDraftDoc = pipelinedraft.Doc
	// PipelineValidationIssue is one structured error or warning.
	PipelineValidationIssue = pipelinedraft.Issue
	// PipelineTopologySummary summarises graph connectivity.
	PipelineTopologySummary = pipelinedraft.Topology
	// PipelineValidationReport is the bounded output of validate_pipeline_yaml.
	PipelineValidationReport = pipelinedraft.Report
)

const (
	maxBatchNodesPerCall      = pipelinedraft.MaxBatchNodes
	maxValidationMessageRunes = pipelinedraft.MaxValidationMessageRunes
)

var (
	parseYAMLIntoDraftDoc       = pipelinedraft.ParseDoc
	normalizeYAMLMap            = pipelinedraft.NormalizeMap
	validatePipelineStateMap    = pipelinedraft.ValidateStateMap
	builtInStateChannels        = pipelinedraft.BuiltInChannels
	validateSingleNodeSemantics = pipelinedraft.ValidateNode
	truncateUTF8                = pipelinedraft.TruncateUTF8
	computePipelineTopology     = pipelinedraft.ComputeTopology
)

// ValidatePipelineYAML validates a pipeline document: the shared pure rules
// (pipelinedraft.Validate), then, when a pool is wired, the rules that need
// the project: the HTTP and DB action rules and the composition cycle and depth.
func ValidatePipelineYAML(
	ctx context.Context,
	pool *pgxpool.Pool,
	projectID objectids.ProjectID,
	appID *objectids.ApplicationID, verID *objectids.ApplicationVersionID,
	draftName string,
	triggerType string,
	rawYAML string,
) PipelineValidationReport {
	report := pipelinedraft.Validate(pipelinedraft.Options{Name: draftName, Trigger: triggerType, ApplicationID: appID}, rawYAML)
	if report.Structural || pool == nil || !projectID.Valid() {
		return report
	}
	if err := repos.CheckHTTPActionOperations(ctx, pool, projectID, rawYAML); err != nil {
		report.AddError("R_HTTP_RULE", "", "operation", err.Error(), "Select an existing enabled HTTP action rule.")
	}
	if err := repos.CheckDBActionOperations(ctx, pool, projectID, rawYAML); err != nil {
		report.AddError("R_DB_RULE", "", "operation", err.Error(), "Select an existing enabled DB action rule and valid SQL.")
	}
	if appID != nil && verID != nil && appID.Valid() && verID.Valid() {
		if schema, ok := projectSchema(projectID.String()); ok {
			if err := repos.CheckVersionComposition(ctx, pool, schema, *appID, *verID, "pipeline", rawYAML, true); err != nil {
				report.AddError(applicationcomposition.Code, "", "nodes", err.Error(), "Break cycles or reduce nested depth <= 6.")
			}
		}
	}
	return report
}
