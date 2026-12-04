package admin_test

// The security_signals section through the handler (ADR-0058 decision 8,
// issue 2337): the schema list declares every key with its documented
// default, and invalid values are refused with a message that names the key
// before anything is stored (no database: the refusals never reach it).

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const securitySignalsValuesPath = "/admin/plugin_config_values/administration/security_signals"

func securitySignalsConfigRouterNoDB() chi.Router {
	principal := auth.User{ID: "7", UserID: "7", Email: "operator@example.com"}
	return configRouter(admin.NewHandler(nil, admin.WithPermissionResolver(
		grantingResolver("platform.config.view", "platform.config.manage"))), &principal)
}

type schemaSection struct {
	ID     string `json:"id"`
	Access struct {
		Area  string `json:"area"`
		Read  string `json:"read_permission"`
		Write string `json:"write_permission"`
	} `json:"access"`
	UnavailableReason string           `json:"unavailable_reason"`
	Fields            []map[string]any `json:"fields"`
}

func TestSecuritySignalsSectionDeclaresEveryKeyWithItsDefault(t *testing.T) {
	recorder := configDo(t, securitySignalsConfigRouterNoDB(), http.MethodGet, "/admin/plugin_config_schemas/administration", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("schema status = %d", recorder.Code)
	}
	var schema struct {
		Sections []schemaSection `json:"sections"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &schema); err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(schema.Sections, func(s schemaSection) bool {
		return s.ID == platformconfig.SectionSecuritySignals
	})
	if index < 0 {
		t.Fatal("the security_signals section is not in the schema list")
	}
	section := schema.Sections[index]
	if section.UnavailableReason != "" {
		t.Errorf("the section is withheld: %s", section.UnavailableReason)
	}
	if section.Access.Area != "security" || section.Access.Read != "platform.config.view" ||
		section.Access.Write != "platform.config.manage" {
		t.Errorf("access = %+v, want security with platform.config.view/manage until E5.1", section.Access)
	}
	categories := []any{}
	for _, c := range platformconfig.SignalCategories(securitysignal.Builtin()) {
		categories = append(categories, c)
	}
	// The documented defaults (audit-evidence-and-retention.mdx).
	want := map[string]any{
		platformconfig.KeySecuritySignalsEnabledCategories:   categories,
		platformconfig.KeySecuritySignalsSeverityOverrides:   []any{},
		platformconfig.KeySecuritySignalsCoalescingWindow:    float64(60),
		platformconfig.KeySecuritySignalsContentLevelCeiling: "metadata",
		platformconfig.KeySecuritySignalsDefaultIdentityMode: "identified",
		platformconfig.KeySecuritySignalsAddressTruncation:   "truncated",
	}
	var keys []string
	for _, field := range section.Fields {
		key, _ := field["key"].(string)
		keys = append(keys, key)
		encodedGot, _ := json.Marshal(field["default"])
		encodedWant, _ := json.Marshal(want[key])
		if string(encodedGot) != string(encodedWant) {
			t.Errorf("%s default = %s, want %s", key, encodedGot, encodedWant)
		}
		if story, pending := platformconfig.SecuritySignalPendingKeys()[key]; pending {
			if description, _ := field["description"].(string); !strings.Contains(description, story) {
				t.Errorf("%s does not name the story that applies it (%s): %q", key, story, description)
			}
		}
	}
	if !slices.Equal(keys, platformconfig.SecuritySignalKeys()) {
		t.Errorf("keys = %v, want %v", keys, platformconfig.SecuritySignalKeys())
	}
}

func TestSecuritySignalsSectionRefusesInvalidValuesNamingTheKey(t *testing.T) {
	router := securitySignalsConfigRouterNoDB()
	for name, tc := range map[string]struct {
		values map[string]any
		key    string
	}{
		"severity urgent": {map[string]any{platformconfig.KeySecuritySignalsSeverityOverrides: []any{"access.authz_denied=urgent"}},
			platformconfig.KeySecuritySignalsSeverityOverrides},
		"window 0":    {map[string]any{platformconfig.KeySecuritySignalsCoalescingWindow: 0}, platformconfig.KeySecuritySignalsCoalescingWindow},
		"ceiling all": {map[string]any{platformconfig.KeySecuritySignalsContentLevelCeiling: "all"}, platformconfig.KeySecuritySignalsContentLevelCeiling},
		"unknown row": {map[string]any{platformconfig.KeySecuritySignalsSeverityOverrides: []any{"access.authz_denied:blocked=high"}},
			platformconfig.KeySecuritySignalsSeverityOverrides},
		"floor lowered": {map[string]any{platformconfig.KeySecuritySignalsSeverityOverrides: []any{"platform.control_disabled=low"}},
			platformconfig.KeySecuritySignalsSeverityOverrides},
	} {
		recorder := configDo(t, router, http.MethodPut, securitySignalsValuesPath, map[string]any{"values": tc.values})
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (body %s)", name, recorder.Code, recorder.Body.String())
			continue
		}
		var body struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		if !strings.Contains(body.Error, `"`+tc.key+`"`) {
			t.Errorf("%s: error %q does not name %q", name, body.Error, tc.key)
		}
	}
}
