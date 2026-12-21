package admin_test

// The agentic_administration section (ADR-0064 section 9, issue 3809): its
// permission, its schema (everything off, no client list) and the refusal of a
// value above its ceiling, through the composed router.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
)

type agenticSchemaField struct {
	Key     string `json:"key"`
	Type    string `json:"type"`
	Default any    `json:"default"`
	Minimum *int   `json:"minimum"`
	Maximum *int   `json:"maximum"`
}

func agenticSchema(t *testing.T) (fields []agenticSchemaField, required string, access map[string]any) {
	t.Helper()
	rec := serveConfig(t, newConfigRouter(adminaccess.Names()...), http.MethodGet, configSchemasPath, "")
	var list struct {
		Sections []struct {
			ID          string               `json:"id"`
			Required    string               `json:"required_permission"`
			Access      map[string]any       `json:"access"`
			Fields      []agenticSchemaField `json:"fields"`
			Unavailable string               `json:"unavailable_reason"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Sections {
		if s.ID == agenticadmin.Section {
			if s.Unavailable != "" {
				t.Fatalf("the section is withheld: %s", s.Unavailable)
			}
			return s.Fields, s.Required, s.Access
		}
	}
	t.Fatal("the section is not in the schema list")
	return nil, "", nil
}

func TestTheAgenticSectionIsOffByDefaultWithNoClientList(t *testing.T) {
	fields, required, access := agenticSchema(t)
	if required != adminaccess.AdminAuthUsersSuperAdmin ||
		access["read_permission"] != adminaccess.AdminAuthUsersSuperAdmin ||
		access["write_permission"] != adminaccess.AdminAuthUsersSuperAdmin {
		t.Fatalf("permissions: required %q access %v, want %s alone", required, access, adminaccess.AdminAuthUsersSuperAdmin)
	}
	defaults := agenticadmin.Defaults()
	byKey := map[string]agenticSchemaField{}
	for _, f := range fields {
		byKey[f.Key] = f
		if strings.Contains(f.Key, "client") && f.Key != agenticadmin.KeyCriticalInClient {
			t.Errorf("field %q looks like a client list", f.Key)
		}
		if f.Type == "boolean" && f.Default != false {
			t.Errorf("%s defaults to %v, want off", f.Key, f.Default)
		}
		if f.Type == "array" {
			t.Errorf("%s is a list: the section has no client list", f.Key)
		}
	}
	for _, key := range agenticadmin.Switches {
		if byKey[key].Type != "boolean" {
			t.Errorf("%s is not a boolean field", key)
		}
	}
	wantDefault := map[string]int{
		agenticadmin.KeyPlansPerHour: defaults.RateLimits.PlansPerHour, agenticadmin.KeyAppliesPerHour: defaults.RateLimits.AppliesPerHour,
		agenticadmin.KeyReadsPerHour: defaults.RateLimits.ReadsPerHour, agenticadmin.KeyPendingPerPerson: defaults.PendingPerPerson,
		agenticadmin.KeyPendingPerDeployment: defaults.PendingPerDeployment,
	}
	for _, l := range agenticadmin.Limits {
		f := byKey[l.Key]
		if f.Type != "integer" || f.Default != float64(wantDefault[l.Key]) || f.Maximum == nil || *f.Maximum != l.Ceiling || f.Minimum == nil {
			t.Errorf("%s = %+v, want an integer defaulting to %d with ceiling %d", l.Key, f, wantDefault[l.Key], l.Ceiling)
		}
	}
	if len(fields) != len(agenticadmin.Switches)+len(agenticadmin.Limits)+1 {
		t.Errorf("%d fields, want the switches, the limits and the model name", len(fields))
	}
}

// Only a global administrator may read or save the section: platform.config
// and the other administration permissions do not open it. A caller without
// the permission is refused with 403 before the reason is asked, whatever the
// save says (ADR-0059: a missing permission never surfaces as reason_required).
func TestOnlyTheGlobalAdministratorOpensTheAgenticSection(t *testing.T) {
	path := configValuesPath + agenticadmin.Section
	aboveCeiling := `{"values":{"rate_limit_plans_per_hour":121}}`
	widensWithoutReason := `{"values":{"enabled":true,"writes_enabled":true}}`
	for name, c := range map[string]struct {
		granted []string
		want    int
	}{
		// The refusal of the value, 400, is only reached through the gate.
		"super admin": {[]string{adminaccess.AdminAuthUsersSuperAdmin}, http.StatusBadRequest},
		"platform config manage": {
			[]string{adminaccess.PlatformConfigManage, adminaccess.PlatformConfigView}, http.StatusForbidden},
		"agent governance": {[]string{adminaccess.AgentsGovernanceManage}, http.StatusForbidden},
		"nothing":          {nil, http.StatusForbidden},
	} {
		router := newConfigRouter(c.granted...)
		if got := serveConfig(t, router, http.MethodPut, path, aboveCeiling).Code; got != c.want {
			t.Errorf("%s: PUT answered %d, want %d", name, got, c.want)
		}
		if c.want == http.StatusForbidden {
			if got := serveConfig(t, router, http.MethodGet, path, "").Code; got != http.StatusForbidden {
				t.Errorf("%s: GET answered %d, want 403", name, got)
			}
			// The 403 comes before the reason: a widening save with no reason
			// is a 403 for this caller, never a 400 reason_required.
			rec := serveConfig(t, router, http.MethodPut, path, widensWithoutReason)
			if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "reason_required") {
				t.Errorf("%s: a widening save with no reason answered %d %s, want 403", name, rec.Code, rec.Body)
			}
		}
	}
}

// A value above a ceiling is refused with the key named, never clamped.
func TestTheAgenticSectionRefusesAValueAboveItsCeiling(t *testing.T) {
	router := newConfigRouter(adminaccess.AdminAuthUsersSuperAdmin)
	path := configValuesPath + agenticadmin.Section
	for key, bad := range map[string]string{
		agenticadmin.KeyPlansPerHour: "121", agenticadmin.KeyAppliesPerHour: "41", agenticadmin.KeyReadsPerHour: "2401",
		agenticadmin.KeyPendingPerPerson: "21", agenticadmin.KeyPendingPerDeployment: "501",
	} {
		rec := serveConfig(t, router, http.MethodPut, path, `{"values":{"`+key+`":`+bad+`}}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), key) {
			t.Errorf("%s=%s answered %d %s, want 400 naming the key", key, bad, rec.Code, rec.Body)
		}
	}
	for name, body := range map[string]string{
		"a string switch":  `{"values":{"enabled":"true"}}`,
		"an unknown key":   `{"values":{"allowed_clients":["x"]}}`,
		"a fractional cap": `{"values":{"rate_limit_plans_per_hour":10.5}}`,
	} {
		if rec := serveConfig(t, router, http.MethodPut, path, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s answered %d %s, want 400", name, rec.Code, rec.Body)
		}
	}
}

// The switchboard is a platform switch of the global administrator, so it
// stays on the Configuration page: it declares no `page` and has no row in
// the Agent policies table, whose items are gated by agents.governance.*.
func TestTheAgenticSectionIsOnConfigurationNotAgentPolicies(t *testing.T) {
	rec := serveConfig(t, newConfigRouter(adminaccess.Names()...), http.MethodGet, configSchemasPath, "")
	var list struct {
		Sections []map[string]any `json:"sections"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Sections {
		if s["id"] == agenticadmin.Section {
			if page, set := s["page"]; set {
				t.Errorf("page = %v, want none (the Configuration page)", page)
			}
			if group, set := s["group"]; set {
				t.Errorf("group = %v, want none", group)
			}
			return
		}
	}
	t.Fatal("the section is not listed")
}
