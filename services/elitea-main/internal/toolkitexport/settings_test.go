package toolkitexport

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const marker = "marker-value"

var declared = map[string]any{
	"project":    map[string]any{"type": "string"},
	"limit":      map[string]any{"type": "integer"},
	"url":        map[string]any{"type": "string"},
	"spec":       map[string]any{"type": "string"},
	"passcode":   map[string]any{"anyOf": []any{map[string]any{"type": "string", "format": "password"}, map[string]any{"type": "null"}}},
	"headers":    map[string]any{"type": "object"},
	"connection": map[string]any{"type": "object", "properties": map[string]any{"host": map[string]any{"type": "string"}, "pin": map[string]any{"secret": true}}},
	"scopes":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
	"dsn":        map[string]any{"type": "string"},
	"pairs": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
		"name": map[string]any{"type": "string"}, "value": map[string]any{"type": "string"}}}},
	"custom_headers": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
		"name": map[string]any{"type": "string"}, "value": map[string]any{"type": "string"}}}},
	"secretkey":  map[string]any{"type": "string"},
	"max_tokens": map[string]any{"type": "string"},
}

func TestSettingsKeepsDeclaredValues(t *testing.T) {
	settings := map[string]any{
		"project": "alpha", "limit": 5.0, "url": "https://jira.example.test/browse/PROJ-2024?view=all",
		"headers":                    map[string]any{"X-Ref": "Bearer {{secret.mine}}", "X-Empty": ""},
		"connection":                 map[string]any{"host": "db.example.test"},
		"scopes":                     []any{"read", "write"},
		"selected_tools":             []any{"get_issue"},
		"jira_configuration":         map[string]any{"elitea_title": "team jira", "private": true, "configuration_uuid": "cfg-1"},
		"pairs":                      []any{map[string]any{"name": "color", "value": "blue"}},
		"max_tokens":                 "32000",
		"enabled_undeclared":         true,
		"available_mcp_tool_schemas": map[string]any{"login": map[string]any{"properties": map[string]any{"token": map[string]any{"type": "string"}}}},
	}
	if got := Settings(settings, declared); !reflect.DeepEqual(got, settings) {
		t.Fatalf("Settings = %v\nwant the input unchanged %v", got, settings)
	}
}

func TestSettingsWithholdsWhatNoSchemaServes(t *testing.T) {
	cases := map[string]map[string]any{
		"schema secret":               {"passcode": marker},
		"secret name":                 {"api_key": marker},
		"number under a secret name":  {"api_token": 424242.0},
		"declared secret name":        {"dsn": marker},
		"undeclared text":             {"something": marker},
		"undeclared number":           {"something": 424242.0},
		"undeclared nested":           {"something": map[string]any{"deep": []any{map[string]any{"x": marker}}}},
		"header":                      {"headers": map[string]any{"X-Anything": marker}},
		"template with typed text":    {"headers": map[string]any{"X-Anything": marker + "{{secret.mine}}"}},
		"nested schema secret":        {"connection": map[string]any{"pin": marker}},
		"undeclared nested field":     {"connection": map[string]any{"other": marker}},
		"list under a secret name":    {"credentials": []any{marker}},
		"configuration data":          {"jira_configuration": map[string]any{"elitea_title": "t", "anything": marker}},
		"url user part":               {"url": "https://user:" + marker + "@example.test"},
		"url user only":               {"url": "https://" + marker + "@example.test"},
		"url query":                   {"url": "https://example.test/x?api_key=" + marker},
		"url path key":                {"url": "https://example.test/s/a1b2c3d4e5f6a7b8c9d0" + marker},
		"url user part in a document": {"spec": "openapi: 3.0.0\nservers:\n  - url: https://user:" + marker + "@example.test\n"},
		"assignment":                  {"project": "Server=db;Password=" + marker},
		"list entry":                  {"scopes": []any{"https://user:" + marker + "@example.test"}},
		"tool description":            {"available_mcp_tools": []any{map[string]any{"description": "https://user:" + marker + "@example.test"}}},
	}
	for name, text := range map[string]string{
		"env file":            "HOST=x\nAPI_KEY=" + marker + "\n",
		"document assignment": "auth:\n  client_secret: s3cr3t" + marker + "\n",
		"json assignment":     `{"api_key":"` + marker + `"}`,
		"basic value":         "Basic YWRtaW46bWFya2VyLXZhbHVl " + marker,
		"bearer value":        "Bearer ab12-" + marker,
		"hook address":        "https://hooks.example.test/webhook/8f2b3c4d-1111-2222-3333-" + marker,
		"short parameter":     "https://example.test/x?pass=" + marker,
	} {
		cases[name] = map[string]any{"project": text}
	}
	declared["options"] = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
	cases["key of an open map"] = map[string]any{"options": map[string]any{"mode": marker}}
	cases["one word name"] = map[string]any{"secretkey": marker}
	cases["header pair"] = map[string]any{"custom_headers": []any{map[string]any{"name": "X-Any", "value": marker}}}
	cases["named pair"] = map[string]any{"pairs": []any{map[string]any{"name": "X-Api-Key", "value": marker}}}
	for name, settings := range cases {
		t.Run(name, func(t *testing.T) {
			out, err := json.Marshal(Settings(settings, declared))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), marker) || strings.Contains(string(out), "424242") {
				t.Fatalf("the value went out: %s", out)
			}
			if !strings.Contains(string(out), Withheld) {
				t.Fatalf("nothing says that a value was withheld: %s", out)
			}
		})
	}
}

func TestSettingsKeepsOrdinaryAddresses(t *testing.T) {
	for _, value := range []string{
		"ssh://git@git.example.test/team/repo.git",
		"git@git.example.test:team/repo.git",
		"https://docs.example.test/sites/ProjectAlpha2024Documents",
		"https://docs.example.test/browse?key=ENG&code=US",
		"Bearer authentication",
		"openapi: 3.0.0\npaths:\n  /login:\n    properties:\n      password:\n        type: string\n      token:\n        description: The session token\n",
	} {
		if got := Settings(map[string]any{"project": value}, declared)["project"]; got != value {
			t.Errorf("%q was withheld", value)
		}
	}
}

func TestDropWithheldNamesEachValue(t *testing.T) {
	dropped := map[string]bool{}
	got := DropWithheld(map[string]any{"a": Withheld, "b": map[string]any{"c": "Bearer " + Withheld, "d": "x"}, "e": []any{Withheld, "y"}}, "", dropped)
	if want := map[string]any{"b": map[string]any{"d": "x"}, "e": []any{"y"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("DropWithheld = %v, want %v", got, want)
	}
	if want := map[string]bool{"a": true, "b.c": true, "e": true}; !reflect.DeepEqual(dropped, want) {
		t.Errorf("dropped = %v, want %v", dropped, want)
	}
}

func TestSettingsOfAnUnknownTypeKeepNoTypedValue(t *testing.T) {
	out := Settings(map[string]any{"project": marker, "limit": 5.0, "on": true, "ref": "{{secret.mine}}"}, nil)
	want := map[string]any{"project": Withheld, "limit": Withheld, "on": true, "ref": "{{secret.mine}}"}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("Settings = %v, want %v", out, want)
	}
}

func TestSettingsReadsALongTextWhole(t *testing.T) {
	long := strings.Repeat("an ordinary line of a long document\n", 6_000)
	if got := Settings(map[string]any{"spec": long}, declared)["spec"]; got != long {
		t.Fatal("a long document with no credential was withheld")
	}
	// Split so that no secret scanner reads this file as holding one.
	if got := Settings(map[string]any{"spec": long + "key: gh" + "p_abcdefghijklmnopqrstuvwxyz0123456789\n"}, declared)["spec"]; got != Withheld {
		t.Fatal("a credential at the end of a long document went out")
	}
}

func TestVariablesKeepNamesOnly(t *testing.T) {
	if got := Variables(map[string]any{"key": marker}); !reflect.DeepEqual(got, map[string]any{"key": Withheld}) {
		t.Fatalf("Variables of a map = %v", got)
	}
	got := Variables([]any{map[string]any{"name": "REGION", "value": marker}})
	if want := []any{map[string]any{"name": "REGION", "value": Withheld}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Variables = %v, want %v", got, want)
	}
}

func TestValuesKeepBookkeeping(t *testing.T) {
	got := Values(map[string]any{"mcp": true, "label": "x", "auth": map[string]any{"access_token": marker}})
	want := map[string]any{"mcp": true, "label": "x", "auth": map[string]any{"access_token": Withheld}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Values = %v, want %v", got, want)
	}
}
