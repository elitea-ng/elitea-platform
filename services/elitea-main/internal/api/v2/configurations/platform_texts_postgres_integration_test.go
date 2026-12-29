package configurations_test

// The platform texts on the compatibility Handler, on a migrated database: the
// create, the update (by the stored type and by the type the update asks for)
// and the delete, on the project's own rights and on platform.texts.manage; the
// reads of a member and of a holder of platform.texts.view.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

func promptBody(label string) map[string]any {
	return map[string]any{
		"elitea_title": "code_assistant", "label": label, "type": "service_prompt", "shared": true,
		"data": map[string]any{"key": "code_assistant", "prompt": "Write short code."},
	}
}

func displayBody() map[string]any {
	return map[string]any{
		"elitea_title": "environment_settings", "label": "Display", "type": "environment_settings",
		"data": map[string]any{"system_sender_name": "Helper", "error_toast_duration": 8000},
	}
}

func projectMember() settingsCaller {
	return settingsCaller{member: []string{
		handler.CurrentConfigurationListPermission, handler.CurrentConfigurationGetPermission,
		handler.CurrentConfigurationCreatePermission, handler.CurrentConfigurationUpdatePermission,
		handler.CurrentConfigurationDeletePermission, handler.ProjectSettingsEditPermission,
	}}
}

func storedTypeOf(t *testing.T, pool *pgxpool.Pool, id objectids.ConfigurationID) string {
	t.Helper()
	var stored string
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT type FROM %s.configuration WHERE id = $1`, schemaOf(globalScopeProject)), id).Scan(&stored); err != nil {
		t.Fatalf("read the stored type: %v", err)
	}
	return stored
}

func textRowExists(t *testing.T, pool *pgxpool.Pool, id objectids.ConfigurationID) bool {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT count(*) FROM %s.configuration WHERE id = $1`, schemaOf(globalScopeProject)), id).Scan(&n); err != nil {
		t.Fatalf("count the row: %v", err)
	}
	return n == 1
}

func createdID(t *testing.T, router http.Handler, body map[string]any) objectids.ConfigurationID {
	t.Helper()
	created := settingsDo(t, router, http.MethodPost, settingsList, body)
	if created.Code != http.StatusCreated && created.Code != http.StatusOK {
		t.Fatalf("create = %d %s, want success", created.Code, created.Body.String())
	}
	return parseCreatedID(t, created.Body.String())
}

func parseCreatedID(t *testing.T, body string) objectids.ConfigurationID {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("decode the create answer: %v", err)
	}
	id, ok := parseConfigurationID(decoded["id"])
	if !ok {
		t.Fatalf("the create answered no id: %s", body)
	}
	return id
}

// The create, the update, the delete and the change of type, on the project's
// own rights: refused, and the row is as it was. On platform.texts.manage:
// done.
func TestTheCompatibilityRoutesHoldThePlatformTextsToTheirPermission(t *testing.T) {
	pool := newCreateEchoPool(t)
	manager, recorded := settingsRouter(pool, settingsCaller{central: []string{adminaccess.PlatformTextsManage}})
	member, _ := settingsRouter(pool, projectMember())
	both := projectMember()
	both.central = []string{adminaccess.PlatformTextsManage}
	memberManager, _ := settingsRouter(pool, both)
	settingsManager, _ := settingsRouter(pool, settingsCaller{central: []string{adminaccess.ProjectsSettingsManage}})

	// CREATE. The member is refused for both types; the manager creates both,
	// from outside the project, and the audit record says it was central.
	for _, body := range []map[string]any{promptBody("Code"), displayBody()} {
		refused := settingsDo(t, member, http.MethodPost, settingsList, body)
		if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "AI instructions permission") {
			t.Fatalf("member create of %v = %d %s, want the platform texts 403", body["type"], refused.Code, refused.Body.String())
		}
		if got := settingsDo(t, settingsManager, http.MethodPost, settingsList, body).Code; got != http.StatusForbidden {
			t.Fatalf("a projects.settings.manage holder created %v: %d", body["type"], got)
		}
	}
	promptID := createdID(t, manager, promptBody("Code"))
	if !recorded().CentralOverride {
		t.Fatal("the central create has no central_override")
	}
	displayID := createdID(t, manager, displayBody())
	row := func(id objectids.ConfigurationID) string { return fmt.Sprintf(settingsRowFmt, globalScopeProject, id) }

	// A case variant of the type is refused too.
	variant := promptBody("Variant")
	variant["type"] = "Service_Prompt"
	if got := settingsDo(t, member, http.MethodPost, settingsList, variant).Code; got != http.StatusForbidden {
		t.Fatalf("a case variant of the type was created by a member: %d", got)
	}

	// UPDATE by the stored type.
	for _, id := range []objectids.ConfigurationID{promptID, displayID} {
		if got := settingsDo(t, member, http.MethodPut, row(id), map[string]any{"label": "Changed"}).Code; got != http.StatusForbidden {
			t.Fatalf("member update of %s = %d, want 403", id, got)
		}
		if got := settingsDo(t, settingsManager, http.MethodPut, row(id), map[string]any{"label": "Changed"}).Code; got != http.StatusForbidden {
			t.Fatalf("settings manager update of %s = %d, want 403", id, got)
		}
	}
	var label string
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT label FROM %s.configuration WHERE id = $1`, schemaOf(globalScopeProject)), promptID).Scan(&label); err != nil || label != "Code" {
		t.Fatalf("a refused update changed the label: %q %v", label, err)
	}
	if got := settingsDo(t, manager, http.MethodPut, row(promptID), map[string]any{"label": "Changed"}); got.Code != http.StatusOK {
		t.Fatalf("manager update = %d %s, want 200", got.Code, got.Body.String())
	}
	if got := settingsDo(t, memberManager, http.MethodPut, row(displayID), map[string]any{"label": "Changed"}); got.Code != http.StatusOK {
		t.Fatalf("member who also manages: update = %d %s, want 200", got.Code, got.Body.String())
	}

	// UPDATE by the type the update asks for: an ordinary row cannot be turned
	// into a platform text by a member, and a platform text cannot be turned
	// into an ordinary row.
	cloud := createdID(t, settingsManager, cloudExecutorBody(false))
	turn := settingsDo(t, member, http.MethodPut, row(cloud), map[string]any{
		"type": "service_prompt", "section": "service_prompts", "data": map[string]any{"key": "code_assistant", "prompt": "x"},
	})
	if turn.Code != http.StatusForbidden || storedTypeOf(t, pool, cloud) != "cloud_executor" {
		t.Fatalf("a member turned a setting into a prompt: %d %s, type %q", turn.Code, turn.Body.String(), storedTypeOf(t, pool, cloud))
	}
	away := settingsDo(t, member, http.MethodPut, row(promptID), map[string]any{
		"type": "cloud_executor", "section": "project_settings", "data": map[string]any{"enabled": true},
	})
	if away.Code != http.StatusForbidden || storedTypeOf(t, pool, promptID) != "service_prompt" {
		t.Fatalf("a member turned a prompt into a setting: %d, type %q", away.Code, storedTypeOf(t, pool, promptID))
	}

	// DELETE.
	for _, id := range []objectids.ConfigurationID{promptID, displayID} {
		if got := settingsDo(t, member, http.MethodDelete, row(id), nil).Code; got != http.StatusForbidden {
			t.Fatalf("member delete of %s = %d, want 403", id, got)
		}
		if !textRowExists(t, pool, id) {
			t.Fatalf("a refused delete removed %s", id)
		}
	}
	for _, id := range []objectids.ConfigurationID{promptID, displayID} {
		if got := settingsDo(t, manager, http.MethodDelete, row(id), nil).Code; got != http.StatusNoContent && got != http.StatusOK {
			t.Fatalf("manager delete of %s = %d", id, got)
		}
		if textRowExists(t, pool, id) {
			t.Fatalf("the manager's delete left %s", id)
		}
	}

	// An ordinary row is untouched by the rule: the member still deletes it
	// (the guarded setting needs models.project_settings.edit, which this
	// member holds).
	if got := settingsDo(t, member, http.MethodDelete, row(cloud), nil).Code; got != http.StatusNoContent && got != http.StatusOK {
		t.Fatalf("member delete of an ordinary setting = %d", got)
	}
}

// The reads stay as they were: a member of the project lists and reads the two
// types with no platform texts name, and so does a holder of the view half
// from outside the project; both see the row the manager wrote.
func TestThePlatformTextsAreStillReadByEveryMember(t *testing.T) {
	pool := newCreateEchoPool(t)
	manager, _ := settingsRouter(pool, settingsCaller{central: []string{adminaccess.PlatformTextsManage}})
	promptID := createdID(t, manager, promptBody("Code"))
	displayID := createdID(t, manager, displayBody())

	member, _ := settingsRouter(pool, projectMember())
	viewer, _ := settingsRouter(pool, settingsCaller{central: []string{adminaccess.PlatformTextsView}})
	settingsViewer, _ := settingsRouter(pool, settingsCaller{central: []string{adminaccess.ProjectsSettingsView}})
	for name, router := range map[string]http.Handler{"member": member, "viewer": viewer} {
		for typeName, want := range map[string]string{"service_prompt": "Write short code.", "environment_settings": "Helper"} {
			listed := settingsDo(t, router, http.MethodGet, settingsList+"?type="+typeName, nil)
			if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), want) {
				t.Fatalf("%s list of %s = %d %s", name, typeName, listed.Code, listed.Body.String())
			}
		}
		for _, id := range []objectids.ConfigurationID{promptID, displayID} {
			if got := settingsDo(t, router, http.MethodGet, fmt.Sprintf(settingsRowFmt, globalScopeProject, id), nil).Code; got != http.StatusOK {
				t.Fatalf("%s read of %s = %d, want 200", name, id, got)
			}
		}
	}
	for _, id := range []objectids.ConfigurationID{promptID, displayID} {
		if got := settingsDo(t, settingsViewer, http.MethodGet, fmt.Sprintf(settingsRowFmt, globalScopeProject, id), nil).Code; got != http.StatusForbidden {
			t.Fatalf("a projects.settings.view holder read a platform text: %d", got)
		}
	}
	// The viewer reads and does not write.
	if got := settingsDo(t, viewer, http.MethodPost, settingsList, promptBody("X")).Code; got != http.StatusForbidden {
		t.Fatalf("a view holder created a prompt: %d", got)
	}
}
