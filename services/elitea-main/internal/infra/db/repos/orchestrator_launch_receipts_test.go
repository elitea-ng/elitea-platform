package repos

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	httpapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

type fakeLaunchDB struct {
	txAccessMode pgx.TxAccessMode
	claimOK      bool
	jobRunning   bool
	jobState     string
	jobDesired   string
	claimInput   storage.HTTPActionInput

	budgetDeadline time.Time
	budgetSpawns   int32
	usedSpawns     int32
	budgetEpoch    int64
	budgetDepth    int32

	apps         map[objectids.ApplicationID]fakeLaunchApp
	attachments  map[objectids.ApplicationVersionID][]fakeLaunchApp
	grants       []fakeGrantRow
	grantsErr    error
	receipts     map[string]*delegatedLaunchReceipt
	predReceipts map[string]*delegatedLaunchReceipt
	wakes        map[string]struct {
		rootRespID string
		execID     string
		gen        int64
	}
	defs       map[string][]byte
	hiddenTool map[objectids.ToolkitID]bool
	sources    map[string][]byte
	sourcesDef map[string][]byte
	scopes     map[string][]byte
	scopeDefs  map[string][]byte
	insertedSc int
	// nested records the agents each execution's launches wrote, by execution id.
	nested map[string]map[objectids.ApplicationID]bool
}

// nestedFor returns the agents recorded for the execution, sorted for stable messages.
func (db *fakeLaunchDB) nestedFor(execID string) []objectids.ApplicationID {
	var out []objectids.ApplicationID
	for id := range db.nested[execID] {
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b objectids.ApplicationID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

type fakeLaunchApp struct {
	id          objectids.ApplicationID
	versionID   objectids.ApplicationVersionID
	name        string
	agentType   string
	detailsJSON string
}

type fakeGrantRow struct {
	id                     objectids.ObjectID
	caller                 objectids.ApplicationID
	callee                 objectids.ApplicationID
	edgeKind               string
	calleeVersionID        objectids.ApplicationVersionID
	grantSet               json.RawMessage
	digest                 string
	state                  string
	governed               bool
	secondApproverRequired bool
	proposedBy             *objectids.UserID
	approvedBy             *objectids.UserID
}

func newFakeLaunchDB(t *testing.T, now time.Time) (*fakeLaunchDB, storage.ContentClaim, string, string) {
	t.Helper()
	execID := "0123456789abcdef0123456789abcdef"
	rootRaw := []byte(`{"agent_type":"agent","instructions":"Unpinned orchestrator root."}`)
	rootSrc, err := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(11), na(1), nv(1), rootRaw)
	if err != nil {
		t.Fatal(err)
	}
	rootSrcRef := rootSrc.Reference()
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
	rootThread := httpapp.RootGraphThread("tenant-a", pn(7), pn(7), "root-thread")
	claim := storage.ContentClaim{
		ExecutionID:     execID,
		Generation:      1,
		ClaimID:         "claim-1",
		FenceToken:      bytes.Repeat([]byte{0x55}, 32),
		PeerCertificate: testWorkloadCert(t, "spiffe://elitea.local/ns/default/sa/worker"),
	}
	db := &fakeLaunchDB{
		claimOK:    true,
		jobRunning: true,
		jobState:   "RUNNING",
		jobDesired: "RUNNING",
		claimInput: storage.HTTPActionInput{
			Payload:             payload,
			ProjectID:           pn(7),
			ActorID:             objectids.UserIDFromTestNumber(11),
			TenantID:            "tenant-a",
			ProjectionProjectID: pn(7),
			ClaimID:             "claim-1",
			LeaseEpoch:          3,
			Deadline:            now.Add(15 * time.Minute),
		},
		budgetDeadline: now.Add(15 * time.Minute),
		budgetSpawns:   12,
		budgetEpoch:    1,
		budgetDepth:    6,
		apps:           map[objectids.ApplicationID]fakeLaunchApp{},
		receipts:       map[string]*delegatedLaunchReceipt{},
		predReceipts:   map[string]*delegatedLaunchReceipt{},
		wakes: map[string]struct {
			rootRespID string
			execID     string
			gen        int64
		}{},
		defs:       map[string][]byte{},
		hiddenTool: map[objectids.ToolkitID]bool{},
		sources:    map[string][]byte{rootSrcRef.SourceID: rootSrc.CanonicalBytes()},
		sourcesDef: map[string][]byte{},
		scopes:     map[string][]byte{},
		scopeDefs:  map[string][]byte{},
	}
	db.defs[rootSrcRef.SourceDefinitionSHA256] = rootRaw
	for i := uint64(10); i <= 17; i++ {
		agentType := "agent"
		instr := fmt.Sprintf("Helper agent %d.", i)
		if i == 17 {
			agentType = "pipeline"
			instr = "entry_point: step1\nnodes:\n  - id: step1\n    type: code\n    language: python\n    code: '1'\n    input: []\n    output: [res]\n"
		}
		details, _ := json.Marshal(map[string]any{
			"agent_type":   agentType,
			"instructions": instr,
			"tools":        []any{},
		})
		db.apps[na(i)] = fakeLaunchApp{
			id:          na(i),
			versionID:   nv(100 + i),
			name:        fmt.Sprintf("Cap-%d", i),
			agentType:   agentType,
			detailsJSON: string(details),
		}
	}
	return db, claim, execID, rootThread
}

func (db *fakeLaunchDB) WithinTx(_ context.Context, opts pgx.TxOptions, fn func(sqlExecutor) error) error {
	prev := db.txAccessMode
	db.txAccessMode = opts.AccessMode
	defer func() { db.txAccessMode = prev }()
	return fn(db)
}

func (db *fakeLaunchDB) WithinProjectTx(ctx context.Context, _ objectids.ProjectID, opts pgx.TxOptions, fn func(sqlExecutor) error) error {
	return db.WithinTx(ctx, opts, fn)
}

func (db *fakeLaunchDB) ResolveCurrentApplicationVersionDetails(_ context.Context, params sqlcgen.ResolveCurrentApplicationVersionDetailsParams) (sqlcgen.ResolveCurrentApplicationVersionDetailsRow, error) {
	a, ok := db.apps[params.ApplicationID]
	if !ok || a.versionID != params.ApplicationVersionID {
		return sqlcgen.ResolveCurrentApplicationVersionDetailsRow{}, pgx.ErrNoRows
	}
	return sqlcgen.ResolveCurrentApplicationVersionDetailsRow{
		ApplicationVersionDetailsJson: a.detailsJSON,
	}, nil
}

func (db *fakeLaunchDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "pg_advisory_xact_lock"):
		return pgconn.NewCommandTag("SELECT 1"), nil
	case strings.Contains(query, "INSERT INTO elitea_runtime.execution_captured_definitions"):
		defSHA := args[3].(string)
		raw := args[4].([]byte)
		db.defs[defSHA] = bytes.Clone(raw)
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "INSERT INTO elitea_runtime.execution_definition_source_refs"):
		sourceID := args[0].(string)
		wire := args[7].([]byte)
		db.sources[sourceID] = bytes.Clone(wire)
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "INSERT INTO elitea_runtime.execution_saved_child_captures"):
		defSHA := args[4].(string)
		sourceID := args[8].(string)
		if sw, ok := db.sources[sourceID]; ok {
			db.sourcesDef[defSHA] = bytes.Clone(sw)
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "INSERT INTO elitea_runtime.execution_nested_agents"):
		execID := args[0].(string)
		if db.nested == nil {
			db.nested = map[string]map[objectids.ApplicationID]bool{}
		}
		if db.nested[execID] == nil {
			db.nested[execID] = map[objectids.ApplicationID]bool{}
		}
		for _, u := range args[3].([]pgtype.UUID) {
			db.nested[execID][objectids.ApplicationID(u.Bytes)] = true
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "INSERT INTO elitea_runtime.execution_delegated_launches"):
		var parentID string
		if p, ok := args[4].(*string); ok && p != nil {
			parentID = *p
		}
		r := &delegatedLaunchReceipt{
			ExecutionID:         args[0].(string),
			Generation:          uint64(args[1].(int64)),
			LaunchID:            args[2].(string),
			DigestSHA256:        args[3].(string),
			ParentLaunchID:      parentID,
			ResourceProjectID:   args[5].(objectids.ProjectID),
			ProjectionProjectID: args[6].(objectids.ProjectID),
			ActorID:             args[7].(objectids.UserID),
			RootInputSHA256:     args[8].(string),
			ApplicationID:       args[9].(objectids.ApplicationID),
			VersionID:           args[10].(objectids.ApplicationVersionID),
			Kind:                args[11].(string),
			Depth:               uint32(args[12].(int16)),
			AncestorIDs:         append([]objectids.ApplicationID{}, args[13].([]objectids.ApplicationID)...),
			DefinitionSHA256:    args[14].(string),
			GrantDigest:         args[15].(string),
			AllowedPurposes:     append([]string{}, args[16].([]string)...),
			BudgetEpoch:         args[17].(int64),
			CallID:              args[18].(string),
			BatchEventID:        args[19].(string),
			Ordinal:             uint32(args[20].(int32)),
			ArgumentsSHA256:     args[21].(string),
			State:               "admitted",
			AdmittedClaimID:     args[22].(string),
			AdmittedLeaseEpoch:  args[23].(int64),
		}
		if _, exists := db.receipts[r.LaunchID]; exists {
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		}
		db.receipts[r.LaunchID] = r
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "INSERT INTO elitea_runtime.execution_saved_child_scopes"):
		scopeID := args[2].(string)
		raw := args[4].([]byte)
		db.scopes[scopeID] = bytes.Clone(raw)
		db.insertedSc++
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "INSERT INTO elitea_runtime.execution_saved_child_definitions"):
		scopeID := args[2].(string)
		defSHA := args[8].(string)
		db.scopeDefs[scopeID+":"+defSHA] = db.defs[defSHA]
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec SQL: %s", query)
	}
}

func (db *fakeLaunchDB) QueryRow(_ context.Context, query string, args ...any) sqlRow {
	switch {
	case strings.Contains(query, "FROM elitea_runtime.execution_jobs j") && strings.Contains(query, "JOIN elitea_runtime.execution_claims c"):
		if !db.claimOK {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{
			db.claimInput.Payload, db.claimInput.ProjectID, db.claimInput.ActorID,
			db.claimInput.TenantID, db.claimInput.ProjectionProjectID, db.claimInput.ClaimID,
			db.claimInput.LeaseEpoch, db.claimInput.Deadline,
		}}
	case strings.Contains(query, "SELECT state='RUNNING' FROM elitea_runtime.execution_jobs"):
		return valuesRow{values: []any{db.jobRunning}}
	case strings.Contains(query, "FROM elitea_runtime.execution_jobs AS j"):
		return valuesRow{values: []any{
			db.claimInput.ActorID.String(), db.claimInput.ProjectID,
			db.jobState, db.jobDesired, "exec-root-1",
		}}
	case strings.Contains(query, "UPDATE elitea_runtime.execution_root_budgets"):
		if db.usedSpawns >= db.budgetSpawns {
			return valuesRow{err: pgx.ErrNoRows}
		}
		db.usedSpawns++
		db.budgetEpoch++
		return valuesRow{values: []any{db.usedSpawns, db.budgetEpoch}}
	case strings.Contains(query, "SELECT epoch") && strings.Contains(query, "FROM elitea_runtime.execution_root_budgets"):
		if !db.budgetDeadline.After(args[2].(time.Time)) {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{db.budgetEpoch}}
	case strings.Contains(query, "FROM elitea_runtime.execution_root_budgets"):
		return valuesRow{values: []any{
			db.claimInput.ProjectID, db.budgetSpawns, db.usedSpawns, db.budgetDepth, db.budgetDeadline,
		}}
	case strings.Contains(query, "FROM elitea_runtime.execution_interrupt_wakes"):
		wakeExec := args[0].(string)
		pred, ok := db.wakes[wakeExec]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{pred.execID, pred.gen}}
	case strings.Contains(query, "SELECT COUNT(*)") && strings.Contains(query, ".folder_access_overrides"):
		ids := args[0].([]objectids.ToolkitID)
		var count int64
		for _, id := range ids {
			if db.hiddenTool[id] {
				count++
			}
		}
		return valuesRow{values: []any{count}}
	case strings.Contains(query, ".applications AS a"):
		id := objectids.ApplicationID(args[0].(objectids.ObjectID))
		a, ok := db.apps[id]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{a.id, a.versionID, a.name, a.agentType, []byte(`{}`)}}
	case strings.Contains(query, "SELECT to_regclass($1)::text"):
		var empty *string
		return valuesRow{values: []any{empty}}
	case strings.Contains(query, ".application_versions"):
		return valuesRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "FROM elitea_runtime.execution_delegated_launches") && strings.Contains(query, "AND call_id = $3"):
		execID := args[0].(string)
		gen := uint64(args[1].(int64))
		callID := args[2].(string)
		batchID := args[3].(string)
		ord := uint32(args[4].(int32))
		var r *delegatedLaunchReceipt
		for _, cand := range db.predReceipts {
			if cand.ExecutionID == execID && cand.Generation == gen &&
				cand.CallID == callID && cand.BatchEventID == batchID && cand.Ordinal == ord {
				r = cand
				break
			}
		}
		if r == nil {
			return valuesRow{err: pgx.ErrNoRows}
		}
		var parentPtr *string
		if r.ParentLaunchID != "" {
			p := r.ParentLaunchID
			parentPtr = &p
		}
		return valuesRow{values: []any{
			r.ExecutionID, int64(r.Generation), r.LaunchID, r.DigestSHA256, parentPtr,
			r.ResourceProjectID, r.ProjectionProjectID, r.ActorID, r.RootInputSHA256,
			r.ApplicationID, r.VersionID, r.Kind, int16(r.Depth), append([]objectids.ApplicationID{}, r.AncestorIDs...), r.DefinitionSHA256,
			r.GrantDigest, append([]string{}, r.AllowedPurposes...), r.BudgetEpoch, r.CallID, r.BatchEventID,
			int32(r.Ordinal), r.ArgumentsSHA256, r.State, r.AdmittedClaimID, r.AdmittedLeaseEpoch,
		}}
	case strings.Contains(query, "FROM elitea_runtime.execution_delegated_launches"):
		execID := args[0].(string)
		gen := uint64(args[1].(int64))
		launchID := args[2].(string)
		r, ok := db.receipts[launchID]
		if !ok || r.ExecutionID != execID || r.Generation != gen {
			r, ok = db.predReceipts[launchID]
			if !ok || r.ExecutionID != execID || r.Generation != gen {
				return valuesRow{err: pgx.ErrNoRows}
			}
		}
		var parentPtr *string
		if r.ParentLaunchID != "" {
			p := r.ParentLaunchID
			parentPtr = &p
		}
		return valuesRow{values: []any{
			r.ExecutionID, int64(r.Generation), r.LaunchID, r.DigestSHA256, parentPtr,
			r.ResourceProjectID, r.ProjectionProjectID, r.ActorID, r.RootInputSHA256,
			r.ApplicationID, r.VersionID, r.Kind, int16(r.Depth), append([]objectids.ApplicationID{}, r.AncestorIDs...), r.DefinitionSHA256,
			r.GrantDigest, append([]string{}, r.AllowedPurposes...), r.BudgetEpoch, r.CallID, r.BatchEventID,
			int32(r.Ordinal), r.ArgumentsSHA256, r.State, r.AdmittedClaimID, r.AdmittedLeaseEpoch,
		}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_captures c") && strings.Contains(query, "SELECT d.definition_bytes,r.canonical_wire,s.definition_bytes"):
		return valuesRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "SELECT count(*),COALESCE(sum(d.byte_length+s.byte_length),0)"):
		return valuesRow{values: []any{int64(len(db.sourcesDef)), int64(0)}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_captures c"):
		defSHA := args[4].(string)
		sw, ok := db.sourcesDef[defSHA]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		var parsed scope.SourceWire
		_ = json.Unmarshal(sw, &parsed)
		return valuesRow{values: []any{bytes.Clone(sw), bytes.Clone(db.defs[parsed.SourceDefinitionSHA256])}}
	case strings.Contains(query, "SELECT definition_bytes FROM elitea_runtime.execution_captured_definitions"):
		defSHA := args[3].(string)
		raw, ok := db.defs[defSHA]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(raw)}}
	case strings.Contains(query, "FROM elitea_runtime.execution_definition_source_refs r"):
		srcID := args[0].(string)
		defSHA := args[5].(string)
		sw, ok := db.sources[srcID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		raw, ok := db.defs[defSHA]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(sw), bytes.Clone(raw)}}
	case strings.Contains(query, "SELECT canonical_wire,digest_sha256,parent_scope_id FROM elitea_runtime.execution_saved_child_scopes"):
		scopeID := args[2].(string)
		raw, ok := db.scopes[scopeID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		w, _ := scope.DecodeWire(raw)
		var parentPtr *string
		if w.Parent != nil {
			p := w.Parent.ScopeID
			parentPtr = &p
		}
		return valuesRow{values: []any{bytes.Clone(raw), scope.Digest(raw), parentPtr}}
	case strings.Contains(query, "SELECT canonical_wire,digest_sha256 FROM elitea_runtime.execution_saved_child_scopes"):
		scopeID := args[2].(string)
		raw, ok := db.scopes[scopeID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(raw), scope.Digest(raw)}}
	case strings.Contains(query, "SELECT canonical_wire FROM elitea_runtime.execution_saved_child_scopes"):
		scopeID := args[2].(string)
		raw, ok := db.scopes[scopeID]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(raw)}}
	case strings.Contains(query, "SELECT count(*),COALESCE(sum(octet_length(canonical_wire)),0)"):
		return valuesRow{values: []any{int64(len(db.scopes)), int64(0)}}
	case strings.Contains(query, "SELECT graph_thread_id FROM elitea_runtime.execution_saved_child_definitions"):
		scopeID := args[2].(string)
		defSHA := args[5].(string)
		if _, ok := db.scopeDefs[scopeID+":"+defSHA]; !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{args[4].(string)}}
	case strings.Contains(query, "FROM elitea_runtime.execution_saved_child_definitions m"):
		scopeID := args[2].(string)
		defSHA := args[5].(string)
		raw, ok := db.scopeDefs[scopeID+":"+defSHA]
		if !ok {
			return valuesRow{err: pgx.ErrNoRows}
		}
		return valuesRow{values: []any{bytes.Clone(raw)}}
	default:
		return valuesRow{err: fmt.Errorf("unexpected QueryRow SQL: %s", query)}
	}
}

func (db *fakeLaunchDB) Query(_ context.Context, query string, args ...any) (sqlRows, error) {
	switch {
	case strings.Contains(query, "FROM elitea_runtime.execution_interrupt_wakes"):
		wakeExec := args[0].(string)
		pred, ok := db.wakes[wakeExec]
		if !ok {
			return &fakeOrchRows{}, nil
		}
		rootResp := pred.rootRespID
		if rootResp == "" {
			rootResp = "00000000-0000-0000-0000-000000000900"
		}
		return &fakeOrchRows{items: []func(dest ...any) error{
			func(dest ...any) error {
				*dest[0].(*string) = rootResp
				*dest[1].(*string) = pred.execID
				*dest[2].(*int64) = pred.gen
				return nil
			},
		}}, nil
	case strings.Contains(query, ".delegation_grants"):
		if db.grantsErr != nil {
			return nil, db.grantsErr
		}
		callee := args[1].(objectids.ApplicationID)
		items := make([]func(dest ...any) error, 0, len(db.grants))
		for _, g := range db.grants {
			if g.callee != callee {
				continue
			}
			row := g
			items = append(items, func(dest ...any) error {
				*dest[0].(*objectids.ObjectID) = row.id
				*dest[1].(*objectids.ApplicationID) = row.caller
				*dest[2].(*objectids.ApplicationID) = row.callee
				*dest[3].(*string) = row.edgeKind
				*dest[4].(*objectids.ApplicationVersionID) = row.calleeVersionID
				*dest[5].(*json.RawMessage) = row.grantSet
				*dest[6].(*string) = row.digest
				*dest[7].(*string) = row.state
				*dest[8].(*bool) = row.governed
				*dest[9].(**objectids.UserID) = row.proposedBy
				*dest[10].(**objectids.UserID) = row.approvedBy
				*dest[11].(*bool) = row.secondApproverRequired
				return nil
			})
		}
		return &fakeOrchRows{items: items}, nil
	case strings.Contains(query, "FROM unnest($1::uuid[], $2::uuid[]) AS wanted"):
		appIDs := args[0].([]objectids.ApplicationID)
		verIDs := args[1].([]objectids.ApplicationVersionID)
		items := make([]func(dest ...any) error, 0, len(appIDs))
		for i, appID := range appIDs {
			a, ok := db.apps[appID]
			if !ok || a.versionID != verIDs[i] {
				continue
			}
			var parsed struct {
				Instructions string `json:"instructions"`
			}
			_ = json.Unmarshal([]byte(a.detailsJSON), &parsed)
			instr := ""
			if a.agentType == "pipeline" {
				instr = parsed.Instructions
			}
			rowApp := a
			rowInstr := instr
			items = append(items, func(dest ...any) error {
				*dest[0].(*objectids.ApplicationID) = rowApp.id
				*dest[1].(*objectids.ApplicationVersionID) = rowApp.versionID
				*dest[2].(*string) = rowApp.name
				*dest[3].(*string) = rowApp.agentType
				*dest[4].(*string) = rowInstr
				return nil
			})
		}
		return &fakeOrchRows{items: items}, nil
	case strings.Contains(query, ".entity_tool_mapping"):
		if len(db.attachments) == 0 || len(args) == 0 {
			return &fakeOrchRows{}, nil
		}
		parentVerIDs, _ := args[0].([]objectids.ApplicationVersionID)
		items := []func(dest ...any) error{}
		for _, pv := range parentVerIDs {
			for idx, child := range db.attachments[pv] {
				p := pv
				c := child
				tkID := tn(uint64(1000 + idx))
				items = append(items, func(dest ...any) error {
					*dest[0].(*objectids.ApplicationVersionID) = p
					*dest[1].(*objectids.ToolkitID) = tkID
					*dest[2].(*string) = c.name
					*dest[3].(*string) = c.id.String()
					*dest[4].(*string) = c.versionID.String()
					return nil
				})
			}
		}
		return &fakeOrchRows{items: items}, nil
	default:
		return &fakeOrchRows{}, nil
	}
}

type fakeLaunchFrozenReader struct{ db *fakeLaunchDB }

func (f fakeLaunchFrozenReader) ReadFrozenSavedChildVersion(_ context.Context, _ storage.ContentClaim, _ objectids.ApplicationID, _ objectids.ApplicationVersionID, expected string) (json.RawMessage, error) {
	raw, ok := f.db.defs[expected]
	if !ok {
		return nil, scope.ErrDenied
	}
	return bytes.Clone(raw), nil
}

func TestOrchestratorLaunchReceiptLifecycleDepthCycleAndRevocation(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db, claim, execID, rootThread := newFakeLaunchDB(t, now)
	orchRepo := (&OrchestratorCapabilitiesRepository{
		projects: db,
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			return map[objectids.ApplicationID]bool{}, nil
		},
		clock: func() time.Time { return now },
	}).WithAllowedPurposes([]scope.Purpose{scope.NestedHTTP, scope.CodeRecovery})

	catalog, err := storage.NewRuntimeSavedChildCatalogSource(fakeLaunchFrozenReader{db: db})
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo := &ExecutionChildScopesRepository{
		store:    db,
		catalog:  catalog,
		purposes: map[scope.Purpose]bool{scope.NestedHTTP: true, scope.CodeRecovery: true},
	}

	makeAdmitReq := func(appNum uint64, kind, parentLaunchID, callID string, ordinal uint32, argsDigest string) agentexecutionapp.AdmitDelegatedLaunchRequest {
		return agentexecutionapp.AdmitDelegatedLaunchRequest{
			ProjectID:         pn(7),
			ActorUserID:       objectids.UserIDFromTestNumber(11),
			ParentExecutionID: execID,
			ParentGeneration:  1,
			Kind:              kind,
			ID:                on(appNum),
			CurrentDepth:      0, // Deliberately forged lower; server derives from parent_launch_id.
			ClaimID:           claim.ClaimID,
			FenceToken:        claim.FenceToken,
			PeerCertificate:   claim.PeerCertificate,
			ParentLaunchID:    parentLaunchID,
			CallID:            callID,
			BatchEventID:      "batch-" + callID,
			Ordinal:           ordinal,
			ArgumentsSHA256:   argsDigest,
		}
	}
	makeScopeReg := func(parentRef *scope.Reference, parentThread string, out agentexecutionapp.AdmitDelegatedLaunchOutcome, callID string, ordinal uint32, argsDigest string, purposes []scope.Purpose) scope.Registration {
		childThread := scope.OrchestratorLaunchChildThread(parentThread, out.LaunchID, out.LaunchDigestSHA256)
		return scope.Registration{
			SchemaVersion: scope.Schema,
			Parent:        parentRef,
			Family: scope.OriginalFamily{
				Kind:                 "orchestrator_launch",
				ParentThreadID:       parentThread,
				ChildThreadID:        childThread,
				NodeID:               "launch_capability",
				Ordinal:              ordinal,
				OriginalInvocationID: "inv-" + callID,
				OriginalCallID:       callID,
				OriginalBatchSHA256:  scope.Digest([]byte("batch-" + callID)),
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
			Purposes: purposes,
			Members: []scope.RequestedMember{{
				MemberPath:             "",
				ThreadID:               childThread,
				FrozenDefinitionSHA256: out.DefinitionSHA256,
			}},
		}
	}

	// 1. Happy path: depth 1 -> 2 -> 3 -> 4 -> 5 -> 6, then depth 7 refused.
	args1 := scope.Digest([]byte(`{"step":1}`))
	var (
		prevLaunchID string
		prevRef      *scope.Reference
		prevThread   = rootThread
		depth1Out    agentexecutionapp.AdmitDelegatedLaunchOutcome
		depth1Ref    scope.Reference
		depth1Thread string
	)
	for hop := uint32(1); hop <= 6; hop++ {
		appNum := uint64(9 + hop) // apps 10..15
		callID := fmt.Sprintf("call-hop-%d", hop)
		out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(appNum, "agent", prevLaunchID, callID, hop, args1))
		if err != nil || !out.Admitted || out.AdmittedDepth != hop || !scope.ValidDigest(out.LaunchID) || !scope.ValidDigest(out.LaunchDigestSHA256) || !scope.ValidDigest(out.DefinitionSHA256) {
			t.Fatalf("hop %d admission failed: out=%+v err=%v", hop, out, err)
		}
		if got := db.nestedFor(execID); !slices.Contains(got, na(appNum)) {
			t.Fatalf("hop %d: the launched agent %v was not recorded for the run: %v", hop, na(appNum), got)
		}
		// Idempotent replay does NOT double-count used_child_spawns.
		before := db.usedSpawns
		replay, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(appNum, "agent", prevLaunchID, callID, hop, args1))
		if err != nil || !replay.Admitted || replay.LaunchID != out.LaunchID || replay.LaunchDigestSHA256 != out.LaunchDigestSHA256 || db.usedSpawns != before {
			t.Fatalf("hop %d replay mismatch or double-counted: out=%+v err=%v before=%d after=%d", hop, replay, err, before, db.usedSpawns)
		}
		// Conflicting replay with different arguments_sha256 refused without spending budget.
		conflict, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(appNum, "agent", prevLaunchID, callID, hop, scope.Digest([]byte("tampered"))))
		if err != nil || conflict.Admitted || db.usedSpawns != before {
			t.Fatalf("hop %d conflicting replay must refuse: out=%+v err=%v", hop, conflict, err)
		}
		// Register saved-child scope and read back.
		reg := makeScopeReg(prevRef, prevThread, out, callID, hop, args1, []scope.Purpose{scope.NestedHTTP})
		wire, err := scopesRepo.RegisterSavedChild(t.Context(), claim, reg)
		if err != nil {
			t.Fatalf("hop %d RegisterSavedChild failed: %v", hop, err)
		}
		ref := wire.Reference()
		owner, err := scopesRepo.ReadRegisteredSavedChildScope(t.Context(), claim, ref, scope.NestedHTTP, wire.Family.ChildThreadID)
		if err != nil || owner.Reference != ref {
			t.Fatalf("hop %d ReadRegisteredSavedChildScope failed: %v", hop, err)
		}
		// lockActiveSavedChildScopeChain (used by http_action_effects) succeeds while admitted.
		if err := lockActiveSavedChildScopeChain(t.Context(), db, httpapp.Admission{
			ExecutionID:      execID,
			Generation:       1,
			ProjectID:        pn(7),
			ActorID:          objectids.UserIDFromTestNumber(11),
			ClaimID:          claim.ClaimID,
			LeaseEpoch:       db.claimInput.LeaseEpoch,
			SavedChildScope:  &httpapp.ScopeRef{ScopeID: ref.ScopeID, Revision: 1, DigestSHA256: ref.DigestSHA256},
			SavedChildThread: wire.Family.ChildThreadID,
		}); err != nil {
			t.Fatalf("hop %d lockActiveSavedChildScopeChain failed: %v", hop, err)
		}
		if hop == 1 {
			depth1Out = out
			depth1Ref = ref
			depth1Thread = wire.Family.ChildThreadID
		}
		prevLaunchID = out.LaunchID
		refCopy := ref
		prevRef = &refCopy
		prevThread = wire.Family.ChildThreadID
	}

	// Depth 7 refused even when client forges CurrentDepth: 0 and omits ActiveAncestorIDs.
	before7 := db.usedSpawns
	out7, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(16, "agent", prevLaunchID, "call-hop-7", 7, args1))
	if err != nil || out7.Admitted || out7.RefusalCode != agentexecutionapp.LaunchRefusalCompositionInvalid || db.usedSpawns != before7 {
		t.Fatalf("depth 7 must refuse with LaunchRefusalCompositionInvalid: out=%+v err=%v", out7, err)
	}

	// Cycle against server-derived ancestor_ids refused even with empty client ActiveAncestorIDs.
	outCycle, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(10, "agent", depth1Out.LaunchID, "call-cycle", 2, args1))
	if err != nil || outCycle.Admitted || outCycle.RefusalCode != agentexecutionapp.LaunchRefusalCompositionInvalid || db.usedSpawns != before7 {
		t.Fatalf("cycle against parent_launch_id must refuse: out=%+v err=%v", outCycle, err)
	}

	// Pipeline target happy path under root (depth 1).
	pipeOut, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(17, "pipeline", "", "call-pipe", 1, args1))
	if err != nil || !pipeOut.Admitted || pipeOut.Kind != "pipeline" || pipeOut.AdmittedDepth != 1 {
		t.Fatalf("pipeline orchestrator launch failed: out=%+v err=%v", pipeOut, err)
	}
	pipeWire, err := scopesRepo.RegisterSavedChild(t.Context(), claim, makeScopeReg(nil, rootThread, pipeOut, "call-pipe", 1, args1, []scope.Purpose{scope.CodeRecovery}))
	if err != nil || !pipeWire.Allows(scope.CodeRecovery) {
		t.Fatalf("pipeline RegisterSavedChild failed: wire=%+v err=%v", pipeWire, err)
	}

	// Revocation fails closed on Admit replay, ReadRegisteredSavedChildScope, lockActiveSavedChildScopeChain, AND RegisterSavedChild!
	db.receipts[depth1Out.LaunchID].State = "revoked"
	if revReplay, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(10, "agent", "", "call-hop-1", 1, args1)); err != nil || revReplay.Admitted {
		t.Fatalf("revoked receipt replayed as admitted: %+v err=%v", revReplay, err)
	}
	if _, err := scopesRepo.ReadRegisteredSavedChildScope(t.Context(), claim, depth1Ref, scope.NestedHTTP, depth1Thread); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("revoked receipt allowed ReadRegisteredSavedChildScope: %v", err)
	}
	if err := lockActiveSavedChildScopeChain(t.Context(), db, httpapp.Admission{
		ExecutionID:      execID,
		Generation:       1,
		ProjectID:        pn(7),
		ActorID:          objectids.UserIDFromTestNumber(11),
		ClaimID:          claim.ClaimID,
		LeaseEpoch:       db.claimInput.LeaseEpoch,
		SavedChildScope:  &httpapp.ScopeRef{ScopeID: depth1Ref.ScopeID, Revision: 1, DigestSHA256: depth1Ref.DigestSHA256},
		SavedChildThread: depth1Thread,
	}); httpapp.FailureCode(err) != httpapp.CodePolicyDenied {
		t.Fatalf("revoked receipt allowed lockActiveSavedChildScopeChain: %v", err)
	}
	// Restore for M3/L4/negative tests below.
	db.receipts[depth1Out.LaunchID].State = "admitted"

	// M3: revoking grandparent L1 blocks L2 -> L3 admission even though L2 is still admitted.
	var l2LaunchID string
	for _, r := range db.receipts {
		if r.Depth == 2 {
			l2LaunchID = r.LaunchID
			break
		}
	}
	db.receipts[depth1Out.LaunchID].State = "revoked"
	beforeM3 := db.usedSpawns
	m3Out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(16, "agent", l2LaunchID, "call-m3", 3, args1))
	if err != nil || m3Out.Admitted || m3Out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing || db.usedSpawns != beforeM3 {
		t.Fatalf("M3: revoked grandparent L1 must block L2->L3 launch: out=%+v err=%v", m3Out, err)
	}
	db.receipts[depth1Out.LaunchID].State = "admitted"

	// L4: mismatched parent_launch_id in ReadRegisteredSavedChildScope and lockActiveSavedChildScopeChain fails closed.
	var hop2ScopeID string
	for sid, raw := range db.scopes {
		w, err := scope.DecodeWire(raw)
		if err == nil && w.Family.Kind == "orchestrator_launch" && w.Parent != nil && w.Parent.ScopeID == depth1Ref.ScopeID {
			hop2ScopeID = sid
			break
		}
	}
	hop2Wire, _ := scope.DecodeWire(db.scopes[hop2ScopeID])
	hop2Ref := hop2Wire.Reference()
	origParentLaunchID := db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID].ParentLaunchID
	db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID].ParentLaunchID = scope.Digest([]byte("other-parent-launch"))
	db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID].DigestSHA256 = delegatedLaunchDigest(*db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID])
	hop2Tampered := hop2Wire
	tamperedDL := *hop2Tampered.Family.DelegatedLaunch
	tamperedDL.DigestSHA256 = db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID].DigestSHA256
	hop2Tampered.Family.DelegatedLaunch = &tamperedDL
	hop2Tampered.Family.ChildThreadID = scope.OrchestratorLaunchChildThread(hop2Tampered.Family.ParentThreadID, tamperedDL.LaunchID, tamperedDL.DigestSHA256)
	hop2Tampered.Family.AdmittedThreads = []string{hop2Tampered.Family.ChildThreadID}
	hop2Tampered.Members[0].ThreadID = hop2Tampered.Family.ChildThreadID
	hop2Tampered.Canonicalize()
	hop2TamperedRef := hop2Tampered.Reference()
	db.scopes[hop2TamperedRef.ScopeID] = hop2Tampered.CanonicalBytes()
	db.scopeDefs[hop2TamperedRef.ScopeID+":"+hop2Tampered.Selected.FrozenDefinitionSHA256] = db.defs[hop2Tampered.Selected.FrozenDefinitionSHA256]
	if _, err := scopesRepo.ReadRegisteredSavedChildScope(t.Context(), claim, hop2TamperedRef, scope.NestedHTTP, hop2Tampered.Family.ChildThreadID); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("L4: mismatched parent_launch_id passed ReadRegisteredSavedChildScope: %v", err)
	}
	if err := lockActiveSavedChildScopeChain(t.Context(), db, httpapp.Admission{
		ExecutionID: execID, Generation: 1, ProjectID: pn(7), ActorID: objectids.UserIDFromTestNumber(11),
		ClaimID: claim.ClaimID, LeaseEpoch: db.claimInput.LeaseEpoch,
		SavedChildScope:  &httpapp.ScopeRef{ScopeID: hop2TamperedRef.ScopeID, Revision: 1, DigestSHA256: hop2TamperedRef.DigestSHA256},
		SavedChildThread: hop2Tampered.Family.ChildThreadID,
	}); httpapp.FailureCode(err) != httpapp.CodePolicyDenied {
		t.Fatalf("L4: mismatched parent_launch_id passed lockActiveSavedChildScopeChain: %v", err)
	}
	db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID].ParentLaunchID = origParentLaunchID
	db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID].DigestSHA256 = delegatedLaunchDigest(*db.receipts[hop2Wire.Family.DelegatedLaunch.LaunchID])
	_ = hop2Ref

	// M2 (AdmitDelegatedLaunch): depth-6 agent with 1 nested agent (SubtreeTiers=2 -> 5+2=7 > 6) refused.
	// Use a fresh depth-5 parent receipt pointing to app 16 with attached child app 17 (agent).
	db.apps[na(18)] = fakeLaunchApp{
		id: na(18), versionID: nv(118), name: "NestedAgent18", agentType: "agent",
		detailsJSON: `{"agent_type":"agent","instructions":"Leaf.","tools":[]}`,
	}
	db.apps[na(16)] = fakeLaunchApp{
		id: na(16), versionID: nv(116), name: "ParentAgent16", agentType: "agent",
		detailsJSON: `{"agent_type":"agent","instructions":"Delegates.","tools":[]}`,
	}
	db.attachments = map[objectids.ApplicationVersionID][]fakeLaunchApp{
		nv(116): {db.apps[na(18)]},
	}
	var l5LaunchID string
	for _, r := range db.receipts {
		if r.Depth == 5 {
			l5LaunchID = r.LaunchID
			break
		}
	}
	beforeM2 := db.usedSpawns
	m2Admit, err := orchRepo.AdmitDelegatedLaunch(t.Context(), makeAdmitReq(16, "agent", l5LaunchID, "call-m2-subtree", 6, args1))
	if err != nil || m2Admit.Admitted || m2Admit.RefusalCode != agentexecutionapp.LaunchRefusalCompositionInvalid || db.usedSpawns != beforeM2 {
		t.Fatalf("M2: depth-6 agent with nested agent (total 7) must refuse: out=%+v err=%v", m2Admit, err)
	}
	db.attachments = nil

	// M2 (RegisterSavedChild): static agent_native child under a depth-6 orchestrator_launch agent (6+1=7 > 6) refused.
	var l6ScopeWire scope.Wire
	for _, raw := range db.scopes {
		w, err := scope.DecodeWire(raw)
		if err == nil && w.Family.Kind == "orchestrator_launch" {
			if r := db.receipts[w.Family.DelegatedLaunch.LaunchID]; r != nil && r.Depth == 6 {
				l6ScopeWire = w
				break
			}
		}
	}
	l6ScopeRef := l6ScopeWire.Reference()
	subCallName := storage.SavedApplicationCallName(na(18), nv(118))
	subRaw := []byte(`{"agent_type":"agent","instructions":"Leaf."}`)
	subDef := scope.FrozenDefinitionDigest(pn(7), na(18), nv(118), subRaw)
	subSrc, _ := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(11), na(18), nv(118), subRaw)
	l6WithTool, _ := json.Marshal(map[string]any{
		"agent_type":   "agent",
		"instructions": "Helper agent 15.",
		"tools": []map[string]any{{
			"type": "application", "toolkit_name": "sub18",
			"settings": map[string]any{"application_id": na(18).String(), "application_version_id": nv(118).String()},
		}},
	})
	// Update l6's definition bytes only in defs/scopeDefs under a matching test copy (depth-6 orchestrator parent).
	l6WithToolDef := scope.FrozenDefinitionDigest(pn(7), l6ScopeWire.Selected.ApplicationID, l6ScopeWire.Selected.VersionID, l6WithTool)
	l6WithToolSrc, _ := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(11), l6ScopeWire.Selected.ApplicationID, l6ScopeWire.Selected.VersionID, l6WithTool)
	l6WithToolSrcRef := l6WithToolSrc.Reference()
	db.defs[l6WithToolDef] = l6WithTool
	db.defs[subDef] = subRaw
	db.sources[l6WithToolSrcRef.SourceID] = l6WithToolSrc.CanonicalBytes()
	db.sources[subSrc.Reference().SourceID] = subSrc.CanonicalBytes()
	db.sourcesDef[subDef] = subSrc.CanonicalBytes()
	l6StaticParent := l6ScopeWire
	l6StaticParent.Selected.FrozenDefinitionSHA256 = l6WithToolDef
	l6StaticParent.Members = []scope.Member{{
		MemberPath: "", ThreadID: l6StaticParent.Family.ChildThreadID,
		ApplicationID: l6StaticParent.Selected.ApplicationID, VersionID: l6StaticParent.Selected.VersionID,
		FrozenDefinitionSHA256: l6WithToolDef, YAMLSHA256: scope.Digest([]byte("Helper agent 15.")),
		AllowedNodeIDs: []string{}, SourceReference: &l6WithToolSrcRef,
	}}
	l6StaticParent.Canonicalize()
	l6StaticRef := l6StaticParent.Reference()
	db.scopes[l6StaticRef.ScopeID] = l6StaticParent.CanonicalBytes()
	db.scopeDefs[l6StaticRef.ScopeID+":"+l6WithToolDef] = l6WithTool
	db.receipts[l6StaticParent.Family.DelegatedLaunch.LaunchID].DefinitionSHA256 = l6WithToolDef
	db.receipts[l6StaticParent.Family.DelegatedLaunch.LaunchID].DigestSHA256 = delegatedLaunchDigest(*db.receipts[l6StaticParent.Family.DelegatedLaunch.LaunchID])
	// Recompute l6StaticParent with updated receipt digest.
	newDL := *l6StaticParent.Family.DelegatedLaunch
	newDL.DigestSHA256 = db.receipts[l6StaticParent.Family.DelegatedLaunch.LaunchID].DigestSHA256
	l6StaticParent.Family.DelegatedLaunch = &newDL
	l6StaticParent.Family.ChildThreadID = scope.OrchestratorLaunchChildThread(l6StaticParent.Family.ParentThreadID, newDL.LaunchID, newDL.DigestSHA256)
	l6StaticParent.Family.AdmittedThreads = []string{l6StaticParent.Family.ChildThreadID}
	l6StaticParent.Members[0].ThreadID = l6StaticParent.Family.ChildThreadID
	l6StaticParent.Canonicalize()
	l6StaticRef = l6StaticParent.Reference()
	db.scopes[l6StaticRef.ScopeID] = l6StaticParent.CanonicalBytes()
	db.scopeDefs[l6StaticRef.ScopeID+":"+l6WithToolDef] = l6WithTool
	subLineage, _ := json.Marshal(struct {
		Schema    string `json:"schema"`
		Batch     string `json:"original_batch_event_id"`
		Ordinal   uint32 `json:"original_ordinal"`
		Call      string `json:"parent_call_id"`
		Tool      string `json:"tool_name"`
		Arguments string `json:"arguments_digest"`
	}{
		Schema: "elitea.pipeline.tool-call.v1", Batch: "b-m2", Ordinal: 1, Call: "c-m2", Tool: subCallName, Arguments: args1,
	})
	subThread := durableToolPipelineThread(l6StaticParent.Family.ChildThreadID, "b-m2", 1, "c-m2", subCallName, args1)
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, scope.Registration{
		SchemaVersion: scope.Schema,
		Parent:        &l6StaticRef,
		Family: scope.OriginalFamily{
			Kind: "agent_native", ParentThreadID: l6StaticParent.Family.ChildThreadID, ChildThreadID: subThread,
			NodeID: subCallName, Ordinal: 1, OriginalInvocationID: "inv-m2", OriginalCallID: "c-m2",
			OriginalBatchSHA256: scope.Digest([]byte("b-m2")), OriginalLineageWireB64: base64.StdEncoding.EncodeToString(subLineage),
			InputSHA256: args1, CatalogSHA256: scope.Digest([]byte("cat-m2")), AdmittedThreads: []string{subThread},
		},
		Selected: scope.SavedSelector{ApplicationID: na(18), VersionID: nv(118), FrozenDefinitionSHA256: subDef},
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members:  []scope.RequestedMember{{ThreadID: subThread, FrozenDefinitionSHA256: subDef}},
	}); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("M2: agent_native under depth-6 orchestrator_launch (total 7) admitted: %v", err)
	}
	_ = l6ScopeRef
}

func TestOrchestratorLaunchNegativeAuthzStaleGrantsAndRegressions(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db, claim, execID, rootThread := newFakeLaunchDB(t, now)
	orchRepo := (&OrchestratorCapabilitiesRepository{
		projects: db,
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			return map[objectids.ApplicationID]bool{}, nil
		},
		clock: func() time.Time { return now },
	}).WithAllowedPurposes([]scope.Purpose{scope.NestedHTTP}) // NestedDB disabled!

	catalog, _ := storage.NewRuntimeSavedChildCatalogSource(fakeLaunchFrozenReader{db: db})
	scopesRepo := &ExecutionChildScopesRepository{
		store:    db,
		catalog:  catalog,
		purposes: map[scope.Purpose]bool{scope.NestedHTTP: true}, // NestedDB disabled!
	}
	argsDigest := scope.Digest([]byte(`{}`))
	baseReq := agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID:         pn(7),
		ActorUserID:       objectids.UserIDFromTestNumber(11),
		ParentExecutionID: execID,
		ParentGeneration:  1,
		Kind:              "agent",
		ID:                on(10),
		ClaimID:           claim.ClaimID,
		FenceToken:        claim.FenceToken,
		PeerCertificate:   claim.PeerCertificate,
		CallID:            "call-authz",
		BatchEventID:      "batch-authz",
		Ordinal:           1,
		ArgumentsSHA256:   argsDigest,
	}

	// Missing cert, bad fence token, expired/released claim, SUSPENDED job, foreign actor, foreign project, partial fields.
	badCert := baseReq
	badCert.PeerCertificate = nil
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), badCert); err != nil || out.Admitted {
		t.Fatalf("missing cert admitted: %+v err=%v", out, err)
	}
	badFence := baseReq
	badFence.FenceToken = []byte("short")
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), badFence); err != nil || out.Admitted {
		t.Fatalf("short fence admitted: %+v err=%v", out, err)
	}
	partial := baseReq
	partial.FenceToken = nil
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), partial); err != nil || out.Admitted {
		t.Fatalf("partial claim fields admitted: %+v err=%v", out, err)
	}
	badActor := baseReq
	badActor.ActorUserID = objectids.UserIDFromTestNumber(99)
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), badActor); err != nil || out.Admitted {
		t.Fatalf("foreign actor admitted: %+v err=%v", out, err)
	}
	badProj := baseReq
	badProj.ProjectID = pn(8)
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), badProj); err != nil || out.Admitted {
		t.Fatalf("foreign project admitted: %+v err=%v", out, err)
	}
	db.claimOK = false
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), baseReq); err != nil || out.Admitted {
		t.Fatalf("expired/released claim admitted: %+v err=%v", out, err)
	}
	db.claimOK = true
	db.jobRunning = false
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), baseReq); err != nil || out.Admitted {
		t.Fatalf("non-RUNNING job admitted: %+v err=%v", out, err)
	}
	db.jobRunning = true

	// Stale grant, mismatched callee_version_id, broken governed/second_approver_required
	// maker-checker, co-existing stale/mismatched+approved, >64 rows, and undefinedTable
	// all fail closed without spending budget (M1).
	proposer := objectids.UserIDFromTestNumber(11)
	approver := objectids.UserIDFromTestNumber(12)
	for name, rows := range map[string][]fakeGrantRow{
		"stale": {{
			id: on(1), caller: na(1), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110),
			grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("a", 64), state: "stale", governed: false,
		}},
		"version_mismatch": {{
			id: on(2), caller: na(1), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(999),
			grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("b", 64), state: "approved", governed: true, proposedBy: &proposer, approvedBy: &approver,
		}},
		"governed_self_approved": {{
			id: on(3), caller: na(1), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110),
			grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("c", 64), state: "approved", governed: true, proposedBy: &proposer, approvedBy: &proposer,
		}},
		"second_approver_self_approved": {{
			id: on(4), caller: na(1), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110),
			grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("d", 64), state: "approved", secondApproverRequired: true, proposedBy: &proposer, approvedBy: &proposer,
		}},
		"second_approver_null_proposer": {{
			id: on(5), caller: na(1), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110),
			grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("e", 64), state: "approved", secondApproverRequired: true, proposedBy: nil, approvedBy: &approver,
		}},
		"coexisting_stale_and_approved": {
			{id: on(6), caller: na(1), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110), grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("a", 64), state: "approved", governed: true, proposedBy: &proposer, approvedBy: &approver},
			{id: on(7), caller: na(2), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110), grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("b", 64), state: "stale"},
		},
		"coexisting_mismatch_and_approved": {
			{id: on(8), caller: na(1), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110), grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("a", 64), state: "approved", governed: true, proposedBy: &proposer, approvedBy: &approver},
			{id: on(9), caller: na(2), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(999), grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("b", 64), state: "approved", governed: true, proposedBy: &proposer, approvedBy: &approver},
		},
		"more_than_64_grants": func() []fakeGrantRow {
			many := make([]fakeGrantRow, 65)
			for i := range many {
				many[i] = fakeGrantRow{
					id: on(uint64(100 + i)), caller: na(uint64(200 + i)), callee: na(10), edgeKind: "sub_agent", calleeVersionID: nv(110),
					grantSet: json.RawMessage(`{"toolkits":{}}`), digest: strings.Repeat("a", 64), state: "approved",
				}
			}
			return many
		}(),
	} {
		t.Run("grant_"+name, func(t *testing.T) {
			db.grants = rows
			before := db.usedSpawns
			out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), baseReq)
			if err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing || db.usedSpawns != before {
				t.Fatalf("%s grant must fail closed with 0 spawns consumed: out=%+v err=%v", name, out, err)
			}
		})
	}
	db.grants = nil
	// M1: undefinedTable on delegation_grants fails closed when enforcing.
	db.grantsErr = &pgconn.PgError{Code: "42P01", Message: `relation "delegation_grants" does not exist`}
	beforeUndef := db.usedSpawns
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), baseReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing || db.usedSpawns != beforeUndef {
		t.Fatalf("M1 undefinedTable must fail closed when enforcing: out=%+v err=%v", out, err)
	}
	db.grantsErr = nil

	// L3: whitespace-only claim_id or call_id fail closed (never degrade to legacy mode).
	for name, mutate := range map[string]func(*agentexecutionapp.AdmitDelegatedLaunchRequest){
		"whitespace_claim_id": func(r *agentexecutionapp.AdmitDelegatedLaunchRequest) { r.ClaimID = "   " },
		"whitespace_call_id":  func(r *agentexecutionapp.AdmitDelegatedLaunchRequest) { r.CallID = "   " },
		"whitespace_batch_id": func(r *agentexecutionapp.AdmitDelegatedLaunchRequest) { r.BatchEventID = "\t " },
	} {
		t.Run("l3_"+name, func(t *testing.T) {
			wsReq := baseReq
			mutate(&wsReq)
			if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), wsReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
				t.Fatalf("L3 %s must fail closed: out=%+v err=%v", name, out, err)
			}
		})
	}

	// Admit valid depth-1 receipt, verify L2 replay metadata immutability + purpose re-intersection,
	// then test wrong digest, mismatched call_id, NestedDB disabled, and agent_native regression.
	orchRepo.WithAllowedPurposes([]scope.Purpose{scope.NestedHTTP, scope.CodeRecovery})
	out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), baseReq)
	if err != nil || !out.Admitted {
		t.Fatalf("expected valid admission: out=%+v err=%v", out, err)
	}
	// L2: mutate live app details & shrink operator allowedPurposes; replay must keep
	// storedDef metadata (never live tools) and re-intersect AllowedPurposes.
	mutatedApp := db.apps[na(10)]
	mutatedApp.name = "MutatedLiveName"
	mutatedApp.detailsJSON = `{"agent_type":"agent","instructions":"Mutated live.","tools":[{"type":"github"}]}`
	db.apps[na(10)] = mutatedApp
	orchRepo.WithAllowedPurposes([]scope.Purpose{scope.NestedHTTP})
	replayL2, err := orchRepo.AdmitDelegatedLaunch(t.Context(), baseReq)
	if err != nil || !replayL2.Admitted || len(replayL2.RequiredToolkitTypes) != 0 ||
		strings.Join(replayL2.AllowedPurposes, ",") != string(scope.NestedHTTP) {
		t.Fatalf("L2 replay leaked live metadata or failed to re-intersect purposes: out=%+v err=%v", replayL2, err)
	}
	childThread := scope.OrchestratorLaunchChildThread(rootThread, out.LaunchID, out.LaunchDigestSHA256)
	validReg := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:                 "orchestrator_launch",
			ParentThreadID:       rootThread,
			ChildThreadID:        childThread,
			NodeID:               "launch_capability",
			Ordinal:              1,
			OriginalInvocationID: "inv-1",
			OriginalCallID:       "call-authz",
			OriginalBatchSHA256:  scope.Digest([]byte("batch-authz")),
			InputSHA256:          argsDigest,
			CatalogSHA256:        scope.Digest([]byte("cat")),
			AdmittedThreads:      []string{childThread},
			DelegatedLaunch:      &scope.DelegatedLaunchRef{LaunchID: out.LaunchID, DigestSHA256: out.LaunchDigestSHA256},
		},
		Selected: scope.SavedSelector{ApplicationID: out.ApplicationID, VersionID: out.VersionID, FrozenDefinitionSHA256: out.DefinitionSHA256},
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members:  []scope.RequestedMember{{ThreadID: childThread, FrozenDefinitionSHA256: out.DefinitionSHA256}},
	}

	// Wrong launch digest.
	badDigestReg := validReg
	badDigestRef := *validReg.Family.DelegatedLaunch
	badDigestRef.DigestSHA256 = scope.Digest([]byte("wrong"))
	badDigestReg.Family.DelegatedLaunch = &badDigestRef
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, badDigestReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("wrong launch digest admitted: %v", err)
	}
	// Mismatched call_id.
	badCallReg := validReg
	badCallReg.Family.OriginalCallID = "other-call"
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, badCallReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("mismatched call_id admitted: %v", err)
	}
	// NestedDB disabled fails closed with 0 scope rows inserted.
	nestedDBReg := validReg
	nestedDBReg.Purposes = []scope.Purpose{scope.NestedDB}
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, nestedDBReg); !errors.Is(err, scope.ErrDenied) || db.insertedSc != 0 {
		t.Fatalf("disabled NestedDB admitted or wrote row: err=%v inserted=%d", err, db.insertedSc)
	}
	// Revoked receipt fails RegisterSavedChild with 0 rows inserted.
	db.receipts[out.LaunchID].State = "revoked"
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, validReg); !errors.Is(err, scope.ErrDenied) || db.insertedSc != 0 {
		t.Fatalf("revoked receipt allowed RegisterSavedChild: err=%v inserted=%d", err, db.insertedSc)
	}
	db.receipts[out.LaunchID].State = "admitted"

	// Regression: agent_native STILL refuses dynamic Orchestrator launch (no static edge on root).
	callName := storage.SavedApplicationCallName(out.ApplicationID, out.VersionID)
	lineage, _ := json.Marshal(struct {
		Schema    string `json:"schema"`
		Batch     string `json:"original_batch_event_id"`
		Ordinal   uint32 `json:"original_ordinal"`
		Call      string `json:"parent_call_id"`
		Tool      string `json:"tool_name"`
		Arguments string `json:"arguments_digest"`
	}{
		Schema: "elitea.pipeline.tool-call.v1", Batch: "batch-authz", Ordinal: 1, Call: "call-authz", Tool: callName, Arguments: argsDigest,
	})
	staticThread := durableToolPipelineThread(rootThread, "batch-authz", 1, "call-authz", callName, argsDigest)
	nativeReg := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:                   "agent_native",
			ParentThreadID:         rootThread,
			ChildThreadID:          staticThread,
			NodeID:                 callName,
			Ordinal:                1,
			OriginalInvocationID:   "inv-1",
			OriginalCallID:         "call-authz",
			OriginalBatchSHA256:    scope.Digest([]byte("batch-authz")),
			OriginalLineageWireB64: base64.StdEncoding.EncodeToString(lineage),
			InputSHA256:            argsDigest,
			CatalogSHA256:          scope.Digest([]byte("cat")),
			AdmittedThreads:        []string{staticThread},
		},
		Selected: validReg.Selected,
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members:  []scope.RequestedMember{{ThreadID: staticThread, FrozenDefinitionSHA256: out.DefinitionSHA256}},
	}
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, nativeReg); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("agent_native must still refuse dynamic Orchestrator launch without static edge, got %v", err)
	}

	// Mixed-version: legacy request omitting claim_id/fence_token returns empty launch_id.
	legacyReq := baseReq
	legacyReq.ClaimID = ""
	legacyReq.FenceToken = nil
	legacyReq.CallID = ""
	legacyReq.BatchEventID = ""
	legacyReq.Ordinal = 0
	legacyReq.ArgumentsSHA256 = ""
	legacyOut, err := orchRepo.AdmitDelegatedLaunch(t.Context(), legacyReq)
	if err != nil || !legacyOut.Admitted || legacyOut.LaunchID != "" || legacyOut.LaunchDigestSHA256 != "" || legacyOut.DefinitionSHA256 != "" || legacyOut.AdmittedDepth != 0 {
		t.Fatalf("unexpected legacy mixed-version response: out=%+v err=%v", legacyOut, err)
	}

	// Nested orchestrator_launch refuses non-orchestrator_launch parent and non-empty parent MemberPath.
	graphParentRaw := []byte(`{"agent_type":"pipeline","instructions":"entry_point: n1\nnodes:\n  - id: n1\n    type: code\n    language: python\n    code: '1'\n    input: []\n    output: [res]\n"}`)
	graphParentDef := scope.FrozenDefinitionDigest(pn(7), na(17), nv(117), graphParentRaw)
	graphSrc, _ := scope.NewSourceWire(pn(7), objectids.UserIDFromTestNumber(11), na(17), nv(117), graphParentRaw)
	graphSrcRef := graphSrc.Reference()
	db.defs[graphParentDef] = graphParentRaw
	db.sources[graphSrcRef.SourceID] = graphSrc.CanonicalBytes()
	nonOrchParent := scope.Wire{
		SchemaVersion:       scope.Schema,
		Revision:            1,
		ExecutionID:         execID,
		Generation:          1,
		TenantID:            "tenant-a",
		ResourceProjectID:   pn(7),
		ProjectionProjectID: pn(7),
		ActorID:             objectids.UserIDFromTestNumber(11),
		RootInputSHA256:     scope.Digest(db.claimInput.Payload),
		Family: scope.OriginalFamily{
			Kind:            "parallel_branch",
			ParentThreadID:  rootThread,
			ChildThreadID:   "p1:non-orch",
			NodeID:          "par",
			OwnedNodeID:     "n1",
			GraphStep:       1,
			Ordinal:         0,
			ConfigSHA256:    scope.Digest([]byte("cfg")),
			InputSHA256:     scope.Digest([]byte("in")),
			BranchesSHA256:  scope.Digest([]byte("br")),
			CatalogSHA256:   scope.Digest([]byte("cat")),
			AdmittedThreads: []string{"p1:non-orch"},
		},
		Selected: scope.SavedSelector{ApplicationID: na(17), VersionID: nv(117), FrozenDefinitionSHA256: graphParentDef},
		Members: []scope.Member{{
			MemberPath:             "",
			ThreadID:               "p1:non-orch",
			ApplicationID:          na(17),
			VersionID:              nv(117),
			FrozenDefinitionSHA256: graphParentDef,
			YAMLSHA256:             scope.Digest([]byte("entry_point: n1\nnodes:\n  - id: n1\n    type: code\n    language: python\n    code: '1'\n    input: []\n    output: [res]\n")),
			AllowedNodeIDs:         []string{"n1"},
			SourceReference:        &graphSrcRef,
		}},
		RequestedPurposes: []scope.Purpose{scope.NestedHTTP},
		Purposes:          []scope.Purpose{scope.NestedHTTP},
	}
	nonOrchParent.Canonicalize()
	nonOrchRef := nonOrchParent.Reference()
	db.scopes[nonOrchRef.ScopeID] = nonOrchParent.CanonicalBytes()
	db.scopeDefs[nonOrchRef.ScopeID+":"+graphParentDef] = graphParentRaw
	nestedUnderNonOrch := validReg
	nestedUnderNonOrch.Parent = &nonOrchRef
	nestedUnderNonOrch.Family.ParentThreadID = "p1:non-orch"
	nestedUnderNonOrch.Family.ChildThreadID = scope.OrchestratorLaunchChildThread("p1:non-orch", out.LaunchID, out.LaunchDigestSHA256)
	nestedUnderNonOrch.Family.AdmittedThreads = []string{nestedUnderNonOrch.Family.ChildThreadID}
	nestedUnderNonOrch.Members = []scope.RequestedMember{{ThreadID: nestedUnderNonOrch.Family.ChildThreadID, FrozenDefinitionSHA256: out.DefinitionSHA256}}
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, nestedUnderNonOrch); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("nested orchestrator_launch under non-orchestrator_launch parent admitted: %v", err)
	}

	// Cumulative depth bound: receipt depth + requested member path depth > 6 refused.
	if maxRequestedMemberDepth([]scope.RequestedMember{{MemberPath: "a/b"}}) != 2 {
		t.Fatal("unexpected maxRequestedMemberDepth")
	}
	db.receipts[out.LaunchID].Depth = 5
	db.receipts[out.LaunchID].ParentLaunchID = scope.Digest([]byte("fake-parent"))
	db.receipts[out.LaunchID].AncestorIDs = []objectids.ApplicationID{na(2), na(3), na(4), na(5)}
	db.receipts[out.LaunchID].DigestSHA256 = delegatedLaunchDigest(*db.receipts[out.LaunchID])
	tooDeepMembers := validReg
	tooDeepRef := *validReg.Family.DelegatedLaunch
	tooDeepRef.DigestSHA256 = db.receipts[out.LaunchID].DigestSHA256
	tooDeepMembers.Family.DelegatedLaunch = &tooDeepRef
	tooDeepMembers.Family.ChildThreadID = scope.OrchestratorLaunchChildThread(rootThread, out.LaunchID, tooDeepRef.DigestSHA256)
	tooDeepMembers.Family.AdmittedThreads = []string{tooDeepMembers.Family.ChildThreadID, tooDeepMembers.Family.ChildThreadID + "/a/b"}
	tooDeepMembers.Members = []scope.RequestedMember{
		{MemberPath: "", ThreadID: tooDeepMembers.Family.ChildThreadID, FrozenDefinitionSHA256: out.DefinitionSHA256},
		{MemberPath: "a/b", ThreadID: tooDeepMembers.Family.ChildThreadID + "/a/b", FrozenDefinitionSHA256: out.DefinitionSHA256},
	}
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, tooDeepMembers); !errors.Is(err, scope.ErrDenied) {
		t.Fatalf("cumulative depth 5+2=7 must be refused, got %v", err)
	}
}

func TestOrchestratorLaunchDurableThreadAcceptedAlongsideLegacy(t *testing.T) {
	now := time.Now().UTC()
	db, claim, _, rootThread := newFakeLaunchDB(t, now)
	orchRepo := &OrchestratorCapabilitiesRepository{
		projects:        db,
		allowedPurposes: []scope.Purpose{scope.NestedHTTP},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			return map[objectids.ApplicationID]bool{}, nil
		},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		clock: func() time.Time { return now },
	}
	scopesRepo := &ExecutionChildScopesRepository{
		store: db,
		catalog: hookCatalogSource{fn: func() (storage.CapturedSavedChildCatalog, error) {
			return storage.CapturedSavedChildCatalog{}, errors.New("unused")
		}},
		purposes: map[scope.Purpose]bool{scope.NestedHTTP: true},
	}
	argsDigest := scope.Digest([]byte(`{"step":"durable"}`))
	out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID:         pn(7),
		ActorUserID:       objectids.UserIDFromTestNumber(11),
		ParentExecutionID: claim.ExecutionID,
		ParentGeneration:  1,
		Kind:              "agent",
		ID:                on(10),
		ClaimID:           claim.ClaimID,
		FenceToken:        claim.FenceToken,
		PeerCertificate:   claim.PeerCertificate,
		CallID:            "call-dur-1",
		BatchEventID:      "batch-dur-1",
		Ordinal:           1,
		ArgumentsSHA256:   argsDigest,
	})
	if err != nil || !out.Admitted {
		t.Fatalf("admit failed: out=%+v err=%v", out, err)
	}
	durableThread := scope.OrchestratorLaunchDurableThread(
		rootThread, "batch-dur-1", 1, "call-dur-1", argsDigest, out.ApplicationID, out.VersionID,
	)
	catalog, err := storage.NewRuntimeSavedChildCatalogSource(fakeLaunchFrozenReader{db: db})
	if err != nil {
		t.Fatal(err)
	}
	scopesRepo.catalog = catalog
	reg := scope.Registration{
		SchemaVersion: scope.Schema,
		Family: scope.OriginalFamily{
			Kind:                 "orchestrator_launch",
			ParentThreadID:       rootThread,
			ChildThreadID:        durableThread,
			NodeID:               "launch_capability",
			Ordinal:              1,
			OriginalInvocationID: "inv-dur-1",
			OriginalCallID:       "call-dur-1",
			OriginalBatchSHA256:  scope.Digest([]byte("batch-dur-1")),
			InputSHA256:          argsDigest,
			CatalogSHA256:        scope.Digest([]byte("cat")),
			AdmittedThreads:      []string{durableThread},
			DelegatedLaunch:      &scope.DelegatedLaunchRef{LaunchID: out.LaunchID, DigestSHA256: out.LaunchDigestSHA256},
		},
		Selected: scope.SavedSelector{ApplicationID: out.ApplicationID, VersionID: out.VersionID, FrozenDefinitionSHA256: out.DefinitionSHA256},
		Purposes: []scope.Purpose{scope.NestedHTTP},
		Members:  []scope.RequestedMember{{ThreadID: durableThread, FrozenDefinitionSHA256: out.DefinitionSHA256}},
	}
	// Wrong child thread is refused before any scope row is inserted.
	badReg := reg
	badReg.Family.ChildThreadID = rootThread + "/orch-v1:" + strings.Repeat("0", 64)
	badReg.Family.AdmittedThreads = []string{badReg.Family.ChildThreadID}
	badReg.Members = []scope.RequestedMember{{ThreadID: badReg.Family.ChildThreadID, FrozenDefinitionSHA256: out.DefinitionSHA256}}
	if _, err := scopesRepo.RegisterSavedChild(t.Context(), claim, badReg); !errors.Is(err, scope.ErrDenied) || db.insertedSc != 0 {
		t.Fatalf("wrong /orch-v1: thread admitted or wrote row: err=%v inserted=%d", err, db.insertedSc)
	}
	wire, err := scopesRepo.RegisterSavedChild(t.Context(), claim, reg)
	if err != nil {
		t.Fatalf("durable /orch-v1: thread refused: %v", err)
	}
	if _, err := verifyDelegatedLaunchWireAdmittedTx(t.Context(), db, wire, ""); err != nil {
		t.Fatalf("verifyDelegatedLaunchWireAdmittedTx refused durable thread: %v", err)
	}
}

type fakeBudgetExecDB struct {
	rows   map[string]int64
	err    error
	lastOp string
}

func (f *fakeBudgetExecDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if f.err != nil {
		return pgconn.CommandTag{}, f.err
	}
	if strings.Contains(query, "SELECT $1, project_id, max_tokens") {
		f.lastOp = "carryover"
		dest := args[0].(string)
		src := args[1].(string)
		if _, exists := f.rows[dest]; exists {
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		}
		v, ok := f.rows[src]
		if !ok {
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		}
		f.rows[dest] = v
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	f.lastOp = "fresh"
	dest := args[0].(string)
	f.rows[dest] = 0
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (f *fakeBudgetExecDB) Query(_ context.Context, _ string, _ ...any) (sqlRows, error) {
	return nil, errors.New("unexpected Query")
}

func (f *fakeBudgetExecDB) QueryRow(_ context.Context, query string, args ...any) sqlRow {
	if strings.Contains(query, "SELECT EXISTS") {
		_, ok := f.rows[args[0].(string)]
		return valuesRow{values: []any{ok}}
	}
	return valuesRow{err: errors.New("unexpected QueryRow")}
}

func TestRecordRootBudgetTxFanoutWakeCarryover(t *testing.T) {
	ctx := t.Context()
	project := pn(7)
	now := time.Now().UTC()
	budget := &agentexecutionapp.RootBudget{
		RootExecutionID:    "exec-wake-2",
		ProjectID:          project,
		MaxTokens:          1000,
		MaxCostMicros:      5000,
		MaxChildSpawns:     12,
		MaxDelegationDepth: 6,
		HardDeadline:       now.Add(30 * time.Minute),
	}
	admission := agentexecutionapp.Admission{
		RootBudget: budget,
		CurrentFanoutWakeTurn: &agentexecutionapp.CurrentFanoutWakeTurn{
			ParkedExecutionID: "exec-park-1",
			ParkedGeneration:  1,
		},
	}

	// Copies parked budget row when present and succeeds idempotently on retry.
	db := &fakeBudgetExecDB{rows: map[string]int64{"exec-park-1": 4}}
	if err := recordRootBudgetTx(ctx, db, admission, project); err != nil {
		t.Fatalf("carryover failed: %v", err)
	}
	if db.lastOp != "carryover" || db.rows["exec-wake-2"] != 4 {
		t.Fatalf("expected carryover=4, got op=%s rows=%v", db.lastOp, db.rows)
	}
	if err := recordRootBudgetTx(ctx, db, admission, project); err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}

	// Fails closed with ErrInvalidAdmission when parked budget row is absent (never mints fresh budget).
	missing := &fakeBudgetExecDB{rows: map[string]int64{}}
	err := recordRootBudgetTx(ctx, missing, admission, project)
	if !errors.Is(err, executionapp.ErrInvalidAdmission) || !strings.Contains(err.Error(), "missing root budget envelope") {
		t.Fatalf("expected ErrInvalidAdmission missing root budget error, got %v", err)
	}
	if _, minted := missing.rows["exec-wake-2"]; minted {
		t.Fatalf("fresh budget row minted for orchestrator wake: %v", missing.rows)
	}
}

func TestFanoutWakePredecessorReplaySpawnsDraftEditAndRevocation(t *testing.T) {
	now := time.Now().UTC()
	db, claim, predExecID, _ := newFakeLaunchDB(t, now)
	proposer := objectids.UserIDFromTestNumber(11)
	approver := objectids.UserIDFromTestNumber(12)
	db.grants = []fakeGrantRow{{
		id:                     objectids.V4FromTestNumber[objectids.ObjectID](91),
		caller:                 na(1),
		callee:                 na(10),
		edgeKind:               "sub_agent",
		calleeVersionID:        nv(110),
		grantSet:               json.RawMessage(`{"toolkits":{}}`),
		digest:                 strings.Repeat("b", 64),
		state:                  "approved",
		governed:               true,
		secondApproverRequired: true,
		proposedBy:             &proposer,
		approvedBy:             &approver,
	}}
	orchRepo := &OrchestratorCapabilitiesRepository{
		projects:        db,
		allowedPurposes: []scope.Purpose{scope.NestedHTTP, scope.CodeRecovery},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			return map[objectids.ApplicationID]bool{}, nil
		},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		clock: func() time.Time { return now },
	}
	args1 := scope.Digest([]byte(`{"hop":1}`))
	args2 := scope.Digest([]byte(`{"hop":2}`))

	// 1. Parked execution E1 admits parent L1 and nested child L2 (2 spawns).
	reqL1 := agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID:         pn(7),
		ActorUserID:       objectids.UserIDFromTestNumber(11),
		ParentExecutionID: predExecID,
		ParentGeneration:  1,
		Kind:              "agent",
		ID:                on(10),
		ClaimID:           claim.ClaimID,
		FenceToken:        claim.FenceToken,
		PeerCertificate:   claim.PeerCertificate,
		CallID:            "wake-call-1",
		BatchEventID:      "wake-batch-1",
		Ordinal:           1,
		ArgumentsSHA256:   args1,
	}
	outL1, err := orchRepo.AdmitDelegatedLaunch(t.Context(), reqL1)
	if err != nil || !outL1.Admitted {
		t.Fatalf("E1 L1 failed: out=%+v err=%v", outL1, err)
	}
	reqL2 := reqL1
	reqL2.ID = on(11)
	reqL2.ParentLaunchID = outL1.LaunchID
	reqL2.CallID = "wake-call-2"
	reqL2.BatchEventID = "wake-batch-2"
	reqL2.Ordinal = 1
	reqL2.ArgumentsSHA256 = args2
	outL2, err := orchRepo.AdmitDelegatedLaunch(t.Context(), reqL2)
	if err != nil || !outL2.Admitted || outL2.AdmittedDepth != 2 {
		t.Fatalf("E1 L2 failed: out=%+v err=%v", outL2, err)
	}
	if db.usedSpawns != 2 {
		t.Fatalf("expected 2 spawns after E1 admissions, got %d", db.usedSpawns)
	}
	if got := db.nestedFor(predExecID); !slices.Equal(got, []objectids.ApplicationID{na(10), na(11)}) {
		t.Fatalf("E1 must record both launched agents, got %v", got)
	}

	// Move E1 receipts into predecessor table and link wake execution E2 -> E1.
	for k, r := range db.receipts {
		db.predReceipts[k] = r
		delete(db.receipts, k)
	}
	wakeExecID := "fedcba9876543210fedcba9876543210"
	db.wakes[wakeExecID] = struct {
		rootRespID string
		execID     string
		gen        int64
	}{rootRespID: "00000000-0000-0000-0000-000000000901", execID: predExecID, gen: 1}
	claim.ExecutionID = wakeExecID

	// Edit draft Cap-10 while parked: replay must serve the pre-park frozen bytes.
	edited := db.apps[na(10)]
	edited.name = "Cap-10-MUTATED"
	edited.detailsJSON = `{"name":"Cap-10-MUTATED","agent_type":"agent","instructions":"Changed while parked.","tools":[{"type":"github"}]}`
	db.apps[na(10)] = edited

	// 2. Wake E2 replays L1 and nested L2 without charging spawns or serving live draft edits.
	wakeReqL1 := reqL1
	wakeReqL1.ParentExecutionID = wakeExecID
	replayL1, err := orchRepo.AdmitDelegatedLaunch(t.Context(), wakeReqL1)
	if err != nil || !replayL1.Admitted || !replayL1.DurableThreadSupported || replayL1.DefinitionSHA256 != outL1.DefinitionSHA256 ||
		len(replayL1.RequiredToolkitTypes) != 0 || !bytes.Equal(replayL1.FrozenApplicationJSON, outL1.FrozenApplicationJSON) {
		t.Fatalf("E2 L1 replay leaked draft edit or failed: out=%+v err=%v", replayL1, err)
	}
	wakeReqL2 := reqL2
	wakeReqL2.ParentExecutionID = wakeExecID
	wakeReqL2.ParentLaunchID = replayL1.LaunchID
	replayL2, err := orchRepo.AdmitDelegatedLaunch(t.Context(), wakeReqL2)
	if err != nil || !replayL2.Admitted || replayL2.AdmittedDepth != 2 || replayL2.DefinitionSHA256 != outL2.DefinitionSHA256 {
		t.Fatalf("E2 L2 nested replay failed: out=%+v err=%v", replayL2, err)
	}
	if db.usedSpawns != 2 {
		t.Fatalf("wake replay double-charged used_child_spawns: got %d, want 2", db.usedSpawns)
	}
	if got := db.nestedFor(wakeExecID); !slices.Equal(got, []objectids.ApplicationID{na(10), na(11)}) {
		t.Fatalf("the woken run must record the replayed agents, got %v", got)
	}

	// 3. Revoked grant fails closed on wake replay.
	delete(db.receipts, replayL1.LaunchID)
	db.grants[0].state = "stale"
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), wakeReqL1); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("revoked grant allowed wake replay: out=%+v err=%v", out, err)
	}
	db.grants[0].state = "approved"

	// 4. Revoked predecessor receipt fails closed (must NOT fall through to fresh admission).
	db.predReceipts[outL1.LaunchID].State = "revoked"
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), wakeReqL1); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("revoked predecessor receipt allowed wake replay or fresh charge: out=%+v err=%v", out, err)
	}
	if db.usedSpawns != 2 {
		t.Fatalf("revoked predecessor receipt charged spawn: got %d, want 2", db.usedSpawns)
	}
	db.predReceipts[outL1.LaunchID].State = "admitted"

	// 5. Cyclic wake chain fails closed.
	db.wakes[predExecID] = struct {
		rootRespID string
		execID     string
		gen        int64
	}{rootRespID: "00000000-0000-0000-0000-000000000901", execID: wakeExecID, gen: 1}
	delete(db.receipts, replayL1.LaunchID)
	wakeReqMissing := wakeReqL1
	wakeReqMissing.CallID = "wake-call-missing"
	if out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), wakeReqMissing); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("cyclic predecessor chain did not fail closed: out=%+v err=%v", out, err)
	}
}

func TestAdmitDelegatedLaunchRejectsHiddenToolkitInStoredDefOnReplay(t *testing.T) {
	now := time.Now().UTC()
	db, claim, predExecID, _ := newFakeLaunchDB(t, now)
	privToolkit := objectids.ToolkitID(objectids.V4FromTestNumber[objectids.ObjectID](77))
	withToolkit := db.apps[na(10)]
	withToolkit.detailsJSON = fmt.Sprintf(`{"name":"Cap-10","agent_type":"agent","instructions":"Uses toolkit.","tools":[{"id":"%s","type":"github"}]}`, privToolkit)
	db.apps[na(10)] = withToolkit
	orchRepo := &OrchestratorCapabilitiesRepository{
		projects:        db,
		allowedPurposes: []scope.Purpose{scope.NestedHTTP},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			return map[objectids.ApplicationID]bool{}, nil
		},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11), FolderRestrictions: true}, nil
		},
		clock: func() time.Time { return now },
	}
	req := agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID:         pn(7),
		ActorUserID:       objectids.UserIDFromTestNumber(11),
		ParentExecutionID: predExecID,
		ParentGeneration:  1,
		Kind:              "agent",
		ID:                on(10),
		ClaimID:           claim.ClaimID,
		FenceToken:        claim.FenceToken,
		PeerCertificate:   claim.PeerCertificate,
		CallID:            "tk-call-1",
		BatchEventID:      "tk-batch-1",
		Ordinal:           1,
		ArgumentsSHA256:   scope.Digest([]byte(`{"tk":1}`)),
	}
	out, err := orchRepo.AdmitDelegatedLaunch(t.Context(), req)
	if err != nil || !out.Admitted || !out.DurableThreadSupported {
		t.Fatalf("initial admit failed: out=%+v err=%v", out, err)
	}
	// Hide toolkit AND remove it from live draft.
	db.hiddenTool[privToolkit] = true
	stripped := db.apps[na(10)]
	stripped.detailsJSON = `{"name":"Cap-10","agent_type":"agent","instructions":"Stripped.","tools":[]}`
	db.apps[na(10)] = stripped

	// Same-execution replay must refuse.
	if replay, err := orchRepo.AdmitDelegatedLaunch(t.Context(), req); err != nil || replay.Admitted || replay.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("same-execution replay served hidden toolkit from storedDef: out=%+v err=%v", replay, err)
	}

	// Predecessor-chain wake replay must refuse with 0 new receipts or spawns.
	for k, r := range db.receipts {
		db.predReceipts[k] = r
		delete(db.receipts, k)
	}
	wakeExecID := "11112222333344445555666677778888"
	db.wakes[wakeExecID] = struct {
		rootRespID string
		execID     string
		gen        int64
	}{rootRespID: "00000000-0000-0000-0000-000000000902", execID: predExecID, gen: 1}
	claim.ExecutionID = wakeExecID
	wakeReq := req
	wakeReq.ParentExecutionID = wakeExecID
	if replay, err := orchRepo.AdmitDelegatedLaunch(t.Context(), wakeReq); err != nil || replay.Admitted || replay.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("wake replay served hidden toolkit from storedDef: out=%+v err=%v", replay, err)
	}
	if len(db.receipts) != 0 || db.usedSpawns != 1 {
		t.Fatalf("refused wake replay mutated state: receipts=%d spawns=%d", len(db.receipts), db.usedSpawns)
	}
}
