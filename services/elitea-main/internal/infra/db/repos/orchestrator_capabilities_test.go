package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

type fakeOrchRow struct {
	scan func(dest ...any) error
}

func (r fakeOrchRow) Scan(dest ...any) error {
	return r.scan(dest...)
}

type fakeOrchRows struct {
	items []func(dest ...any) error
	idx   int
	err   error
}

func (r *fakeOrchRows) Close() {}
func (r *fakeOrchRows) Err() error {
	return r.err
}
func (r *fakeOrchRows) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeOrchRows) Scan(dest ...any) error {
	return r.items[r.idx-1](dest...)
}

type fakeOrchTx struct {
	parentActor    string
	parentProject  objectids.ProjectID
	parentState    string
	parentDesired  string
	parentMissing  bool
	budgetMissing  bool
	budgetDeadline time.Time
	budgetSpawns   int32
	usedSpawns     int32
	budgetDepth    int32
	appMissing     bool
	detailsJSON    string
	grants         [][]any
}

func (f *fakeOrchTx) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (f *fakeOrchTx) ResolveCurrentApplicationVersionDetails(_ context.Context, _ sqlcgen.ResolveCurrentApplicationVersionDetailsParams) (sqlcgen.ResolveCurrentApplicationVersionDetailsRow, error) {
	return sqlcgen.ResolveCurrentApplicationVersionDetailsRow{
		ApplicationVersionDetailsJson: f.detailsJSON,
	}, nil
}

func (f *fakeOrchTx) QueryRow(_ context.Context, sql string, _ ...any) sqlRow {
	return fakeOrchRow{scan: func(dest ...any) error {
		switch {
		case strings.Contains(sql, "FROM elitea_runtime.execution_jobs"):
			if f.parentMissing {
				return pgx.ErrNoRows
			}
			*dest[0].(*string) = f.parentActor
			*dest[1].(*objectids.ProjectID) = f.parentProject
			*dest[2].(*string) = f.parentState
			*dest[3].(*string) = f.parentDesired
			*dest[4].(*string) = "exec-root-1"
			return nil
		case strings.Contains(sql, "UPDATE elitea_runtime.execution_root_budgets"):
			if f.budgetMissing || f.usedSpawns >= f.budgetSpawns {
				return pgx.ErrNoRows
			}
			f.usedSpawns++
			*dest[0].(*int32) = f.usedSpawns
			*dest[1].(*int64) = int64(f.usedSpawns) + 1
			return nil
		case strings.Contains(sql, "FROM elitea_runtime.execution_root_budgets"):
			if f.budgetMissing {
				return pgx.ErrNoRows
			}
			*dest[0].(*objectids.ProjectID) = pn(7)
			*dest[1].(*int32) = f.budgetSpawns
			*dest[2].(*int32) = f.usedSpawns
			*dest[3].(*int32) = f.budgetDepth
			*dest[4].(*time.Time) = f.budgetDeadline
			return nil
		case strings.Contains(sql, ".applications AS a"):
			if f.appMissing {
				return pgx.ErrNoRows
			}
			*dest[0].(*objectids.ApplicationID) = na(15)
			*dest[1].(*objectids.ApplicationVersionID) = nv(25)
			*dest[2].(*string) = "Helper"
			*dest[3].(*string) = "agent"
			*dest[4].(*[]byte) = []byte(`{}`)
			return nil
		case strings.Contains(sql, "FROM pg_attribute"):
			// frozenSkillVersionFilter's probe: skill_versions has a status.
			*dest[0].(*bool) = true
			return nil
		case strings.Contains(sql, "FROM p_00000000000000000000000000000007.application_versions"):
			// NewCompositionSource version query -> single simple agent with no children
			return pgx.ErrNoRows
		default:
			return fmt.Errorf("unexpected QueryRow SQL: %s", sql)
		}
	}}
}

func (f *fakeOrchTx) Query(_ context.Context, sql string, _ ...any) (sqlRows, error) {
	if strings.Contains(sql, ".delegation_grants") {
		items := make([]func(dest ...any) error, 0, len(f.grants))
		for _, g := range f.grants {
			row := g
			items = append(items, func(dest ...any) error {
				*dest[0].(*objectids.ObjectID) = row[0].(objectids.ObjectID)
				*dest[1].(*objectids.ApplicationID) = row[1].(objectids.ApplicationID)
				*dest[2].(*objectids.ApplicationID) = row[2].(objectids.ApplicationID)
				*dest[3].(*string) = row[3].(string)
				*dest[4].(*objectids.ApplicationVersionID) = row[4].(objectids.ApplicationVersionID)
				*dest[5].(*json.RawMessage) = row[5].(json.RawMessage)
				*dest[6].(*string) = row[6].(string)
				*dest[7].(*string) = row[7].(string)
				*dest[8].(*bool) = row[8].(bool)
				if len(row) > 9 && row[9] != nil {
					*dest[9].(**objectids.UserID) = row[9].(*objectids.UserID)
				}
				if len(row) > 10 && row[10] != nil {
					*dest[10].(**objectids.UserID) = row[10].(*objectids.UserID)
				}
				if len(row) > 11 && row[11] != nil {
					*dest[11].(*bool) = row[11].(bool)
				}
				return nil
			})
		}
		return &fakeOrchRows{items: items}, nil
	}
	return &fakeOrchRows{}, nil
}

type fakeOrchProjects struct {
	tx sqlExecutor
}

func (p fakeOrchProjects) WithinProjectTx(_ context.Context, _ objectids.ProjectID, _ pgx.TxOptions, fn func(sqlExecutor) error) error {
	return fn(p.tx)
}

func TestOrchestratorCapabilitiesRepositoryGovernanceAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	baseReq := agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID:         pn(7),
		ActorUserID:       objectids.UserIDFromTestNumber(11),
		ParentExecutionID: "exec-1",
		ParentGeneration:  1,
		Kind:              "agent",
		ID:                on(15),
		CurrentDepth:      0,
	}

	// NB6: genuine accessResolver DB errors propagate cleanly instead of returning ErrCapabilityNotFound.
	dbErr := errors.New("connection reset by peer")
	repoErr := &OrchestratorCapabilitiesRepository{
		projects: fakeOrchProjects{tx: &fakeOrchTx{}},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{}, dbErr
		},
	}
	if _, err := repoErr.DescribeCapability(context.Background(), agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(7), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "agent", ID: on(15),
	}); !errors.Is(err, dbErr) {
		t.Fatalf("NB6 DescribeCapability should propagate DB error, got %v", err)
	}
	if _, err := repoErr.AdmitDelegatedLaunch(context.Background(), baseReq); !errors.Is(err, dbErr) {
		t.Fatalf("NB6 AdmitDelegatedLaunch should propagate DB error, got %v", err)
	}

	// B3: fail closed when retiredAgents returns a DB error.
	repoRetiredErr := &OrchestratorCapabilitiesRepository{
		projects: fakeOrchProjects{tx: &fakeOrchTx{
			parentActor:    "00000000-0000-0000-0000-000000000011",
			parentProject:  pn(7),
			parentState:    "RUNNING",
			parentDesired:  "RUNNING",
			budgetDeadline: now.Add(10 * time.Minute),
			budgetSpawns:   5,
			budgetDepth:    3,
			detailsJSON:    `{"tools":[]}`,
		}},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			return nil, errors.New("lifecycle registry unavailable")
		},
		clock: func() time.Time { return now },
	}
	if out, err := repoRetiredErr.AdmitDelegatedLaunch(context.Background(), baseReq); err == nil || out.Admitted {
		t.Fatalf("expected fail-closed error when retiredAgents fails, got out=%+v err=%v", out, err)
	}

	// B3: parent verification rejects foreign actor or missing parent.
	repoForeignParent := &OrchestratorCapabilitiesRepository{
		projects: fakeOrchProjects{tx: &fakeOrchTx{
			parentActor:   "00000000-0000-0000-0000-000000000999",
			parentProject: pn(7),
			parentState:   "RUNNING",
			parentDesired: "RUNNING",
			budgetMissing: true,
		}},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		clock: func() time.Time { return now },
	}
	if out, err := repoForeignParent.AdmitDelegatedLaunch(context.Background(), baseReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("expected refusal for foreign parent actor, got out=%+v err=%v", out, err)
	}

	// B3: server-side execution_root_budgets rejects expired hard deadline.
	repoExpiredBudget := &OrchestratorCapabilitiesRepository{
		projects: fakeOrchProjects{tx: &fakeOrchTx{
			parentActor:    "00000000-0000-0000-0000-000000000011",
			parentProject:  pn(7),
			parentState:    "RUNNING",
			parentDesired:  "RUNNING",
			budgetDeadline: now.Add(-time.Second),
			budgetSpawns:   5,
			budgetDepth:    3,
		}},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		clock: func() time.Time { return now },
	}
	if out, err := repoExpiredBudget.AdmitDelegatedLaunch(context.Background(), baseReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalBudgetExceeded {
		t.Fatalf("expected budget refusal for expired deadline, got out=%+v err=%v", out, err)
	}

	// B3: real delegation_grants are populated on admitted launch.
	repoAdmitted := &OrchestratorCapabilitiesRepository{
		projects: fakeOrchProjects{tx: &fakeOrchTx{
			parentActor:    "00000000-0000-0000-0000-000000000011",
			parentProject:  pn(7),
			parentState:    "RUNNING",
			parentDesired:  "RUNNING",
			budgetDeadline: now.Add(10 * time.Minute),
			budgetSpawns:   5,
			budgetDepth:    3,
			detailsJSON:    `{"tools":[]}`,
			grants: [][]any{func() []any {
				proposer := objectids.UserIDFromTestNumber(11)
				approver := objectids.UserIDFromTestNumber(12)
				return []any{
					objectids.V4FromTestNumber[objectids.ObjectID](77), na(1), na(15), "sub_agent", nv(25),
					json.RawMessage(`{"toolkits":{}}`), strings.Repeat("a", 64), "approved", true, &proposer, &approver,
				}
			}()},
		}},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			return map[objectids.ApplicationID]bool{}, nil
		},
		clock: func() time.Time { return now },
	}
	admitted, err := repoAdmitted.AdmitDelegatedLaunch(context.Background(), baseReq)
	if err != nil || !admitted.Admitted || len(admitted.GrantJSON) == 0 || !strings.Contains(string(admitted.GrantJSON), `"state":"approved"`) {
		t.Fatalf("expected admitted with populated GrantJSON, got out=%+v err=%v", admitted, err)
	}

	// B3-BUDGET: 1) missing execution_root_budgets row fails closed with LaunchRefusalDelegationMissing.
	repoMissingBudget := &OrchestratorCapabilitiesRepository{
		projects: fakeOrchProjects{tx: &fakeOrchTx{
			parentActor:   "00000000-0000-0000-0000-000000000011",
			parentProject: pn(7),
			parentState:   "RUNNING",
			parentDesired: "RUNNING",
			budgetMissing: true,
		}},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		clock: func() time.Time { return now },
	}
	if out, err := repoMissingBudget.AdmitDelegatedLaunch(context.Background(), baseReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalDelegationMissing {
		t.Fatalf("expected LaunchRefusalDelegationMissing when root budget row is absent, got out=%+v err=%v", out, err)
	}

	// B3-BUDGET: 2) repeated admissions increment used_child_spawns via UPDATE and (max+1)-th fails closed,
	// while 3) refused calls (retired/hidden/invalid) do NOT consume a spawn slot.
	txBudget := &fakeOrchTx{
		parentActor:    "00000000-0000-0000-0000-000000000011",
		parentProject:  pn(7),
		parentState:    "RUNNING",
		parentDesired:  "RUNNING",
		budgetDeadline: now.Add(10 * time.Minute),
		budgetSpawns:   2,
		usedSpawns:     0,
		budgetDepth:    3,
		detailsJSON:    `{"tools":[]}`,
	}
	isRetired := false
	repoBudget := &OrchestratorCapabilitiesRepository{
		projects: fakeOrchProjects{tx: txBudget},
		accessResolver: func(context.Context, string, objectids.UserID) (foldervisibility.Access, error) {
			return foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}, nil
		},
		retiredLookup: func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
			if isRetired {
				return map[objectids.ApplicationID]bool{na(15): true}, nil
			}
			return map[objectids.ApplicationID]bool{}, nil
		},
		clock: func() time.Time { return now },
	}
	// Refused retired call must NOT increment usedSpawns.
	isRetired = true
	if out, err := repoBudget.AdmitDelegatedLaunch(context.Background(), baseReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalRetired || txBudget.usedSpawns != 0 {
		t.Fatalf("retired call must fail closed without consuming spawn slot, got out=%+v err=%v used=%d", out, err, txBudget.usedSpawns)
	}
	// Refused hidden/missing capability must NOT increment usedSpawns.
	isRetired = false
	txBudget.appMissing = true
	if _, err := repoBudget.AdmitDelegatedLaunch(context.Background(), baseReq); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) || txBudget.usedSpawns != 0 {
		t.Fatalf("hidden/missing capability must fail ErrCapabilityNotFound without consuming spawn slot, got err=%v used=%d", err, txBudget.usedSpawns)
	}
	txBudget.appMissing = false

	// B3-BUDGET: 4) ActiveAncestorIDs cycle & depth bounds fail closed even if CurrentDepth == 0.
	cycleReq := baseReq
	cycleReq.ActiveAncestorIDs = []objectids.ApplicationID{na(15)}
	if out, err := repoBudget.AdmitDelegatedLaunch(context.Background(), cycleReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalCompositionInvalid || txBudget.usedSpawns != 0 {
		t.Fatalf("expected cycle refusal with 0 spawns consumed, got out=%+v err=%v used=%d", out, err, txBudget.usedSpawns)
	}
	deepReq := baseReq
	deepReq.CurrentDepth = 0
	deepReq.ActiveAncestorIDs = []objectids.ApplicationID{na(901), na(902), na(903)}
	if out, err := repoBudget.AdmitDelegatedLaunch(context.Background(), deepReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalCompositionInvalid || txBudget.usedSpawns != 0 {
		t.Fatalf("expected depth refusal when len(ActiveAncestorIDs) >= max_delegation_depth, got out=%+v err=%v used=%d", out, err, txBudget.usedSpawns)
	}

	// Admitted call 1 & 2 succeed and increment used_child_spawns; call 3 is refused with LaunchRefusalBudgetExceeded.
	for i := int32(1); i <= 2; i++ {
		out, err := repoBudget.AdmitDelegatedLaunch(context.Background(), baseReq)
		if err != nil || !out.Admitted || txBudget.usedSpawns != i {
			t.Fatalf("admitted call %d expected usedSpawns=%d, got out=%+v err=%v used=%d", i, i, out, err, txBudget.usedSpawns)
		}
	}
	if out, err := repoBudget.AdmitDelegatedLaunch(context.Background(), baseReq); err != nil || out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalBudgetExceeded || txBudget.usedSpawns != 2 {
		t.Fatalf("expected (max_child_spawns+1)-th call to refuse with LaunchRefusalBudgetExceeded, got out=%+v err=%v used=%d", out, err, txBudget.usedSpawns)
	}
}

type captureSkillQueryTx struct {
	fakeOrchTx
	hasSkills      bool
	hasTrust       bool
	trustCount     int64
	lastQuerySQL   string
	lastQueryArgs  []any
	skillTrustHits int
}

func (c *captureSkillQueryTx) QueryRow(ctx context.Context, sql string, args ...any) sqlRow {
	if strings.Contains(sql, "to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL") {
		return fakeOrchRow{scan: func(dest ...any) error {
			*dest[0].(*bool) = c.hasSkills
			*dest[1].(*bool) = c.hasTrust
			return nil
		}}
	}
	if strings.Contains(sql, "SELECT to_regclass($1) IS NOT NULL") {
		return fakeOrchRow{scan: func(dest ...any) error {
			*dest[0].(*bool) = c.hasTrust
			return nil
		}}
	}
	if strings.Contains(sql, ".skills AS s") {
		return fakeOrchRow{scan: func(dest ...any) error {
			*dest[0].(*objectids.SkillID) = skn(55)
			*dest[1].(*objectids.SkillVersionID) = svn(66)
			*dest[2].(*string) = "foreign-skill"
			*dest[3].(*string) = "desc"
			*dest[4].(*string) = "do work"
			*dest[5].(*[]byte) = []byte(`{"parent_project_id":99}`)
			return nil
		}}
	}
	if strings.Contains(sql, ".skill_trust") {
		c.skillTrustHits++
		return fakeOrchRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = c.trustCount
			return nil
		}}
	}
	return c.fakeOrchTx.QueryRow(ctx, sql, args...)
}

func (c *captureSkillQueryTx) Query(_ context.Context, sql string, args ...any) (sqlRows, error) {
	c.lastQuerySQL = sql
	c.lastQueryArgs = append([]any(nil), args...)
	return &fakeOrchRows{}, nil
}

func TestOrchestratorCapabilitiesSkillArgsAndTrustGuard(t *testing.T) {
	ctx := context.Background()

	// 1. hasTrust=true, FolderRestrictions=false -> $1::text binds the project GUID text (never an id type).
	txTrustOnly := &captureSkillQueryTx{hasSkills: true, hasTrust: true}
	if _, err := listVisibleSkillCapabilities(ctx, txTrustOnly, "p_90119", pn(90119), foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}); err != nil {
		t.Fatalf("listVisibleSkillCapabilities(trust): %v", err)
	}
	if len(txTrustOnly.lastQueryArgs) != 1 {
		t.Fatalf("expected 1 arg for trust-only query, got %d (%#v)", len(txTrustOnly.lastQueryArgs), txTrustOnly.lastQueryArgs)
	}
	projectArg, ok := txTrustOnly.lastQueryArgs[0].(string)
	if !ok || projectArg != pn(90119).String() {
		t.Fatalf("expected string project arg %q for $1::text, got %T (%#v)", pn(90119).String(), txTrustOnly.lastQueryArgs[0], txTrustOnly.lastQueryArgs[0])
	}
	if !strings.Contains(txTrustOnly.lastQuerySQL, "$1::text") {
		t.Fatalf("expected $1::text in trust SQL, got %s", txTrustOnly.lastQuerySQL)
	}
	// #3714: the copies an agent publish froze are not project skills.
	if !strings.Contains(txTrustOnly.lastQuerySQL, "sv.status <> 'embedded'") {
		t.Fatalf("expected the frozen skill versions filtered out, got %s", txTrustOnly.lastQuerySQL)
	}

	// 2. hasTrust=true, FolderRestrictions=true -> $1::text (the project GUID text) and $2 (int64 ActorID).
	txTrustRestricted := &captureSkillQueryTx{hasSkills: true, hasTrust: true}
	if _, err := listVisibleSkillCapabilities(ctx, txTrustRestricted, "p_90119", pn(90119), foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11), FolderRestrictions: true}); err != nil {
		t.Fatalf("listVisibleSkillCapabilities(trust+restricted): %v", err)
	}
	if len(txTrustRestricted.lastQueryArgs) != 2 {
		t.Fatalf("expected 2 args for trust+restricted query, got %d", len(txTrustRestricted.lastQueryArgs))
	}
	if s, ok := txTrustRestricted.lastQueryArgs[0].(string); !ok || s != pn(90119).String() {
		t.Fatalf("expected args[0] string %q, got %T (%#v)", pn(90119).String(), txTrustRestricted.lastQueryArgs[0], txTrustRestricted.lastQueryArgs[0])
	}
	if id, ok := txTrustRestricted.lastQueryArgs[1].(objectids.UserID); !ok || id != objectids.UserIDFromTestNumber(11) {
		t.Fatalf("expected args[1] user 11, got %T (%#v)", txTrustRestricted.lastQueryArgs[1], txTrustRestricted.lastQueryArgs[1])
	}
	if !strings.Contains(txTrustRestricted.lastQuerySQL, "access.user_id = $2") {
		t.Fatalf("expected access.user_id = $2 when hasTrust=true, got %s", txTrustRestricted.lastQuerySQL)
	}

	// 3. hasTrust=false, FolderRestrictions=true -> binds $1 (NOT $2!) with len(args)==1 (ActorID).
	txNoTrustRestricted := &captureSkillQueryTx{hasSkills: true, hasTrust: false}
	if _, err := listVisibleSkillCapabilities(ctx, txNoTrustRestricted, "p_90119", pn(90119), foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11), FolderRestrictions: true}); err != nil {
		t.Fatalf("listVisibleSkillCapabilities(no-trust+restricted): %v", err)
	}
	if len(txNoTrustRestricted.lastQueryArgs) != 1 {
		t.Fatalf("expected len(args)==1 when hasTrust=false & FolderRestrictions=true, got %d (%#v)", len(txNoTrustRestricted.lastQueryArgs), txNoTrustRestricted.lastQueryArgs)
	}
	if actorArg, ok := txNoTrustRestricted.lastQueryArgs[0].(objectids.UserID); !ok || actorArg != objectids.UserIDFromTestNumber(11) {
		t.Fatalf("expected args[0] user 11, got %T (%#v)", txNoTrustRestricted.lastQueryArgs[0], txNoTrustRestricted.lastQueryArgs[0])
	}
	if !strings.Contains(txNoTrustRestricted.lastQuerySQL, "access.user_id = $1") || strings.Contains(txNoTrustRestricted.lastQuerySQL, "$2") {
		t.Fatalf("expected access.user_id = $1 with no $2, got %s", txNoTrustRestricted.lastQuerySQL)
	}

	// 4. hasTrust=false, FolderRestrictions=false -> len(args)==0.
	txNoTrustOpen := &captureSkillQueryTx{hasSkills: true, hasTrust: false}
	if _, err := listVisibleSkillCapabilities(ctx, txNoTrustOpen, "p_90119", pn(90119), foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)}); err != nil {
		t.Fatalf("listVisibleSkillCapabilities(no-trust+open): %v", err)
	}
	if len(txNoTrustOpen.lastQueryArgs) != 0 {
		t.Fatalf("expected 0 args when hasTrust=false & FolderRestrictions=false, got %d", len(txNoTrustOpen.lastQueryArgs))
	}

	// 5. describeSkillCapability skips skill_trust query when to_regclass reports absent.
	txDescNoTrust := &captureSkillQueryTx{hasTrust: false}
	descOut, err := describeSkillCapability(ctx, txDescNoTrust, "p_00000000000000000000000000000007", agentexecutionapp.DescribeCapabilityRequest{
		ProjectID: pn(7), ActorUserID: objectids.UserIDFromTestNumber(11), Kind: "skill", ID: on(55),
	}, foldervisibility.Access{ActorID: objectids.UserIDFromTestNumber(11)})
	if err != nil {
		t.Fatalf("describeSkillCapability without skill_trust: %v", err)
	}
	if txDescNoTrust.skillTrustHits != 0 || descOut.Trust != "trusted" {
		t.Fatalf("expected skill_trust skipped and trust=trusted, got hits=%d trust=%s", txDescNoTrust.skillTrustHits, descOut.Trust)
	}
}
