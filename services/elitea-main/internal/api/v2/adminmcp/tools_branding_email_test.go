package adminmcp

// plan_branding_and_email (ADR-0064 decision 3; story M2.5, issue 3833), without
// a database. The same rules over the real router and PostgreSQL are in
// internal/api (admin_mcp_plan_branding_email_postgres_integration_test.go).

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/emailsettings"
)

type fakeEmailFacts struct {
	res   emailsettings.Resolution
	ready bool
	reads int
}

func (f *fakeEmailFacts) Resolution(context.Context) (emailsettings.Resolution, bool) {
	f.reads++
	return f.res, f.ready
}

// emailResolution is a resolution the way the resolver makes one: the stored
// layer over an empty environment.
func emailResolution(stored emailsettings.Settings, passwordSource string) emailsettings.Resolution {
	return emailsettings.Resolution{
		Stored: stored, Effective: stored, PasswordSet: passwordSource != emailsettings.SourceUnset, PasswordSource: passwordSource,
	}
}

type brandingRig struct {
	*writeRig
	deps   BrandingEmailDeps
	config *realConfigFacts
	email  *fakeEmailFacts
}

func newBrandingRig(t *testing.T) *brandingRig {
	t.Helper()
	r := &brandingRig{writeRig: newWriteRig(t), config: newRealConfigFacts(), email: &fakeEmailFacts{ready: true, res: emailResolution(emailsettings.Settings{}, emailsettings.SourceUnset)}}
	r.deps = BrandingEmailDeps{
		Runner: r.runner, Plans: r.maker, Config: r.config, Email: r.email, Routes: r.caller,
		Writes: func(context.Context) bool { return r.writes },
	}
	return r
}

func (r *brandingRig) plan(t *testing.T, arguments string) (map[string]any, error) {
	t.Helper()
	return r.run(t, BrandingEmailTools(r.deps)[0], BrandingEmailDecl, arguments)
}

func (r *brandingRig) planned(t *testing.T, arguments string) plans.NewPlan {
	t.Helper()
	if _, err := r.plan(t, arguments); err != nil {
		t.Fatalf("%s: %v", arguments, err)
	}
	if len(r.maker.made) == 0 {
		t.Fatalf("%s: no plan", arguments)
	}
	return r.maker.made[len(r.maker.made)-1]
}

func (r *brandingRig) refusedFor(t *testing.T, arguments, argument string) {
	t.Helper()
	before := len(r.maker.made)
	_, err := r.plan(t, arguments)
	var refused *ArgumentError
	if !errors.As(err, &refused) || refused.Argument != argument {
		t.Fatalf("%s: got %v, want the argument %q", arguments, err, argument)
	}
	if len(r.maker.made) != before {
		t.Fatalf("%s: a plan was made", arguments)
	}
}

func (r *brandingRig) kind(t *testing.T, name string) plans.Kind {
	t.Helper()
	return kindNamed(t, BrandingEmailKinds(r.deps), name)
}

const relayChange = `{"email":{"host":"smtp.example.org","port":587,"tls":"starttls","from":"noreply@example.org"}}`

// A branding save changes the fields it names, on the ordinary entry, and sends
// only those fields.
func TestABrandingSaveIsAnOrdinaryPlanOfTheFieldsItNames(t *testing.T) {
	r := newBrandingRig(t)
	r.config.stored["branding"] = map[string]any{"product_name": "Old name"}
	made := r.planned(t, `{"branding":{"values":{"product_name":"New name","product_tagline":"A tagline"}}}`)
	if level, console := LevelOfSpecs(made.Steps); level != plans.LevelNone || console || len(made.Steps) != 1 {
		t.Fatalf("%s %v %d", level, console, len(made.Steps))
	}
	if entry := made.Steps[0].Entries[0]; entry.Method != http.MethodPut || entry.Pattern != brandingRoute {
		t.Fatalf("%+v", entry)
	}
	if len(made.Diff) != 2 || made.Diff[0].Field != "branding.product_name" {
		t.Fatalf("%+v", made.Diff)
	}
	if _, err := r.kind(t, KindBrandingSave).Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params); err != nil {
		t.Fatal(err)
	}
	call := r.caller.calls[0]
	var body struct {
		Values map[string]any `json:"values"`
	}
	_ = json.Unmarshal(call.Body, &body)
	if call.Method != http.MethodPut || call.Route != brandingRoute || len(body.Values) != 2 {
		t.Fatalf("%+v %s", call, call.Body)
	}
	// What the route's checks refuse is refused while planning; so is a key that is
	// not a branding field, and a value that changes nothing.
	r.refusedFor(t, `{"branding":{"values":{"hue":"not a colour"}}}`, "branding.values")
	r.refusedFor(t, `{"branding":{"values":{"no_such_key":1}}}`, "branding.values")
	r.refusedFor(t, `{"branding":{"values":{"product_name":"Old name"}}}`, "branding.values")
	r.refusedFor(t, `{"branding":{"values":{"product_name":"x"},"reset":true}}`, "branding")
	r.refusedFor(t, `{"branding":{}}`, "branding")
	r.refusedFor(t, `{}`, "branding")
}

// A reset deletes every stored field, so it is dangerous: a client cannot apply
// it before the person confirms, and the plan lists what goes.
func TestAResetOfTheBrandingIsDangerousAndListsWhatGoes(t *testing.T) {
	r := newBrandingRig(t)
	r.refusedFor(t, `{"branding":{"reset":true}}`, "branding.reset")
	r.config.stored["branding"] = map[string]any{"product_name": "Name", "hue": "#112233"}
	made := r.planned(t, `{"branding":{"reset":true}}`)
	if level, _ := LevelOfSpecs(made.Steps); level != plans.LevelDangerous {
		t.Fatalf("%s", level)
	}
	if entry := made.Steps[0].Entries[0]; entry.Method != http.MethodDelete || entry.Pattern != brandingRoute {
		t.Fatalf("%+v", entry)
	}
	if len(made.Diff) != 2 || string(made.Diff[0].After) != "null" {
		t.Fatalf("%+v", made.Diff)
	}
	out, calls := r.applyFromClient(t, r.planOf(made), BrandingEmailDecl)
	if out["status"] != "confirmation_required" || len(calls) != 0 && calls[len(calls)-1] == "apply" {
		t.Fatalf("%v %v", out, calls)
	}
	// The state hash is the stored fields: a field that arrives after the plan
	// makes it stale.
	kind := r.kind(t, KindBrandingReset)
	at := stateOf(t, pinnedKind(kind), made.Steps[0].Params)
	if stateOf(t, kind, made.Steps[0].Params) != at {
		t.Fatal("nothing changed and the state did")
	}
	r.config.stored["branding"]["product_tagline"] = "new"
	if stateOf(t, kind, made.Steps[0].Params) == at {
		t.Fatal("a field stored after the plan is not stale")
	}
}

// The relay is an outside endpoint: a plan that changes the e-mail settings is
// confirmed by the person whatever it changes, and a client cannot apply it.
func TestAnEmailPlanIsAlwaysConfirmedByThePerson(t *testing.T) {
	r := newBrandingRig(t)
	for name, arguments := range map[string]string{
		"the relay":        relayChange,
		"only the sender":  `{"email":{"from":"noreply@example.org"}}`,
		"only the address": `{"email":{"public_base_url":"https://app.example.org"}}`,
	} {
		made := r.planned(t, arguments)
		step := made.Steps[0]
		if !step.GrantsAccess {
			t.Errorf("%s: the step does not grant access", name)
		}
		if level, _ := LevelOfSpecs(made.Steps); level != plans.LevelAccess {
			t.Errorf("%s: level %s", name, level)
		}
		out, calls := r.applyFromClient(t, r.planOf(made), BrandingEmailDecl)
		if out["status"] != "confirmation_required" || len(calls) != 0 && calls[len(calls)-1] == "apply" {
			t.Errorf("%s: %v %v", name, out, calls)
		}
	}
}

// The login secret is never an argument, a diff, a summary or a parameter of a
// step: the plan says one is to be entered, and the slot carries it.
func TestTheLoginSecretNeverEntersAPlan(t *testing.T) {
	const canary = "smtp-secret-9f3a1c-must-never-appear"
	r := newBrandingRig(t)
	for _, name := range []string{"password", "smtp_password", "secret", "login_secret"} {
		_, err := r.plan(t, `{"email":{"host":"smtp.example.org","username":"mailer","`+name+`":"`+canary+`"}}`)
		var refused *ArgumentError
		if !errors.As(err, &refused) || strings.Contains(err.Error(), canary) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	made := r.planned(t, `{"email":{"host":"smtp.example.org","port":587,"tls":"starttls","username":"mailer","from":"noreply@example.org","smtp_login":"enter_on_plan_page"}}`)
	step := made.Steps[0]
	if !step.Slot {
		t.Fatal("the step has no slot for the login secret")
	}
	text := string(made.Steps[0].Params) + made.Summary + string(jsonOf(made.Diff))
	if strings.Contains(text, canary) || strings.Contains(strings.ToLower(text), "password") {
		t.Fatalf("a plan carries the secret or a field of it: %s", text)
	}
	// The step sends the value from the slot in the route's body, and nowhere else.
	value, err := slots.NewValue(canary)
	if err != nil {
		t.Fatal(err)
	}
	kind := r.kind(t, KindEmailSettings)
	result, err := kind.RunSlot(context.Background(), steprunnerFacts(nil), made.Steps[0].Params, &value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(jsonString(result), canary) {
		t.Fatalf("the result carries the secret: %+v", result)
	}
	call := r.caller.calls[0]
	var body map[string]any
	_ = json.Unmarshal(call.Body, &body)
	if call.Route != emailRoute || call.Method != http.MethodPut || body["password"] != canary || body["host"] != "smtp.example.org" {
		t.Fatalf("%+v %s", call, call.Body)
	}
	// Without the value the step does not run.
	r.caller.calls = nil
	if _, err := kind.RunSlot(context.Background(), steprunnerFacts(nil), made.Steps[0].Params, nil); err == nil || len(r.caller.calls) != 0 {
		t.Fatalf("a step without its value ran: %v", err)
	}
}

func jsonString(value any) string { return string(jsonOf(value)) }

// A kept secret is not in the body, a cleared one is the empty text.
func TestAKeptOrClearedLoginSecretIsNotTheStepsToSend(t *testing.T) {
	r := newBrandingRig(t)
	r.email.res = emailResolution(emailsettings.Settings{Host: "smtp.example.org", Port: 587, TLS: "starttls", Username: "mailer", From: "a@example.org"}, emailsettings.SourceDatabase)
	kept := r.planned(t, `{"email":{"from":"b@example.org"}}`)
	if kept.Steps[0].Slot {
		t.Fatal("a kept secret has a slot")
	}
	if _, err := r.kind(t, KindEmailSettings).RunSlot(context.Background(), steprunnerFacts(nil), kept.Steps[0].Params, nil); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(r.caller.calls[0].Body, &body)
	if _, present := body["password"]; present || body["from"] != "b@example.org" || body["username"] != "mailer" {
		t.Fatalf("%s", r.caller.calls[0].Body)
	}
	cleared := r.planned(t, `{"email":{"username":"","smtp_login":"clear"}}`)
	if _, err := r.kind(t, KindEmailSettings).RunSlot(context.Background(), steprunnerFacts(nil), cleared.Steps[0].Params, nil); err != nil {
		t.Fatal(err)
	}
	body = nil
	_ = json.Unmarshal(r.caller.calls[1].Body, &body)
	if value, present := body["password"]; !present || value != "" {
		t.Fatalf("%s", r.caller.calls[1].Body)
	}
}

// A kept login secret does not follow the relay to a new host, port or TLS mode:
// the plan is refused by the function the save route asks, and entering the
// secret again is the way through.
func TestAKeptLoginSecretDoesNotFollowTheRelay(t *testing.T) {
	r := newBrandingRig(t)
	r.email.res = emailResolution(emailsettings.Settings{Host: "smtp.example.org", Port: 587, TLS: "starttls", Username: "mailer", From: "a@example.org"}, emailsettings.SourceDatabase)
	r.refusedFor(t, `{"email":{"host":"relay.example.net"}}`, "email.smtp_login")
	r.refusedFor(t, `{"email":{"port":2525}}`, "email.smtp_login")
	r.refusedFor(t, `{"email":{"tls":"none"}}`, "email.smtp_login")
	r.refusedFor(t, `{"email":{"host":"relay.example.net","smtp_login":"keep"}}`, "email.smtp_login")
	moved := r.planned(t, `{"email":{"host":"relay.example.net","smtp_login":"enter_on_plan_page"}}`)
	if !moved.Steps[0].Slot {
		t.Fatal("no slot")
	}
	// A move to the host the environment already supplies is no move.
	r.email.res.Environment = emailsettings.Settings{Host: "relay.example.net", Port: 587, TLS: "starttls"}
	r.email.res.Effective.Host = "smtp.example.org"
	r.planned(t, `{"email":{"host":"relay.example.net","smtp_login":"clear","username":""}}`)
}

// A user name goes with a login secret, and a secret with a user name.
func TestAUserNameAndALoginSecretGoTogether(t *testing.T) {
	r := newBrandingRig(t)
	r.refusedFor(t, `{"email":{"host":"smtp.example.org","username":"mailer"}}`, "email.smtp_login")
	r.refusedFor(t, `{"email":{"host":"smtp.example.org","smtp_login":"enter_on_plan_page"}}`, "email.username")
	r.refusedFor(t, `{"email":{"host":"smtp.example.org","smtp_login":"clear"}}`, "email.smtp_login")
	r.planned(t, `{"email":{"host":"smtp.example.org","username":"mailer","smtp_login":"enter_on_plan_page"}}`)
	r.planned(t, `{"email":{"host":"smtp.example.org"}}`)
}

// The values of the e-mail settings are the route's: a refusal names the field.
func TestEmailValuesAreCheckedByTheStoresOwnRules(t *testing.T) {
	r := newBrandingRig(t)
	r.refusedFor(t, `{"email":{"from":"not an address"}}`, "email.from")
	r.refusedFor(t, `{"email":{"reply_to":"nope"}}`, "email.reply_to")
	if _, err := r.plan(t, `{"email":{"port":70000}}`); err == nil || len(r.maker.made) != 0 {
		t.Fatalf("a port the schema refuses: %v", err)
	}
	r.refusedFor(t, `{"email":{"public_base_url":"ftp://example.org"}}`, "email.public_base_url")
	if _, err := r.plan(t, `{"email":{"tls":"always"}}`); err == nil || len(r.maker.made) != 0 {
		t.Fatalf("a TLS mode the schema refuses: %v", err)
	}
	r.refusedFor(t, `{"email":{"host":"smtp.example.org","smtp_login":"yes"}}`, "email.smtp_login")
	// Nothing to change is no plan.
	r.email.res = emailResolution(emailsettings.Settings{Host: "smtp.example.org"}, emailsettings.SourceUnset)
	r.refusedFor(t, `{"email":{"host":"smtp.example.org"}}`, "email")
	// A deployment without the store or the vault has no plan to make.
	r.email.ready = false
	r.refusedFor(t, relayChange, "email")
}

// Addresses and the user name are personal data: they are not in the open plan.
func TestAddressesOfTheEmailPlanAreMarkedPersonal(t *testing.T) {
	r := newBrandingRig(t)
	made := r.planned(t, `{"email":{"host":"smtp.example.org","username":"mailer","smtp_login":"enter_on_plan_page","from":"noreply@example.org","reply_to":"help@example.org"},"send_test_email_to":"person@example.org"}`)
	personal := map[string]bool{}
	for _, field := range made.Diff {
		if field.Redaction == plans.RedactPersonal {
			personal[field.Field] = true
		}
		if field.Field == "email.host" && field.Redaction != "" {
			t.Errorf("the relay host is not personal data: %+v", field)
		}
	}
	for _, name := range []string{"email.username", "email.from", "email.reply_to", "email.test_message_to"} {
		if !personal[name] {
			t.Errorf("%s is not marked personal: %+v", name, made.Diff)
		}
	}
}

// The test message is a step of its own, after the settings, only when the plan
// names an address, and never without a change of the settings.
func TestTheTestMessageIsAnOptionalLastStep(t *testing.T) {
	r := newBrandingRig(t)
	if made := r.planned(t, relayChange); len(made.Steps) != 1 {
		t.Fatalf("%d steps without an address", len(made.Steps))
	}
	made := r.planned(t, `{"email":{"host":"smtp.example.org"},"send_test_email_to":"person@example.org"}`)
	if len(made.Steps) != 2 || made.Steps[0].Kind != KindEmailSettings || made.Steps[1].Kind != KindEmailTest {
		t.Fatalf("%+v", made.Steps)
	}
	if entry := made.Steps[1].Entries[0]; entry.Method != http.MethodPost || entry.Pattern != emailTestRoute {
		t.Fatalf("%+v", entry)
	}
	if _, err := r.kind(t, KindEmailTest).Run(context.Background(), steprunnerFacts(nil), made.Steps[1].Params); err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	_ = json.Unmarshal(r.caller.calls[0].Body, &body)
	if r.caller.calls[0].Route != emailTestRoute || body["to"] != "person@example.org" {
		t.Fatalf("%+v", r.caller.calls[0])
	}
	r.refusedFor(t, `{"branding":{"values":{"product_name":"x"}},"send_test_email_to":"person@example.org"}`, "send_test_email_to")
	r.refusedFor(t, `{"email":{"host":"smtp.example.org"},"send_test_email_to":"Person <person@example.org>"}`, "send_test_email_to")
	r.refusedFor(t, `{"email":{"host":"smtp.example.org"},"send_test_email_to":"not an address"}`, "send_test_email_to")
}

// Planning never dials: a relay that listens on a local port sees no connection,
// the route is not called and the facts are only read.
func TestPlanningMakesNoOutboundConnection(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no local listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan struct{}, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			_ = conn.Close()
		}
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	r := newBrandingRig(t)
	arguments := `{"email":{"host":"` + host + `","port":` + port + `,"tls":"none"},"send_test_email_to":"person@example.org"}`
	r.planned(t, arguments)
	select {
	case <-accepted:
		t.Fatal("planning connected to the relay")
	case <-time.After(300 * time.Millisecond):
	}
	if len(r.caller.calls) != 0 {
		t.Fatal("planning called a route")
	}
}

// The permission of each part is the permission of its own entry: a holder of
// the e-mail permission alone plans the relay, and is refused the branding; a
// holder of the branding permission alone is refused the relay.
func TestEachPartNeedsThePermissionOfItsOwnEntry(t *testing.T) {
	r := newBrandingRig(t)
	r.resolution.Permissions = []string{adminaccess.PlatformEmailManage}
	r.planned(t, `{"email":{"host":"smtp.example.org"}}`)
	before := len(r.maker.made)
	if _, err := r.plan(t, `{"email":{"host":"smtp.example.org"},"branding":{"values":{"product_name":"x"}}}`); err == nil || len(r.maker.made) != before {
		t.Fatalf("the branding part was planned without its permission: %v", err)
	}
	r.resolution.Permissions = []string{adminaccess.ConfigurationBranding}
	before = len(r.maker.made)
	if _, err := r.plan(t, `{"branding":{"values":{"product_name":"x"}},"email":{"host":"smtp.example.org"}}`); err == nil || len(r.maker.made) != before {
		t.Fatalf("the e-mail part was planned without its permission: %v", err)
	}
	r.planned(t, `{"branding":{"values":{"product_name":"x"}}}`)
}

// The state hash of the e-mail step covers the stored layers and where a login
// secret is in force, never the secret: a change after the plan makes it stale.
func TestAnEmailPlanIsStaleWhenTheSettingsChangeAfterIt(t *testing.T) {
	r := newBrandingRig(t)
	made := r.planned(t, relayChange)
	kind := r.kind(t, KindEmailSettings)
	at := stateOf(t, pinnedKind(kind), made.Steps[0].Params)
	if stateOf(t, kind, made.Steps[0].Params) != at {
		t.Fatal("nothing changed and the state did")
	}
	r.email.res = emailResolution(emailsettings.Settings{Host: "other.example.org"}, emailsettings.SourceUnset)
	if stateOf(t, kind, made.Steps[0].Params) == at {
		t.Fatal("a changed stored layer is not stale")
	}
	r.email.res = emailResolution(emailsettings.Settings{}, emailsettings.SourceDatabase)
	if stateOf(t, kind, made.Steps[0].Params) == at {
		t.Fatal("a login secret that appeared is not stale")
	}
}

// Nothing is written while planning, and a plan with writes off is refused.
func TestPlanBrandingAndEmailWritesNothingAndNeedsWritesOn(t *testing.T) {
	r := newBrandingRig(t)
	r.planned(t, relayChange)
	r.planned(t, `{"branding":{"values":{"product_name":"x"}}}`)
	if len(r.caller.calls) != 0 {
		t.Fatal("planning called a route")
	}
	r.writes = false
	before := len(r.maker.made)
	if _, err := r.plan(t, relayChange); err == nil || len(r.maker.made) != before {
		t.Fatalf("writes are off and the plan went on: %v", err)
	}
}

// The branding is planned by this tool; the section tool refuses it.
func TestTheSectionToolLeavesTheBrandingToThisOne(t *testing.T) {
	r := newConfigRig(t)
	r.refusedFor(t, `{"section":"branding","values":{"product_name":"x"}}`, "section")
}
