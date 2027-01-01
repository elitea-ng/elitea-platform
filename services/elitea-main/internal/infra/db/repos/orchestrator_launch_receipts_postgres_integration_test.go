package repos

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	httpapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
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
			governed := req
			governed.Mode, governed.VersionID = chatdiscovery.ModeGoverned, on(999) // what the worker was shown is another version
			if replay, err = orchRepo.AdmitDelegatedLaunch(ctx, governed); err != nil || !replay.Admitted || replay.LaunchID != out.LaunchID || replay.VersionID != out.VersionID {
				t.Fatalf("pg hop 1 replay after legacy failed: out=%+v err=%v", replay, err)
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

func TestPostgresFanoutWakeBudgetCarryoverReplayAndHardening(t *testing.T) {
	w := newHTTPWorld(t, "POST")
	ctx := t.Context()
	projectID := g7Project(1)

	seedJob := func(execID string, payload []byte) storage.ContentClaim {
		w.exec(`INSERT INTO elitea_runtime.input_bundles (input_bundle_id, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by)
			SELECT 'bundle-'||$2, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by
			FROM elitea_runtime.input_bundles WHERE input_bundle_id='bundle-'||$1
			ON CONFLICT (input_bundle_id) DO NOTHING`, httpWorldExecution, execID)
		w.exec(`INSERT INTO elitea_runtime.input_bundle_entries (input_bundle_id, entry_id, entry_version, semantic_role, media_type, content_digest, content_size, content_reference, classification, required_grant_audience, content_bytes)
			SELECT 'bundle-'||$2, entry_id, entry_version, semantic_role, media_type, sha256($3), octet_length($3), content_reference, classification, required_grant_audience, $3
			FROM elitea_runtime.input_bundle_entries WHERE input_bundle_id='bundle-'||$1
			ON CONFLICT (input_bundle_id, entry_id) DO NOTHING`, httpWorldExecution, execID, payload)
		w.exec(`INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state, invocation_state, admitted_at)
			SELECT $2, 1, 'cmd-'||$2, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, 'bundle-'||$2, sha256(convert_to($2::text,'UTF8')), idempotency_scope, 'idem-'||$2, 'RUNNING', 'RUNNING', 'MAY_HAVE_STARTED', admitted_at
			FROM elitea_runtime.execution_jobs WHERE execution_id=$1 AND generation=1`, httpWorldExecution, execID)
		w.admit(execID)
		return w.access(execID, projectID, "claim-"+execID, 1, 0x22)
	}

	rootRaw := []byte(`{"agent_type":"agent","instructions":"Unpinned orchestrator root."}`)
	var rootSrcRef scope.SourceReference
	if err := w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		var err error
		rootSrcRef, err = captureMainSourceReference(ctx, tx, projectID, httpWorldActor, na(1), nv(1), rootRaw)
		return err
	}); err != nil {
		t.Fatalf("capture root source: %v", err)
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

	e0Exec := httpWorldExecution
	e1Exec := "e1000000000000000000000000000001"
	e2Exec := "e2000000000000000000000000000002"
	e3Exec := "e3000000000000000000000000000003"
	eCondExec := "ec00000000000000000000000000000c"
	eExpExec := "ee00000000000000000000000000000e"
	e1Claim := seedJob(e1Exec, payload)
	e2Claim := seedJob(e2Exec, payload)
	e3Claim := seedJob(e3Exec, payload)
	eCondClaim := seedJob(eCondExec, payload)
	eExpClaim := seedJob(eExpExec, payload)

	// Record run chain E0 -> E1 where E0 holds the authoritative budget (used=3, epoch=7)
	// and E1 holds an unused row (used=0, epoch=1).
	e0Deadline := time.Now().UTC().Add(45 * time.Minute).Truncate(time.Microsecond)
	w.exec(`INSERT INTO elitea_runtime.execution_root_budgets (
		root_execution_id, project_id, max_tokens, max_cost_micros,
		max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline, epoch
	) VALUES ($1, $2, 100000, 500000, 12, 3, 6, $3, 7)`, e0Exec, projectID, e0Deadline)
	w.exec(`INSERT INTO elitea_runtime.execution_root_budgets (
		root_execution_id, project_id, max_tokens, max_cost_micros,
		max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline, epoch
	) VALUES ($1, $2, 100000, 500000, 12, 0, 6, now() + interval '4 hours', 1)`, e1Exec, projectID)
	w.exec(`INSERT INTO elitea_runtime.run_chains (root_execution_id, project_id, owner_user_id, conversation_uuid, origin, grant_id, grant_json, max_continuations, deadline, last_execution_id)
		VALUES ($1, $2, $3, '00000000-0000-0000-0000-000000000777', 'cloud', '00000000-0000-0000-0000-000000000778', '{}'::jsonb, 10, now() + interval '1 hour', $1)`, e0Exec, projectID, httpWorldActor)
	w.exec(`INSERT INTO elitea_runtime.run_chain_links (execution_id, root_execution_id, continuation_index, kind)
		VALUES ($1, $1, 0, 'root'), ($2, $1, 1, 'step_limit')`, e0Exec, e1Exec)

	// 1. Carryover through run_chain_links (E1 -> wake E2) copies E0's used=3, epoch=7, deadline=e0Deadline.
	if err := w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		return recordRootBudgetTx(ctx, tx, agentexecutionapp.Admission{
			RootBudget: &agentexecutionapp.RootBudget{
				RootExecutionID: e2Exec, ProjectID: projectID,
				MaxTokens: 999999, MaxCostMicros: 999999, MaxChildSpawns: 99, MaxDelegationDepth: 6,
				HardDeadline: time.Now().UTC().Add(10 * time.Hour),
			},
			CurrentFanoutWakeTurn: &agentexecutionapp.CurrentFanoutWakeTurn{ParkedExecutionID: e1Exec, ParkedGeneration: 1},
		}, projectID)
	}); err != nil {
		t.Fatalf("E1->E2 budget carryover failed: %v", err)
	}
	var gotUsed int32
	var gotEpoch int64
	var gotDeadline time.Time
	if err := w.pool.QueryRow(ctx, `SELECT used_child_spawns, epoch, hard_deadline FROM elitea_runtime.execution_root_budgets WHERE root_execution_id=$1`, e2Exec).Scan(&gotUsed, &gotEpoch, &gotDeadline); err != nil {
		t.Fatal(err)
	}
	if gotUsed != 3 || gotEpoch != 7 || !gotDeadline.UTC().Equal(e0Deadline) {
		t.Fatalf("run_chain_links carryover drifted: used=%d epoch=%d deadline=%v (want 3, 7, %v)", gotUsed, gotEpoch, gotDeadline.UTC(), e0Deadline)
	}

	// Multi-wake monotonic carryover E2 -> E3.
	if err := w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		return recordRootBudgetTx(ctx, tx, agentexecutionapp.Admission{
			RootBudget: &agentexecutionapp.RootBudget{RootExecutionID: e3Exec, ProjectID: projectID},
			CurrentFanoutWakeTurn: &agentexecutionapp.CurrentFanoutWakeTurn{
				ParkedExecutionID: e2Exec, ParkedGeneration: 1,
			},
		}, projectID)
	}); err != nil {
		t.Fatalf("E2->E3 budget carryover failed: %v", err)
	}
	if err := w.pool.QueryRow(ctx, `SELECT used_child_spawns, epoch FROM elitea_runtime.execution_root_budgets WHERE root_execution_id=$1`, e3Exec).Scan(&gotUsed, &gotEpoch); err != nil || gotUsed != 3 || gotEpoch != 7 {
		t.Fatalf("E2->E3 carryover mismatch: used=%d epoch=%d err=%v", gotUsed, gotEpoch, err)
	}

	// Missing parked budget fails fast with executionapp.ErrInvalidAdmission.
	err = w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		return recordRootBudgetTx(ctx, tx, agentexecutionapp.Admission{
			RootBudget:            &agentexecutionapp.RootBudget{RootExecutionID: "ef00000000000000000000000000000f", ProjectID: projectID},
			CurrentFanoutWakeTurn: &agentexecutionapp.CurrentFanoutWakeTurn{ParkedExecutionID: eCondExec, ParkedGeneration: 1},
		}, projectID)
	})
	if !errors.Is(err, executionapp.ErrInvalidAdmission) {
		t.Fatalf("expected ErrInvalidAdmission on missing parked budget, got %v", err)
	}

	// Seed response + wakes: E1 -> E2 (fanout_wake), E2 -> E3 (fanout_wake), E1 -> E_cond (condition_resume).
	respID := "00000000-0000-0000-0000-000000000801"
	convID := objectids.V4FromTestNumber[objectids.ObjectID](802)
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_responses (root_response_id, project_id, conversation_id, decision_revision)
		VALUES ($1::uuid, $2, $3, 3)`, respID, projectID, convID)
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_wakes (root_response_id, decision_revision, project_id, parked_execution_id, parked_generation, idempotency_key, state, wake_execution_id, kind)
		VALUES
		($1::uuid, 1, $2, $3, 1, 'continue-interrupt/'||$1||'/1', 'DONE', $4, 'fanout_wake'),
		($1::uuid, 2, $2, $4, 1, 'continue-interrupt/'||$1||'/2', 'ADMITTED', $5, 'fanout_wake')`,
		respID, projectID, e1Exec, e2Exec, e3Exec)
	respCondID := "00000000-0000-0000-0000-000000000803"
	waitID := "00000000-0000-0000-0000-000000000804"
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_responses (root_response_id, project_id, conversation_id, decision_revision)
		VALUES ($1::uuid, $2, $3, 1)`, respCondID, projectID, convID)
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_wakes (root_response_id, decision_revision, project_id, parked_execution_id, parked_generation, idempotency_key, state, wake_execution_id, kind, wait_id)
		VALUES ($1::uuid, 1, $2, $3, 1, 'continue-condition/'||$1||'/'||$4, 'ADMITTED', $5, 'condition_resume', $4::uuid)`,
		respCondID, projectID, e1Exec, waitID, eCondExec)
	// Expired budget carried over to eExpExec must refuse AdmitDelegatedLaunch.
	expiredAt := time.Now().UTC().Add(-5 * time.Minute)
	w.exec(`INSERT INTO elitea_runtime.execution_root_budgets (
		root_execution_id, project_id, max_tokens, max_cost_micros,
		max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline, epoch
	) VALUES ($1, $2, 100000, 500000, 12, 0, 6, $3, 1)`, eExpExec, projectID, expiredAt)

	// Seed apps: App20 (with hidden toolkit T_priv), App21/App22/App23 (depth 1..3), App24 (HTTP node pipeline).
	privToolkit := objectids.ToolkitID(objectids.V4FromTestNumber[objectids.ObjectID](95))
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at) VALUES
		($1, 'AppTK', 'tk', $6, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'),
		($2, 'AppD1', 'd1', $6, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'),
		($3, 'AppD2', 'd2', $6, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'),
		($4, 'AppD3', 'd3', $6, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'),
		($5, 'AppHTTP', 'http', $6, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`),
		na(20), na(21), na(22), na(23), na(24), projectID)
	httpYAML := "state: {report: dict}\nentry_point: send\nnodes:\n  - id: send\n    type: http\n    revision: 2\n    operation: tracker.item\n    request:\n      path: {item: {from: k}}\n    response: {mode: json}\n    output: [report]\n    transition: END\n"
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions, agent_type, meta, created_at) VALUES
		($1, $6, 'latest', 'draft', $11, '{"model_name":"gpt-4o"}'::jsonb, 'Uses private toolkit.', 'agent', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		($2, $7, 'latest', 'draft', $11, '{"model_name":"gpt-4o"}'::jsonb, 'D1', 'agent', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		($3, $8, 'latest', 'draft', $11, '{"model_name":"gpt-4o"}'::jsonb, 'D2', 'agent', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		($4, $9, 'latest', 'draft', $11, '{"model_name":"gpt-4o"}'::jsonb, 'D3', 'agent', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		($5, $10, 'latest', 'draft', $11, '{"model_name":"gpt-4o"}'::jsonb, $12, 'pipeline', '{}'::jsonb, now() AT TIME ZONE 'UTC')`),
		nv(120), nv(121), nv(122), nv(123), nv(124), na(20), na(21), na(22), na(23), na(24), httpWorldActor, httpYAML)
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at)
		VALUES ($1, 'github', 'priv-gh', 'private', '{}'::jsonb, $2, $3, '{}'::jsonb, now() AT TIME ZONE 'UTC')`),
		privToolkit, projectID, httpWorldActor)
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
		VALUES ($1, $2, $3, 'agent', '[]'::jsonb, now() AT TIME ZONE 'UTC')`),
		privToolkit, na(20), nv(120))

	orchRepo, err := NewOrchestratorCapabilitiesRepository(w.pool)
	if err != nil {
		t.Fatal(err)
	}
	orchRepo.WithAllowedPurposes([]scope.Purpose{scope.NestedHTTP})
	orchRepo.accessResolver = func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
		return foldervisibility.Access{ActorID: httpWorldActor, FolderRestrictions: true}, nil
	}
	scopesRepo, err := NewExecutionChildScopesRepository(w.pool, nil, []scope.Purpose{scope.NestedHTTP})
	if err != nil {
		t.Fatal(err)
	}
	argsD := scope.Digest([]byte(`{"test":1}`))
	makeReq := func(claim storage.ContentClaim, appNum uint64, kind, parentLaunch, callID string, ord uint32) agentexecutionapp.AdmitDelegatedLaunchRequest {
		return agentexecutionapp.AdmitDelegatedLaunchRequest{
			ProjectID: projectID, ActorUserID: httpWorldActor,
			ParentExecutionID: claim.ExecutionID, ParentGeneration: 1,
			Kind: kind, ID: on(appNum),
			ClaimID: claim.ClaimID, FenceToken: claim.FenceToken, PeerCertificate: claim.PeerCertificate,
			ParentLaunchID: parentLaunch, CallID: callID, BatchEventID: "b-" + callID, Ordinal: ord, ArgumentsSHA256: argsD,
		}
	}

	// Expired deadline fails closed.
	if out, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(eExpClaim, 21, "agent", "", "exp-1", 1)); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalBudgetExceeded {
		t.Fatalf("expired deadline admitted: out=%+v err=%v", out, err)
	}

	// Ensure folder-visibility tables exist before initial AppTK admit (when FolderRestrictions is enabled).
	w.exec(tq(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL)`))
	w.exec(tq(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL)`))
	w.exec(tq(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL)`))

	// 2. Hidden toolkit in storedDef after live draft removal refuses BOTH E1 same-exec and E2 wake replay.
	tkOut, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e1Claim, 20, "agent", "", "tk-1", 1))
	if err != nil || !tkOut.Admitted || !tkOut.DurableThreadSupported {
		t.Fatalf("initial AppTK admit failed: out=%+v err=%v", tkOut, err)
	}
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.entity_folders (id, entity_type) VALUES (899, 'toolkit')`))
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) VALUES (898, 899, 'toolkit', $1)`), privToolkit)
	w.exec(tq(`INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (897, 899, $1, 'no_access')`), httpWorldActor)
	w.exec(tq(`DELETE FROM p_00000000000000000000000000000001.entity_tool_mapping WHERE entity_version_id=$1 AND tool_id=$2`), nv(120), privToolkit)
	if out, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e1Claim, 20, "agent", "", "tk-1", 1)); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("E1 same-exec replay served hidden toolkit: out=%+v err=%v", out, err)
	}
	if out, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e2Claim, 20, "agent", "", "tk-1", 1)); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("E2 wake replay served hidden toolkit: out=%+v err=%v", out, err)
	}
	var e2TkReceipts int64
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.execution_delegated_launches WHERE execution_id=$1`, e2Exec).Scan(&e2TkReceipts); err != nil || e2TkReceipts != 0 {
		t.Fatalf("refused wake replay wrote receipts=%d err=%v", e2TkReceipts, err)
	}

	// 3. HTTP-node pipeline wake replay preserves original source_definition provenance.
	httpOut, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e1Claim, 24, "pipeline", "", "http-1", 1))
	if err != nil || !httpOut.Admitted {
		t.Fatalf("E1 HTTP pipeline admit failed: out=%+v err=%v", httpOut, err)
	}
	// In the modes after legacy too, although the pipeline has no default
	// version by now: a started item goes on. A new launch of it is refused.
	governed := makeReq(e2Claim, 24, "pipeline", "", "http-2", 1)
	governed.Mode = chatdiscovery.ModeGoverned
	if out, err := orchRepo.AdmitDelegatedLaunch(ctx, governed); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
		t.Fatalf("a new launch without a default version: out=%+v err=%v", out, err)
	}
	governed = makeReq(e2Claim, 24, "pipeline", "", "http-1", 1)
	governed.Mode = chatdiscovery.ModeGoverned
	httpReplay, err := orchRepo.AdmitDelegatedLaunch(ctx, governed)
	if err != nil || !httpReplay.Admitted || httpReplay.DefinitionSHA256 != httpOut.DefinitionSHA256 {
		t.Fatalf("E2 HTTP pipeline wake replay failed: out=%+v err=%v", httpReplay, err)
	}
	var e1SrcID, e2SrcID string
	if err := w.pool.QueryRow(ctx, `SELECT source_id FROM elitea_runtime.execution_saved_child_captures WHERE execution_id=$1 AND application_id=$2`, e1Exec, na(24)).Scan(&e1SrcID); err != nil {
		t.Fatal(err)
	}
	if err := w.pool.QueryRow(ctx, `SELECT source_id FROM elitea_runtime.execution_saved_child_captures WHERE execution_id=$1 AND application_id=$2`, e2Exec, na(24)).Scan(&e2SrcID); err != nil || e2SrcID != e1SrcID {
		t.Fatalf("HTTP wake replay corrupted source_id: e1=%s e2=%s err=%v", e1SrcID, e2SrcID, err)
	}
	// Pre-freeze source bytes differ from frozenBytes (with http_action_snapshot).
	var origSrc []byte
	if err := w.pool.QueryRow(ctx, `SELECT s.definition_bytes FROM elitea_runtime.execution_saved_child_captures c JOIN elitea_runtime.execution_definition_source_refs r ON r.source_id=c.source_id JOIN elitea_runtime.execution_captured_definitions s ON s.resource_project_id=r.resource_project_id AND s.application_id=r.application_id AND s.version_id=r.version_id AND s.definition_sha256=r.definition_sha256 WHERE c.execution_id=$1 AND c.application_id=$2`, e1Exec, na(24)).Scan(&origSrc); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(origSrc, httpOut.FrozenApplicationJSON) {
		t.Fatal("expected HTTP pipeline frozenBytes != origSourceDef")
	}
	if err := scopesRepo.CaptureFrozenSavedChildVersion(ctx, e2Claim, na(24), nv(124), httpOut.DefinitionSHA256, httpOut.FrozenApplicationJSON, origSrc); err != nil {
		t.Fatalf("CaptureFrozenSavedChildVersion conflicted with wake replay source provenance: %v", err)
	}

	// 4. Depth-3 grandparent revocation blocks E2 replay of L3; condition_resume does not traverse.
	l1, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e1Claim, 21, "agent", "", "d-1", 1))
	if err != nil || !l1.Admitted {
		t.Fatalf("E1 L1 failed: %v", err)
	}
	l2, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e1Claim, 22, "agent", l1.LaunchID, "d-2", 1))
	if err != nil || !l2.Admitted {
		t.Fatalf("E1 L2 failed: %v", err)
	}
	l3, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e1Claim, 23, "agent", l2.LaunchID, "d-3", 1))
	if err != nil || !l3.Admitted {
		t.Fatalf("E1 L3 failed: %v", err)
	}
	// condition_resume must NOT find E1's L1 (charges a fresh spawn on its own budget row instead).
	w.exec(`INSERT INTO elitea_runtime.execution_root_budgets (
		root_execution_id, project_id, max_tokens, max_cost_micros,
		max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline, epoch
	) VALUES ($1, $2, 100000, 500000, 12, 0, 6, now() + interval '1 hour', 1)`, eCondExec, projectID)
	condOut, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(eCondClaim, 21, "agent", "", "d-1", 1))
	if err != nil || !condOut.Admitted {
		t.Fatalf("condition_resume fresh launch failed: out=%+v err=%v", condOut, err)
	}
	var condUsed int32
	if err := w.pool.QueryRow(ctx, `SELECT used_child_spawns FROM elitea_runtime.execution_root_budgets WHERE root_execution_id=$1`, eCondExec).Scan(&condUsed); err != nil || condUsed != 1 {
		t.Fatalf("condition_resume traversed fanout_wake predecessor chain: used=%d err=%v", condUsed, err)
	}
	// Replay L1 and L2 on E2, revoke grandparent E1.L1, then E2 replay of L3 must fail closed.
	e2l1, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e2Claim, 21, "agent", "", "d-1", 1))
	if err != nil || !e2l1.Admitted {
		t.Fatalf("E2 L1 replay failed: out=%+v err=%v", e2l1, err)
	}
	e2l2, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e2Claim, 22, "agent", e2l1.LaunchID, "d-2", 1))
	if err != nil || !e2l2.Admitted {
		t.Fatalf("E2 L2 replay failed: out=%+v err=%v", e2l2, err)
	}
	w.exec(`UPDATE elitea_runtime.execution_delegated_launches SET state='revoked' WHERE execution_id=$1 AND generation=1 AND launch_id=$2`, e1Exec, l1.LaunchID)
	if out, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e2Claim, 23, "agent", e2l2.LaunchID, "d-3", 1)); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("revoked grandparent E1.L1 allowed E2 L3 replay: out=%+v err=%v", out, err)
	}
	// Verify hop-16 succeeds and hop-17 fails closed on the fanout_wake chain.
	_ = e3Claim
	chainResp := "00000000-0000-0000-0000-000000000810"
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_responses (root_response_id, project_id, conversation_id, decision_revision)
		VALUES ($1::uuid, $2, $3, 20)`, chainResp, projectID, convID)
	prev := e1Exec
	for h := 1; h <= 17; h++ {
		cur := fmt.Sprintf("aa%030x", h)
		seedJob(cur, payload)
		state := "DONE"
		if h == 17 {
			state = "ADMITTED"
		}
		w.exec(`INSERT INTO elitea_runtime.execution_interrupt_wakes (root_response_id, decision_revision, project_id, parked_execution_id, parked_generation, idempotency_key, state, wake_execution_id, kind)
			VALUES ($1::uuid, $2, $3, $4, 1, $7, $5, $6, 'fanout_wake')`,
			chainResp, h, projectID, prev, state, cur, fmt.Sprintf("continue-interrupt/%s/%d", chainResp, h))
		prev = cur
	}
	hop16 := fmt.Sprintf("aa%030x", 16)
	hop17 := fmt.Sprintf("aa%030x", 17)
	err = w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		rec, found, err := findPredecessorDelegatedLaunchTx(ctx, tx, hop16, makeReq(e2Claim, 24, "pipeline", "", "http-1", 1), na(24), nv(124), "pipeline", nil, nil)
		if err != nil {
			return err
		}
		if !found || rec.ExecutionID != e1Exec {
			return fmt.Errorf("expected hop 16 to find E1 http-1, got found=%v exec=%s", found, rec.ExecutionID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("hop 16 failed: %v", err)
	}
	err = w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		_, _, err := findPredecessorDelegatedLaunchTx(ctx, tx, hop17, makeReq(e2Claim, 24, "pipeline", "", "http-1", 1), na(24), nv(124), "pipeline", nil, nil)
		return err
	})
	if !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("expected hop 17 to fail closed with ErrDenied, got %v", err)
	}

	// 5. Duplicate fanout_wake rows for the same wake_execution_id fail closed.
	dupWakeExec := "dd0000000000000000000000000000dd"
	dupResp := "00000000-0000-0000-0000-000000000813"
	seedJob(dupWakeExec, payload)
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_responses (root_response_id, project_id, conversation_id, decision_revision)
		VALUES ($1::uuid, $2, $3, 2)`, dupResp, projectID, convID)
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_wakes (root_response_id, decision_revision, project_id, parked_execution_id, parked_generation, idempotency_key, state, wake_execution_id, kind)
		VALUES ($1::uuid, 1, $2, $3, 1, 'continue-interrupt/'||$1||'/1', 'DONE', $4, 'fanout_wake'),
		       ($1::uuid, 2, $2, $3, 1, 'continue-interrupt/'||$1||'/2', 'ADMITTED', $4, 'fanout_wake')`,
		dupResp, projectID, e1Exec, dupWakeExec)
	err = w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		_, _, _, _, err := readFanoutWakePredecessorTx(ctx, tx, dupWakeExec, projectID)
		return err
	})
	if !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("expected duplicate fanout_wake rows to fail closed with ErrDenied, got %v", err)
	}

	// 6. Cross-root_response_id hop mismatch fails closed.
	crossRespA := "00000000-0000-0000-0000-000000000811"
	crossRespB := "00000000-0000-0000-0000-000000000812"
	crossMid := "cc000000000000000000000000000001"
	crossLeaf := "cc000000000000000000000000000002"
	seedJob(crossMid, payload)
	seedJob(crossLeaf, payload)
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_responses (root_response_id, project_id, conversation_id, decision_revision)
		VALUES ($1::uuid, $3, $4, 1), ($2::uuid, $3, $4, 1)`, crossRespA, crossRespB, projectID, convID)
	w.exec(`INSERT INTO elitea_runtime.execution_interrupt_wakes (root_response_id, decision_revision, project_id, parked_execution_id, parked_generation, idempotency_key, state, wake_execution_id, kind)
		VALUES ($1::uuid, 1, $3, $4, 1, 'continue-interrupt/'||$1||'/1', 'DONE', $5, 'fanout_wake'),
		       ($2::uuid, 1, $3, $5, 1, 'continue-interrupt/'||$2||'/1', 'ADMITTED', $6, 'fanout_wake')`,
		crossRespA, crossRespB, projectID, e1Exec, crossMid, crossLeaf)
	err = w.repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		_, _, err := findPredecessorDelegatedLaunchTx(ctx, tx, crossLeaf, makeReq(e2Claim, 24, "pipeline", "", "http-1", 1), na(24), nv(124), "pipeline", nil, nil)
		return err
	})
	if !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("expected cross-root_response_id mismatch to fail closed with ErrDenied, got %v", err)
	}

	// 7. Full spawn budget (used == max): WorkerRootBudget reports MaxChildSpawns=0,
	// predecessor wake replay on E3 still succeeds without charging spawns, and fresh launch is refused.
	w.exec(`UPDATE elitea_runtime.execution_root_budgets SET used_child_spawns = max_child_spawns WHERE root_execution_id = $1`, e3Exec)
	budgetStore, err := NewRootBudgetStore(w.pool)
	if err != nil {
		t.Fatal(err)
	}
	env, err := budgetStore.WorkerRootBudget(ctx, &runtimev1.WorkerCommandV1{RootExecutionId: e3Exec})
	if err != nil || env == nil || env.GetMaxChildSpawns() != 0 {
		t.Fatalf("expected WorkerRootBudget MaxChildSpawns=0 at full budget, got env=%+v err=%v", env, err)
	}
	var beforeUsed int32
	if err := w.pool.QueryRow(ctx, `SELECT used_child_spawns FROM elitea_runtime.execution_root_budgets WHERE root_execution_id=$1`, e3Exec).Scan(&beforeUsed); err != nil {
		t.Fatal(err)
	}
	replayFull, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e3Claim, 24, "pipeline", "", "http-1", 1))
	if err != nil || !replayFull.Admitted {
		t.Fatalf("expected predecessor wake replay to succeed at full spawn budget, got out=%+v err=%v", replayFull, err)
	}
	var afterUsed int32
	if err := w.pool.QueryRow(ctx, `SELECT used_child_spawns FROM elitea_runtime.execution_root_budgets WHERE root_execution_id=$1`, e3Exec).Scan(&afterUsed); err != nil || afterUsed != beforeUsed {
		t.Fatalf("wake replay charged spawns at full budget: before=%d after=%d err=%v", beforeUsed, afterUsed, err)
	}
	freshFull, err := orchRepo.AdmitDelegatedLaunch(ctx, makeReq(e3Claim, 21, "agent", "", "fresh-over-budget", 9))
	if err != nil || freshFull.Admitted || freshFull.RefusalCode != agentexecutionapp.LaunchRefusalBudgetExceeded {
		t.Fatalf("expected fresh launch at full budget to fail with budget exceeded, got out=%+v err=%v", freshFull, err)
	}

	// 8. The launches of the conversation are counted over its turns, one call
	// once, although the wake wrote the receipt of `http-1` again (ADR-0080).
	w.exec(`INSERT INTO elitea_runtime.agent_execution_jobs (execution_id, generation, capability_id, input_bundle_id,
			request_entry_id, client_stream_id, client_message_id, client_execution_generation, sio_event)
		SELECT job.execution_id, job.generation, job.capability_id, job.input_bundle_id,
			(SELECT min(entry_id) FROM elitea_runtime.input_bundle_entries AS entry WHERE entry.input_bundle_id = job.input_bundle_id),
			$1::text, 'message-' || job.execution_id, '1', 'chat_predict'
		FROM elitea_runtime.execution_jobs AS job WHERE job.execution_id = ANY ($2)
		ON CONFLICT (execution_id, generation) DO UPDATE SET client_stream_id = EXCLUDED.client_stream_id`,
		"conversation-limit", []string{e1Exec, e2Exec, e3Exec})
	var receipts, calls int
	if err := w.pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT call_id) FROM elitea_runtime.execution_delegated_launches
		WHERE execution_id = ANY ($1)`, []string{e1Exec, e2Exec, e3Exec}).Scan(&receipts, &calls); err != nil || receipts <= calls || calls < 2 {
		t.Fatalf("fixture: %d receipts of %d calls, %v", receipts, calls, err)
	}
	limited := func(callID string, appNum uint64, kind string, ord uint32, limit int) agentexecutionapp.AdmitDelegatedLaunchOutcome {
		t.Helper()
		req := makeReq(e3Claim, appNum, kind, "", callID, ord)
		req.MaxConversationLaunches = limit
		out, err := orchRepo.AdmitDelegatedLaunch(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	w.exec(`UPDATE elitea_runtime.execution_root_budgets SET max_child_spawns = used_child_spawns + 2 WHERE root_execution_id = $1`, e3Exec)
	if out := limited("one-too-many", 21, "agent", 9, calls); out.Admitted ||
		out.RefusalCode != agentexecutionapp.LaunchRefusalBudgetExceeded || !strings.HasPrefix(out.RefusalMessage, agentexecutionapp.LimitReached) {
		t.Fatalf("launch %d of %d: %+v", calls+1, calls, out)
	}
	if out := limited("http-1", 24, "pipeline", 1, 1); !out.Admitted {
		t.Fatalf("the limit refused a launch that already ran: %+v", out)
	}
	if out := limited("one-too-many", 21, "agent", 9, calls+1); !out.Admitted {
		t.Fatalf("launch %d of %d: %+v", calls+1, calls+1, out)
	}
}
