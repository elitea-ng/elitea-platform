package api

// What a plan tool tells its client about people (ADR-0064 decision 7): the
// answer to the creation of a plan carries names and addresses only for a client
// that may be shown personal data, by the decision the read tools use. The page of
// the person keeps the open form.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

func diffText(t *testing.T, answer *callAnswer) string {
	t.Helper()
	encoded, err := json.Marshal(answer.StructuredContent["diff"])
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestTheAnswerToAnEmailPlanCarriesAddressesOnlyForAClientThatMayBeShownThem(t *testing.T) {
	const address = "personal-from-address@example.org"
	j, _ := newEmailJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'email'`)
	plan := func(token, host string) *callAnswer {
		t.Helper()
		answer, _ := j.callTool(token, "plan_branding_and_email",
			`{"email":{"host":"`+host+`","port":587,"tls":"starttls","from":"`+address+`"}}`)
		if answer == nil || answer.IsError {
			t.Fatalf("plan_branding_and_email: %+v", answer)
		}
		return answer
	}
	// The client holds the scope and the platform allows it: the open form.
	shown := plan(j.token, "relay-one.example.org")
	if !strings.Contains(diffText(t, shown), address) {
		t.Fatalf("a client that may be shown personal data got no address: %s", diffText(t, shown))
	}
	// The page of the person has it too.
	planID, _ := shown.StructuredContent["plan_id"].(string)
	if _, page := j.console(http.MethodGet, "/api/v2/console/plans/"+planID, nil, true); !strings.Contains(toJSON(t, page["diff"]), address) {
		t.Fatalf("the page of the person lost the address: %v", page["diff"])
	}
	// A later read of the plan by the same decision: open for this client, recorded
	// for one without the scope.
	if later, _ := j.callTool(j.token, "show_plan", `{"plan_id":"`+planID+`"}`); later == nil || !strings.Contains(diffText(t, later), address) {
		t.Fatalf("a later read by a client that may be shown personal data lost the address: %+v", later)
	}
	if later, _ := j.callTool(j.tokenWithoutPersonalData(), "show_plan", `{"plan_id":"`+planID+`"}`); later == nil || later.IsError || strings.Contains(diffText(t, later), address) {
		t.Fatalf("a later read without the scope carried the address: %+v", later)
	}
	// Without the scope: the recorded form.
	hidden := plan(j.tokenWithoutPersonalData(), "relay-two.example.org")
	if text := diffText(t, hidden); strings.Contains(text, address) || !strings.Contains(text, `"redacted":"personal"`) {
		t.Fatalf("a client without the personal data scope got the address: %s", text)
	}
	// With the scope and the setting off: the recorded form.
	j.allowPersonalDataForExternalClients(false)
	if later, _ := j.callTool(j.token, "show_plan", `{"plan_id":"`+planID+`"}`); later == nil || later.IsError || strings.Contains(diffText(t, later), address) {
		t.Fatalf("a later read with the setting off carried the address: %+v", later)
	}
	off := plan(j.token, "relay-three.example.org")
	if text := diffText(t, off); strings.Contains(text, address) || !strings.Contains(text, `"redacted":"personal"`) {
		t.Fatalf("the setting off still gave the address: %s", text)
	}
}

func toJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestThePlanOfPeopleNeedsThePersonalDataDecisionAndTellsNoMoreThanTheReadsDo(t *testing.T) {
	j := newJourney(t)
	alice := j.user("alice-personal@example.org")
	call := func(token, ref string) *callAnswer {
		t.Helper()
		answer, _ := j.callTool(token, "plan_user_lifecycle", `{"action":"suspend","users":[{"email":"`+ref+`"}]}`)
		if answer == nil {
			t.Fatal("no answer")
		}
		return answer
	}
	// With the scope and the setting on, the open form names the person.
	shown, _ := j.callTool(j.token, "plan_user_lifecycle", `{"action":"suspend","users":[{"user_id":"`+alice.String()+`"}]}`)
	if shown == nil || shown.IsError || !strings.Contains(diffText(t, shown), "alice-personal@example.org") {
		t.Fatalf("%+v", shown)
	}
	// Without the scope, a known and an unknown address get the same refusal, the
	// one of the read tools, and no plan is made.
	plansBefore := j.text(`SELECT count(*)::text FROM elitea_auth.admin_plans WHERE tool = 'plan_user_lifecycle'`)
	without := j.tokenWithoutPersonalData()
	known, unknown := call(without, "alice-personal@example.org"), call(without, "nobody-at-all@example.org")
	for _, answer := range []*callAnswer{known, unknown} {
		if !answer.IsError || answer.code() != string(faults.AdminMcpPersonalDataScopeMissing) {
			t.Fatalf("a client without the scope was not refused as the reads refuse it: %+v", answer)
		}
	}
	// Everything but the request id, which is different for every call.
	same := func(a *callAnswer) string {
		fields := map[string]any{}
		for key, value := range a.StructuredContent {
			if key != "request_id" {
				fields[key] = value
			}
		}
		return toJSON(t, fields)
	}
	if same(known) != same(unknown) {
		t.Fatalf("the answer tells a known address from an unknown one: %v / %v", known.StructuredContent, unknown.StructuredContent)
	}
	// With the scope and the setting off: the other refusal of the reads.
	j.allowPersonalDataForExternalClients(false)
	if answer := call(j.token, "alice-personal@example.org"); !answer.IsError || answer.code() != string(faults.AdminMcpPersonalDataExternalOff) {
		t.Fatalf("the setting off did not refuse: %+v", answer)
	}
	if j.text(`SELECT count(*)::text FROM elitea_auth.admin_plans WHERE tool = 'plan_user_lifecycle'`) != plansBefore {
		t.Fatal("a refused call made a plan")
	}
}
