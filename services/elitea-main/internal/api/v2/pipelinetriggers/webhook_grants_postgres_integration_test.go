package pipelinetriggers_test

// The ends of a webhook grant (ADR-0069 decision 14, issue 4560), against a real
// PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - a void (a change of owner, for one) ends the grant, writes an audit row
//     and tells the owner, and a webhook with no grant is not an error;
//   - the sweep ends an expired grant, and every grant once the platform switch
//     is not `allowed`;
//   - the project switch going off ends the grants of the project, each with its
//     audit row and its notice.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

var grantProject = objectids.ProjectIDFromTestNumber(1)

// setWebhookGrantsPlatform saves approvals.webhook_grants.
func (h *harness) setWebhookGrantsPlatform(t *testing.T, mode string) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', 'webhook_grants', to_jsonb($1::text), now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`, mode); err != nil {
		t.Fatalf("save the platform switch: %v", err)
	}
}

func (h *harness) grantStore() *repos.WebhookGrantStore {
	return repos.NewWebhookGrantStore(h.pool, platformconfig.WebhookGrantSettingsSource{Pool: h.pool})
}

// grantFor makes an active grant on the webhook, with both switches on.
func (h *harness) grantFor(t *testing.T, hook seededWebhook) repos.WebhookGrant {
	t.Helper()
	h.setWebhookGrantsPlatform(t, platformconfig.WebhookGrantsAllowed)
	store := h.grantStore()
	if _, err := store.SetProjectSwitch(context.Background(), grantProject, true, ownerUserID); err != nil {
		t.Fatalf("project switch: %v", err)
	}
	id, err := uuid.Parse(hook.id)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := store.Create(context.Background(), repos.NewWebhookGrant{
		ProjectID: grantProject, WebhookID: id, VersionID: hook.version, OwnerID: ownerUserID, CreatedBy: ownerUserID,
		Tools:         []repos.WebhookGrantTool{{ToolkitName: "github", ToolName: "create_issue", Category: "write"}},
		ToolSetDigest: "sha256:test", ExpiresAt: time.Now().Add(48 * time.Hour), SecretRotatedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("create a grant: %v", err)
	}
	return grant
}

func (h *harness) grantNotices(t *testing.T) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM centry.notifications WHERE event_type = 'inbound_webhook_grant_ended'`).Scan(&n); err != nil {
		t.Fatalf("count the notices: %v", err)
	}
	return n
}

func (h *harness) grantLapseEvents() []audit.Event {
	var found []audit.Event
	for _, event := range h.recorder.all() {
		if event.Action == "inbound_webhook.grant_lapsed" {
			found = append(found, event)
		}
	}
	return found
}

func TestAVoidEndsTheGrantWritesAnAuditRowAndTellsTheOwner(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{})
	grant := h.grantFor(t, hook)

	if err := h.handler.VoidWebhookGrants(context.Background(), grantProject, grant.WebhookID, repos.WebhookGrantLapseOwnerChange); err != nil {
		t.Fatalf("void: %v", err)
	}
	last, err := h.grantStore().Latest(context.Background(), grantProject, grant.WebhookID)
	if err != nil || last.State != repos.WebhookGrantLapsed || last.LapseReason != repos.WebhookGrantLapseOwnerChange {
		t.Fatalf("the grant after a void: %+v, %v", last, err)
	}
	events := h.grantLapseEvents()
	if len(events) != 1 || events[0].EntityName != hook.id || events[0].UserGUID == nil || *events[0].UserGUID != ownerUserID {
		t.Fatalf("the audit rows of the lapse: %+v", events)
	}
	if h.grantNotices(t) != 1 {
		t.Fatalf("notices = %d, want 1", h.grantNotices(t))
	}
	// A second void finds no grant: nothing to end, no second row.
	if err := h.handler.VoidWebhookGrants(context.Background(), grantProject, grant.WebhookID, repos.WebhookGrantLapseOwnerChange); err != nil {
		t.Fatalf("a void of a webhook with no grant: %v", err)
	}
	if len(h.grantLapseEvents()) != 1 || h.grantNotices(t) != 1 {
		t.Fatal("a void with nothing to end wrote a second row or notice")
	}
}

func TestTheSweepEndsAnExpiredGrantAndEveryGrantWhenThePlatformForbids(t *testing.T) {
	h := newWebhookHarness(t)
	expired := h.seedWebhook(t, webhookSeed{name: "Expired"})
	live := h.seedWebhook(t, webhookSeed{name: "Live"})
	h.grantFor(t, expired)
	h.grantFor(t, live)
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.inbound_webhook_grants SET expires_at = now() - interval '1 minute' WHERE binding_id = $1::uuid`, homeSchema),
		expired.id); err != nil {
		t.Fatal(err)
	}
	ended, err := h.handler.SweepWebhookGrants(context.Background())
	if err != nil || ended != 1 {
		t.Fatalf("the sweep ended %d, err = %v; want only the expired grant", ended, err)
	}
	if h.grantNotices(t) != 1 {
		t.Fatalf("notices = %d, want 1", h.grantNotices(t))
	}

	h.setWebhookGrantsPlatform(t, platformconfig.WebhookGrantsForbidden)
	ended, err = h.handler.SweepWebhookGrants(context.Background())
	if err != nil || ended != 1 {
		t.Fatalf("the sweep after the platform forbade grants ended %d, err = %v; want the live grant", ended, err)
	}
	liveID, _ := uuid.Parse(live.id)
	last, err := h.grantStore().Latest(context.Background(), grantProject, liveID)
	if err != nil || last.State != repos.WebhookGrantLapsed || last.LapseReason != repos.WebhookGrantLapsePlatformOff {
		t.Fatalf("the live grant: %+v, %v", last, err)
	}
}

func TestTurningTheProjectSwitchOffEndsItsGrantsAndTellsTheirOwners(t *testing.T) {
	h := newWebhookHarness(t)
	first := h.seedWebhook(t, webhookSeed{name: "First"})
	second := h.seedWebhook(t, webhookSeed{name: "Second"})
	h.grantFor(t, first)
	h.grantFor(t, second)
	if err := h.handler.SetWebhookGrantSwitch(context.Background(), grantProject, false, ownerUserID); err != nil {
		t.Fatalf("switch: %v", err)
	}
	if got := len(h.grantLapseEvents()); got != 2 || h.grantNotices(t) != 2 {
		t.Fatalf("audit rows = %d, notices = %d; want 2 and 2", got, h.grantNotices(t))
	}
	for _, hook := range []seededWebhook{first, second} {
		id, _ := uuid.Parse(hook.id)
		if _, err := h.grantStore().Active(context.Background(), grantProject, id); err == nil {
			t.Fatalf("webhook %s still has an active grant", hook.id)
		}
	}
}
