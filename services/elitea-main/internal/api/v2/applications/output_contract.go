package applications

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentproposal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/contextview"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/outputcontract"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/proactivity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolenvelope"
)

// outputContractRefusal is the typed 422 body of a refused output contract
// (ADR-0043 decision 2, #1500).
type outputContractRefusal struct {
	Error  string `json:"error"`
	Code   string `json:"code"`
	Reason string `json:"reason"`
	NodeID string `json:"node_id,omitempty"`
}

// checkOutputContracts checks the output contracts a version save carries:
// body.meta.output_contract (an agent; refused on a pipeline) and the
// output_contract of every LLM node of body.instructions (a pipeline).
// agentType is the version's agent_type: the body's, else the stored one.
// It answers false when it wrote the 422.
func checkOutputContracts(w http.ResponseWriter, body map[string]any, agentType string) bool {
	if body == nil {
		return true
	}
	if !checkCitations(w, body) {
		return false
	}
	if !checkMemoryBlock(w, body) {
		return false
	}
	if !checkContextBlock(w, body) {
		return false
	}
	if !checkToolEnvelope(w, body) {
		return false
	}
	if !checkProactivity(w, body) {
		return false
	}
	if !checkCapabilities(w, body) {
		return false
	}
	var err error
	if meta, _ := body["meta"].(map[string]any); meta != nil {
		err = outputcontract.CheckMeta(agentType, meta)
	}
	if instructions, _ := body["instructions"].(string); err == nil && instructions != "" {
		err = outputcontract.CheckPipeline(instructions)
	}
	if err == nil {
		return true
	}
	var refusal *outputcontract.Error
	if !errors.As(err, &refusal) {
		return true
	}
	writeJSON(w, http.StatusUnprocessableEntity, outputContractRefusal{
		Error:  refusal.Error(),
		Code:   outputcontract.Code,
		Reason: refusal.Reason,
		NodeID: refusal.NodeID,
	})
	return false
}

// bodyAgentType is the agent_type a version body sets, or fallback.
func bodyAgentType(body map[string]any, fallback string) string {
	if agentType, ok := body["agent_type"].(string); ok && agentType != "" {
		return agentType
	}
	return fallback
}

// storedApplicationAgentType is the agent_type of an application's stored
// version (its base version, else its newest), for a new version whose body
// names none: a meta contract on a pipeline application is then refused as
// it is on update. It queries only when the body has no agent_type and its
// meta holds a contract; otherwise, and when nothing is found, it answers "".
func (h *Handler) storedApplicationAgentType(ctx context.Context, projectID, applicationID string, body map[string]any) string {
	if h.pool == nil || bodyAgentType(body, "") != "" {
		return ""
	}
	if meta, _ := body["meta"].(map[string]any); meta == nil || meta[outputcontract.MetaKey] == nil {
		return ""
	}
	schema, ok := tenantSchema(projectID)
	if !ok {
		return ""
	}
	var agentType string
	err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT agent_type FROM %s.application_versions WHERE application_id = $1
		 ORDER BY (name = 'base') DESC, created_at DESC, id DESC LIMIT 1`, schema),
		applicationID).Scan(&agentType)
	if err != nil {
		return ""
	}
	return agentType
}

// checkMemoryBlock refuses an invalid meta.memory (ADR-0050 decision 1b,
// #1607) with a typed 422. It answers false when it wrote the refusal.
func checkMemoryBlock(w http.ResponseWriter, body map[string]any) bool {
	meta, _ := body["meta"].(map[string]any)
	if meta == nil {
		return true
	}
	if _, err := agentmemory.Parse(meta[agentmemory.MetaKey]); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": err.Error(), "code": "memory_block_invalid",
		})
		return false
	}
	return true
}

// checkContextBlock refuses an invalid meta.context (ADR-0050 decision 9b,
// issue 1609) with a typed 422. It answers false when it wrote the refusal.
func checkContextBlock(w http.ResponseWriter, body map[string]any) bool {
	meta, _ := body["meta"].(map[string]any)
	if meta == nil {
		return true
	}
	if _, err := contextview.Parse(meta[contextview.MetaKey]); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": err.Error(), "code": "context_block_invalid",
		})
		return false
	}
	return true
}

// checkProactivity refuses an invalid meta.proactivity (ADR-0050 decision
// 2, issue 1618) with a typed 422. It answers false when it wrote the
// refusal.
func checkProactivity(w http.ResponseWriter, body map[string]any) bool {
	meta, _ := body["meta"].(map[string]any)
	if err := proactivity.Check(meta); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": err.Error(), "code": proactivity.Code,
		})
		return false
	}
	return true
}

// checkToolEnvelope refuses an invalid meta.tool_envelope (ADR-0050 decision
// 3, issue 1613) with a typed 422. It answers false when it wrote the
// refusal.
func checkToolEnvelope(w http.ResponseWriter, body map[string]any) bool {
	meta, _ := body["meta"].(map[string]any)
	if err := toolenvelope.Check(meta); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": err.Error(), "code": toolenvelope.Code,
		})
		return false
	}
	return true
}

// checkCapabilities refuses a meta.capabilities that is not an object of
// booleans (ADR-0050 decision 5a, #1615: can_propose_agents) with a typed
// 422. It answers false when it wrote the refusal.
func checkCapabilities(w http.ResponseWriter, body map[string]any) bool {
	meta, _ := body["meta"].(map[string]any)
	if meta == nil {
		return true
	}
	if err := agentproposal.CheckCapabilities(meta); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": err.Error(), "code": "capabilities_block_invalid",
		})
		return false
	}
	return true
}
