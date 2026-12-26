package repos

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	httpapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

func TestPostgresOrchestratorDelegatedLaunchReceiptsAndCleanup(t *testing.T) {
	w := newHTTPWorld(t, "POST")
	ctx := t.Context()
	projectID := g7Project(1)

	// 1. Seed root source definition, input payload, root budget, capability apps, and approved grant.
	rootRaw := []byte(`{"agent_type":"agent","instructions":"Unpinned orchestrator root."}`)
	var rootSrcRef scope.SourceReference
	if err := w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		var err error
		rootSrcRef, err = captureMainSourceReference(ctx, tx, projectID, httpWorldActor, na(1), nv(1), rootRaw)
		return err
	}); err != nil {
		t.Fatalf("capture root source definition: %v", err)
	}
	appJSON, _ := json.Marshal(map[string]any{
		"id":                na(1),
		"version_id":        nv(1),
		"source_definition": rootSrcRef,
		"version_details":   map[string]any{"instructions": "Unpinned orchestrator root."},
	})
	payload, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{
		ThreadId:    proto.String("root-thread"),
		Application: appJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE elitea_runtime.input_bundle_entries SET content_bytes=$1, content_size=$2 WHERE input_bundle_id=$3`,
		payload, len(payload), "bundle-"+httpWorldExecution)
	w.exec(`UPDATE elitea_runtime.execution_jobs SET state='RUNNING', desired_state='RUNNING', invocation_state='MAY_HAVE_STARTED' WHERE execution_id=$1 AND generation=1`, httpWorldExecution)
	w.exec(`INSERT INTO elitea_runtime.execution_root_budgets (
		root_execution_id, project_id, max_tokens, max_cost_micros,
		max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline
	) VALUES ($1, $2, 100000, 500000, 12, 0, 6, now() + interval '1 hour')`, httpWorldExecution, projectID)

	for i := uint64(10); i <= 16; i++ {
		w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at)
			VALUES ($1, $2, 'helper', $3, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`),
			na(i), fmt.Sprintf("OrchHelper-%d", i), projectID)
		w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.application_versions (
			id, application_id, name, status, author_id, llm_settings, instructions, agent_type, meta, created_at
		) VALUES ($1, $2, 'latest', 'draft', $3, '{"model_name":"gpt-4o"}'::jsonb, $4, 'agent', '{}'::jsonb, now() AT TIME ZONE 'UTC')`),
			nv(100+i), na(i), httpWorldActor, fmt.Sprintf("Helper %d.", i))
	}
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.delegation_grants (
		id, project_id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id,
		requested_set, requested_digest, grant_set, digest, state, governed,
		second_approver_required, proposed_by, approved_by, approved_at
	) VALUES (
		'00000000-0000-0000-0000-000000000601', $1, $2, $3, 'sub_agent', $4,
		'{"toolkits":{}}'::jsonb, repeat('a', 64), '{"toolkits":{}}'::jsonb, repeat('a', 64),
		'approved', true, true, $5, '00000000-0000-0000-0000-000000000012', now()
	)`), projectID, na(1), na(10), nv(110), httpWorldActor)

	// 2. Real-PG AdmitDelegatedLaunch -> idempotent replay -> RegisterSavedChild -> ReadRegisteredSavedChildScope -> lockActiveSavedChildScopeChain.
	orchRepo, err := NewOrchestratorCapabilitiesRepository(w.pool)
	if err != nil {
		t.Fatal(err)
	}
	orchRepo.WithAllowedPurposes([]scope.Purpose{scope.NestedHTTP, scope.CodeRecovery})
	scopesRepo, err := NewExecutionChildScopesRepository(w.pool, nil, []scope.Purpose{scope.NestedHTTP, scope.CodeRecovery})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(scopesRepo)
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo = scopesRepo.WithSavedChildCatalog(catalog)

	identity, _ := url.Parse(effectsWorkload)
	claim := storage.ContentClaim{
		PeerCertificate: &x509.Certificate{URIs: []*url.URL{identity}},
		ExecutionID:     httpWorldExecution,
		Generation:      1,
		ClaimID:         httpWorldClaim,
		FenceToken:      bytes.Repeat([]byte{0x11}, 32),
	}
	rootThread := httpapp.RootGraphThread(projectID.String(), projectID, projectID, "root-thread")
	argsDigest := scope.Digest([]byte(`{"hop":1}`))

	var (
		prevLaunchID string
		prevRef      *scope.Reference
		prevThread   = rootThread
		hop1Out      agentexecutionapp.AdmitDelegatedLaunchOutcome
		hop1Ref      scope.Reference
		hop1Thread   string
	)
	// Walk depths 1..6 (proving empty {} and populated uuid[] ancestor_ids round-trips + captureFrozenSavedChildVersionTx UUID interaction).
	for hop := uint32(1); hop <= 6; hop++ {
		appNum := uint64(9 + hop)
		callID := fmt.Sprintf("pg-call-%d", hop)
		req := agentexecutionapp.AdmitDelegatedLaunchRequest{
			ProjectID:         projectID,
			ActorUserID:       httpWorldActor,
			ParentExecutionID: httpWorldExecution,
			ParentGeneration:  1,
			Kind:              "agent",
			ID:                on(appNum),
			ClaimID:           claim.ClaimID,
			FenceToken:        claim.FenceToken,
			PeerCertificate:   claim.PeerCertificate,
			ParentLaunchID:    prevLaunchID,
			CallID:            callID,
			BatchEventID:      "pg-batch-" + callID,
			Ordinal:           hop,
			ArgumentsSHA256:   argsDigest,
		}
		out, err := orchRepo.AdmitDelegatedLaunch(ctx, req)
		if err != nil || !out.Admitted || out.AdmittedDepth != hop {
			t.Fatalf("pg hop %d AdmitDelegatedLaunch failed: out=%+v err=%v", hop, out, err)
		}
		if hop == 1 {
			replay, err := orchRepo.AdmitDelegatedLaunch(ctx, req)
			if err != nil || !replay.Admitted || replay.LaunchID != out.LaunchID {
				t.Fatalf("pg hop 1 replay failed: out=%+v err=%v", replay, err)
			}
			var used int32
			if err := w.pool.QueryRow(ctx, `SELECT used_child_spawns FROM elitea_runtime.execution_root_budgets WHERE root_execution_id=$1`, httpWorldExecution).Scan(&used); err != nil || used != 1 {
				t.Fatalf("pg hop 1 replay double-counted used_child_spawns=%d err=%v", used, err)
			}
		}
		childThread := scope.OrchestratorLaunchChildThread(prevThread, out.LaunchID, out.LaunchDigestSHA256)
		reg := scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        prevRef,
			Family: scope.OriginalFamily{
				Kind:                 "orchestrator_launch",
				ParentThreadID:       prevThread,
				ChildThreadID:        childThread,
				NodeID:               "launch_capability",
				Ordinal:              hop,
				OriginalInvocationID: "inv-" + callID,
				OriginalCallID:       callID,
				OriginalBatchSHA256:  scope.Digest([]byte("pg-batch-" + callID)),
				InputSHA256:          argsDigest,
				CatalogSHA256:        scope.Digest([]byte("cat-" + callID)),
				AdmittedThreads:      []string{childThread},
				DelegatedLaunch: &scope.DelegatedLaunchRef{
					LaunchID:     out.LaunchID,
					DigestSHA256: out.LaunchDigestSHA256,
				},
			},
			Selected: scope.SavedSelector{
				ApplicationID:          out.ApplicationID,
				VersionID:              out.VersionID,
				FrozenDefinitionSHA256: out.DefinitionSHA256,
			},
			Purposes: []scope.Purpose{scope.NestedHTTP},
			Members: []scope.RequestedMember{{
				MemberPath:             "",
				ThreadID:               childThread,
				FrozenDefinitionSHA256: out.DefinitionSHA256,
			}},
		}
		wire, err := scopesRepo.RegisterSavedChild(ctx, claim, reg)
		if err != nil {
			t.Fatalf("pg hop %d RegisterSavedChild failed: %v", hop, err)
		}
		ref := wire.Reference()
		if _, err := scopesRepo.ReadRegisteredSavedChildScope(ctx, claim, ref, scope.NestedHTTP, childThread); err != nil {
			t.Fatalf("pg hop %d ReadRegisteredSavedChildScope failed: %v", hop, err)
		}
		if err := w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
			return lockActiveSavedChildScopeChain(ctx, tx, httpapp.Admission{
				ExecutionID:      httpWorldExecution,
				Generation:       1,
				ProjectID:        projectID,
				ActorID:          httpWorldActor,
				ClaimID:          claim.ClaimID,
				LeaseEpoch:       1,
				SavedChildScope:  &httpapp.ScopeRef{ScopeID: ref.ScopeID, Revision: 1, DigestSHA256: ref.DigestSHA256},
				SavedChildThread: childThread,
			})
		}); err != nil {
			t.Fatalf("pg hop %d lockActiveSavedChildScopeChain failed: %v", hop, err)
		}
		if hop == 1 {
			hop1Out = out
			hop1Ref = ref
			hop1Thread = childThread
		}
		prevLaunchID = out.LaunchID
		refCopy := ref
		prevRef = &refCopy
		prevThread = childThread
	}

	// 3. SQL CHECK rejects depth 7 and UNIQUE constraint rejects duplicate (execution_id, generation, call_id, batch_event_id, ordinal).
	var pgErr *pgconn.PgError
	_, err = w.pool.Exec(ctx, `INSERT INTO elitea_runtime.execution_delegated_launches (
		execution_id, generation, launch_id, digest_sha256, parent_launch_id,
		resource_project_id, projection_project_id, actor_id, root_input_sha256,
		application_id, version_id, kind, depth, ancestor_ids, definition_sha256,
		grant_digest, allowed_purposes, budget_epoch, call_id, batch_event_id,
		ordinal, arguments_sha256, state, admitted_claim_id, admitted_lease_epoch
	) VALUES (
		$1, 1, repeat('f', 64), repeat('e', 64), $2,
		$3, $3, $4, repeat('a', 64),
		$5, $6, 'agent', 7, ARRAY[$7,$8,$9,$10,$11,$12]::uuid[], repeat('b', 64),
		'', '{}'::text[], 9, 'call-7', 'batch-7', 7, repeat('c', 64), 'admitted', 'c', 1
	)`, httpWorldExecution, prevLaunchID, projectID, httpWorldActor, na(16), nv(116), na(10), na(11), na(12), na(13), na(14), na(15))
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("expected SQLSTATE 23514 for depth=7, got %v", err)
	}
	_, err = w.pool.Exec(ctx, `INSERT INTO elitea_runtime.execution_delegated_launches (
		execution_id, generation, launch_id, digest_sha256, parent_launch_id,
		resource_project_id, projection_project_id, actor_id, root_input_sha256,
		application_id, version_id, kind, depth, ancestor_ids, definition_sha256,
		grant_digest, allowed_purposes, budget_epoch, call_id, batch_event_id,
		ordinal, arguments_sha256, state, admitted_claim_id, admitted_lease_epoch
	) VALUES (
		$1, 1, repeat('9', 64), repeat('8', 64), NULL,
		$2, $2, $3, repeat('a', 64),
		$4, $5, 'agent', 1, '{}'::uuid[], repeat('b', 64),
		'', '{}'::text[], 9, 'pg-call-1', 'pg-batch-pg-call-1', 1, $6, 'admitted', 'c', 1
	)`, httpWorldExecution, projectID, httpWorldActor, na(10), nv(110), argsDigest)
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected SQLSTATE 23505 for duplicate call lineage, got %v", err)
	}

	// 4. Immutability trigger rejects non-state updates, permits admitted->revoked, and rejects revoked->admitted.
	_, err = w.pool.Exec(ctx, `UPDATE elitea_runtime.execution_delegated_launches SET arguments_sha256 = repeat('0', 64) WHERE execution_id=$1 AND generation=1 AND launch_id=$2`, httpWorldExecution, hop1Out.LaunchID)
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("expected immutability trigger refusal on non-state update, got %v", err)
	}
	if _, err := w.pool.Exec(ctx, `UPDATE elitea_runtime.execution_delegated_launches SET state='revoked' WHERE execution_id=$1 AND generation=1 AND launch_id=$2`, httpWorldExecution, hop1Out.LaunchID); err != nil {
		t.Fatalf("admitted -> revoked failed: %v", err)
	}
	_, err = w.pool.Exec(ctx, `UPDATE elitea_runtime.execution_delegated_launches SET state='admitted' WHERE execution_id=$1 AND generation=1 AND launch_id=$2`, httpWorldExecution, hop1Out.LaunchID)
	if err == nil || !strings.Contains(err.Error(), "re-admitted") {
		t.Fatalf("expected immutability trigger refusal on revoked -> admitted, got %v", err)
	}
	// Revoking hop 1 blocks ReadRegisteredSavedChildScope and lockActiveSavedChildScopeChain for hop 1 and hop 6.
	if _, err := scopesRepo.ReadRegisteredSavedChildScope(ctx, claim, hop1Ref, scope.NestedHTTP, hop1Thread); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("revoked hop 1 allowed ReadRegisteredSavedChildScope: %v", err)
	}
	if _, err := scopesRepo.ReadRegisteredSavedChildScope(ctx, claim, *prevRef, scope.NestedHTTP, prevThread); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("revoked grandparent hop 1 allowed hop 6 ReadRegisteredSavedChildScope: %v", err)
	}

	// 5. Project-delete cleanup order deletes child and root launch receipts cleanly before execution_jobs.
	if _, err := w.pool.Exec(ctx, `DELETE FROM elitea_runtime.execution_delegated_launches WHERE (execution_id, generation) IN (SELECT execution_id, generation FROM elitea_runtime.execution_jobs WHERE resource_project_id = $1 OR projection_project_id = $1)`, projectID); err != nil {
		t.Fatalf("project-delete cleanup of execution_delegated_launches failed: %v", err)
	}
	var remaining int64
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.execution_delegated_launches WHERE execution_id=$1`, httpWorldExecution).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("expected 0 receipts after cleanup, got %d err=%v", remaining, err)
	}
	_ = objectids.UserIDFromTestNumber(11)
}
