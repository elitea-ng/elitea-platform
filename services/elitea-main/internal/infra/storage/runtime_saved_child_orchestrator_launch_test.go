package storage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
)

func TestCaptureSavedChildCatalogOrchestratorLaunch(t *testing.T) {
	projectID := objectids.ProjectIDFromTestNumber(7)
	actorID := objectids.UserIDFromTestNumber(9)
	parentRaw := json.RawMessage(`{"agent_type":"agent","instructions":"Unpinned orchestrator."}`)
	agentApp := objectids.ApplicationIDFromTestNumber(31)
	agentVer := objectids.ApplicationVersionIDFromTestNumber(41)
	agentRaw := json.RawMessage(`{"agent_type":"agent","instructions":"Helper agent instructions."}`)
	agentDigest := scope.FrozenDefinitionDigest(projectID, agentApp, agentVer, agentRaw)

	pipeApp := objectids.ApplicationIDFromTestNumber(51)
	pipeVer := objectids.ApplicationVersionIDFromTestNumber(61)
	pipeRaw, err := json.Marshal(map[string]any{
		"agent_type":   "pipeline",
		"instructions": "entry_point: step1\nnodes:\n  - id: step1\n    type: code\n    language: python\n    code: '1'\n    input: []\n    output: [res]\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	pipeRaw, err = FreezeHTTPChildVersion(pipeApp, pipeVer, pipeRaw)
	if err != nil {
		t.Fatal(err)
	}
	pipeDigest := scope.FrozenDefinitionDigest(projectID, pipeApp, pipeVer, pipeRaw)

	source, err := NewRuntimeSavedChildCatalogSource(&savedChildScopeCaptureFixture{
		definitions: map[string]json.RawMessage{
			agentDigest: agentRaw,
			pipeDigest:  pipeRaw,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	parent := scope.OwningDefinition{
		ThreadID:             "root/thread",
		ResourceProjectID:    projectID,
		ActorID:              actorID,
		PreRedemptionVersion: parentRaw,
	}
	input := HTTPActionInput{ProjectID: projectID, ActorID: actorID}
	makeReq := func(appID objectids.ApplicationID, verID objectids.ApplicationVersionID, digest string) scope.Registration {
		launchID := scope.Digest([]byte("launch-" + appID.String()))
		launchDigest := scope.Digest([]byte("digest-" + appID.String()))
		childThread := scope.OrchestratorLaunchChildThread(parent.ThreadID, launchID, launchDigest)
		return scope.Registration{
			SchemaVersion: scope.Schema,
			Family: scope.OriginalFamily{
				Kind:                 "orchestrator_launch",
				ParentThreadID:       parent.ThreadID,
				ChildThreadID:        childThread,
				NodeID:               "launch_capability",
				Ordinal:              1,
				OriginalInvocationID: "inv-1",
				OriginalCallID:       "call-1",
				OriginalBatchSHA256:  scope.Digest([]byte("batch-1")),
				InputSHA256:          scope.Digest([]byte("{}")),
				CatalogSHA256:        scope.Digest([]byte("cat-1")),
				AdmittedThreads:      []string{childThread},
				DelegatedLaunch: &scope.DelegatedLaunchRef{
					LaunchID:     launchID,
					DigestSHA256: launchDigest,
				},
			},
			Selected: scope.SavedSelector{
				ApplicationID:          appID,
				VersionID:              verID,
				FrozenDefinitionSHA256: digest,
			},
			Purposes: []scope.Purpose{scope.NestedHTTP},
			Members: []scope.RequestedMember{{
				MemberPath:             "",
				ThreadID:               childThread,
				FrozenDefinitionSHA256: digest,
			}},
		}
	}

	// Happy paths: agent and pipeline both resolve without static SavedChildEdge on parent.
	agentCat, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, input, parent, makeReq(agentApp, agentVer, agentDigest))
	if err != nil || len(agentCat.Members) != 1 || agentCat.Members[0].FrozenDefinitionSHA256 != agentDigest {
		t.Fatalf("orchestrator_launch agent catalog failed: cat=%+v err=%v", agentCat, err)
	}
	pipeCat, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, input, parent, makeReq(pipeApp, pipeVer, pipeDigest))
	if err != nil || len(pipeCat.Members) != 1 || pipeCat.Members[0].FrozenDefinitionSHA256 != pipeDigest || len(pipeCat.Members[0].AllowedNodeIDs) != 1 {
		t.Fatalf("orchestrator_launch pipeline catalog failed: cat=%+v err=%v", pipeCat, err)
	}

	// Negative: SavedChildEdge still refuses orchestrator_launch directly.
	if _, err := SavedChildEdge(parentRaw, makeReq(agentApp, agentVer, agentDigest).Family, projectID); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("SavedChildEdge must reject orchestrator_launch, got %v", err)
	}

	// Negative: tampered definition digest fails closed.
	badDigest := makeReq(agentApp, agentVer, agentDigest)
	badDigest.Selected.FrozenDefinitionSHA256 = scope.Digest([]byte("tampered"))
	badDigest.Members[0].FrozenDefinitionSHA256 = badDigest.Selected.FrozenDefinitionSHA256
	if _, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, input, parent, badDigest); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("tampered digest must fail closed, got %v", err)
	}

	// Negative: non-empty Selected.MemberPath fails closed.
	badPath := makeReq(agentApp, agentVer, agentDigest)
	badPath.Selected.MemberPath = "step1"
	if _, err := source.CaptureSavedChildCatalog(context.Background(), ContentClaim{}, input, parent, badPath); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("non-empty Selected.MemberPath must fail closed, got %v", err)
	}
}
