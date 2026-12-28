package api

// plan_branding_and_email from the plan to the rows, through the finished router
// over PostgreSQL (ADR-0064 decision 3; story M2.5, issue 3833): the branding
// save and reset, the relay's settings with the login secret entered in a slot
// of the plan page, and no connection to the relay while planning or applying.

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/emailsettings"
)

// emailJourneyVault is the vault of the e-mail settings, in memory: what the
// store seals and what it clears.
type emailJourneyVault struct {
	mu     sync.Mutex
	values map[string]string
}

func (v *emailJourneyVault) StoreAdminHiddenSecret(_ context.Context, name, value string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.values[name] = value
	return nil
}

func (v *emailJourneyVault) LookupAdminHiddenSecret(_ context.Context, name string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if value, ok := v.values[name]; ok {
		return value, nil
	}
	return "", secrets.ErrSecretNotFound
}

func (v *emailJourneyVault) DeleteAdminHiddenSecret(_ context.Context, name string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.values, name)
	return nil
}

func (v *emailJourneyVault) sealed() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.values[emailsettings.SecretName()]
}

func newEmailJourney(t *testing.T) (*journey, *emailJourneyVault) {
	t.Helper()
	vault := &emailJourneyVault{values: map[string]string{}}
	j := newJourney(t, func(cfg *RouterConfig) {
		cfg.EmailSettings = emailsettings.NewResolver(emailsettings.NewStore(cfg.Pool, vault), emailsettings.Settings{}, "")
	})
	for _, permission := range permissionsOfDecls() {
		if strings.HasPrefix(permission, "configuration.secrets.") {
			t.Fatalf("the person of these journeys holds %s: the slot must not need it", permission)
		}
	}
	return j, vault
}

// relay is a local port that counts connections: nothing the tool does may
// reach it.
type relay struct {
	listener net.Listener
	mu       sync.Mutex
	count    int
}

func newRelay(t *testing.T) *relay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no local listener: %v", err)
	}
	r := &relay{listener: listener}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			r.mu.Lock()
			r.count++
			r.mu.Unlock()
			_ = conn.Close()
		}
	}()
	return r
}

func (r *relay) hostPort() (string, string) {
	host, port, _ := net.SplitHostPort(r.listener.Addr().String())
	return host, port
}

func (r *relay) connections() int {
	time.Sleep(200 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

func (j *journey) platformValue(section, key string) string {
	j.t.Helper()
	return j.text(`SELECT COALESCE((SELECT value::text FROM centry.platform_config WHERE section = $1 AND key = $2), 'absent')`, section, key)
}

func TestJourneyABrandingSaveIsAnOrdinaryPlanTheClientApplies(t *testing.T) {
	j := newJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'branding'`)
	planID, made := j.plan("plan_branding_and_email", `{"branding":{"values":{"product_name":"Journey name","product_tagline":"A tagline"}}}`)
	if made["level"] != "none" || made["console_only"] != false {
		t.Fatalf("%v", made)
	}
	if j.platformValue("branding", "product_name") != "absent" {
		t.Fatal("planning wrote the branding")
	}
	applied, status := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("apply: http %d %+v receipts %v", status, applied, j.receipts(planID))
	}
	if got := j.platformValue("branding", "product_name"); got != `"Journey name"` {
		t.Fatalf("%s", got)
	}
	// The section tool leaves the branding to this one.
	if answer, _ := j.callTool(j.token, "plan_update_configuration_section", `{"section":"branding","values":{"product_name":"Other"}}`); answer == nil || !answer.IsError {
		t.Fatalf("the section tool planned the branding: %+v", answer)
	}
}

func TestJourneyAResetOfTheBrandingIsDangerousAndTheClientNeedsTheConfirmation(t *testing.T) {
	j := newJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'branding'`)
	j.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('branding', 'product_name', '"Reset me"'::jsonb, now() AT TIME ZONE 'UTC')`)
	planID, made := j.plan("plan_branding_and_email", `{"branding":{"reset":true}}`)
	if made["level"] != "dangerous" {
		t.Fatalf("%v", made)
	}
	answer := j.do(adminMCPRequest{token: j.token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"apply_plan","arguments":{"plan_id":"` + planID + `"}}}`})
	if !needsThePerson(answer.Body.String()) || j.platformValue("branding", "product_name") == "absent" {
		t.Fatalf("an unconfirmed reset was applied: %s", answer.Body.String())
	}
	j.confirmAndApply(planID)
	if got := j.text(`SELECT count(*)::text FROM centry.platform_config WHERE section = 'branding'`); got != "0" {
		t.Fatalf("%s rows of the branding are left", got)
	}
}

func TestJourneyTheRelayIsConfirmedAndTheLoginSecretIsEnteredByThePerson(t *testing.T) {
	const canary = "journey-smtp-secret-7b21d4-must-never-appear"
	j, vault := newEmailJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'email'`)
	relay := newRelay(t)
	host, port := relay.hostPort()
	planID, made := j.plan("plan_branding_and_email",
		`{"email":{"host":"`+host+`","port":`+port+`,"tls":"none","username":"mailer","from":"noreply@example.org","smtp_login":"enter_on_plan_page"}}`)
	if made["level"] != "access" || made["state"] != "pending_slots" {
		t.Fatalf("%v", made)
	}
	if j.platformValue("email", "smtp_host") != "absent" || vault.sealed() != "" {
		t.Fatal("planning wrote the settings or the secret")
	}
	// The client does not apply it, with or without the secret, before the person
	// confirms: the relay is an outside endpoint.
	if status, page := j.console(http.MethodPut, "/api/v2/console/plans/"+planID+"/slots/0", map[string]string{"secret": canary}, true); status/100 != 2 {
		t.Fatalf("the slot of a holder of the e-mail permission alone: %d %v", status, page)
	}
	j.confirmAndApply(planID)
	if got := j.platformValue("email", "smtp_host"); got != `"`+host+`"` {
		t.Fatalf("host %s", got)
	}
	if vault.sealed() != canary {
		t.Fatal("the login secret was not sealed with the e-mail sealer")
	}
	j.assertNoSecretInTheRecords(canary)
	if n := relay.connections(); n != 0 {
		t.Fatalf("the platform connected to the relay %d times while planning and applying", n)
	}
	// A kept secret does not follow the relay to another host.
	answer, _ := j.callTool(j.token, "plan_branding_and_email", `{"email":{"host":"other.example.org"}}`)
	if answer == nil || !answer.IsError {
		t.Fatalf("a kept secret was planned to follow the relay: %+v", answer)
	}
}

func TestJourneyTheTestMessageIsAStepAfterTheSettingsAndItsFailureKeepsThem(t *testing.T) {
	j, _ := newEmailJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'email'`)
	planID, made := j.plan("plan_branding_and_email",
		`{"email":{"host":"relay.example.org","port":587,"tls":"starttls","from":"noreply@example.org"},"send_test_email_to":"person@example.org"}`)
	if made["level"] != "access" {
		t.Fatalf("%v", made)
	}
	digest, target := j.pageOf(planID)
	if status, page := j.console(http.MethodPost, "/api/v2/console/plans/"+planID+"/confirm", map[string]string{"digest": digest, "typed_name": target}, true); status/100 != 2 {
		t.Fatalf("confirm: %d %v", status, page)
	}
	// This deployment has no mailer: the route answers that e-mail is not
	// available, the second step fails and the first stays.
	applied, _ := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if applied != nil && applied.StructuredContent["state"] == "applied" {
		t.Fatalf("the test message was sent with no mailer: %+v", applied)
	}
	if got := j.platformValue("email", "smtp_host"); got != `"relay.example.org"` {
		t.Fatalf("the settings were not kept: %s", got)
	}
	receipts := j.receipts(planID)
	if len(receipts) != 2 || strings.HasSuffix(receipts[1], "|") {
		t.Fatalf("receipts %v", receipts)
	}
}

// A person who holds the e-mail permission and nothing else (no configuration,
// no branding and no secrets permission) plans the relay and enters the login
// secret in the slot: the slot is gated by the permission of the step.
func TestAHolderOfTheEmailPermissionAloneFillsTheLoginSlot(t *testing.T) {
	const canary = "journey-email-only-secret-5d90c1-never-appears"
	j, vault := newEmailJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'email'`)
	j.exec(`DELETE FROM public.auth_core__role_permission WHERE permission <> $1`, adminaccess.PlatformEmailManage)
	j.settle()
	for _, other := range []string{adminaccess.PlatformConfigManage, adminaccess.ConfigurationSecretsSecretCreate} {
		if got := j.text(`SELECT count(*)::text FROM public.auth_core__role_permission WHERE permission = $1`, other); got != "0" {
			t.Fatalf("the person still holds %s", other)
		}
	}
	planID, made := j.plan("plan_branding_and_email",
		`{"email":{"host":"relay.example.org","port":587,"tls":"starttls","username":"mailer","from":"noreply@example.org","smtp_login":"enter_on_plan_page"}}`)
	if made["state"] != "pending_slots" {
		t.Fatalf("%v", made)
	}
	if status, page := j.console(http.MethodPut, "/api/v2/console/plans/"+planID+"/slots/0", map[string]string{"secret": canary}, true); status/100 != 2 {
		t.Fatalf("the slot of a holder of the e-mail permission alone: %d %v", status, page)
	}
	if vault.sealed() != "" {
		t.Fatal("the secret reached the e-mail vault before the plan was applied")
	}
	j.assertNoSecretInTheRecords(canary)
}
