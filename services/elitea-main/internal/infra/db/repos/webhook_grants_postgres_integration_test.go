package repos

// The store of the grants of "run without asking" for an inbound webhook
// (ADR-0069 decision 14, issue 4560), against a real PostgreSQL. Requires
// ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - a fresh installation refuses every grant (the platform switch is
//     forbidden by default), and so does a project whose own switch is off;
//   - at most one grant of a webhook is active, and the limits and the end date
//     stay inside what the platform allows;
//   - a project switch going off, and the platform switch not being allowed,
//     each lapse the grants they cover, with a reason;
//   - the approval ledger accepts the reason webhook_grant with its webhook, and
//     still refuses a grant id with any other reason.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type fixedGrantSettings struct {
	settings platformconfig.WebhookGrantSettings
}

func (f fixedGrantSettings) Get(context.Context) (platformconfig.WebhookGrantSettings, error) {
	return f.settings, nil
}

func allowedGrantSettings() platformconfig.WebhookGrantSettings {
	settings := platformconfig.DefaultWebhookGrantSettings()
	settings.Allowed = true
	return settings
}

type grantFixture struct {
	db      *dbtest.Database
	store   *WebhookGrantStore
	project objectids.ProjectID
	owner   objectids.UserID
	version objectids.ApplicationVersionID
	webhook uuid.UUID
}

func newGrantFixture(t *testing.T, settings platformconfig.WebhookGrantSettings) grantFixture {
	t.Helper()
	db := dbtest.New(t)
	agent := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "hooked", Instructions: "go"})
	return grantFixture{
		db: db, store: NewWebhookGrantStore(db.Pool, fixedGrantSettings{settings: settings}),
		project: dbtest.DefaultProject, owner: dbtest.DefaultUserID, version: agent.VersionID, webhook: uuid.New(),
	}
}

func (f grantFixture) request() NewWebhookGrant {
	return NewWebhookGrant{
		ProjectID: f.project, WebhookID: f.webhook, VersionID: f.version, OwnerID: f.owner, CreatedBy: f.owner,
		Tools: []WebhookGrantTool{
			{ToolkitName: "github", ToolName: "create_issue", Category: "write"},
		},
		ToolSetDigest: "sha256:digest", ExpiresAt: time.Now().Add(24 * time.Hour), SecretRotatedAt: time.Now(),
	}
}

// The platform default is `allowed`, and a project's own switch is off until
// the project turns it on (#4590): a fresh installation, which saved neither,
// makes no grant until a project does; once it does, the grant is made.
func TestAFreshInstallationAllowsGrantsOnlyWhereTheProjectSwitchIsOn(t *testing.T) {
	db := dbtest.New(t)
	agent := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "fresh", Instructions: "go"})
	// The real reader, on a database that never saved the approvals keys.
	store := NewWebhookGrantStore(db.Pool, platformconfig.WebhookGrantSettingsSource{Pool: db.Pool})
	settings, err := store.PlatformSettings(t.Context())
	if err != nil || !settings.Allowed {
		t.Fatalf("the platform default of a fresh installation = %+v, %v; want allowed", settings, err)
	}
	f := grantFixture{
		db: db, store: store, project: dbtest.DefaultProject, owner: dbtest.DefaultUserID,
		version: agent.VersionID, webhook: uuid.New(),
	}
	if _, err := store.Create(t.Context(), f.request()); !errors.Is(err, ErrWebhookGrantsProjectOff) {
		t.Fatalf("a grant before the project turned its switch on: %v, want the project refusal", err)
	}
	if err := store.SetProjectSwitchForTest(t, f); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(t.Context(), f.request()); err != nil {
		t.Fatalf("a grant after the project turned its switch on: %v", err)
	}
	// An administrator who saves `forbidden` ends it again.
	if _, err := db.Pool.Exec(t.Context(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', 'webhook_grants', '"forbidden"'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatal(err)
	}
	f.webhook = uuid.New()
	if _, err := store.Create(t.Context(), f.request()); !errors.Is(err, ErrWebhookGrantsForbidden) {
		t.Fatalf("a grant after the administrator saved forbidden: %v, want the platform refusal", err)
	}
}

// A store with no reader of the settings is not a fresh installation: it never
// guesses a yes.
func TestAFreshInstallationRefusesEveryGrant(t *testing.T) {
	f := newGrantFixture(t, platformconfig.DefaultWebhookGrantSettings())
	if err := f.store.SetProjectSwitchForTest(t, f); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Create(t.Context(), f.request()); !errors.Is(err, ErrWebhookGrantsForbidden) {
		t.Fatalf("a grant on a fresh installation: %v, want the platform refusal", err)
	}
	// The store without a reader of the settings never guesses a yes.
	bare := NewWebhookGrantStore(f.db.Pool, nil)
	if _, err := bare.Create(t.Context(), f.request()); !errors.Is(err, ErrWebhookGrantsForbidden) {
		t.Fatalf("a grant with no settings reader: %v, want the platform refusal", err)
	}
}

// SetProjectSwitchForTest turns the project switch on, as the route will.
func (s *WebhookGrantStore) SetProjectSwitchForTest(t *testing.T, f grantFixture) error {
	t.Helper()
	_, err := s.SetProjectSwitch(t.Context(), f.project, true, f.owner)
	return err
}

func TestAProjectWithTheSwitchOffCannotMakeAGrant(t *testing.T) {
	f := newGrantFixture(t, allowedGrantSettings())
	if _, err := f.store.Create(t.Context(), f.request()); !errors.Is(err, ErrWebhookGrantsProjectOff) {
		t.Fatalf("a grant in a project that never saved the switch: %v, want the project refusal", err)
	}
	if _, err := f.store.SetProjectSwitch(t.Context(), f.project, false, f.owner); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Create(t.Context(), f.request()); !errors.Is(err, ErrWebhookGrantsProjectOff) {
		t.Fatalf("a grant with the switch saved off: %v, want the project refusal", err)
	}
	if _, err := f.store.Active(t.Context(), f.project, f.webhook); !errors.Is(err, ErrWebhookGrantNotFound) {
		t.Fatalf("a refused grant left a row: %v", err)
	}
}

func TestOneGrantIsActiveAndTheLimitsStayInsideThePlatformMaximum(t *testing.T) {
	f := newGrantFixture(t, allowedGrantSettings())
	if err := f.store.SetProjectSwitchForTest(t, f); err != nil {
		t.Fatal(err)
	}
	grant, err := f.store.Create(t.Context(), f.request())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if grant.State != WebhookGrantActive || grant.MaxRunsPerHour != 20 || grant.MaxUsesPerDay != 100 ||
		len(grant.Tools) != 1 || !grant.HasTool("github", "create_issue") || grant.HasTool("github", "delete_repo") {
		t.Fatalf("the grant: %+v", grant)
	}
	if _, err := f.store.Create(t.Context(), f.request()); !errors.Is(err, ErrWebhookGrantActive) {
		t.Fatalf("a second active grant: %v, want ErrWebhookGrantActive", err)
	}

	other := f.request()
	other.WebhookID = uuid.New()
	for name, mutate := range map[string]func(*NewWebhookGrant){
		"runs above the maximum":   func(g *NewWebhookGrant) { g.MaxRunsPerHour = 21 },
		"uses above the maximum":   func(g *NewWebhookGrant) { g.MaxUsesPerDay = 101 },
		"no tools":                 func(g *NewWebhookGrant) { g.Tools = nil },
		"seventeen tools":          func(g *NewWebhookGrant) { g.Tools = manyGrantTools(17) },
		"a tool named twice":       func(g *NewWebhookGrant) { g.Tools = append(g.Tools, g.Tools[0]) },
		"an end in the past":       func(g *NewWebhookGrant) { g.ExpiresAt = time.Now().Add(-time.Minute) },
		"an end after the maximum": func(g *NewWebhookGrant) { g.ExpiresAt = time.Now().Add(91 * 24 * time.Hour) },
		"no digest":                func(g *NewWebhookGrant) { g.ToolSetDigest = "" },
	} {
		candidate := other
		mutate(&candidate)
		if _, err := f.store.Create(t.Context(), candidate); !errors.Is(err, ErrWebhookGrantInvalid) {
			t.Errorf("%s: %v, want ErrWebhookGrantInvalid", name, err)
		}
	}
}

func manyGrantTools(n int) []WebhookGrantTool {
	tools := make([]WebhookGrantTool, 0, n)
	for i := 0; i < n; i++ {
		tools = append(tools, WebhookGrantTool{ToolkitName: "kit", ToolName: "tool" + string(rune('a'+i)), Category: "write"})
	}
	return tools
}

func TestAProjectSwitchGoingOffLapsesItsGrants(t *testing.T) {
	f := newGrantFixture(t, allowedGrantSettings())
	if err := f.store.SetProjectSwitchForTest(t, f); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Create(t.Context(), f.request()); err != nil {
		t.Fatal(err)
	}
	lapsed, err := f.store.SetProjectSwitch(t.Context(), f.project, false, f.owner)
	if err != nil || len(lapsed) != 1 {
		t.Fatalf("lapsed = %d, err = %v; want 1", len(lapsed), err)
	}
	if _, err := f.store.Active(t.Context(), f.project, f.webhook); !errors.Is(err, ErrWebhookGrantNotFound) {
		t.Fatalf("a grant is still active after its switch went off: %v", err)
	}
	last, err := f.store.Latest(t.Context(), f.project, f.webhook)
	if err != nil || last.State != WebhookGrantLapsed || last.LapseReason != WebhookGrantLapseProjectOff || last.EndedAt == nil {
		t.Fatalf("the ended grant: %+v, %v", last, err)
	}
	if on, err := f.store.ProjectSwitch(t.Context(), f.project); err != nil || on {
		t.Fatalf("the switch = %v, %v; want off", on, err)
	}
}

func TestForbiddingOnThePlatformLapsesEveryGrant(t *testing.T) {
	f := newGrantFixture(t, allowedGrantSettings())
	if err := f.store.SetProjectSwitchForTest(t, f); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Create(t.Context(), f.request()); err != nil {
		t.Fatal(err)
	}
	lapsed, err := f.store.LapseProjectForPlatform(t.Context(), f.project)
	if err != nil || len(lapsed) != 1 || lapsed[0].Grant.LapseReason != WebhookGrantLapsePlatformOff {
		t.Fatalf("lapsed = %+v, err = %v", lapsed, err)
	}
	if _, err := f.store.Active(t.Context(), f.project, f.webhook); !errors.Is(err, ErrWebhookGrantNotFound) {
		t.Fatalf("a grant is still active after the platform forbade grants: %v", err)
	}
	// Once ended, a grant can be made again only through the switches.
	if _, err := f.store.Create(t.Context(), f.request()); err != nil {
		t.Fatalf("a new grant after a lapse while the switches allow it: %v", err)
	}
}

func TestAnExpiredGrantLapsesAndALapseNeedsAKnownReason(t *testing.T) {
	f := newGrantFixture(t, allowedGrantSettings())
	if err := f.store.SetProjectSwitchForTest(t, f); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Create(t.Context(), f.request()); err != nil {
		t.Fatal(err)
	}
	if lapsed, err := f.store.LapseProjectExpired(t.Context(), f.project); err != nil || len(lapsed) != 0 {
		t.Fatalf("a grant inside its time lapsed: %+v, %v", lapsed, err)
	}
	f.db.Exec(t, `UPDATE `+f.db.Schema(f.project)+`.inbound_webhook_grants SET expires_at = now() - interval '1 minute'`)
	grant, err := f.store.Active(t.Context(), f.project, f.webhook)
	if err != nil || grant.Active(time.Now()) {
		t.Fatalf("a grant past its end must not read as active: %+v, %v", grant, err)
	}
	if lapsed, err := f.store.LapseProjectExpired(t.Context(), f.project); err != nil || len(lapsed) != 1 ||
		lapsed[0].Grant.LapseReason != WebhookGrantLapseExpired {
		t.Fatalf("lapsed = %+v, %v", lapsed, err)
	}
	if _, _, err := f.store.Lapse(t.Context(), f.project, f.webhook, "because"); err == nil {
		t.Fatal("a lapse with a reason the store does not know must be refused")
	}
}

func TestTheLedgerAcceptsTheWebhookGrantReasonAndRefusesAGrantIDWithAnyOther(t *testing.T) {
	f := newGrantFixture(t, allowedGrantSettings())
	insert := func(interrupt, reason, actor string, grant, webhook any) error {
		_, err := f.db.Pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.approval_ledger
    (project_id, execution_id, interrupt_id, path, phase, outcome, actor_kind, actor_user_guid, audit_event_id,
     trigger_origin, reason, grant_id, webhook_id)
VALUES ($1, 'execution-1', $2, 'interrupt', 'decision', 'approved', $3, $4, gen_random_uuid(), 'webhook', NULLIF($5, ''), $6, $7)`,
			f.project, interrupt, actor, f.owner, reason, grant, webhook)
		return err
	}
	grantID, webhookID := uuid.New(), uuid.New()
	if err := insert("i-ok", "webhook_grant", "user", grantID, webhookID); err != nil {
		t.Fatalf("a webhook grant row: %v", err)
	}
	if err := insert("i-person", "unattended_grant", "user", grantID, nil); err != nil {
		t.Fatalf("the grant of a person must still be accepted: %v", err)
	}
	for name, run := range map[string]func() error{
		"a grant id with the reason approved":           func() error { return insert("i-1", "approved", "user", grantID, nil) },
		"a grant id with no reason":                     func() error { return insert("i-2", "", "user", grantID, nil) },
		"a webhook grant with no webhook":               func() error { return insert("i-3", "webhook_grant", "user", grantID, nil) },
		"a webhook grant with no grant id":              func() error { return insert("i-4", "webhook_grant", "user", nil, webhookID) },
		"a webhook id with the reason unattended_grant": func() error { return insert("i-5", "unattended_grant", "user", grantID, webhookID) },
		"a webhook grant answered by a system actor":    func() error { return insert("i-6", "webhook_grant", "system", grantID, webhookID) },
	} {
		if err := run(); err == nil {
			t.Errorf("%s: the ledger accepted it", name)
		}
	}
}
