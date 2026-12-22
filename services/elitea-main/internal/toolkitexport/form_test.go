package toolkitexport

import (
	"reflect"
	"testing"
)

func TestFormSettingsServeWhatTheProjectReads(t *testing.T) {
	const kept = "kept"
	for name, test := range map[string]struct{ stored, want map[string]any }{
		"ordinary values": {
			map[string]any{"project": "alpha", "limit": 5.0, "undeclared": "text", "client_id": "id-1", "access_key_id": "id-2", "ref": "{{secret.mine}}"},
			map[string]any{"project": "alpha", "limit": 5.0, "undeclared": "text", "client_id": "id-1", "access_key_id": "id-2", "ref": "{{secret.mine}}"},
		},
		"schema secret":           {map[string]any{"passcode": marker}, map[string]any{"passcode": Withheld}},
		"declared by name":        {map[string]any{"dsn": marker}, map[string]any{"dsn": Withheld}},
		"undeclared secret name":  {map[string]any{"password": marker, "x": kept}, map[string]any{"x": kept}},
		"headers":                 {map[string]any{"headers": map[string]any{"X-A": marker, "X-B": ""}}, map[string]any{"headers": map[string]any{"X-A": Withheld, "X-B": ""}}},
		"address user":            {map[string]any{"url": "https://user:" + marker + "@host.test/p?x=1"}, map[string]any{"url": "https://" + Withheld + "@host.test/p?x=1"}},
		"address parameter":       {map[string]any{"url": "https://host.test/p?a=1&api_key=" + marker + "&b=2"}, map[string]any{"url": "https://host.test/p?a=1&api_key=" + Withheld + "&b=2"}},
		"ordinary address":        {map[string]any{"url": "ssh://git@host.test/p?view=all"}, map[string]any{"url": "ssh://git@host.test/p?view=all"}},
		"connection text":         {map[string]any{"project": "Server=db;Password=" + marker}, map[string]any{"project": Withheld}},
		"key document":            {map[string]any{"spec": "a: 1\n-----BEGIN PRIVATE KEY-----\nx\n"}, map[string]any{"spec": Withheld}},
		"document stays editable": {map[string]any{"spec": "a: 1\npassword: x1y2z3a4\n"}, map[string]any{"spec": "a: 1\npassword: x1y2z3a4\n"}},
	} {
		if got := FormSettings(test.stored, declared); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: FormSettings = %v, want %v", name, got, test.want)
		}
	}
}

func TestAddressFollowsWhereAToolkitConnects(t *testing.T) {
	base := map[string]any{
		"url": "https://one.test", "branch": "main", "selected_tools": []any{"a"},
		"available_mcp_tool_schemas": map[string]any{"a": map[string]any{"description": "see https://docs.test"}},
		"jira_configuration":         map[string]any{"elitea_title": "one"},
	}
	for name, test := range map[string]struct {
		key   string
		value any
		same  bool
	}{
		"branch":         {"branch", "next", true},
		"tools":          {"selected_tools", []any{"b"}, true},
		"tool schemas":   {"available_mcp_tool_schemas", map[string]any{}, true},
		"url":            {"url", "https://two.test", false},
		"host by value":  {"somewhere", "two.test", false},
		"port":           {"port", 8443.0, false},
		"host header":    {"headers", map[string]any{"Host": "two"}, false},
		"certificates":   {"ssl_verify", false, false},
		"configuration":  {"jira_configuration", map[string]any{"elitea_title": "two"}, false},
		"redirects":      {"follow_redirects", true, false},
		"host list":      {"hosts", []any{"two"}, false},
		"nested host":    {"members", []any{map[string]any{"host": "two"}}, false},
		"trailing dot":   {"somewhere", "two.test.", false},
		"letter case":    {"url", "https://ONE.test", false},
		"address user":   {"url", "https://user@one.test", false},
		"repository":     {"repository", "git@two.test:team/code", false},
		"literal":        {"somewhere", "[::1]", false},
		"list of values": {"servers", []any{"https://two.test"}, false},
	} {
		changed := map[string]any{}
		for key, value := range base {
			changed[key] = value
		}
		changed[test.key] = test.value
		if got := SameAddress(base, changed, nil); got != test.same {
			t.Errorf("%s: same address = %v, want %v", name, got, test.same)
		}
	}
}
