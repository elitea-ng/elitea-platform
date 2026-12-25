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

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

const securitySignalsValuesPath = "/admin/plugin_config_values/administration/security_signals"

func securitySignalsConfigRouterNoDB() chi.Router {
	principal := auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), Email: "operator@example.com"}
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
		return s.ID == signalconfig.SectionSecuritySignals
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
	for _, c := range signalconfig.SignalCategories(securitysignal.Builtin()) {
		categories = append(categories, c)
	}
	// The documented defaults (audit-evidence-and-retention.mdx).
	want := map[string]any{
		signalconfig.KeySecuritySignalsEnabledCategories:     categories,
		signalconfig.KeySecuritySignalsSeverityOverrides:     []any{},
		signalconfig.KeySecuritySignalsCoalescingWindow:      float64(60),
		signalconfig.KeySecuritySignalsContentLevelCeiling:   "metadata",
		signalconfig.KeySecuritySignalsDefaultIdentityMode:   "identified",
		signalconfig.KeySecuritySignalsAddressTruncation:     "truncated",
		signalconfig.KeySecuritySignalsDisclosureText:        platformconfig.DefaultSecurityDisclosureText,
		signalconfig.KeySecuritySignalsNoticeShowControlName: false,
		// E4.13a (issue 2400): project sinks off, under a pseudonymous and a
		// metadata ceiling.
		signalconfig.KeySecuritySignalsProjectSinksEnabled:        false,
		signalconfig.KeySecuritySignalsProjectSinkIdentityCeiling: "pseudonymous",
		signalconfig.KeySecuritySignalsProjectSinkContentCeiling:  "metadata",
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
		if story, pending := signalconfig.SecuritySignalPendingKeys()[key]; pending {
			if description, _ := field["description"].(string); !strings.Contains(description, story) {
				t.Errorf("%s does not name the story that applies it (%s): %q", key, story, description)
			}
		}
	}
	if !slices.Equal(keys, signalconfig.SecuritySignalKeys()) {
		t.Errorf("keys = %v, want %v", keys, signalconfig.SecuritySignalKeys())
	}
}

func TestSecuritySignalsSectionRefusesInvalidValuesNamingTheKey(t *testing.T) {
	router := securitySignalsConfigRouterNoDB()
	for name, tc := range map[string]struct {
		values map[string]any
		key    string
	}{
		"severity urgent": {map[string]any{signalconfig.KeySecuritySignalsSeverityOverrides: []any{"access.authz_denied=urgent"}},
			signalconfig.KeySecuritySignalsSeverityOverrides},
		"window 0":    {map[string]any{signalconfig.KeySecuritySignalsCoalescingWindow: 0}, signalconfig.KeySecuritySignalsCoalescingWindow},
		"ceiling all": {map[string]any{signalconfig.KeySecuritySignalsContentLevelCeiling: "all"}, signalconfig.KeySecuritySignalsContentLevelCeiling},
		"unknown row": {map[string]any{signalconfig.KeySecuritySignalsSeverityOverrides: []any{"access.authz_denied:blocked=high"}},
			signalconfig.KeySecuritySignalsSeverityOverrides},
		"floor lowered": {map[string]any{signalconfig.KeySecuritySignalsSeverityOverrides: []any{"platform.control_disabled=low"}},
			signalconfig.KeySecuritySignalsSeverityOverrides},
		"notice too long": {map[string]any{signalconfig.KeySecuritySignalsDisclosureText: strings.Repeat("a", 501)},
			signalconfig.KeySecuritySignalsDisclosureText},
		"notice markup": {map[string]any{signalconfig.KeySecuritySignalsDisclosureText: `<a href="x">y</a>`},
			signalconfig.KeySecuritySignalsDisclosureText},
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
