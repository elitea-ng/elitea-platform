package adminmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// keyLike has the shape of a provider key and is none.
var keyLike = "sk-" + strings.Repeat("Ab1", 12)

// CI test V14: a string that looks like a secret is refused by every plan tool of
// the real catalogue, wherever it is in the arguments, before the tool runs.
func TestAKeyLikeArgumentIsRefusedByEveryPlanTool(t *testing.T) {
	catalogue := realCatalogue(t)
	writers := 0
	for _, name := range catalogue.names {
		tool, _ := catalogue.lookup(name)
		if !tool.Writes {
			continue
		}
		writers++
		for where, arguments := range map[string]string{
			"a field":        `{"plan_id":"` + keyLike + `"}`,
			"a nested value": `{"a":{"b":[1,{"c":"` + keyLike + `"}]}}`,
			"a key":          `{"` + keyLike + `":1}`,
			"inside a text":  `{"note":"use ` + keyLike + ` for it"}`,
		} {
			ran := false
			probe := tool
			probe.Run = func(context.Context, auth.User, json.RawMessage) (any, error) {
				ran = true
				return map[string]any{}, nil
			}
			cfg, seen := testConfig(t, probe)
			user := person("llm.read", "llm.write")
			cfg.Authenticator = fakeAuthenticator{user: user}
			probe.Scope, probe.AnyScope, probe.Opens = "", true, nil
			tools, err := NewTools(probe)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Tools = tools
			cfg.WritesEnabled = func(context.Context) bool { return true }
			body, headers := modern("tools/call", `"name":"`+tool.Name+`","arguments":`+arguments)
			headers["Mcp-Name"] = tool.Name
			response := post(cfg, seen, body, headers)
			out := structured(decodeBody(response.Body.Bytes()))
			if ran || response.Code != http.StatusOK || out["code"] != "CREDENTIALS_VIA_FORM" {
				t.Fatalf("%s, %s: ran %v, %d %s", tool.Name, where, ran, response.Code, response.Body)
			}
			rows, _ := json.Marshal(seen.events)
			signals, _ := json.Marshal(seen.refusals)
			for name, text := range map[string]string{"answer": response.Body.String(), "audit": string(rows), "signal": string(signals)} {
				if strings.Contains(text, keyLike) {
					t.Errorf("%s, %s: the value is in the %s", tool.Name, where, name)
				}
			}
			if len(seen.events) != 1 || len(seen.refusals) != 1 || seen.refusals[0].Kind != accesssignal.KindAgentAdminRefused ||
				seen.refusals[0].Reason != ReasonCredentialsViaForm {
				t.Fatalf("%s, %s: %d rows, signals %+v", tool.Name, where, len(seen.events), seen.refusals)
			}
		}
	}
	if writers == 0 {
		t.Fatal("the catalogue has no plan tool")
	}
}

// No plan tool asks for a secret: a slot is the only place for one.
func TestNoToolSchemaAsksForASecret(t *testing.T) {
	catalogue := realCatalogue(t)
	for _, name := range catalogue.names {
		tool, _ := catalogue.lookup(name)
		var schema any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		for _, property := range propertyNames(schema) {
			lower := strings.ToLower(property)
			if slices.ContainsFunc([]string{"secret", "password", "api_key", "apikey", "credential", "private_key"}, func(word string) bool {
				return strings.Contains(lower, word)
			}) {
				t.Errorf("%s has the input %q", tool.Name, property)
			}
		}
	}
}

func propertyNames(schema any) []string {
	var names []string
	switch v := schema.(type) {
	case map[string]any:
		if properties, ok := v["properties"].(map[string]any); ok {
			for name := range properties {
				names = append(names, name)
			}
		}
		for _, nested := range v {
			names = append(names, propertyNames(nested)...)
		}
	case []any:
		for _, nested := range v {
			names = append(names, propertyNames(nested)...)
		}
	}
	return names
}

func TestAKeyLikeAnswerOfAFormIsRefused(t *testing.T) {
	r := newApplyRig(t, dangerousPlan)
	r.send(Version20260728, `{"elicitation":{"form":{}}}`, "")
	got, body := r.send(Version20260728, `{"elicitation":{"form":{}}}`,
		answerWith("accept", `{"target_name":"example-1","reason_code":"other","reason":"`+keyLike+`"}`))
	if structured(got)["code"] != "CREDENTIALS_VIA_FORM" || slices.Contains(r.store.calls, "confirm") || strings.Contains(body, keyLike) {
		t.Fatalf("calls %v: %s", r.store.calls, body)
	}
}

func TestAPlanThatWaitsForASecretSendsThePersonToTheSlot(t *testing.T) {
	r := newApplyRig(t, slotPlan(plans.LevelDangerous))
	_, body := r.send(Version20260728, `{"elicitation":{"form":{},"url":{}}}`, "")
	if !strings.Contains(body, slotURL+"1") || slices.Contains(r.store.calls, "apply") {
		t.Fatalf("calls %v: %s", r.store.calls, body)
	}
	got, body := r.send(Version20250618, "", "")
	out := structured(got)
	list, _ := out["slots"].([]any)
	if out["status"] != "value_required" || len(list) != 2 || strings.Contains(body, `"value"`) {
		t.Fatalf("the link answer: %s", body)
	}
	second, _ := list[1].(map[string]any)
	if second["set"] != false || second["url"] != slotURL+"1" || second["label"] != "API key" {
		t.Fatalf("the open slot: %v", second)
	}
}
