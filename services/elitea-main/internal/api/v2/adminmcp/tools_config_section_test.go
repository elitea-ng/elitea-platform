package adminmcp

// plan_update_configuration_section (ADR-0064 decision 3; story M2.4, issue
// 3832), without a database, over the real section schemas and checks of the
// Configuration route. The same rules over the real router and PostgreSQL are in
// internal/api (admin_mcp_plan_config_postgres_integration_test.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// realConfigFacts answers the schema, the merge and the checks from the
// Configuration route's own functions, over stored values held in memory.
type realConfigFacts struct {
	stored map[string]map[string]any
	read   int
}

func newRealConfigFacts() *realConfigFacts {
	return &realConfigFacts{stored: map[string]map[string]any{}}
}

func (f *realConfigFacts) Section(id string) (ConfigSectionInfo, bool) {
	section, ok := admin.PlannedSection(id)
	if !ok {
		return ConfigSectionInfo{}, false
	}
	info := ConfigSectionInfo{ID: section.ID, Elsewhere: section.Elsewhere}
	for _, field := range section.Fields {
		info.Fields = append(info.Fields, ConfigField{Key: field.Key, Credential: field.Credential, Unavailable: field.Unavailable})
	}
	return info, true
}

func (f *realConfigFacts) Stored(_ context.Context, id string) (map[string]any, error) {
	f.read++
	out := map[string]any{}
	for key, value := range f.stored[id] {
		out[key] = value
	}
	return out, nil
}

func (f *realConfigFacts) Merged(id string, stored map[string]any) map[string]any {
	return admin.MergedSection(id, stored)
}

func (f *realConfigFacts) Check(id string, values, stored map[string]any) (int, string) {
	return admin.CheckSectionValues(id, values, stored)
}

type configRig struct {
	*writeRig
	cfg   ConfigDeps
	facts *realConfigFacts
}

func newConfigRig(t *testing.T) *configRig {
	t.Helper()
	r := &configRig{writeRig: newWriteRig(t), facts: newRealConfigFacts()}
	r.cfg = ConfigDeps{Runner: r.runner, Plans: r.maker, Facts: r.facts, Routes: r.caller, Writes: func(context.Context) bool { return r.writes }}
	return r
}

func (r *configRig) plan(t *testing.T, arguments string) (map[string]any, error) {
	t.Helper()
	return r.run(t, ConfigTools(r.cfg)[0], ConfigSectionDecl, arguments)
}

func (r *configRig) planned(t *testing.T, arguments string) plans.NewPlan {
	t.Helper()
	if _, err := r.plan(t, arguments); err != nil {
		t.Fatalf("%s: %v", arguments, err)
	}
	if len(r.maker.made) == 0 {
		t.Fatalf("%s: no plan", arguments)
	}
	return r.maker.made[len(r.maker.made)-1]
}

func (r *configRig) refusedFor(t *testing.T, arguments, argument string) {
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

func (r *configRig) step(t *testing.T, made plans.NewPlan) plans.Kind {
	t.Helper()
	return kindNamed(t, ConfigKinds(r.cfg), KindConfigSection)
}

const maintenanceOn = `{"section":"maintenance","values":{"maintenance_enabled":true}}`

// The sections of the declaration are the sections of the route: an entry of the
// declaration whose section the Configuration route does not know is a stale
// declaration, and a section of the route with no entry fails the table test.
func TestEveryDeclaredSectionIsASectionOfTheConfigurationRoute(t *testing.T) {
	seen := 0
	for _, entry := range ConfigSectionDecl.Entries {
		section, _, _ := strings.Cut(entry.Name, ":")
		if _, ok := admin.PlannedSection(section); !ok {
			t.Errorf("%s declares %s, which the route does not know", ToolPlanConfigSection, entry.Name)
		}
		seen++
	}
	if seen < 50 {
		t.Fatalf("only %d entries: the check ran over almost nothing", seen)
	}
}

// A step is made on exactly the entry of its section, and no section is judged
// by the entry of another or by a milder entry of its own: for every section of
// the table, the entry the tool picks for an unchanged value is the section's
// own, a section the table splits by a classifier it does not know is not
// offered, and the maintenance section goes by its classifier in both directions.
func TestAStepIsMadeOnExactlyTheEntryOfItsSection(t *testing.T) {
	table := adminaccess.ActionTable()
	checked := 0
	for _, entry := range table.Route(http.MethodPut, configRoute) {
		section := entry.Selector.Value
		picked, ok := SectionEntry(section, map[string]any{}, map[string]any{})
		entries := SectionEntries(section)
		switch {
		case len(entries) == 1:
			if !ok || picked.Key() != entry.Key() {
				t.Errorf("%s: picked %s", section, picked.Key())
			}
		case section == platformconfig.SectionMaintenance:
			if !ok || picked.Name != "maintenance:other" {
				t.Errorf("maintenance with no change: %q", picked.Name)
			}
		case section == platformconfig.SectionDefaultSecrets:
			if !ok || picked.Name != "default_secrets:other" {
				t.Errorf("default_secrets with no change: %q", picked.Name)
			}
		default:
			if ok {
				t.Errorf("%s has %d entries and a classifier the tool does not know, and it picked %s", section, len(entries), picked.Key())
			}
		}
		checked++
	}
	if checked < 50 {
		t.Fatalf("%d entries", checked)
	}
	on := map[string]any{platformconfig.KeyMaintenanceEnabled: true}
	off := map[string]any{platformconfig.KeyMaintenanceEnabled: false}
	for name, c := range map[string]struct {
		before, after map[string]any
		want          string
	}{
		"turned on":     {off, on, "maintenance:on"},
		"kept on":       {on, on, "maintenance:other"},
		"turned off":    {on, off, "maintenance:other"},
		"kept off":      {off, off, "maintenance:other"},
		"on from empty": {nil, on, "maintenance:on"},
	} {
		picked, ok := SectionEntry(platformconfig.SectionMaintenance, c.before, c.after)
		if !ok || picked.Name != c.want {
			t.Errorf("%s: %q, want %q", name, picked.Name, c.want)
		}
	}
}

// The requirement of allowed hosts goes by the same function as the route and
// the audit event: only a save that turns it from on to off is the dangerous
// entry, and turning it on is the ordinary one.
func TestTurningOffTheSecretHostRequirementIsTheDangerousEntry(t *testing.T) {
	on := map[string]any{platformconfig.KeyRequireSecretHosts: true}
	off := map[string]any{platformconfig.KeyRequireSecretHosts: false}
	for name, c := range map[string]struct {
		before, after map[string]any
		want          string
	}{
		"turned off":     {on, off, "default_secrets:off"},
		"turned on":      {off, on, "default_secrets:other"},
		"kept on":        {on, on, "default_secrets:other"},
		"kept off":       {off, off, "default_secrets:other"},
		"off from empty": {nil, off, "default_secrets:other"},
		"on from empty":  {nil, on, "default_secrets:other"},
	} {
		picked, ok := SectionEntry(platformconfig.SectionDefaultSecrets, c.before, c.after)
		if !ok || picked.Name != c.want {
			t.Errorf("%s: %q, want %q", name, picked.Name, c.want)
		}
	}
}

// A plan that turns the requirement off is dangerous and says so; one that
// turns it on, or changes the other setting of the section, is as it was.
func TestAPlanThatTurnsTheSecretHostRequirementOffIsDangerous(t *testing.T) {
	r := newConfigRig(t)
	r.facts.stored["default_secrets"] = map[string]any{platformconfig.KeyRequireSecretHosts: true}
	off := r.planned(t, `{"section":"default_secrets","values":{"require_secret_hosts":false}}`)
	if got := off.Steps[0].Entries[0].Name; got != "default_secrets:off" {
		t.Fatalf("the entry is %q", got)
	}
	if level, console := LevelOfSpecs(off.Steps); level != plans.LevelDangerous || console {
		t.Fatalf("%s %v", level, console)
	}
	if !strings.Contains(off.Summary, "turns off the requirement of allowed hosts") {
		t.Fatalf("the summary does not say so: %q", off.Summary)
	}
	r.facts.stored["default_secrets"] = map[string]any{platformconfig.KeyRequireSecretHosts: false}
	on := r.planned(t, `{"section":"default_secrets","values":{"require_secret_hosts":true}}`)
	if got := on.Steps[0].Entries[0].Name; got != "default_secrets:other" {
		t.Fatalf("turning it on is %q", got)
	}
	if level, _ := LevelOfSpecs(on.Steps); level != plans.LevelNone {
		t.Fatalf("turning it on is %s", level)
	}
	// The step never runs as a milder entry than it was planned as.
	r.facts.stored["default_secrets"] = map[string]any{platformconfig.KeyRequireSecretHosts: true}
	made := r.planned(t, `{"section":"default_secrets","values":{"require_secret_hosts":false}}`)
	r.facts.stored["default_secrets"] = map[string]any{platformconfig.KeyRequireSecretHosts: false}
	if _, err := r.step(t, made).Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params); err == nil {
		t.Fatal("a step planned as turning the requirement off ran as an ordinary save")
	}
	if len(r.caller.calls) != 0 {
		t.Fatal("the route was called")
	}
}

// The danger is the table's, by the same function the console uses: a plain
// section is not dangerous, turning maintenance on is, and a plan of it says so.
func TestAPlanOfAPlainSectionAndOfMaintenanceOnGetTheirOwnLevels(t *testing.T) {
	r := newConfigRig(t)
	plain := r.planned(t, `{"section":"markdown_images","values":{"mode":"open"}}`)
	if got := plain.Steps[0].Entries[0].Name; got != "markdown_images" {
		t.Fatalf("the entry is %q", got)
	}
	if level, console := LevelOfSpecs(plain.Steps); level != plans.LevelNone || console {
		t.Fatalf("%s %v", level, console)
	}

	r.facts.stored["maintenance"] = map[string]any{platformconfig.KeyMaintenanceEnabled: false}
	on := r.planned(t, maintenanceOn)
	if got := on.Steps[0].Entries[0].Name; got != "maintenance:on" {
		t.Fatalf("the entry is %q", got)
	}
	if level, console := LevelOfSpecs(on.Steps); level != plans.LevelDangerous || console {
		t.Fatalf("%s %v", level, console)
	}
	if !strings.Contains(on.Summary, "turns maintenance on") {
		t.Fatalf("the summary does not say so: %q", on.Summary)
	}
	// A save of the same section that does not turn it on is the ordinary entry.
	r.facts.stored["maintenance"] = map[string]any{platformconfig.KeyMaintenanceEnabled: true}
	other := r.planned(t, `{"section":"maintenance","values":{"maintenance_enabled":false}}`)
	if got := other.Steps[0].Entries[0].Name; got != "maintenance:other" {
		t.Fatalf("turning it off is %q", got)
	}
	if len(r.caller.calls) != 0 {
		t.Fatal("planning called a route")
	}
}

// What no tool changes is refused at plan and again at apply, and so is a
// section nothing could apply or a dedicated surface holds.
func TestTheSectionsNoToolChangesAreRefusedAtPlanAndAtApply(t *testing.T) {
	r := newConfigRig(t)
	// The call is refused: for these sections the admission of the first entry
	// refuses a client's scope (no scope opens them), and the tool's own refusal
	// answers where admission would pass (changeOf, asked directly).
	for _, section := range []string{"break_glass", "agentic_administration", "coding_clients"} {
		before := len(r.maker.made)
		if _, err := r.plan(t, `{"section":"`+section+`","values":{"enabled":true}}`); err == nil || len(r.maker.made) != before {
			t.Fatalf("%s: a plan was made or no refusal: %v", section, err)
		}
		_, err := r.cfg.changeOf(context.Background(), section, map[string]any{"enabled": true})
		var refused *ArgumentError
		if !errors.As(err, &refused) || refused.Argument != "section" {
			t.Fatalf("%s: the tool did not refuse it: %v", section, err)
		}
	}
	// A section a dedicated surface holds, and a section no one has.
	for _, section := range []string{"email", "auth", "native_clients", "no_such_section"} {
		_, err := r.cfg.changeOf(context.Background(), section, map[string]any{"enabled": true})
		var refused *ArgumentError
		if !errors.As(err, &refused) || refused.Argument != "section" {
			t.Fatalf("%s: %v", section, err)
		}
	}
	// At apply, a step that names one of them is refused before the route is asked.
	kind := kindNamed(t, ConfigKinds(r.cfg), KindConfigSection)
	for _, section := range []string{"break_glass", "agentic_administration"} {
		params := jsonOf(configParams{Section: section, Values: map[string]any{"enabled": true}, Outcome: section})
		_, err := kind.Run(context.Background(), steprunnerFacts(nil), params)
		var failure interface{ Code() faults.Code }
		if err == nil || errors.As(err, &failure) && failure.Code() == "" {
			t.Fatalf("%s: the step ran: %v", section, err)
		}
	}
	if len(r.caller.calls) != 0 {
		t.Fatal("a route was called")
	}
}

// A field that holds a credential is never set from a plan, and the refusal does
// not name the value.
func TestAFieldThatHoldsACredentialIsNeverSetFromAPlan(t *testing.T) {
	const secret = "sk-config-0123456789-must-never-appear"
	r := newConfigRig(t)
	checked := 0
	for _, entry := range ConfigSectionDecl.Entries {
		section, _, _ := strings.Cut(entry.Name, ":")
		info, ok := r.facts.Section(section)
		if !ok {
			continue
		}
		for _, field := range info.Fields {
			if !field.Credential {
				continue
			}
			checked++
			_, err := r.plan(t, `{"section":"`+section+`","values":{"`+field.Key+`":"`+secret+`"}}`)
			var refused *ArgumentError
			if !errors.As(err, &refused) || strings.Contains(err.Error(), secret) {
				t.Fatalf("%s.%s: %v", section, field.Key, err)
			}
		}
	}
	t.Logf("%d credential fields of the writable sections", checked)
	// A schema with a credential field, to prove the refusal without relying on
	// what the sections declare today.
	r.cfg.Facts = credentialFacts{realConfigFacts: r.facts}
	r.refusedFor(t, `{"section":"markdown_images","values":{"mode":"allowlist","api_token":"`+secret+`"}}`, "values")
	if len(r.maker.made) != 0 {
		t.Fatal("a plan was made")
	}
}

type credentialFacts struct{ *realConfigFacts }

func (f credentialFacts) Section(id string) (ConfigSectionInfo, bool) {
	info, ok := f.realConfigFacts.Section(id)
	info.Fields = append(info.Fields, ConfigField{Key: "api_token", Credential: true})
	return info, ok
}

func (f credentialFacts) Check(string, map[string]any, map[string]any) (int, string) { return 0, "" }

// What the route would refuse is refused while planning, and so is a key the
// schema does not declare or a change that changes nothing.
func TestPlanUpdateConfigurationSectionRefusesWhatTheRouteWouldRefuse(t *testing.T) {
	r := newConfigRig(t)
	r.refusedFor(t, `{"section":"markdown_images","values":{"no_such_key":1}}`, "values")
	r.refusedFor(t, `{"section":"markdown_images","values":{"mode":"no_such_mode"}}`, "values")
	r.refusedFor(t, `{"section":"markdown_images","values":{}}`, "values")
	r.refusedFor(t, `{"section":"Markdown Images","values":{"mode":"open"}}`, "section")
	r.refusedFor(t, `{"values":{"mode":"open"}}`, "section")
	// A value the section already holds is not a change.
	r.facts.stored["markdown_images"] = map[string]any{"mode": "open"}
	r.refusedFor(t, `{"section":"markdown_images","values":{"mode":"open"}}`, "values")
	// An unknown argument is refused as one.
	_, err := r.plan(t, `{"section":"markdown_images","values":{"mode":"open"},"console_only":false}`)
	var refused *ArgumentError
	if !errors.As(err, &refused) {
		t.Fatalf("%v", err)
	}
}

// The values of a section never reach a plan beyond what the plan changes, and
// the fields the plan does not name are not sent.
func TestOnlyTheChangedFieldsAreInThePlanAndInTheRoutesBody(t *testing.T) {
	r := newConfigRig(t)
	r.facts.stored["markdown_images"] = map[string]any{"mode": "open", "hosts": []any{"images.example.org"}}
	made := r.planned(t, `{"section":"markdown_images","values":{"mode":"open","hosts":["images.example.org","cdn.example.org"]}}`)
	if len(made.Diff) != 1 || made.Diff[0].Field != "section.markdown_images.hosts" {
		t.Fatalf("%+v", made.Diff)
	}
	var params configParams
	_ = json.Unmarshal(made.Steps[0].Params, &params)
	if len(params.Values) != 1 || params.Values["hosts"] == nil {
		t.Fatalf("%+v", params)
	}
	kind := r.step(t, made)
	if _, err := kind.Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params); err != nil {
		t.Fatal(err)
	}
	if len(r.caller.calls) != 1 {
		t.Fatalf("%d calls", len(r.caller.calls))
	}
	call := r.caller.calls[0]
	if call.Method != http.MethodPut || call.Route != configRoute || call.Path["plugin"] != "markdown_images" ||
		call.Reason.Code != adminaccess.ReasonMaintenance {
		t.Fatalf("%+v", call)
	}
	var body struct {
		Values map[string]any `json:"values"`
	}
	_ = json.Unmarshal(call.Body, &body)
	if len(body.Values) != 1 || body.Values["hosts"] == nil {
		t.Fatalf("the body is %s", call.Body)
	}
}

// The person must hold the permission of THE SECTION, not only one that opens
// the route: a person with the platform settings permission is refused a section
// of the agent governance, at plan.
func TestThePermissionOfTheSectionIsCheckedAtPlan(t *testing.T) {
	r := newConfigRig(t)
	r.resolution.Permissions = []string{adminaccess.PlatformConfigManage}
	r.planned(t, `{"section":"markdown_images","values":{"mode":"open"}}`)
	before := len(r.maker.made)
	_, err := r.plan(t, `{"section":"worker_egress","values":{"worker_egress_allowlist":["files.example.org"]}}`)
	if err == nil {
		t.Fatal("a person without agents.governance.manage planned a section of it")
	}
	var refusedArgument *ArgumentError
	if errors.As(err, &refusedArgument) {
		t.Fatalf("refused as an argument, not as a permission: %v", err)
	}
	if len(r.maker.made) != before {
		t.Fatal("a plan was made")
	}
	// Maintenance has a permission of its own.
	_, err = r.plan(t, maintenanceOn)
	if err == nil {
		t.Fatal("a person without platform.maintenance.manage planned maintenance")
	}
}

// The state hash covers the section as it is served, as parsed values: a change
// of a value, of a key the plan did not name, or of a default under it goes
// stale, and a different JSON text of the same values does not.
func TestASectionThatChangesBetweenPlanAndApplyIsStale(t *testing.T) {
	r := newConfigRig(t)
	r.facts.stored["markdown_images"] = map[string]any{"mode": "allowlist"}
	made := r.planned(t, `{"section":"markdown_images","values":{"mode":"open"}}`)
	kind := r.step(t, made)
	at := stateOf(t, pinnedKind(kind), made.Steps[0].Params)
	if now := stateOf(t, kind, made.Steps[0].Params); now != at {
		t.Fatal("the section did not change and the state did")
	}
	r.facts.stored["markdown_images"] = map[string]any{"mode": "open"}
	if now := stateOf(t, kind, made.Steps[0].Params); now == at {
		t.Fatal("a changed value is not stale")
	}
	r.facts.stored["markdown_images"] = map[string]any{"mode": "allowlist", "hosts": []any{"x.example.org"}}
	if now := stateOf(t, kind, made.Steps[0].Params); now == at {
		t.Fatal("a changed key the plan does not name is not stale")
	}
}

// pinnedKind is the kind as the plan store reads it while a plan is made.
func pinnedKind(kind plans.Kind) plans.Kind {
	state := kind.State
	kind.State = func(ctx context.Context, raw json.RawMessage) (string, error) { return state(pinned(ctx), raw) }
	return kind
}

// A step is decided again when it runs: a stored maintenance that is on now makes
// the planned "turn on" an ordinary save, and the step never runs as a milder
// entry than it was planned as.
func TestAStepIsNeverRunAsAnotherEntryThanItWasPlannedAs(t *testing.T) {
	r := newConfigRig(t)
	r.facts.stored["maintenance"] = map[string]any{platformconfig.KeyMaintenanceEnabled: false}
	made := r.planned(t, maintenanceOn)
	r.facts.stored["maintenance"] = map[string]any{platformconfig.KeyMaintenanceEnabled: true}
	kind := r.step(t, made)
	_, err := kind.Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params)
	if err == nil {
		t.Fatal("the step ran")
	}
	if len(r.caller.calls) != 0 {
		t.Fatal("the route was called")
	}
	// The other direction: planned as ordinary, now it turns maintenance on.
	r.facts.stored["maintenance"] = map[string]any{platformconfig.KeyMaintenanceEnabled: true}
	ordinary := r.planned(t, `{"section":"maintenance","values":{"maintenance_enabled":false}}`)
	r.facts.stored["maintenance"] = map[string]any{platformconfig.KeyMaintenanceEnabled: false}
	changed := jsonOf(configParams{Section: "maintenance", Values: map[string]any{platformconfig.KeyMaintenanceEnabled: true}, Outcome: "maintenance:other"})
	if _, err := r.step(t, ordinary).Run(context.Background(), steprunnerFacts(nil), changed); err == nil {
		t.Fatal("a step planned as ordinary ran as maintenance turned on")
	}
	if len(r.caller.calls) != 0 {
		t.Fatal("the route was called")
	}
}

// Nothing is written while planning, and a plan with writes off is refused.
func TestPlanUpdateConfigurationSectionWritesNothingAndNeedsWritesOn(t *testing.T) {
	r := newConfigRig(t)
	r.planned(t, `{"section":"markdown_images","values":{"mode":"open"}}`)
	if len(r.caller.calls) != 0 {
		t.Fatal("planning called a route")
	}
	r.writes = false
	before := len(r.maker.made)
	if _, err := r.plan(t, `{"section":"markdown_images","values":{"mode":"open"}}`); err == nil || len(r.maker.made) != before {
		t.Fatalf("writes are off and the plan went on: %v", err)
	}
}

// A plan of a section is as dangerous as the table says, and a client cannot
// apply a dangerous one without the person's confirmation.
func TestAClientCannotApplyAMaintenancePlanWithoutTheConfirmation(t *testing.T) {
	r := newConfigRig(t)
	r.facts.stored["maintenance"] = map[string]any{platformconfig.KeyMaintenanceEnabled: false}
	made := r.planned(t, maintenanceOn)
	out, calls := r.applyFromClient(t, r.planOf(made), ConfigSectionDecl)
	if out["status"] != "confirmation_required" || slices.Contains(calls, "apply") {
		t.Fatalf("%v %v", out, calls)
	}
}

// The check of the input itself, apart from the check that the plan changes
// something: an empty values object is refused by the parser, so removing that
// check fails this test (the plan test above would still pass, since a plan that
// changes nothing is refused later on its own).
func TestTheParserRefusesAnEmptyOrAnOversizedValuesObject(t *testing.T) {
	for _, arguments := range []string{
		`{"section":"markdown_images","values":{}}`,
		`{"section":"markdown_images"}`,
	} {
		_, err := parseConfigInput(json.RawMessage(arguments))
		var refused *ArgumentError
		if !errors.As(err, &refused) || refused.Argument != "values" {
			t.Fatalf("%s: %v", arguments, err)
		}
	}
	many := map[string]any{}
	for i := 0; i <= maxConfigValues; i++ {
		many[fmt.Sprintf("k%d", i)] = i
	}
	encoded, _ := json.Marshal(map[string]any{"section": "markdown_images", "values": many})
	if _, err := parseConfigInput(encoded); err == nil {
		t.Fatal("an oversized values object was accepted")
	}
	if _, err := parseConfigInput(json.RawMessage(`{"section":"markdown_images","values":{"mode":"open"}}`)); err != nil {
		t.Fatalf("a valid input was refused: %v", err)
	}
}
