package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The cloud_executor section shows how storage encryption at rest was
// established: "attested by operator" is weaker evidence than a backend that
// reports its rule, and the admin form says which one this deployment has.
func TestCloudExecutorSectionShowsTheEncryptionAnswer(t *testing.T) {
	notice := func(status string) (string, bool) {
		// The section lists only for a caller who may read it.
		handler := NewHandler(nil, WithCloudExecutorEncryption(status),
			WithPermissionResolver(fixedResolver{adminaccess.ConfigurationNativeClients}))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/admin/plugin_config_schemas/administration", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: objectids.UserIDFromTestNumber(5).String(), UserID: objectids.UserIDFromTestNumber(5).String()}))
		handler.PluginConfigSchemas(rec, req)
		var body struct {
			Sections []map[string]any `json:"sections"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		for _, section := range body.Sections {
			if section["id"] == platformconfig.SectionCloudExecutor {
				value, ok := section["notice"].(string)
				return value, ok
			}
		}
		t.Fatal("no cloud_executor section")
		return "", false
	}
	if got, _ := notice("attested"); !strings.Contains(got, "attested by operator") {
		t.Fatalf("attested notice = %q", got)
	}
	if got, _ := notice("confirmed"); !strings.Contains(got, "reported by the storage backend") {
		t.Fatalf("confirmed notice = %q", got)
	}
	if got, _ := notice("refused"); !strings.Contains(got, "not confirmed") {
		t.Fatalf("refused notice = %q", got)
	}
	if got, ok := notice(""); ok {
		t.Fatalf("a deployment without the handoff shows %q", got)
	}
	// The static schema is not changed by a handler: a second handler
	// without the option shows no notice.
	for _, section := range configSections() {
		if _, ok := section["notice"]; ok {
			t.Fatalf("configSections() carries a notice: %v", section["id"])
		}
	}
}

// "Default for Projects" sits right after the platform switch, is a boolean
// that is off by default, and is a key the section's save accepts.
func TestCloudExecutorSectionOffersTheProjectDefault(t *testing.T) {
	section, ok := findConfigSection(platformconfig.SectionCloudExecutor)
	if !ok || len(section.fields) < 2 {
		t.Fatal("no cloud_executor section")
	}
	first, second := section.fields[0], section.fields[1]
	if first["key"] != platformconfig.KeyCloudExecutorEnabled ||
		second["key"] != platformconfig.KeyCloudExecutorProjectDefaultEnabled ||
		second["type"] != "boolean" || second["default"] != false || second["title"] != "Default for Projects" {
		t.Fatalf("first fields = %v, %v", first, second)
	}
	if reason := validateSectionValues(section, map[string]any{
		platformconfig.KeyCloudExecutorEnabled: true, platformconfig.KeyCloudExecutorProjectDefaultEnabled: true,
	}); reason != "" {
		t.Fatalf("saving the project default was refused: %s", reason)
	}
	if reason := validateSectionValues(section, map[string]any{
		platformconfig.KeyCloudExecutorProjectDefaultEnabled: "yes",
	}); reason == "" {
		t.Fatal("a non-boolean project default was accepted")
	}
}

// The form shows the effective project default: on an upgraded deployment
// that saved only `enabled: true`, it is on (so saving the untouched form
// keeps every project on); a saved value is shown as saved.
func TestCloudExecutorFormShowsTheEffectiveProjectDefault(t *testing.T) {
	section, ok := findConfigSection(platformconfig.SectionCloudExecutor)
	if !ok {
		t.Fatal("no cloud_executor section")
	}
	key := platformconfig.KeyCloudExecutorProjectDefaultEnabled
	for _, tc := range []struct {
		name   string
		stored map[string]any
		want   bool
	}{
		{"never saved", map[string]any{}, false},
		{"upgrade: enabled saved, default absent", map[string]any{platformconfig.KeyCloudExecutorEnabled: true}, true},
		{"enabled off, default absent", map[string]any{platformconfig.KeyCloudExecutorEnabled: false}, false},
		{"saved default wins", map[string]any{platformconfig.KeyCloudExecutorEnabled: true, key: false}, false},
	} {
		if got := mergeSectionValues(section, tc.stored)[key]; got != tc.want {
			t.Errorf("%s: %s = %v, want %v", tc.name, key, got, tc.want)
		}
	}
}
