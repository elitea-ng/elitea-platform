package pipelinedraft

import (
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

// PatchResult is what ApplyNodePatch made of one batch of nodes.
type PatchResult struct {
	// Nodes is the whole node list after the batch: the existing nodes in their
	// order, an updated node in place, a new node at the end. The document the
	// patch was applied to is not changed.
	Nodes []map[string]any
	// Batch is the accepted nodes of the batch, as they were written.
	Batch []map[string]any
	// AppliedIDs are the ids of Batch.
	AppliedIDs []string
	// Errors are the batch's structural refusals (a node that is not an object,
	// an id or a type that is not admitted, too many nodes). NodeErrors are the
	// rule violations inside the accepted nodes; they are only looked for when
	// Errors is empty. Warnings do not refuse. The patch is only to be kept
	// when both lists are empty.
	Errors     []string
	NodeErrors []string
	Warnings   []string
}

// ApplyNodePatch upserts a batch of nodes into the document's nodes and checks
// each node of the batch the way the builder does: an admitted type, the shape
// of its fields, its mappings and placeholders against the state, and the
// pipeline's node limit. The edges of a node may still be missing (they are
// connected later) but are checked when they are supplied.
func ApplyNodePatch(doc *Doc, appID *objectids.ApplicationID, batch []any) PatchResult {
	var result PatchResult
	candidate := make([]map[string]any, 0, len(doc.Nodes)+len(batch))
	indexByID := make(map[string]int, len(doc.Nodes)+len(batch))
	for _, existing := range doc.Nodes {
		cp := NormalizeMap(existing)
		id, _ := cp["id"].(string)
		indexByID[id] = len(candidate)
		candidate = append(candidate, cp)
	}
	admitted := make(map[string]struct{}, len(pipelinelimits.AdmittedNodeTypes()))
	for _, nodeType := range pipelinelimits.AdmittedNodeTypes() {
		admitted[nodeType] = struct{}{}
	}

	for idx, item := range batch {
		raw, isMap := item.(map[string]any)
		if !isMap {
			result.Errors = append(result.Errors, fmt.Sprintf("nodes[%d]: must be an object", idx))
			continue
		}
		cp := NormalizeMap(raw)
		nodeID, _ := cp["id"].(string)
		if !pipelinelimits.ValidGraphID(nodeID) {
			result.Errors = append(result.Errors, fmt.Sprintf("nodes[%d]: invalid id %q", idx, nodeID))
			continue
		}
		nodeType, _ := cp["type"].(string)
		if _, ok := admitted[nodeType]; !ok {
			result.Errors = append(result.Errors, fmt.Sprintf("node %q: unsupported node type %q", nodeID, nodeType))
			continue
		}
		if (doc.Trigger == "schedule" || doc.Trigger == "webhook") && (nodeType == "hitl" || nodeType == "printer") {
			result.Errors = append(result.Errors, fmt.Sprintf("node %q: %s nodes are not allowed on %s pipelines", nodeID, nodeType, doc.Trigger))
			continue
		}
		if nodeType == "printer" {
			result.Warnings = append(result.Warnings, fmt.Sprintf("node %q: 'printer' is deprecated; prefer hitl or state output", nodeID))
		}
		if at, exists := indexByID[nodeID]; exists {
			candidate[at] = cp
		} else {
			indexByID[nodeID] = len(candidate)
			candidate = append(candidate, cp)
		}
		result.Batch = append(result.Batch, cp)
		result.AppliedIDs = append(result.AppliedIDs, nodeID)
	}
	if len(candidate) > pipelinelimits.MaxNodes {
		result.Errors = append(result.Errors, pipelinelimits.ErrTooManyNodes.Error())
	}
	result.Nodes = candidate
	if len(result.Errors) == 0 {
		result.NodeErrors = checkBatchNodes(doc, appID, candidate, result.Batch)
	}
	return result
}

// checkBatchNodes runs the node rules over the nodes of a batch, with every node
// of the candidate list in view so that references inside the batch resolve.
func checkBatchNodes(doc *Doc, appID *objectids.ApplicationID, candidate, batch []map[string]any) []string {
	stateTypes, stateReducers, _ := ValidateStateMap(doc.State)
	knownVars := make(map[string]string, len(stateTypes)+len(BuiltInChannels))
	for k, v := range BuiltInChannels {
		knownVars[k] = v
	}
	for k, v := range stateTypes {
		knownVars[k] = v
	}
	all := make(map[string]map[string]any, len(candidate))
	locals := map[string]map[string]bool{}
	fanoutOwned := map[string]bool{}
	for _, node := range candidate {
		id, _ := node["id"].(string)
		all[id] = node
		collectFanoutOwnership(node, fanoutOwned, locals)
	}
	var errs []string
	for _, node := range batch {
		id, _ := node["id"].(string)
		nodeType, _ := node["type"].(string)
		localVars := make(map[string]string, len(knownVars)+2)
		for k, v := range knownVars {
			localVars[k] = v
		}
		for extra := range locals[id] {
			localVars[extra] = "any"
		}
		report := Report{OK: true}
		ValidateNode(id, nodeType, node, all, fanoutOwned[id], localVars, stateReducers, doc.Name, appID, true, &report)
		for _, issue := range report.Errors {
			errs = append(errs, issue.Message)
		}
	}
	return errs
}

// collectFanoutOwnership records the nodes a Map worker or a Parallel branch
// owns, and the loop variables a Map gives its worker.
func collectFanoutOwnership(node map[string]any, owned map[string]bool, locals map[string]map[string]bool) {
	switch nodeType, _ := node["type"].(string); nodeType {
	case "map":
		worker, _ := node["worker"].(string)
		if worker == "" {
			return
		}
		owned[worker] = true
		if locals[worker] == nil {
			locals[worker] = map[string]bool{}
		}
		if item, _ := node["item"].(string); item != "" {
			locals[worker][item] = true
		}
		if index, _ := node["index"].(string); index != "" {
			locals[worker][index] = true
		}
	case "parallel":
		branches, _ := node["branches"].([]any)
		for _, branch := range branches {
			if m, ok := branch.(map[string]any); ok {
				if target, _ := m["node"].(string); target != "" {
					owned[target] = true
				}
			}
		}
	}
}
