package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitlaunch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const maxDelegatedLaunchDepth = 6
const maxDelegatedLaunchOrdinal = 64
const maxFanoutWakePredecessorHops = 16

type delegatedLaunchReceipt struct {
	ExecutionID         string
	Generation          uint64
	LaunchID            string
	DigestSHA256        string
	ParentLaunchID      string
	ResourceProjectID   objectids.ProjectID
	ProjectionProjectID objectids.ProjectID
	ActorID             objectids.UserID
	RootInputSHA256     string
	ApplicationID       objectids.ApplicationID
	VersionID           objectids.ApplicationVersionID
	Kind                string
	Depth               uint32
	AncestorIDs         []objectids.ApplicationID
	DefinitionSHA256    string
	GrantDigest         string
	AllowedPurposes     []string
	BudgetEpoch         int64
	CallID              string
	BatchEventID        string
	Ordinal             uint32
	ArgumentsSHA256     string
	State               string
	AdmittedClaimID     string
	AdmittedLeaseEpoch  int64
}

func boundedLaunchText(value string, limit int) bool {
	return value != "" && strings.TrimSpace(value) != "" && len(value) <= limit && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func delegatedLaunchID(
	executionID string,
	generation uint64,
	rootInputSHA256 string,
	parentLaunchID string,
	callID string,
	batchEventID string,
	ordinal uint32,
) string {
	payload, _ := json.Marshal(struct {
		ExecutionID     string `json:"execution_id"`
		Generation      uint64 `json:"generation"`
		RootInputSHA256 string `json:"root_input_sha256"`
		ParentLaunchID  string `json:"parent_launch_id"`
		CallID          string `json:"call_id"`
		BatchEventID    string `json:"batch_event_id"`
		Ordinal         uint32 `json:"ordinal"`
	}{
		ExecutionID:     executionID,
		Generation:      generation,
		RootInputSHA256: rootInputSHA256,
		ParentLaunchID:  parentLaunchID,
		CallID:          callID,
		BatchEventID:    batchEventID,
		Ordinal:         ordinal,
	})
	return scope.Digest(append([]byte("elitea.runtime.delegated-launch-id.v1\x00"), payload...))
}

func normalizedLaunchPurposes(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if scope.Purpose(value).Valid() && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

func delegatedLaunchDigest(r delegatedLaunchReceipt) string {
	ancestors := r.AncestorIDs
	if ancestors == nil {
		ancestors = []objectids.ApplicationID{}
	}
	purposes := normalizedLaunchPurposes(r.AllowedPurposes)
	payload, _ := json.Marshal(struct {
		ExecutionID         string                         `json:"execution_id"`
		Generation          uint64                         `json:"generation"`
		LaunchID            string                         `json:"launch_id"`
		ParentLaunchID      string                         `json:"parent_launch_id"`
		ResourceProjectID   objectids.ProjectID            `json:"resource_project_id"`
		ProjectionProjectID objectids.ProjectID            `json:"projection_project_id"`
		ActorID             objectids.UserID               `json:"actor_id"`
		RootInputSHA256     string                         `json:"root_input_sha256"`
		ApplicationID       objectids.ApplicationID        `json:"application_id"`
		VersionID           objectids.ApplicationVersionID `json:"version_id"`
		Kind                string                         `json:"kind"`
		Depth               uint32                         `json:"depth"`
		AncestorIDs         []objectids.ApplicationID      `json:"ancestor_ids"`
		DefinitionSHA256    string                         `json:"definition_sha256"`
		GrantDigest         string                         `json:"grant_digest"`
		AllowedPurposes     []string                       `json:"allowed_purposes"`
		BudgetEpoch         int64                          `json:"budget_epoch"`
		CallID              string                         `json:"call_id"`
		BatchEventID        string                         `json:"batch_event_id"`
		Ordinal             uint32                         `json:"ordinal"`
		ArgumentsSHA256     string                         `json:"arguments_sha256"`
		AdmittedClaimID     string                         `json:"admitted_claim_id"`
		AdmittedLeaseEpoch  int64                          `json:"admitted_lease_epoch"`
	}{
		ExecutionID:         r.ExecutionID,
		Generation:          r.Generation,
		LaunchID:            r.LaunchID,
		ParentLaunchID:      r.ParentLaunchID,
		ResourceProjectID:   r.ResourceProjectID,
		ProjectionProjectID: r.ProjectionProjectID,
		ActorID:             r.ActorID,
		RootInputSHA256:     r.RootInputSHA256,
		ApplicationID:       r.ApplicationID,
		VersionID:           r.VersionID,
		Kind:                r.Kind,
		Depth:               r.Depth,
		AncestorIDs:         ancestors,
		DefinitionSHA256:    r.DefinitionSHA256,
		GrantDigest:         r.GrantDigest,
		AllowedPurposes:     purposes,
		BudgetEpoch:         r.BudgetEpoch,
		CallID:              r.CallID,
		BatchEventID:        r.BatchEventID,
		Ordinal:             r.Ordinal,
		ArgumentsSHA256:     r.ArgumentsSHA256,
		AdmittedClaimID:     r.AdmittedClaimID,
		AdmittedLeaseEpoch:  r.AdmittedLeaseEpoch,
	})
	return scope.Digest(append([]byte("elitea.runtime.delegated-launch-receipt.v1\x00"), payload...))
}

func validateDelegatedLaunchReceipt(r delegatedLaunchReceipt) bool {
	if !scope.ValidDigest(r.LaunchID) || !scope.ValidDigest(r.DigestSHA256) ||
		!r.ResourceProjectID.Valid() || !r.ProjectionProjectID.Valid() || !r.ActorID.Valid() ||
		!scope.ValidDigest(r.RootInputSHA256) || !r.ApplicationID.Valid() || !r.VersionID.Valid() ||
		(r.Kind != "agent" && r.Kind != "pipeline" && r.Kind != toolkitlaunch.Kind) ||
		r.Depth < 1 || r.Depth > maxDelegatedLaunchDepth ||
		!scope.ValidDigest(r.DefinitionSHA256) ||
		(r.GrantDigest != "" && !scope.ValidDigest(r.GrantDigest)) ||
		r.BudgetEpoch < 1 || !boundedLaunchText(r.CallID, 1024) || !boundedLaunchText(r.BatchEventID, 1024) ||
		r.Ordinal < 1 || r.Ordinal > maxDelegatedLaunchOrdinal || !scope.ValidDigest(r.ArgumentsSHA256) ||
		(r.State != "admitted" && r.State != "revoked") ||
		!boundedLaunchText(r.AdmittedClaimID, 256) || r.AdmittedLeaseEpoch < 1 {
		return false
	}
	if r.ParentLaunchID == "" {
		if r.Depth != 1 || len(r.AncestorIDs) != 0 {
			return false
		}
	} else {
		if !scope.ValidDigest(r.ParentLaunchID) || r.ParentLaunchID == r.LaunchID ||
			r.Depth < 2 || len(r.AncestorIDs) != int(r.Depth)-1 {
			return false
		}
	}
	if slices.Contains(r.AncestorIDs, r.ApplicationID) {
		return false
	}
	for _, purpose := range r.AllowedPurposes {
		if !scope.Purpose(purpose).Valid() {
			return false
		}
	}
	expectedID := delegatedLaunchID(r.ExecutionID, r.Generation, r.RootInputSHA256, r.ParentLaunchID, r.CallID, r.BatchEventID, r.Ordinal)
	return r.LaunchID == expectedID && r.DigestSHA256 == delegatedLaunchDigest(r)
}

func scanDelegatedLaunchReceipt(row sqlRow) (delegatedLaunchReceipt, bool, error) {
	var (
		r              delegatedLaunchReceipt
		parentLaunchID *string
		gen            int64
		depth          int16
		ordinal        int32
	)
	err := row.Scan(
		&r.ExecutionID, &gen, &r.LaunchID, &r.DigestSHA256, &parentLaunchID,
		&r.ResourceProjectID, &r.ProjectionProjectID, &r.ActorID, &r.RootInputSHA256,
		&r.ApplicationID, &r.VersionID, &r.Kind, &depth, &r.AncestorIDs, &r.DefinitionSHA256,
		&r.GrantDigest, &r.AllowedPurposes, &r.BudgetEpoch, &r.CallID, &r.BatchEventID,
		&ordinal, &r.ArgumentsSHA256, &r.State, &r.AdmittedClaimID, &r.AdmittedLeaseEpoch,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return delegatedLaunchReceipt{}, false, nil
		}
		return delegatedLaunchReceipt{}, false, scope.ErrUnavailable
	}
	if gen <= 0 || depth < 1 || ordinal < 1 {
		return delegatedLaunchReceipt{}, true, scope.ErrDenied
	}
	r.Generation = uint64(gen)
	r.Depth = uint32(depth)
	r.Ordinal = uint32(ordinal)
	if parentLaunchID != nil {
		r.ParentLaunchID = *parentLaunchID
	}
	if r.AncestorIDs == nil {
		r.AncestorIDs = []objectids.ApplicationID{}
	}
	if r.AllowedPurposes == nil {
		r.AllowedPurposes = []string{}
	}
	if !validateDelegatedLaunchReceipt(r) {
		return delegatedLaunchReceipt{}, true, scope.ErrDenied
	}
	return r, true, nil
}

func lookupDelegatedLaunchReceiptTx(ctx context.Context, tx sqlExecutor, executionID string, generation uint64, launchID string) (delegatedLaunchReceipt, bool, error) {
	if tx == nil || executionID == "" || generation == 0 || !scope.ValidDigest(launchID) {
		return delegatedLaunchReceipt{}, false, scope.ErrDenied
	}
	row := tx.QueryRow(ctx, `
SELECT execution_id, generation, launch_id, digest_sha256, parent_launch_id,
       resource_project_id, projection_project_id, actor_id, root_input_sha256,
       application_id, version_id, kind, depth, ancestor_ids, definition_sha256,
       grant_digest, allowed_purposes, budget_epoch, call_id, batch_event_id,
       ordinal, arguments_sha256, state, admitted_claim_id, admitted_lease_epoch
FROM elitea_runtime.execution_delegated_launches
WHERE execution_id = $1 AND generation = $2 AND launch_id = $3
FOR SHARE`, executionID, int64(generation), launchID)
	return scanDelegatedLaunchReceipt(row)
}

func readFanoutWakePredecessorTx(ctx context.Context, tx sqlExecutor, wakeExecID string, projectID objectids.ProjectID) (string, string, int64, bool, error) {
	rows, err := tx.Query(ctx, `
SELECT root_response_id::text, parked_execution_id, parked_generation
FROM elitea_runtime.execution_interrupt_wakes
WHERE wake_execution_id = $1
  AND project_id = $2
  AND kind = 'fanout_wake'
  AND state IN ('ADMITTED', 'DONE')
ORDER BY decision_revision DESC
LIMIT 2
FOR SHARE`, wakeExecID, projectID)
	if err != nil {
		return "", "", 0, false, scope.ErrUnavailable
	}
	type wakePred struct {
		rootResponseID string
		predExecID     string
		predGen        int64
	}
	var preds []wakePred
	for rows.Next() {
		var p wakePred
		if err := rows.Scan(&p.rootResponseID, &p.predExecID, &p.predGen); err != nil {
			rows.Close()
			return "", "", 0, false, scope.ErrUnavailable
		}
		preds = append(preds, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", "", 0, false, scope.ErrUnavailable
	}
	rows.Close()
	if len(preds) == 0 {
		return "", "", 0, false, nil
	}
	if len(preds) > 1 {
		return "", "", 0, true, scope.ErrDenied
	}
	return preds[0].rootResponseID, preds[0].predExecID, preds[0].predGen, true, nil
}

func verifyPredecessorLaunchLineageTx(
	ctx context.Context,
	tx sqlExecutor,
	predExecID string,
	predGen uint64,
	candidate delegatedLaunchReceipt,
	req agentexecutionapp.AdmitDelegatedLaunchRequest,
	appID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
	kind string,
	parentReceipt *delegatedLaunchReceipt,
	derivedAncestors []objectids.ApplicationID,
) error {
	if candidate.ArgumentsSHA256 != req.ArgumentsSHA256 ||
		candidate.ApplicationID != appID ||
		candidate.VersionID != versionID ||
		candidate.Kind != kind {
		return scope.ErrDenied
	}
	if req.ParentLaunchID == "" {
		if candidate.ParentLaunchID != "" || candidate.Depth != 1 || len(candidate.AncestorIDs) != 0 {
			return scope.ErrDenied
		}
		return nil
	}
	if parentReceipt == nil || candidate.ParentLaunchID == "" ||
		candidate.Depth != parentReceipt.Depth+1 ||
		!slices.Equal(candidate.AncestorIDs, derivedAncestors) {
		return scope.ErrDenied
	}
	predParentID := candidate.ParentLaunchID
	wakeCur := *parentReceipt
	seenPred := map[string]bool{candidate.LaunchID: true}
	seenWake := map[string]bool{wakeCur.LaunchID: true}
	for step := 0; step < maxDelegatedLaunchDepth; step++ {
		if predParentID == "" || seenPred[predParentID] {
			return scope.ErrDenied
		}
		seenPred[predParentID] = true
		predParent, err := readDelegatedLaunchReceiptTx(ctx, tx, predExecID, predGen, predParentID)
		if err != nil {
			return err
		}
		if predParent.State != "admitted" || wakeCur.State != "admitted" ||
			predParent.CallID != wakeCur.CallID ||
			predParent.BatchEventID != wakeCur.BatchEventID ||
			predParent.Ordinal != wakeCur.Ordinal ||
			predParent.ApplicationID != wakeCur.ApplicationID ||
			predParent.VersionID != wakeCur.VersionID ||
			predParent.Kind != wakeCur.Kind ||
			predParent.ArgumentsSHA256 != wakeCur.ArgumentsSHA256 ||
			predParent.Depth != wakeCur.Depth {
			return scope.ErrDenied
		}
		if predParent.ParentLaunchID == "" && wakeCur.ParentLaunchID == "" {
			if predParent.Depth != 1 || len(predParent.AncestorIDs) != 0 || len(wakeCur.AncestorIDs) != 0 {
				return scope.ErrDenied
			}
			return nil
		}
		if predParent.ParentLaunchID == "" || wakeCur.ParentLaunchID == "" || seenWake[wakeCur.ParentLaunchID] {
			return scope.ErrDenied
		}
		seenWake[wakeCur.ParentLaunchID] = true
		nextWake, err := readDelegatedLaunchReceiptTx(ctx, tx, wakeCur.ExecutionID, wakeCur.Generation, wakeCur.ParentLaunchID)
		if err != nil {
			return err
		}
		predParentID = predParent.ParentLaunchID
		wakeCur = nextWake
	}
	return scope.ErrDenied
}

// findPredecessorDelegatedLaunchTx walks the verified fanout_wake predecessor
// chain (bounded, cycle-guarded, FOR SHARE) to locate a prior launch receipt
// for the same call lineage slot. Any malformed, cyclic, conflicting, or
// over-depth chain fails closed with scope.ErrDenied rather than falling
// through to a fresh spawn charge.
func findPredecessorDelegatedLaunchTx(
	ctx context.Context,
	tx sqlExecutor,
	wakeExecID string,
	req agentexecutionapp.AdmitDelegatedLaunchRequest,
	appID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
	kind string,
	parentReceipt *delegatedLaunchReceipt,
	derivedAncestors []objectids.ApplicationID,
) (delegatedLaunchReceipt, bool, error) {
	seen := map[string]bool{wakeExecID: true}
	curExecID := wakeExecID
	expectedRootResponseID := ""
	for hop := 0; hop < maxFanoutWakePredecessorHops; hop++ {
		rootResponseID, predExecID, predGen, ok, err := readFanoutWakePredecessorTx(ctx, tx, curExecID, req.ProjectID)
		if err != nil {
			return delegatedLaunchReceipt{}, ok, err
		}
		if !ok {
			return delegatedLaunchReceipt{}, false, nil
		}
		if rootResponseID == "" {
			return delegatedLaunchReceipt{}, true, scope.ErrDenied
		}
		if expectedRootResponseID == "" {
			expectedRootResponseID = rootResponseID
		} else if rootResponseID != expectedRootResponseID {
			return delegatedLaunchReceipt{}, true, scope.ErrDenied
		}
		if predExecID == "" || predGen <= 0 || seen[predExecID] {
			return delegatedLaunchReceipt{}, true, scope.ErrDenied
		}
		seen[predExecID] = true
		row := tx.QueryRow(ctx, `
SELECT execution_id, generation, launch_id, digest_sha256, parent_launch_id,
       resource_project_id, projection_project_id, actor_id, root_input_sha256,
       application_id, version_id, kind, depth, ancestor_ids, definition_sha256,
       grant_digest, allowed_purposes, budget_epoch, call_id, batch_event_id,
       ordinal, arguments_sha256, state, admitted_claim_id, admitted_lease_epoch
FROM elitea_runtime.execution_delegated_launches
WHERE execution_id = $1 AND generation = $2
  AND call_id = $3 AND batch_event_id = $4 AND ordinal = $5
FOR SHARE`, predExecID, predGen, req.CallID, req.BatchEventID, int32(req.Ordinal))
		candidate, found, scanErr := scanDelegatedLaunchReceipt(row)
		if scanErr != nil {
			return delegatedLaunchReceipt{}, found, scanErr
		}
		if found {
			if err := verifyPredecessorLaunchLineageTx(
				ctx, tx, predExecID, uint64(predGen), candidate, req,
				appID, versionID, kind, parentReceipt, derivedAncestors,
			); err != nil {
				return delegatedLaunchReceipt{}, true, err
			}
			return candidate, true, nil
		}
		curExecID = predExecID
	}
	_, _, _, more, err := readFanoutWakePredecessorTx(ctx, tx, curExecID, req.ProjectID)
	if err != nil {
		return delegatedLaunchReceipt{}, more, err
	}
	if more {
		return delegatedLaunchReceipt{}, true, scope.ErrDenied
	}
	return delegatedLaunchReceipt{}, false, nil
}

// admittedLaunchVersion is the version of the receipt that the launch slot of
// req already has, on this execution or on one it continues. It checks no more
// than the slot and the item: the admission reads the same receipt again and
// verifies it in full before it replays it.
func admittedLaunchVersion(
	ctx context.Context, tx sqlExecutor, req agentexecutionapp.AdmitDelegatedLaunchRequest, executionID, launchID string,
) (objectids.ApplicationVersionID, bool, error) {
	none := objectids.ApplicationVersionID{}
	receipt, found, err := lookupDelegatedLaunchReceiptTx(ctx, tx, executionID, req.ParentGeneration, launchID)
	if err != nil && !errors.Is(err, scope.ErrDenied) {
		return none, false, fmt.Errorf("look for the receipt of a repeated launch: %w", err)
	}
	if found {
		return receipt.VersionID, receipt.ApplicationID == objectids.ApplicationID(req.ID), nil
	}
	seen := map[string]bool{executionID: true}
	for range maxFanoutWakePredecessorHops {
		_, previous, generation, ok, err := readFanoutWakePredecessorTx(ctx, tx, executionID, req.ProjectID)
		if errors.Is(err, scope.ErrDenied) || (err == nil && (!ok || previous == "" || seen[previous])) {
			return none, false, nil
		}
		if err != nil {
			return none, false, fmt.Errorf("look for the earlier run of a repeated launch: %w", err)
		}
		seen[previous], executionID = true, previous
		var version objectids.ApplicationVersionID
		err = tx.QueryRow(ctx, `
SELECT version_id FROM elitea_runtime.execution_delegated_launches
WHERE execution_id = $1 AND generation = $2 AND call_id = $3 AND batch_event_id = $4 AND ordinal = $5 AND application_id = $6`,
			previous, generation, req.CallID, req.BatchEventID, int32(req.Ordinal), req.ID).Scan(&version)
		if err == nil {
			return version, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return none, false, fmt.Errorf("read the receipt of a repeated launch: %w", err)
		}
	}
	return none, false, nil
}

func readDelegatedLaunchReceiptTx(ctx context.Context, tx sqlExecutor, executionID string, generation uint64, launchID string) (delegatedLaunchReceipt, error) {
	r, found, err := lookupDelegatedLaunchReceiptTx(ctx, tx, executionID, generation, launchID)
	if err != nil {
		return delegatedLaunchReceipt{}, err
	}
	if !found {
		return delegatedLaunchReceipt{}, scope.ErrDenied
	}
	return r, nil
}

func launchAllowsPurpose(allowed []string, purpose scope.Purpose) bool {
	return purpose.Valid() && slices.Contains(allowed, string(purpose))
}

func maxRequestedMemberDepth(members []scope.RequestedMember) int {
	maxDepth := 0
	for _, member := range members {
		if member.MemberPath == "" {
			continue
		}
		depth := strings.Count(member.MemberPath, "/") + 1
		if depth > maxDepth {
			maxDepth = depth
		}
	}
	return maxDepth
}

func validOrchestratorLaunchChildThread(parentThread string, r delegatedLaunchReceipt, childThread string) bool {
	if childThread == scope.OrchestratorLaunchChildThread(parentThread, r.LaunchID, r.DigestSHA256) {
		return true
	}
	return childThread == scope.OrchestratorLaunchDurableThread(
		parentThread,
		r.BatchEventID,
		r.Ordinal,
		r.CallID,
		r.ArgumentsSHA256,
		r.ApplicationID,
		r.VersionID,
	)
}

func verifyDelegatedLaunchWireAdmittedTx(ctx context.Context, tx sqlExecutor, wire scope.Wire, expectedParentLaunchID string) (delegatedLaunchReceipt, error) {
	if wire.Family.Kind != "orchestrator_launch" || wire.Family.DelegatedLaunch == nil || wire.Family.DelegatedLaunch.Validate() != nil {
		return delegatedLaunchReceipt{}, scope.ErrDenied
	}
	r, err := readDelegatedLaunchReceiptTx(ctx, tx, wire.ExecutionID, wire.Generation, wire.Family.DelegatedLaunch.LaunchID)
	if err != nil {
		return delegatedLaunchReceipt{}, err
	}
	if r.State != "admitted" ||
		r.DigestSHA256 != wire.Family.DelegatedLaunch.DigestSHA256 ||
		r.ResourceProjectID != wire.ResourceProjectID ||
		r.ProjectionProjectID != wire.ProjectionProjectID ||
		r.ActorID != wire.ActorID ||
		r.RootInputSHA256 != wire.RootInputSHA256 ||
		r.ApplicationID != wire.Selected.ApplicationID ||
		r.VersionID != wire.Selected.VersionID ||
		wire.Selected.MemberPath != "" ||
		r.DefinitionSHA256 != wire.Selected.FrozenDefinitionSHA256 ||
		r.CallID != wire.Family.OriginalCallID ||
		scope.Digest([]byte(r.BatchEventID)) != wire.Family.OriginalBatchSHA256 ||
		r.Ordinal != wire.Family.Ordinal ||
		r.ArgumentsSHA256 != wire.Family.InputSHA256 ||
		!validOrchestratorLaunchChildThread(wire.Family.ParentThreadID, r, wire.Family.ChildThreadID) {
		return delegatedLaunchReceipt{}, scope.ErrDenied
	}
	if wire.Parent == nil {
		if expectedParentLaunchID != "" || r.ParentLaunchID != "" || r.Depth != 1 {
			return delegatedLaunchReceipt{}, scope.ErrDenied
		}
	} else {
		if !scope.ValidDigest(expectedParentLaunchID) || r.ParentLaunchID != expectedParentLaunchID || r.Depth < 2 {
			return delegatedLaunchReceipt{}, scope.ErrDenied
		}
	}
	for _, purpose := range wire.Purposes {
		if !launchAllowsPurpose(r.AllowedPurposes, purpose) {
			return delegatedLaunchReceipt{}, scope.ErrDenied
		}
	}
	return r, nil
}

// verifyDelegatedLaunchChainTx verifies every orchestrator_launch scope in a
// leaf-to-root locked scope chain against its immediate parent scope's
// DelegatedLaunch.LaunchID (or empty string at root).
func verifyDelegatedLaunchChainTx(ctx context.Context, tx sqlExecutor, chain []scope.Wire) error {
	for i := range chain {
		if chain[i].Family.Kind != "orchestrator_launch" {
			continue
		}
		expectedParentLaunchID := ""
		if chain[i].Parent != nil {
			if i+1 >= len(chain) || chain[i+1].Family.Kind != "orchestrator_launch" || chain[i+1].Family.DelegatedLaunch == nil {
				return scope.ErrDenied
			}
			expectedParentLaunchID = chain[i+1].Family.DelegatedLaunch.LaunchID
		}
		if _, err := verifyDelegatedLaunchWireAdmittedTx(ctx, tx, chain[i], expectedParentLaunchID); err != nil {
			return err
		}
	}
	return nil
}

func memberPathTierCount(path string) int {
	if path == "" {
		return 0
	}
	return strings.Count(path, "/") + 1
}

// enclosingScopeStaticDepthFromChainTx accumulates static member path tiers
// plus agent_native/agent_graph hops from a leaf-to-root parent scope chain
// already loaded and verified by readRegisteredWithRootAndChain. When an
// enclosing orchestrator_launch scope is reached, its admitted receipt depth
// anchors the accumulated static tiers. Root agent_native/agent_graph scopes
// (parent == nil) consume one hop because their selected child sits at
// MemberPath == "", whereas root map_item/parallel_branch scopes start their
// owned-agent MemberPath at one segment and add zero extra hops.
func enclosingScopeStaticDepthFromChainTx(
	ctx context.Context,
	tx sqlExecutor,
	claim storage.ContentClaim,
	chain []scope.Wire,
	parentMemberPath string,
) (int, error) {
	staticTiers := memberPathTierCount(parentMemberPath)
	for i := range chain {
		w := chain[i]
		if w.Family.Kind == "orchestrator_launch" {
			if w.Family.DelegatedLaunch == nil {
				return 0, scope.ErrDenied
			}
			receipt, err := readDelegatedLaunchReceiptTx(ctx, tx, claim.ExecutionID, claim.Generation, w.Family.DelegatedLaunch.LaunchID)
			if err != nil {
				return 0, err
			}
			return int(receipt.Depth) + staticTiers, nil
		}
		if w.Family.Kind == "agent_native" || w.Family.Kind == "agent_graph" {
			staticTiers++
		}
		if w.Parent != nil {
			if i+1 >= len(chain) {
				return 0, scope.ErrDenied
			}
			member, err := chain[i+1].Member(w.Family.ParentThreadID)
			if err != nil {
				return 0, scope.ErrDenied
			}
			staticTiers += memberPathTierCount(member.MemberPath)
		}
	}
	return staticTiers, nil
}
