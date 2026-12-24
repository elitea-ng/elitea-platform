package runtimeplane

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
)

// THE CODE ENGINE'S ROUTE TO THE SANDBOX (issue 4128).
//
// A code dimension's validation runs in the platform's code sandbox, the one
// the `run_code` tool and the pipeline `code` node use. Main cannot submit a
// sandbox job itself: the supervisor accepts a job only from the worker that
// holds an active execution, with a grant Main signs for that execution. So
// the validation is an EXECUTION: a run of a one-node pipeline whose only node
// is a Python `code` node. That is the smallest path that keeps everything
// the sandbox route already has: the admission of the run, the grant, the
// supervisor's isolation (no network, no credentials, bounded time, memory and
// output), the audit, and the stop use case that cancels it.
//
// THE PIPELINE. It is fixed text plus the dimension's code as one string
// literal (evaluation.CodeScorerSource). The case reaches it as the run's
// input, a JSON document the program parses with json.loads: case data is data,
// and no source text is built from it. One case is one run, so one isolated
// execution per case and nothing carried between cases.
//
// WHERE THE PIPELINE LIVES. A run executes a stored version, so the scorer is
// a pipeline application in the project (CodeScorerStore): one application,
// one version per distinct program (named by the program's digest), created on
// first use under the run's author.

// CodeScorerStore provisions the scorer pipeline: it returns the application
// and version that run `instructions`, creating them when missing.
type CodeScorerStore interface {
	EnsureScorer(ctx context.Context, projectID objectids.ProjectID, authorID int64, versionName, instructions string) (applicationID, versionID int64, err error)
}

// CodeRunner implements evaluation.CodeExecutor over the case runner.
type CodeRunner struct {
	runner *Runner
	store  CodeScorerStore
}

var _ evaluation.CodeExecutor = (*CodeRunner)(nil)

// NewCodeRunner builds the executor. Both parts are required.
func NewCodeRunner(runner *Runner, store CodeScorerStore) *CodeRunner {
	return &CodeRunner{runner: runner, store: store}
}

// scorerPipeline is the definition of the one-node pipeline, as JSON (which
// is YAML). `input` is the run's text, `answer` the node's report.
func scorerPipeline(source string) (string, error) {
	encoded, err := json.Marshal(map[string]any{
		"state":       map[string]any{"input": "str", "answer": "str"},
		"entry_point": "score",
		"nodes": []any{map[string]any{
			"id":                "score",
			"type":              "code",
			"language":          "python",
			"code":              map[string]any{"type": "fixed", "value": source},
			"input":             []string{"input"},
			"output":            []string{"answer"},
			"structured_output": false,
			"transition":        "END",
		}},
	})
	return string(encoded), err
}

// ExecuteCode runs one validation as one run of the scorer pipeline.
func (c *CodeRunner) ExecuteCode(ctx context.Context, request evaluation.CodeRequest) (evaluation.CodeExecution, error) {
	if c == nil || c.runner == nil || c.store == nil {
		return evaluation.CodeExecution{}, evaluation.ErrCodeSandboxUnavailable
	}
	project, err := strconv.ParseInt(request.ProjectID, 10, 64)
	if err != nil || project <= 0 || request.ActorUserID <= 0 {
		return evaluation.CodeExecution{}, errors.New("the validation needs a project and an author")
	}
	data, err := evaluation.CodeDataJSON(request.Data)
	if err != nil {
		return evaluation.CodeExecution{}, err
	}
	source, err := evaluation.CodeScorerSource(request.Code)
	if err != nil {
		return evaluation.CodeExecution{}, err
	}
	instructions, err := scorerPipeline(source)
	if err != nil {
		return evaluation.CodeExecution{}, err
	}
	digest, err := evaluation.CodeScorerDigest(request.Code)
	if err != nil {
		return evaluation.CodeExecution{}, err
	}
	applicationID, versionID, err := c.store.EnsureScorer(ctx, objectids.ProjectIDFromInt64(project), int64(request.ActorUserID), "code-"+digest[:24], instructions)
	if err != nil {
		if ctx.Err() != nil {
			return evaluation.CodeExecution{}, ctx.Err()
		}
		return evaluation.CodeExecution{}, errors.New("the validation's pipeline could not be prepared")
	}

	result, err := c.runner.RunCase(ctx, evaluation.AgentRunRequest{
		ProjectID:     request.ProjectID,
		RunID:         request.RunID,
		CaseID:        request.CaseID + ", dimension " + request.DimensionID,
		ActorUserID:   request.ActorUserID,
		ApplicationID: objectids.ApplicationIDFromInt64(applicationID),
		VersionID:     objectids.ApplicationVersionIDFromInt64(versionID),
		Input:         data,
		TimeLimit:     request.TimeLimit,
	})
	execution := evaluation.CodeExecution{ExecutionID: result.ExecutionID}
	// The validation's transcript is not kept: its outcome is on the result
	// the orchestrator stores, and a run of many cases must not leave a
	// conversation for each. Done whatever the outcome (a cancel included).
	c.runner.forget(ctx, project, result.ConversationUUID)
	if err != nil {
		return execution, err
	}
	switch result.Outcome {
	case evaluation.AgentOutcomeCompleted:
		execution.Report = unquoteReport(strings.TrimSpace(result.Output))
	case evaluation.AgentOutcomeTimedOut:
		execution.TimedOut = true
	default:
		execution.Failure = result.Failure
		if execution.Failure == "" {
			execution.Failure = "the validation run ended as " + result.Outcome
		}
	}
	return execution, nil
}

// unquoteReport undoes one layer of JSON string quoting. The node's value is a
// string, which reaches the run's text as it is; should a transport quote it,
// the report is still the document inside.
func unquoteReport(text string) string {
	if len(text) < 2 || text[0] != '"' {
		return text
	}
	var inner string
	if err := json.Unmarshal([]byte(text), &inner); err != nil {
		return text
	}
	return strings.TrimSpace(inner)
}
