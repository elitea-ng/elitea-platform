package pipelinetriggers_test

// The inbound webhook as a resource and its hooks route (ADR-0069, issues 4550,
// 4551 and 4553), against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - the webhook row and its directory row are one transaction;
//   - the boot check fails on a webhook without a directory row and on a
//     directory row without a webhook;
//   - a malformed id, an unknown id, a directory row without a webhook, a
//     revoked, paused, pending and suspended webhook, a wrong secret, a wrong
//     provider suffix and an owner without access all get the same status,
//     the same headers and the same body, and the cause is in the security
//     signal;
//   - the first delivery that finds the owner without access suspends the
//     webhook, the administrators get one notice, and the webhook stays
//     suspended when the owner comes back.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const (
	// The members of the notice test: an administrator by role, the owner of
	// the project, a plain member and a system account with the admin role.
	adminUserID  = int64(51)
	projectOwner = int64(52)

	systemUserID = int64(54)

	// lostOwnerID is an owner who holds no permission in any project.

)

var plainMember = objectids.UserIDFromTestNumber(53)

var lostOwnerID = objectids.UserIDFromTestNumber(99)

func hookTarget(id string) string { return "/api/v2/hooks/" + id }

// newWebhookHarness is the harness on the converted database, which holds the
// shared directory of shared 0419 and the webhook tables of every project.
func newWebhookHarness(t *testing.T) *harness { t.Helper(); return newHarness(t) }

// The projects of these tests, and one that has no schema.
var (
	homeProjectID  = objectids.ProjectIDFromTestNumber(1)
	otherProjectID = objectids.ProjectIDFromTestNumber(2)
	goneProjectID  = objectids.ProjectIDFromTestNumber(987654)
)

// webhookSeed is one webhook on a fresh pipeline version.
type webhookSeed struct {
	name               string
	owner              objectids.UserID
	authMode           string
	kind               string
	onApprovalRequired string
	version            objectids.ApplicationVersionID // the zero id seeds a new pipeline version
}

type seededWebhook struct {
	id, secret string
	version    objectids.ApplicationVersionID
}

func (h *harness) seedWebhook(t *testing.T, seed webhookSeed) seededWebhook {
	t.Helper()
	if seed.name == "" {
		seed.name = "Nightly report"
	}
	if seed.owner == (objectids.UserID{}) {
		seed.owner = ownerUserID
	}
	if !seed.version.Valid() {
		seed.version = seedPipeline(t, h.pool, homeSchema, "Report "+uuid.NewString(), seed.owner)
	}
	var application objectids.ApplicationID
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT application_id FROM %s.application_versions WHERE id = $1`, homeSchema), seed.version).Scan(&application); err != nil {
		t.Fatalf("read the application of the version: %v", err)
	}
	created, err := h.handler.CreateWebhookForTest(context.Background(), pipelinetriggers.WebhookForTest{
		ProjectID: homeProjectID, ApplicationID: application, VersionID: seed.version, Name: seed.name,
		TargetKind: seed.kind, OwnerID: seed.owner, AuthMode: seed.authMode,
		OnApprovalRequired: seed.onApprovalRequired,
	})
	if err != nil {
		t.Fatalf("create the webhook: %v", err)
	}
	return seededWebhook{id: created.ID, secret: created.Secret, version: seed.version}
}

func (h *harness) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (h *harness) setWebhookState(t *testing.T, id, state string) {
	t.Helper()
	statement := fmt.Sprintf(`UPDATE %s.inbound_webhooks SET state = $2 WHERE id = $1::uuid`, homeSchema)
	switch state {
	case "revoked":
		statement = fmt.Sprintf(
			`UPDATE %s.inbound_webhooks SET state = $2, revoked_at = now() WHERE id = $1::uuid`, homeSchema)
	case "suspended":
		statement = fmt.Sprintf(
			`UPDATE %s.inbound_webhooks SET state = $2, suspended_at = now(), suspended_reason = 'owner_access' WHERE id = $1::uuid`, homeSchema)
	}
	if _, err := h.pool.Exec(context.Background(), statement, id, state); err != nil {
		t.Fatalf("set the state %s: %v", state, err)
	}
}

func (h *harness) webhookState(t *testing.T, id string) string {
	t.Helper()
	var state string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT state FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), id).Scan(&state); err != nil {
		t.Fatalf("read the state: %v", err)
	}
	return state
}

/* ── story 1: the tables, the directory and the boot check ────────────── */

func TestAWebhookAndItsDirectoryRowAreWrittenTogether(t *testing.T) {
	h := newWebhookHarness(t)
	first := h.seedWebhook(t, webhookSeed{name: "Alerts"})

	var project objectids.ProjectID
	if err := h.pool.QueryRow(context.Background(),
		`SELECT project_id FROM elitea_runtime.inbound_webhook_directory WHERE webhook_id = $1::uuid`, first.id,
	).Scan(&project); err != nil || project != homeProjectID {
		t.Fatalf("directory row of the new webhook: project %s, err %v", project, err)
	}
	// The id is a random version 4 uuid, and the row starts as the ADR says.
	var version, state, mode string
	var action *string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT substring(id::text FROM 15 FOR 1), state, on_approval_required, auth_mode FROM %s.inbound_webhooks WHERE id = $1::uuid`,
		homeSchema), first.id).Scan(&version, &state, &action, &mode); err != nil {
		t.Fatal(err)
	}
	if version != "4" || state != "active" || action != nil || mode != "token" {
		t.Fatalf("new webhook: uuid version %s, state %s, on_approval_required %v (want NULL), mode %s", version, state, action, mode)
	}
	if h.vault.size() != 1 {
		t.Fatalf("vault entries = %d, want the one secret", h.vault.size())
	}
	if err := h.handler.CheckWebhookDirectory(context.Background()); err != nil {
		t.Fatalf("boot check on a consistent database: %v", err)
	}

	// Several webhooks on one version, each with a name of its own.
	second := h.seedWebhook(t, webhookSeed{name: "Deploys", version: first.version})
	if second.id == first.id {
		t.Fatal("two webhooks share an id")
	}
}

func TestTheNameOfAWebhookIsUniquePerVersionAmongTheOnesThatAreNotRevoked(t *testing.T) {
	h := newWebhookHarness(t)
	first := h.seedWebhook(t, webhookSeed{name: "Alerts"})
	directoryRows := h.count(t, `SELECT count(*) FROM elitea_runtime.inbound_webhook_directory`)
	secrets := h.vault.size()

	_, err := h.handler.CreateWebhookForTest(context.Background(), pipelinetriggers.WebhookForTest{
		ProjectID: homeProjectID, ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: first.version, Name: "alerts", OwnerID: ownerUserID,
	})
	if !errors.Is(err, pipelinetriggers.ErrWebhookNameTakenForTest) {
		t.Fatalf("a second webhook named like the first (case aside): err = %v, want the name-taken refusal", err)
	}
	// A refused create leaves no directory row and no secret behind.
	if got := h.count(t, `SELECT count(*) FROM elitea_runtime.inbound_webhook_directory`); got != directoryRows {
		t.Fatalf("directory rows = %d after a refused create, want %d", got, directoryRows)
	}
	if h.vault.size() != secrets {
		t.Fatalf("vault entries = %d after a refused create, want %d", h.vault.size(), secrets)
	}

	// A revoked webhook stays as evidence and does not hold its name.
	h.setWebhookState(t, first.id, "revoked")
	again := h.seedWebhook(t, webhookSeed{name: "Alerts", version: first.version})
	if again.id == first.id {
		t.Fatal("the new webhook has the id of the revoked one")
	}
	if got := h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks WHERE version_id = $1`, homeSchema), first.version); got != 2 {
		t.Fatalf("webhook rows of the version = %d, want the revoked one and the new one", got)
	}
}

func TestACreateThatFailsLeavesNoDirectoryRowAndNoSecret(t *testing.T) {
	h := newWebhookHarness(t)
	// The project has no tenant schema, so the webhook row cannot be written.
	_, err := h.handler.CreateWebhookForTest(context.Background(), pipelinetriggers.WebhookForTest{
		ProjectID: goneProjectID, ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(1), Name: "Alerts", OwnerID: ownerUserID,
	})
	if err == nil {
		t.Fatal("a webhook was created in a project that has no schema")
	}
	if got := h.count(t, `SELECT count(*) FROM elitea_runtime.inbound_webhook_directory`); got != 0 {
		t.Fatalf("directory rows = %d, want none", got)
	}
	if h.vault.size() != 0 {
		t.Fatalf("vault entries = %d, want none", h.vault.size())
	}
}

func TestTheBootCheckFailsOnADisagreementOfTheTwoSides(t *testing.T) {
	ctx := context.Background()
	check := func(h *harness) *pipelinetriggers.WebhookDirectoryError {
		t.Helper()
		var failure *pipelinetriggers.WebhookDirectoryError
		if err := h.handler.CheckWebhookDirectory(ctx); !errors.As(err, &failure) {
			t.Fatalf("boot check = %v, want a directory disagreement", err)
		}
		return failure
	}

	t.Run("a webhook without a directory row", func(t *testing.T) {
		h := newWebhookHarness(t)
		hook := h.seedWebhook(t, webhookSeed{})
		if _, err := h.pool.Exec(ctx, `DELETE FROM elitea_runtime.inbound_webhook_directory WHERE webhook_id = $1::uuid`, hook.id); err != nil {
			t.Fatal(err)
		}
		failure := check(h)
		if failure.WithoutDirectoryRow != 1 || failure.DirectoryWithoutWebhook != 0 || len(failure.Examples) != 1 || failure.Examples[0] != hook.id {
			t.Fatalf("disagreement = %+v", failure)
		}
	})
	t.Run("a directory row without a webhook, in a project that has the table", func(t *testing.T) {
		h := newWebhookHarness(t)
		h.seedWebhook(t, webhookSeed{})
		if _, err := h.pool.Exec(ctx,
			`INSERT INTO elitea_runtime.inbound_webhook_directory (webhook_id, project_id) VALUES (gen_random_uuid(), $1)`, homeProjectID); err != nil {
			t.Fatal(err)
		}
		if failure := check(h); failure.DirectoryWithoutWebhook != 1 || failure.WithoutDirectoryRow != 0 {
			t.Fatalf("disagreement = %+v", failure)
		}
	})
	t.Run("a directory row for a project that is gone", func(t *testing.T) {
		h := newWebhookHarness(t)
		if _, err := h.pool.Exec(ctx,
			`INSERT INTO elitea_runtime.inbound_webhook_directory (webhook_id, project_id) VALUES (gen_random_uuid(), $1)`, goneProjectID); err != nil {
			t.Fatal(err)
		}
		if failure := check(h); failure.DirectoryWithoutWebhook != 1 {
			t.Fatalf("disagreement = %+v", failure)
		}
	})
	t.Run("a directory row that names another project", func(t *testing.T) {
		h := newWebhookHarness(t)
		hook := h.seedWebhook(t, webhookSeed{})
		if _, err := h.pool.Exec(ctx,
			`UPDATE elitea_runtime.inbound_webhook_directory SET project_id = $2 WHERE webhook_id = $1::uuid`, hook.id, otherProjectID); err != nil {
			t.Fatal(err)
		}
		// The webhook is in project 1 and the directory says 2: the route would
		// read project 2 and find nothing. It is both a webhook with no right
		// row and a row with no webhook.
		failure := check(h)
		if failure.WithoutDirectoryRow != 1 {
			t.Fatalf("disagreement = %+v", failure)
		}
	})
	t.Run("a database that has no directory yet has nothing to check", func(t *testing.T) {
		h := newHarness(t)
		if err := h.handler.CheckWebhookDirectory(ctx); err != nil {
			t.Fatalf("boot check without the directory table = %v", err)
		}
	})
}

func TestTheDeliveryListKeepsTheLast100AndDropsWhatIsOlderThan30Days(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{})
	ctx := context.Background()
	if err := h.handler.RecordDeliveriesForTest(ctx, homeProjectID, hook.id, 105); err != nil {
		t.Fatal(err)
	}
	rows := fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid`, homeSchema)
	if got := h.count(t, rows, hook.id); got != 100 {
		t.Fatalf("delivery rows = %d, want the last 100", got)
	}
	if _, err := h.pool.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.inbound_webhook_deliveries SET received_at = now() - interval '31 days' WHERE id IN (
		   SELECT id FROM %[1]s.inbound_webhook_deliveries ORDER BY id LIMIT 10)`, homeSchema)); err != nil {
		t.Fatal(err)
	}
	if err := h.handler.RecordDeliveriesForTest(ctx, homeProjectID, hook.id, 1); err != nil {
		t.Fatal(err)
	}
	if got := h.count(t, rows, hook.id); got != 91 {
		t.Fatalf("delivery rows = %d, want the 90 that are young and the new one", got)
	}
}

/* ── story 2: the hooks route ──────────────────────────────────────────── */

func TestTheHooksRouteAdmitsARunAsTheOwnerAndKeepsMetadataOnly(t *testing.T) {
	h := newWebhookHarness(t)
	installApprovalTables(t, h.pool)
	hook := h.seedWebhook(t, webhookSeed{owner: ownerUserID, onApprovalRequired: "fail"})
	// A second webhook on the SAME version keeps the default action: the
	// action is the webhook's, not the version's.
	other := h.seedWebhook(t, webhookSeed{name: "Second", version: hook.version})
	if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', 'unattended_default', '"notify_and_wait"', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}

	response := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"run it"}`,
		map[string]string{"Authorization": "Bearer " + hook.secret, "X-GitHub-Delivery": "delivery-7"})
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body = %s", response.Code, response.Body.String())
	}
	if body := decode(t, response); body["execution_id"] != "execution-1" || body["events_url"] != "/api/v2/executions/"+homeProject+"/execution-1/events" {
		t.Fatalf("answer = %v", body)
	}
	request, ok := h.start.last()
	if !ok || request.ActorUserID != ownerUserID || request.ProjectID != homeProjectID || request.UserInput != "run it" {
		t.Fatalf("dispatch = %+v (%v)", request, ok)
	}

	// The conversation is stamped with the webhook's uuid, which is what the
	// agent run limit counts.
	if meta := h.conversationMeta(t, request.ConversationUUID); meta["trigger_id"] != hook.id || meta["trigger_origin"] != "Webhook" {
		t.Fatalf("conversation meta = %v", meta)
	}
	// The approval action is the webhook's own, copied before the run starts.
	var action string
	if err := h.pool.QueryRow(context.Background(),
		`SELECT on_approval_required FROM elitea_runtime.unattended_run_policies WHERE project_id = $2 AND conversation_uuid = $1::uuid`,
		request.ConversationUUID, homeProjectID).Scan(&action); err != nil || action != "fail" {
		t.Fatalf("run snapshot = %q (%v), want the webhook's fail", action, err)
	}
	h.start.mu.Lock()
	h.start.outcome.ExecutionID = "execution-2"
	h.start.mu.Unlock()
	if got := h.do(t, http.MethodPost, hookTarget(other.id), `{"input":"again"}`,
		map[string]string{"Authorization": "Bearer " + other.secret}); got.Code != http.StatusAccepted {
		t.Fatalf("second webhook: %d %s", got.Code, got.Body.String())
	}
	request, _ = h.start.last()
	if err := h.pool.QueryRow(context.Background(),
		`SELECT on_approval_required FROM elitea_runtime.unattended_run_policies WHERE project_id = $2 AND conversation_uuid = $1::uuid`,
		request.ConversationUUID, homeProjectID).Scan(&action); err != nil || action != "notify_and_wait" {
		t.Fatalf("second webhook's run snapshot = %q (%v), want notify_and_wait", action, err)
	}

	// What the list of the webhook keeps: metadata only.
	var outcome, signature string
	var status, bodyBytes int
	var sender, execution *string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
SELECT outcome, http_status, signature_result, body_bytes, sender_delivery_id, execution_id
  FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid`, homeSchema), hook.id,
	).Scan(&outcome, &status, &signature, &bodyBytes, &sender, &execution); err != nil {
		t.Fatalf("read the delivery row: %v", err)
	}
	if outcome != "accepted" || status != 202 || signature != "not_signed" || bodyBytes != len(`{"input":"run it"}`) ||
		sender == nil || *sender != "delivery-7" || execution == nil || *execution != "execution-1" {
		t.Fatalf("delivery row = %s %d %s %d %v %v", outcome, status, signature, bodyBytes, sender, execution)
	}
	if h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks WHERE id = $1::uuid AND last_used_at IS NOT NULL`, homeSchema), hook.id) != 1 {
		t.Fatal("the webhook was not stamped as used")
	}

	// The audit row names the route pattern, never the address that was called.
	events := h.recorder.all()
	last := events[len(events)-1]
	if last.HTTPRoute != pipelinetriggers.WebhookPath || strings.Contains(last.Action, hook.id) {
		t.Fatalf("audit row = %q %q", last.HTTPRoute, last.Action)
	}
}

func TestAnAgentWebhookRunsAnAgentAndAWebhookIsCountedByItsUUID(t *testing.T) {
	h := newWebhookHarness(t)
	agentVersion := seedAgent(t, h.pool, homeSchema, "Reader", ownerUserID)
	hook := h.seedWebhook(t, webhookSeed{kind: "agent", version: agentVersion})

	for i := 0; i < 4; i++ {
		response := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"hello"}`,
			map[string]string{"Authorization": "Bearer " + hook.secret})
		if response.Code != http.StatusAccepted {
			t.Fatalf("call %d: %d %s", i, response.Code, response.Body.String())
		}
		request, _ := h.start.last()
		seedStreamingResponse(t, h.pool, homeSchema, request.ConversationUUID)
	}
	// Four runs are still streaming: the limit of agent webhooks (4 in flight)
	// stops the fifth, with the uuid as the key it counts by.
	response := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"hello"}`,
		map[string]string{"Authorization": "Bearer " + hook.secret})
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("fifth call: %d %s, want 429", response.Code, response.Body.String())
	}
	var outcome string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT outcome FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid ORDER BY id DESC LIMIT 1`, homeSchema),
		hook.id).Scan(&outcome); err != nil || outcome != "too_many_runs" {
		t.Fatalf("last delivery outcome = %q (%v)", outcome, err)
	}
}

func TestASignedWebhookAnswersARepeatedDeliveryWithTheFirstRun(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{authMode: pipelinetriggers.AuthModeHMACSHA256})
	body := `{"input":"push"}`
	headers := signedGitHubHeaders(hook.secret, body, "push")

	first := h.do(t, http.MethodPost, hookTarget(hook.id)+"/github", body, headers)
	if first.Code != http.StatusAccepted {
		t.Fatalf("first: %d %s", first.Code, first.Body.String())
	}
	second := h.do(t, http.MethodPost, hookTarget(hook.id)+"/github", body, headers)
	if second.Code != http.StatusAccepted || second.Body.String() != first.Body.String() {
		t.Fatalf("repeat: %d %s, want the first answer %s", second.Code, second.Body.String(), first.Body.String())
	}
	if h.start.count() != 1 {
		t.Fatalf("runs started = %d, want one for a signed delivery sent twice", h.start.count())
	}
	rows, err := h.pool.Query(context.Background(), fmt.Sprintf(
		`SELECT outcome, signature_result, event FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid ORDER BY id`, homeSchema), hook.id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var outcome, signature string
		var event *string
		if err := rows.Scan(&outcome, &signature, &event); err != nil {
			t.Fatal(err)
		}
		got = append(got, outcome+"/"+signature+"/"+*event)
	}
	if want := []string{"accepted/verified/push", "duplicate/verified/push"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("delivery list = %v, want %v", got, want)
	}
	// The replay set is keyed by the webhook id: a rotation of anything else
	// does not empty it, and a legacy trigger never shares its keys.
	if h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_trigger_deliveries WHERE token_id = $1`, homeSchema), hook.id) != 1 {
		t.Fatal("the replay set holds no key under the webhook id")
	}
}

// Every cause of "this address cannot be used" is one answer.
func TestEveryAddressThatCannotBeUsedGetsTheSameAnswer(t *testing.T) {
	h := newWebhookHarness(t)
	live := h.seedWebhook(t, webhookSeed{name: "Live"})
	revoked := h.seedWebhook(t, webhookSeed{name: "Revoked"})
	paused := h.seedWebhook(t, webhookSeed{name: "Paused"})
	pending := h.seedWebhook(t, webhookSeed{name: "Pending"})
	suspended := h.seedWebhook(t, webhookSeed{name: "Suspended"})
	lostOwner := h.seedWebhook(t, webhookSeed{name: "Lost owner", owner: lostOwnerID})
	h.setWebhookState(t, revoked.id, "revoked")
	h.setWebhookState(t, paused.id, "paused")
	h.setWebhookState(t, pending.id, "pending_acceptance")
	h.setWebhookState(t, suspended.id, "suspended")
	orphan, gone := uuid.NewString(), uuid.NewString()
	for id, project := range map[string]objectids.ProjectID{orphan: homeProjectID, gone: goneProjectID} {
		if _, err := h.pool.Exec(context.Background(),
			`INSERT INTO elitea_runtime.inbound_webhook_directory (webhook_id, project_id) VALUES ($1::uuid, $2)`, id, project); err != nil {
			t.Fatal(err)
		}
	}

	type attempt struct {
		name    string
		target  string
		secret  string
		reasons []string
	}
	version1 := "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
	attempts := []attempt{
		{"an id that is not a uuid", hookTarget("7"), live.secret, []string{pipelinetriggers.SignalReasonWebhookIDMalformed}},
		{"a legacy token id", hookTarget("0123456789abcdef0123456789abcdef"), live.secret, []string{pipelinetriggers.SignalReasonWebhookIDMalformed}},
		{"a uuid of another version", hookTarget(version1), live.secret, []string{pipelinetriggers.SignalReasonWebhookIDMalformed}},
		{"an unknown id", hookTarget(uuid.NewString()), live.secret, []string{pipelinetriggers.SignalReasonWebhookUnknown}},
		{"a directory row without a webhook", hookTarget(orphan), live.secret, []string{pipelinetriggers.SignalReasonWebhookDirectoryOrphan}},
		{"a directory row of a project that is gone", hookTarget(gone), live.secret, []string{pipelinetriggers.SignalReasonWebhookDirectoryOrphan}},
		{"a revoked webhook", hookTarget(revoked.id), revoked.secret, []string{pipelinetriggers.SignalReasonTriggerRevoked}},
		{"a paused webhook", hookTarget(paused.id), paused.secret, []string{pipelinetriggers.SignalReasonWebhookNotRunning}},
		{"a webhook that waits for its owner", hookTarget(pending.id), pending.secret, []string{pipelinetriggers.SignalReasonWebhookNotRunning}},
		{"a suspended webhook", hookTarget(suspended.id), suspended.secret, []string{pipelinetriggers.SignalReasonWebhookNotRunning}},
		{"a wrong secret", hookTarget(live.id), "not-the-secret", []string{pipelinetriggers.SignalReasonSecretInvalid}},
		{"another webhook's secret", hookTarget(live.id), paused.secret, []string{pipelinetriggers.SignalReasonSecretInvalid}},
		{"a provider suffix the webhook does not carry", hookTarget(live.id) + "/github", live.secret, []string{pipelinetriggers.SignalReasonProviderMismatch}},
		{"an owner without access", hookTarget(lostOwner.id), lostOwner.secret, []string{pipelinetriggers.SignalReasonOwnerAccessLost}},
	}

	sink := &accesssignaltest.Recorder{}
	baseline := post(h.router, sink, hookTarget(uuid.NewString()), bearer(live.secret))
	if baseline.Code != http.StatusUnauthorized || !strings.Contains(baseline.Body.String(), "this webhook cannot be used") {
		t.Fatalf("baseline = %d %s", baseline.Code, baseline.Body.String())
	}
	sink.Reset()

	for _, test := range attempts {
		t.Run(test.name, func(t *testing.T) {
			got := post(h.router, sink, test.target, bearer(test.secret))
			if got.Code != baseline.Code || got.Body.String() != baseline.Body.String() || !reflect.DeepEqual(got.Header(), baseline.Header()) {
				t.Fatalf("got %d %v %s, want %d %v %s", got.Code, got.Header(), got.Body, baseline.Code, baseline.Header(), baseline.Body)
			}
			refusals := sink.Refusals()
			sink.Reset()
			if len(refusals) != 1 || refusals[0].Plane != pipelinetriggers.SignalPlane || !contains(test.reasons, refusals[0].Reason) {
				t.Fatalf("signals = %+v, want one of %v", refusals, test.reasons)
			}
			if h.start.count() != 0 {
				t.Fatalf("a run started for %s", test.name)
			}
		})
	}

	// The same webhook with the right secret and no cause is a run, so the
	// refusals above were the causes and not a route that never worked.
	if got := h.do(t, http.MethodPost, hookTarget(live.id), `{"input":"go"}`,
		map[string]string{"Authorization": "Bearer " + live.secret}); got.Code != http.StatusAccepted {
		t.Fatalf("live webhook: %d %s", got.Code, got.Body.String())
	}
	// Only a call that passed the authentication is in the list of a webhook.
	if got := h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid`, homeSchema), live.id); got != 1 {
		t.Fatalf("delivery rows of the live webhook = %d, want only the accepted one", got)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// A call that carries no credential at all raises no signal, as at the legacy
// route (owner decision on #3259), and still gets the single refusal.
func TestACallWithNoCredentialRaisesNoSignal(t *testing.T) {
	h := newWebhookHarness(t)
	sink := &accesssignaltest.Recorder{}
	for _, target := range []string{hookTarget("nope"), hookTarget(uuid.NewString())} {
		if got := post(h.router, sink, target, nil); got.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", target, got.Code)
		}
		expectOne(t, sink, "", objectids.ProjectID{})
	}
}

func TestAWebhookOfAKindThisReleaseDoesNotRunAnswers501OnlyAfterAuthentication(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{kind: pipelinetriggers.TargetKindExternalConditionRecheck})
	if got := h.do(t, http.MethodPost, hookTarget(hook.id), `{}`,
		map[string]string{"Authorization": "Bearer wrong"}); got.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d, want the single refusal", got.Code)
	}
	if got := h.do(t, http.MethodPost, hookTarget(hook.id), `{}`,
		map[string]string{"Authorization": "Bearer " + hook.secret}); got.Code != http.StatusNotImplemented {
		t.Fatalf("right secret: %d %s, want 501", got.Code, got.Body.String())
	}
	if h.start.count() != 0 {
		t.Fatal("a run started for a kind that is not served")
	}
}

func TestNothingTheCallerSendsSelectsTheProjectOrTheIdentity(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{})
	headers := map[string]string{
		"Authorization": "Bearer " + hook.secret,
		"X-Project-Id":  "2", "X-User-Id": "1", "X-Elitea-Project": "2",
	}
	response := h.do(t, http.MethodPost, hookTarget(hook.id)+"?project_id=2&user_id=00000000-0000-0000-0000-000000000001",
		`{"input":"x","project_id":2,"user_id":"00000000-0000-0000-0000-000000000001","version_id":999,"created_by":"00000000-0000-0000-0000-000000000001"}`, headers)
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d %s", response.Code, response.Body.String())
	}
	request, _ := h.start.last()
	if request.ProjectID != homeProjectID || request.ActorUserID != ownerUserID {
		t.Fatalf("run = project %s, actor %s; the stored row decides", request.ProjectID, request.ActorUserID)
	}
}

/* ── story 4: the owner ────────────────────────────────────────────────── */

// seedProjectMembers writes the people the notice goes to and the ones it does
// not, into the project of the converted database and its legacy auth tables.
func seedProjectMembers(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, statement := range []string{
		`UPDATE centry.project SET owner_id = '00000000-0000-0000-0000-000000000052' WHERE id = $1`,
		`INSERT INTO public.auth_core__user (id, email, name) VALUES
		   ('00000000-0000-0000-0000-000000000051', 'admin@example.test', 'Admin'), ('00000000-0000-0000-0000-000000000052', 'owner@example.test', 'Owner'),
		   ('00000000-0000-0000-0000-000000000053', 'member@example.test', 'Member'), ('00000000-0000-0000-0000-000000000054', 'system@centry.user', 'System')
		 ON CONFLICT (id) DO NOTHING`,
		`INSERT INTO public.auth_core__project_role (project_id, name) SELECT $1, name FROM (VALUES ('admin'), ('viewer')) AS role (name)
		 WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__project_role WHERE project_id = $1 AND name = role.name)`,
		`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
		 SELECT $1, member.user_id, role.id
		   FROM (VALUES ('00000000-0000-0000-0000-000000000051'::uuid, 'admin'), ('00000000-0000-0000-0000-000000000053'::uuid, 'viewer'), ('00000000-0000-0000-0000-000000000054'::uuid, 'admin')) AS member (user_id, role_name)
		   JOIN public.auth_core__project_role AS role ON role.project_id = $1 AND role.name = member.role_name
		 ON CONFLICT DO NOTHING`,
	} {
		args := []any{}
		if strings.Contains(statement, "$1") {
			args = append(args, homeProjectID)
		}
		if _, err := pool.Exec(context.Background(), statement, args...); err != nil {
			t.Fatalf("seed the members: %v\n%s", err, statement)
		}
	}
}

func notices(t *testing.T, h *harness) map[objectids.UserID]int {
	t.Helper()
	rows, err := h.pool.Query(context.Background(),
		`SELECT user_id FROM centry.notifications WHERE event_type = 'inbound_webhook_suspended'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[objectids.UserID]int{}
	for rows.Next() {
		var user objectids.UserID
		if err := rows.Scan(&user); err != nil {
			t.Fatal(err)
		}
		got[user]++
	}
	return got
}

func TestAnOwnerWhoLostAccessSuspendsTheWebhookOnceAndItStaysSuspended(t *testing.T) {
	h := newWebhookHarness(t)
	seedProjectMembers(t, h.pool)
	hook := h.seedWebhook(t, webhookSeed{owner: lostOwnerID})
	unknown := h.do(t, http.MethodPost, hookTarget(uuid.NewString()), `{"input":"x"}`, nil)

	first := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"x"}`, map[string]string{"Authorization": "Bearer " + hook.secret})
	// The sender sees the one refusal an unknown address gets.
	if first.Code != unknown.Code || first.Body.String() != unknown.Body.String() || !reflect.DeepEqual(first.Header(), unknown.Header()) {
		t.Fatalf("owner without access: %d %s, want the answer of an unknown address: %d %s",
			first.Code, first.Body.String(), unknown.Code, unknown.Body.String())
	}
	if h.start.count() != 0 {
		t.Fatal("a run started for an owner without access")
	}
	if got := h.webhookState(t, hook.id); got != "suspended" {
		t.Fatalf("state = %s, want suspended", got)
	}
	var reason string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT suspended_reason FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), hook.id).Scan(&reason); err != nil || reason != "owner_access" {
		t.Fatalf("suspended_reason = %q (%v)", reason, err)
	}
	var outcome string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT outcome FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid ORDER BY id LIMIT 1`, homeSchema), hook.id).Scan(&outcome); err != nil || outcome != "refused_owner_access" {
		t.Fatalf("first delivery outcome = %q (%v)", outcome, err)
	}
	// One notice for each administrator of the project and for nobody else:
	// the member who is no administrator and the system account get none.
	if got, want := notices(t, h), map[int64]int{adminUserID: 1, projectOwner: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notices = %v, want %v", got, want)
	}

	// More deliveries: the same refusal, and no second notice.
	for i := 0; i < 3; i++ {
		again := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"x"}`, map[string]string{"Authorization": "Bearer " + hook.secret})
		if again.Code != unknown.Code || again.Body.String() != unknown.Body.String() {
			t.Fatalf("delivery %d: %d %s", i, again.Code, again.Body.String())
		}
	}
	if got, want := notices(t, h), map[int64]int{adminUserID: 1, projectOwner: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notices after more deliveries = %v, want %v", got, want)
	}

	// The owner gets access back. Nothing resumes the webhook.
	regained := pipelinetriggers.NewPlatformHandler(h.pool, h.start, h.vault,
		fixedPermissions{userID: lostOwnerID, projectID: homeProject, permissions: []string{pipelinetriggers.RunPermission}},
		h.recorder, nil, nil, nil)
	router := mountRoutes(regained)
	for i := 0; i < 2; i++ {
		got := post(router, &accesssignaltest.Recorder{}, hookTarget(hook.id), bearer(hook.secret))
		if got.Code != unknown.Code || got.Body.String() != unknown.Body.String() {
			t.Fatalf("after the owner regained access: %d %s", got.Code, got.Body.String())
		}
	}
	if state := h.webhookState(t, hook.id); state != "suspended" || h.start.count() != 0 {
		t.Fatalf("after the owner regained access: state %s, runs %d; the webhook must stay suspended", state, h.start.count())
	}
}

func TestDeliveriesAtTheSameInstantSuspendOnceAndNoticeOnce(t *testing.T) {
	h := newWebhookHarness(t)
	seedProjectMembers(t, h.pool)
	hook := h.seedWebhook(t, webhookSeed{owner: lostOwnerID})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			request := httptest.NewRequest(http.MethodPost, hookTarget(hook.id), strings.NewReader(`{"input":"x"}`))
			request.Header.Set("Authorization", "Bearer "+hook.secret)
			h.router.ServeHTTP(httptest.NewRecorder(), request)
		}()
	}
	wg.Wait()
	if got, want := notices(t, h), map[int64]int{adminUserID: 1, projectOwner: 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notices after 8 parallel deliveries = %v, want %v", got, want)
	}
}

// A failed read of the owner's permission is not an owner without access: it
// must not suspend anything.
func TestAFailedPermissionReadSuspendsNothing(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{})
	broken := pipelinetriggers.NewPlatformHandler(h.pool, h.start, h.vault, brokenPermissions{}, h.recorder, nil, nil, nil)
	got := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"x"}`, nil)
	_ = got
	response := post(mountRoutes(broken), &accesssignaltest.Recorder{}, hookTarget(hook.id), bearer(hook.secret))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %s, want 503", response.Code, response.Body.String())
	}
	if state := h.webhookState(t, hook.id); state != "active" {
		t.Fatalf("state = %s after a failed permission read, want active", state)
	}
	if h.start.count() != 0 {
		t.Fatal("a run started although the owner could not be checked")
	}
}

type brokenPermissions struct{}

func (brokenPermissions) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{}, errors.New("the resolver is down")
}

func TestAWebhookWithNoActionFollowsThePlatformDefault(t *testing.T) {
	h := newWebhookHarness(t)
	installApprovalTables(t, h.pool)
	if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', 'unattended_default', '"fail"', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	hook := h.seedWebhook(t, webhookSeed{name: "No action"})
	response := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"run it"}`,
		map[string]string{"Authorization": "Bearer " + hook.secret})
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body = %s", response.Code, response.Body.String())
	}
	request, _ := h.start.last()
	var action string
	if err := h.pool.QueryRow(context.Background(),
		`SELECT on_approval_required FROM elitea_runtime.unattended_run_policies WHERE project_id = $2 AND conversation_uuid = $1::uuid`,
		request.ConversationUUID, homeProjectID).Scan(&action); err != nil || action != "fail" {
		t.Fatalf("run snapshot = %q (%v), want the platform default fail", action, err)
	}
}

func TestALargeBodyWithoutTheSecretIsRefusedLikeAnUnknownAddress(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Custom bearer"})
	big := strings.Repeat("a", 70*1024)
	known := h.do(t, http.MethodPost, hookTarget(hook.id), big, nil)
	unknown := h.do(t, http.MethodPost, hookTarget(uuid.NewString()), big, nil)
	if known.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized {
		t.Fatalf("status known %d, unknown %d, want 401 for both", known.Code, unknown.Code)
	}
	if known.Body.String() != unknown.Body.String() || !reflect.DeepEqual(known.Header(), unknown.Header()) {
		t.Fatalf("the two refusals differ: %q %v / %q %v",
			known.Body.String(), known.Header(), unknown.Body.String(), unknown.Header())
	}
	// With the secret the cap still applies.
	withSecret := h.do(t, http.MethodPost, hookTarget(hook.id), big,
		map[string]string{"Authorization": "Bearer " + hook.secret})
	if withSecret.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("with the secret: %d, want 413", withSecret.Code)
	}
}
