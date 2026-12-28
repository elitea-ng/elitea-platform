package evaluation

// Evaluation spend attribution (legacy issue 6677).
//
// Every model call a run makes is signed with an attribution id, which the
// gateway stores as gateway.llm_request_logs.execution_id. The ids name the
// run, the case and the ROLE of the call:
//
//	eval:<run>:case:<case>   the agent turn that answers the case
//	eval:<run>:judge:<case>  every judge call that grades that answer
//
// So "what did this run cost" is one prefix (`eval:<run>:`), and "what did the
// agent cost against what the judge cost" is a second segment. The agent and
// the judge are separate roles and the analytics reads never add one into the
// other's figure (internal/infra/db/repos/analytics_evaluation.go).
//
// The run and the case are named by their GUIDs, so an id is 84 characters: the
// gateway and its log take at most 128. Every analytics read is scoped by the
// project column the log row carries as well.
//
// Before this file the agent turn and the judge call sent NO execution id,
// and their spend was indistinguishable from a browser's /predict_llm turn.

const (
	// AttributionPrefix starts every evaluation attribution id.
	AttributionPrefix = "eval:"
	// AttributionRoleAgent and AttributionRoleJudge are the third segment.
	AttributionRoleAgent = "case"
	AttributionRoleJudge = "judge"
)

// RunAttributionPrefix is the prefix every model call of one run carries.
func RunAttributionPrefix(runID string) string {
	return AttributionPrefix + runID + ":"
}

// AgentAttributionID is the id of the agent turn for one case.
func AgentAttributionID(runID, caseID string) string {
	return RunAttributionPrefix(runID) + AttributionRoleAgent + ":" + caseID
}

// JudgeAttributionID is the id of every judge call for one case.
func JudgeAttributionID(runID, caseID string) string {
	return RunAttributionPrefix(runID) + AttributionRoleJudge + ":" + caseID
}
