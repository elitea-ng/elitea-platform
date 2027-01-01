package repos

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitlaunch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const launchKitSettings = `{"selected_tools": ["get_issue", "create_branch", "create_issue"], "url": "https://desk.invalid/private",
  "github_configuration": {"elitea_title": "http_creds", "private": false}}`

var launchKit = objectids.ToolkitIDFromTestNumber(8100)

// toolkitLaunchWorld is a running chat turn in a project with one toolkit.
type toolkitLaunchWorld struct {
	*httpWorld
	repo    *OrchestratorCapabilitiesRepository
	started *StartedToolkits
	claim   storage.ContentClaim
	root    []byte
}

func newToolkitLaunchWorld(t *testing.T) *toolkitLaunchWorld {
	t.Helper()
	w := &toolkitLaunchWorld{httpWorld: newHTTPWorld(t, "POST")}
	identity, err := url.Parse(effectsWorkload)
	if err != nil {
		t.Fatal(err)
	}
	w.claim = storage.ContentClaim{
		PeerCertificate: &x509.Certificate{URIs: []*url.URL{identity}}, ExecutionID: httpWorldExecution, Generation: 1,
		ClaimID: httpWorldClaim, FenceToken: bytes.Repeat([]byte{0x11}, 32),
	}
	rootRaw := []byte(`{"agent_type":"agent","instructions":"Root."}`)
	var source scope.SourceReference
	if err := w.httpWorld.repo.store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) (err error) {
		source, err = captureMainSourceReference(t.Context(), tx, g7Project(1), httpWorldActor, na(1), nv(1), rootRaw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	application, err := json.Marshal(map[string]any{
		"id": na(1), "version_id": nv(1), "source_definition": source, "version_details": map[string]any{"instructions": "Root."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if w.root, err = proto.Marshal(&runtimev1.AgentExecutionInputV1{ThreadId: proto.String("root-thread"), Application: application}); err != nil {
		t.Fatal(err)
	}
	w.startRun(httpWorldExecution)
	w.exec(`INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at)
VALUES ($1, 'github', 'Desk', '', $2::jsonb, '00000000-0000-0000-0000-000000000001', $3, '{}'::jsonb, now() AT TIME ZONE 'utc')`,
		launchKit, launchKitSettings, httpWorldActor)
	if w.repo, err = NewOrchestratorCapabilitiesRepository(w.pool); err != nil {
		t.Fatal(err)
	}
	w.rules(false)
	return w
}

func (w *toolkitLaunchWorld) rules(governed bool, suspended ...safety.Suspension) {
	w.t.Helper()
	rules, credentials := toolkitRulesOver(w.t, w.pool, governed, suspended...), discoveryScope{public: g7Project(1)}
	w.repo.WithToolkitRules(rules).WithCredentialScope(credentials)
	w.started = NewStartedToolkits(w.pool, rules, credentials)
}

func (w *toolkitLaunchWorld) startRun(execution string) {
	w.t.Helper()
	w.exec(`UPDATE elitea_runtime.input_bundle_entries SET content_bytes = $1, content_size = $2 WHERE input_bundle_id = $3`,
		w.root, len(w.root), "bundle-"+execution)
	w.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'RUNNING' WHERE execution_id = $1`, execution)
	w.exec(`UPDATE elitea_runtime.agent_execution_jobs SET client_stream_id = 'one-chat' WHERE execution_id = $1`, execution)
	w.exec(`INSERT INTO elitea_runtime.execution_root_budgets (root_execution_id, project_id, max_tokens, max_cost_micros, max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline)
VALUES ($1, $2, 100000, 500000, 12, 0, 6, $3)`, execution, g7Project(1), time.Now().Add(time.Hour))
}

// resumed is the run that goes on with the turn after a pause.
func (w *toolkitLaunchWorld) resumed() storage.ContentClaim {
	w.t.Helper()
	const execution = "e1000000000000000000000000005041"
	w.job(execution, g7Project(1), "RUNNING")
	claim := w.access(execution, g7Project(1), "claim-resumed", 1, 0x44)
	w.admit(execution)
	w.startRun(execution)
	return claim
}

func (w *toolkitLaunchWorld) request(claim storage.ContentClaim, call string) agentexecutionapp.AdmitDelegatedLaunchRequest {
	return agentexecutionapp.AdmitDelegatedLaunchRequest{
		ProjectID: g7Project(1), ActorUserID: httpWorldActor, ParentExecutionID: claim.ExecutionID, ParentGeneration: 1,
		Kind: toolkitlaunch.Kind, ID: objectids.ObjectID(launchKit), Mode: chatdiscovery.ModeGovernedToolkits,
		ClaimID: claim.ClaimID, FenceToken: claim.FenceToken, PeerCertificate: claim.PeerCertificate,
		CallID: call, BatchEventID: "batch-" + call, Ordinal: 1, ArgumentsSHA256: scope.Digest([]byte(`{"task":"x"}`)),
	}
}

func (w *toolkitLaunchWorld) launch(claim storage.ContentClaim, call string) agentexecutionapp.AdmitDelegatedLaunchOutcome {
	w.t.Helper()
	out, err := w.repo.AdmitDelegatedLaunch(w.t.Context(), w.request(claim, call))
	if err != nil {
		w.t.Fatalf("launch %s: %v", call, err)
	}
	return out
}

func (w *toolkitLaunchWorld) admitted(claim storage.ContentClaim, call string) agentexecutionapp.AdmitDelegatedLaunchOutcome {
	w.t.Helper()
	out := w.launch(claim, call)
	if !out.Admitted {
		w.t.Fatalf("launch %s was refused: %s %s", call, out.RefusalCode, out.RefusalMessage)
	}
	return out
}

func (w *toolkitLaunchWorld) count(query string) (n int) {
	w.t.Helper()
	if err := w.pool.QueryRow(w.t.Context(), query).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *toolkitLaunchWorld) read(claim storage.ContentClaim, out agentexecutionapp.AdmitDelegatedLaunchOutcome) (storage.StartedToolkit, bool, error) {
	w.t.Helper()
	return w.started.ReadStartedToolkit(w.t.Context(), claim, g7Project(1), httpWorldActor, out.ApplicationID, out.VersionID)
}

func TestPostgresAToolkitStartsWithAReceiptAndADefinitionWithoutSettings(t *testing.T) {
	w := newToolkitLaunchWorld(t)
	out := w.admitted(w.claim, "call-1")
	if out.Kind != "toolkit" || out.Name != "Desk" || out.ApplicationID != toolkitlaunch.ApplicationID(launchKit) ||
		!slices.Equal(out.RequiredToolkitTypes, []string{"github"}) || out.AdmittedDepth != 1 {
		t.Errorf("outcome = %+v", out)
	}
	definition, err := toolkitlaunch.Decode(out.FrozenApplicationJSON)
	if err != nil || definition.VersionID() != out.VersionID || !slices.Equal(definition.Tools, []string{"get_issue", "create_issue"}) {
		t.Errorf("definition = %+v, %v", definition, err)
	}
	var stored []byte
	if err := w.pool.QueryRow(t.Context(), `
SELECT definition.definition_bytes
FROM elitea_runtime.execution_delegated_launches AS launch
JOIN elitea_runtime.execution_captured_definitions AS definition USING (resource_project_id, application_id, version_id, definition_sha256)
WHERE launch.kind = 'toolkit' AND launch.launch_id = $1`, out.LaunchID).Scan(&stored); err != nil || !bytes.Equal(stored, out.FrozenApplicationJSON) {
		t.Errorf("stored = %s, %v", stored, err)
	}
	for _, private := range []string{"desk.invalid", "http_creds", "github_configuration"} {
		if bytes.Contains(stored, []byte(private)) {
			t.Errorf("the definition has the setting %s", private)
		}
	}
	// The same call again is the same start.
	if again := w.admitted(w.claim, "call-1"); again.LaunchID != out.LaunchID || again.VersionID != out.VersionID {
		t.Errorf("repeated = %+v", again)
	}
	if used := w.count(`SELECT used_child_spawns FROM elitea_runtime.execution_root_budgets`); used != 1 {
		t.Errorf("%d starts were counted", used)
	}
	// The run reads the toolkit with its settings, and only what was offered.
	started, ok, err := w.read(w.claim, out)
	if err != nil || !ok || started.DefinitionSHA256 != out.DefinitionSHA256 ||
		!bytes.Contains(started.VersionDetails, []byte("desk.invalid")) || bytes.Contains(started.VersionDetails, []byte("create_branch")) {
		t.Errorf("read = %s, %v, %v", started.VersionDetails, ok, err)
	}
	// Another run, or another pair, has no such toolkit.
	other := w.claim
	other.ExecutionID = "e1000000000000000000000000000009"
	if _, ok, err := w.read(other, out); ok || err != nil {
		t.Errorf("another run read it: %v, %v", ok, err)
	}
	if _, ok, err := w.started.ReadStartedToolkit(t.Context(), w.claim, g7Project(1), httpWorldActor, na(1), nv(1)); ok || err != nil {
		t.Errorf("a saved agent was read as a toolkit: %v, %v", ok, err)
	}
	if _, _, err := w.started.ReadStartedToolkit(t.Context(), w.claim, g7Project(1), httpWorldActor, na(1), out.VersionID); !errors.Is(err, storage.ErrContentNotFound) {
		t.Errorf("another agent id = %v", err)
	}
}

func TestPostgresChangedSettingsRefuseTheStartedToolkit(t *testing.T) {
	for name, change := range map[string]string{
		"setting":    `UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = settings || '{"url": "https://other.invalid"}'`,
		"selection":  `UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = settings || '{"selected_tools": ["get_issue"]}'`,
		"credential": `UPDATE p_00000000000000000000000000000001.configuration SET updated_at = now() AT TIME ZONE 'utc' + interval '1 hour'`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newToolkitLaunchWorld(t)
			out := w.admitted(w.claim, "call-1")
			resumed := w.resumed()
			if again := w.admitted(resumed, "call-1"); again.VersionID != out.VersionID || again.DefinitionSHA256 != out.DefinitionSHA256 {
				t.Errorf("resumed without a change = %+v", again)
			}
			w.exec(change)
			if _, ok, err := w.read(w.claim, out); !ok || !errors.Is(err, storage.ErrContentNotFound) {
				t.Errorf("read after the change = %v, %v", ok, err)
			}
			for _, claim := range []storage.ContentClaim{w.claim, resumed} {
				if again := w.launch(claim, "call-1"); again.Admitted || again.RefusalCode != agentexecutionapp.LaunchRefusalToolkitChanged {
					t.Errorf("the same call after the change = %+v", again)
				}
			}
			// The model asks again: a new call starts the toolkit as it is now.
			if fresh := w.admitted(resumed, "call-2"); fresh.VersionID == out.VersionID || fresh.ApplicationID != out.ApplicationID {
				t.Errorf("new call = %+v", fresh)
			}
		})
	}
}

func TestPostgresAToolkitThatAChatCannotFindDoesNotStart(t *testing.T) {
	w := newToolkitLaunchWorld(t)
	out := w.admitted(w.claim, "call-1")
	notFound := func(name string, edit func(*agentexecutionapp.AdmitDelegatedLaunchRequest)) {
		t.Helper()
		req := w.request(w.claim, "call-"+name)
		if edit != nil {
			edit(&req)
		}
		if got, err := w.repo.AdmitDelegatedLaunch(t.Context(), req); !errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	notFound("legacy", func(req *agentexecutionapp.AdmitDelegatedLaunchRequest) { req.Mode = chatdiscovery.ModeLegacy })
	notFound("governed", func(req *agentexecutionapp.AdmitDelegatedLaunchRequest) { req.Mode = chatdiscovery.ModeGoverned })
	notFound("another id", func(req *agentexecutionapp.AdmitDelegatedLaunchRequest) { req.ID = on(8199) })
	notFound("with a version", func(req *agentexecutionapp.AdmitDelegatedLaunchRequest) { req.VersionID = on(1) })

	const table = `p_00000000000000000000000000000001.elitea_tools`
	for name, state := range map[string][2]string{
		"switched off":  {`UPDATE ` + table + ` SET meta = '{"discovery_off": true}'`, `UPDATE ` + table + ` SET meta = '{}'`},
		"excluded type": {`UPDATE ` + table + ` SET type = 'memory'`, `UPDATE ` + table + ` SET type = 'github'`},
		"not built":     {`UPDATE ` + table + ` SET type = 'unknown'`, `UPDATE ` + table + ` SET type = 'github'`},
		"all blocked": {`UPDATE ` + table + ` SET settings = settings || '{"selected_tools": ["create_branch"]}'`,
			`UPDATE ` + table + ` SET settings = '` + launchKitSettings + `'`},
	} {
		w.exec(state[0])
		notFound(name, nil)
		if _, _, err := w.read(w.claim, out); !errors.Is(err, storage.ErrContentNotFound) {
			t.Errorf("%s: read = %v", name, err)
		}
		w.exec(state[1])
	}
	w.rules(false, safety.Suspension{Target: safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: "github"}})
	notFound("suspended type", nil)
	w.rules(false)
	w.admitted(w.claim, "call-again")
	w.exec(`DELETE FROM ` + table)
	notFound("deleted", nil)
}

// Before the switch to GUIDs the table of frozen definitions has numbers for ids.
func TestPostgresNoToolkitStartsBeforeTheSwitchToGUIDs(t *testing.T) {
	w := newToolkitLaunchWorld(t)
	w.exec(`ALTER TABLE elitea_runtime.execution_captured_definitions RENAME COLUMN application_id TO application_guid`)
	w.exec(`ALTER TABLE elitea_runtime.execution_captured_definitions ADD COLUMN application_id integer`)
	out := w.launch(w.claim, "call-1")
	if out.Admitted || out.RefusalCode != agentexecutionapp.LaunchRefusalToolkitNotReady || !strings.Contains(out.RefusalMessage, "not available yet") {
		t.Errorf("before the switch = %+v", out)
	}
	if n := w.count(`SELECT ((SELECT count(*) FROM elitea_runtime.execution_delegated_launches) + (SELECT sum(used_child_spawns) FROM elitea_runtime.execution_root_budgets))::int`); n != 0 {
		t.Errorf("the refused start left %d marks", n)
	}
	// A saved agent of the run is read as before.
	if _, ok, err := w.started.ReadStartedToolkit(t.Context(), w.claim, g7Project(1), httpWorldActor, na(1), nv(1)); ok || err != nil {
		t.Errorf("a saved agent = %v, %v", ok, err)
	}
	w.exec(`ALTER TABLE elitea_runtime.execution_captured_definitions DROP COLUMN application_id`)
	w.exec(`ALTER TABLE elitea_runtime.execution_captured_definitions RENAME COLUMN application_guid TO application_id`)
	w.admitted(w.claim, "call-1")
}

// 0475 replaces the check that 0440 created, and can run again.
func TestPostgresAReceiptNamesAToolkitAndNoOtherKind(t *testing.T) {
	w := newToolkitLaunchWorld(t)
	out := w.admitted(w.claim, "call-1")
	if n := w.count(`SELECT count(*) FROM pg_constraint WHERE conrelid = 'elitea_runtime.execution_delegated_launches'::regclass
  AND contype = 'c' AND convalidated AND pg_get_constraintdef(oid) LIKE '%kind%'`); n != 1 {
		t.Errorf("%d checks of the kind", n)
	}
	insert := `INSERT INTO elitea_runtime.execution_delegated_launches
SELECT (jsonb_populate_record(launch, jsonb_build_object('launch_id', repeat('e', 64), 'call_id', 'call-other', 'kind', $2::text))).*
FROM elitea_runtime.execution_delegated_launches AS launch WHERE launch_id = $1`
	for _, kind := range []string{"skill", "mcp", "Toolkit"} {
		var refused *pgconn.PgError
		if _, err := w.pool.Exec(t.Context(), insert, out.LaunchID, kind); !errors.As(err, &refused) ||
			refused.ConstraintName != "execution_delegated_launches_kind_check" {
			t.Errorf("kind %s = %v", kind, err)
		}
	}
	w.exec(insert, out.LaunchID, "pipeline")
	migration, err := platformmigrations.Files.ReadFile("shared/0475_toolkit_launch_receipts.sql")
	if err != nil {
		t.Fatal(err)
	}
	w.exec(string(migration))
	w.exec(`DELETE FROM elitea_runtime.execution_delegated_launches WHERE kind = 'pipeline'`)
}

// A call of a started toolkit is a call of that toolkit: the answers of the person
// for it count, and its settings are watched.
func TestPostgresACallOfAStartedToolkitIsACallOfThatToolkit(t *testing.T) {
	h := newDiscoveryHarness(t)
	response := h.turn(interruptAsker)
	definition := toolkitlaunch.Definition{ToolkitID: discoveryKit, Type: "github", Name: "git", Tools: []string{"create_issue"}, SettingsSHA256: "sha256:aa"}
	raw, err := definition.Encode()
	if err != nil {
		t.Fatal(err)
	}
	application, version := toolkitlaunch.ApplicationID(discoveryKit), definition.VersionID()
	digest := scope.FrozenDefinitionDigest(h.project, application, version, raw)
	if err := pgx.BeginFunc(t.Context(), h.pool, func(tx pgx.Tx) error {
		return captureMainDefinition(t.Context(), pgxExecutor{queryer: tx}, h.project, application, version, digest, raw)
	}); err != nil {
		t.Fatal(err)
	}
	h.exec(`INSERT INTO elitea_runtime.execution_delegated_launches (execution_id, generation, launch_id, digest_sha256, resource_project_id,
  projection_project_id, actor_id, root_input_sha256, application_id, version_id, kind, depth, definition_sha256, budget_epoch, call_id,
  batch_event_id, ordinal, arguments_sha256, admitted_claim_id, admitted_lease_epoch)
VALUES ($1, 1, repeat('a', 64), repeat('b', 64), $2, $2, $3, repeat('c', 64), $4, $5, 'toolkit', 1, $6, 1, 'launch', 'batch', 1, repeat('d', 64), 'claim', 1)`,
		h.executions[response], h.project, interruptAsker, application, version, digest)
	inChild := func(tool string) storage.DiscoveryClearanceCall {
		call := h.call(response, "git", "github", tool)
		call.AgentVersionID = version.String()
		return call
	}
	if answer := h.expect(inChild("create_issue"), discoveryclearance.Ask, "before an answer"); !answer.MayAllow {
		t.Errorf("no answer for the chat is offered: %+v", answer)
	}
	h.refused(inChild("create_branch"), discoveryclearance.RefusedNotOffered)
	h.allow(interruptAsker, response, inChild("create_issue"))
	h.expect(inChild("create_issue"), discoveryclearance.Run, "after the answer")
	// The same toolkit without the child has the same answer.
	h.expect(h.write(response), discoveryclearance.Run, "attached")
	h.exec(`UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = settings || '{"url": "https://other.invalid"}' WHERE id = $1`, discoveryKit)
	h.expect(inChild("create_issue"), discoveryclearance.Ask, "after a change")
}
