package reads

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"strings"
	"testing"
)

// The catalogue stays inside its budget (ADR-0064 decision 3, test 7): at
// most 30 tools and 12,000 tokens of tool definitions, with four characters to
// a token as the measure.
func TestTheCatalogueStaysInsideItsBudget(t *testing.T) {
	catalogue := mustLoad(t)
	if len(catalogue.Tools) > MaxTools {
		t.Fatalf("%d tools", len(catalogue.Tools))
	}
	size := 0
	for _, tool := range catalogue.Tools {
		definition, _ := json.Marshal(map[string]any{
			"name": tool.Name, "title": tool.Title, "description": tool.Description(),
			"inputSchema": tool.InputSchema(), "outputSchema": tool.OutputSchema(),
		})
		size += len(definition)
	}
	if tokens := size / 4; tokens > MaxToolTokens {
		t.Fatalf("the tool definitions are about %d tokens; the budget is %d", tokens, MaxToolTokens)
	} else {
		t.Logf("%d tools, about %d of %d tokens", len(catalogue.Tools), tokens, MaxToolTokens)
	}
}

var (
	ipLike   = regexp.MustCompile(`\d{1,3}(\.\d{1,3}){3}`)
	urlLike  = regexp.MustCompile(`https?://`)
	emailish = regexp.MustCompile(`\S+@\S+`)
)

// No platform data in a name or a description: the text is the catalogue's own
// and holds no address, no URL and no number that is not part of a word.
func TestToolDefinitionsHoldNoPlatformData(t *testing.T) {
	for _, tool := range mustLoad(t).Tools {
		texts := []string{tool.Name, tool.Title, tool.Description()}
		for _, view := range tool.Views {
			texts = append(texts, view.Name, view.Summary)
			for _, arg := range view.Arguments {
				texts = append(texts, arg.Name, arg.Summary)
			}
		}
		for _, text := range texts {
			if emailish.MatchString(text) || ipLike.MatchString(text) || urlLike.MatchString(text) ||
				regexp.MustCompile(`\d`).MatchString(text) {
				t.Errorf("%s: %q looks like platform data", tool.Name, text)
			}
			if addr, err := netip.ParseAddr(strings.TrimSpace(text)); err == nil {
				t.Errorf("%s: %q is an address %v", tool.Name, text, addr)
			}
		}
		if !json.Valid(tool.InputSchema()) || !json.Valid(tool.OutputSchema()) {
			t.Errorf("%s: a schema is not JSON", tool.Name)
		}
	}
}

// The output schema of a tool is what its views return: the personal field
// markers are not shown, and the schema names no secret field.
func TestOutputSchemaShowsNoInternalKeywords(t *testing.T) {
	for _, tool := range mustLoad(t).Tools {
		if schema := string(tool.OutputSchema()); strings.Contains(schema, "x-personal") || strings.Contains(schema, "x-map") {
			t.Errorf("%s: an internal keyword is in the output schema", tool.Name)
		}
	}
}

func TestPrepareChecksEveryArgument(t *testing.T) {
	catalogue := mustLoad(t)
	users, _ := catalogue.Tool("read_users")
	access, _ := catalogue.Tool("read_access")
	cases := []struct {
		name string
		tool Tool
		args string
		ok   bool
	}{
		{"minimal", users, `{"view":"accounts"}`, true},
		{"paged", users, `{"view":"accounts","limit":50,"cursor":"25","search":"jane"}`, true},
		{"no view", users, `{}`, false},
		{"an unknown view", users, `{"view":"nope"}`, false},
		{"an unknown argument", users, `{"view":"accounts","password":"x"}`, false},
		{"an argument of another view", users, `{"view":"accounts","user_id":"00000000-0000-0000-0000-000000000003"}`, false},
		{"a limit over the maximum", users, `{"view":"accounts","limit":101}`, false},
		{"a limit of zero", users, `{"view":"accounts","limit":0}`, false},
		{"a cursor that is not a number", users, `{"view":"accounts","cursor":"1;DROP"}`, false},
		{"a negative offset", users, `{"view":"accounts","cursor":"-1"}`, false},
		{"paging on a view that does not page", users, `{"view":"mode_roles","limit":5}`, false},
		{"include on a view that is not personal data", access, `{"view":"role_definitions","include":["email"]}`, false},
		{"include on a personal view", users, `{"view":"accounts","include":["email","ip"]}`, true},
		{"include of something else", users, `{"view":"accounts","include":["name"]}`, false},
		{"a missing required argument", access, `{"view":"role_comparison","role_a":"x"}`, false},
		{"two roles", access, `{"view":"role_comparison","role_a":"auditor","role_b":"llm_manager"}`, true},
		{"a path argument", access, `{"view":"role_suggestion","user_id":"00000000-0000-0000-0000-000000000012"}`, true},
		{"a path argument that climbs", access, `{"view":"role_comparison","role_a":"../x","role_b":"y"}`, false},
		{"a string with a separator", users, `{"view":"accounts","search":"a&limit=1000"}`, false},
		{"a string over its length", users, `{"view":"accounts","search":"` + strings.Repeat("a", 101) + `"}`, false},
		{"a negative id", access, `{"view":"role_suggestion","user_id":-1}`, false},
		{"a float id", access, `{"view":"role_suggestion","user_id":1.5}`, false},
		{"not an object", users, `[1]`, false},
		{"trailing data", users, `{"view":"accounts"}{}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := c.tool.Prepare(json.RawMessage(c.args))
			if (err == nil) != c.ok {
				t.Fatalf("err = %v, want ok=%v", err, c.ok)
			}
		})
	}
	request, err := access.Prepare(json.RawMessage(`{"view":"role_comparison","role_a":"auditor","role_b":"llm_manager"}`))
	if err != nil || request.Query.Get("a") != "auditor" || request.Query.Get("b") != "llm_manager" {
		t.Fatalf("the route's own parameter names are not used: %+v %v", request, err)
	}
	request, _ = users.Prepare(json.RawMessage(`{"view":"accounts","limit":10,"cursor":"30"}`))
	if request.Query.Get("limit") != "10" || request.Query.Get("offset") != "30" || request.Path["mode"] != "administration" ||
		request.Page.Offset != 30 || request.Page.Limit != 10 {
		t.Fatalf("request = %+v", request)
	}
}

func TestOpensNeedsTheAreaScopeAndForPersonalDataTheOtherScope(t *testing.T) {
	catalogue := mustLoad(t)
	budgets, _ := catalogue.Tool("read_budgets")
	security, _ := catalogue.Tool("read_security")
	opens := func(scopes []string, permission string) bool {
		for _, scope := range scopes {
			if scope == "area:"+permission {
				return true
			}
		}
		return false
	}
	if budgets.Opens(nil, opens, "personal") || budgets.Opens([]string{"area:models.admin.project_budgets.view"}, opens, "personal") ||
		!budgets.Opens([]string{"area:models.admin.project_budgets.view", "personal"}, opens, "personal") {
		t.Fatal("the budgets view returns owners, so it needs the area scope and the personal data scope")
	}
	// Security: the event types are not personal data; the audit trail is.
	if !security.Opens([]string{"area:models.admin.audit_trail.view"}, opens, "personal") {
		t.Fatal("the audit event types need no personal data scope")
	}
	if !security.Opens([]string{"area:security.signals.view"}, opens, "personal") {
		t.Fatal("the signal aggregates need no personal data scope")
	}
	// A personal data view is open only with the scope.
	signals, _ := security.View("signals")
	if !signals.Personal() {
		t.Fatal("the signal list is personal data")
	}
	if !security.Opens([]string{"area:security.signals.view", "personal"}, opens, "personal") {
		t.Fatal("the signals open with the scope")
	}
}
