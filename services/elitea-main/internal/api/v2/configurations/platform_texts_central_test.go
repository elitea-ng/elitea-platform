package configurations_test

// The platform texts (shared 0452): the AI instructions (service_prompt) and
// the display settings (environment_settings). A write of either type takes
// platform.texts.manage in the administration mode on EVERY write path of the
// configuration rows; the reads of every project are unchanged.
//
// One test per path: the reviewed mutation route (create, update, delete), the
// compatibility Handler (create at the route gate; update, delete and a change
// of type in platform_texts_postgres_integration_test.go), and the reads.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

const (
	textsProject = "00000000-0000-0000-0000-000000000007"
	textsList    = "/api/v2/configurations/configurations/" + textsProject
	textsRow     = "/api/v2/configurations/configuration/" + textsProject + "/"
	textsRefused = "this setting needs the AI instructions permission"
)

var (
	promptRowID = objectids.ConfigurationIDFromTestNumber(23)
	envRowID    = objectids.ConfigurationIDFromTestNumber(24)
)

var textRows = currentMutationReader{types: map[objectids.ConfigurationID]string{
	guardedRowID:    configurationapp.CloudExecutorConfigurationType,
	credentialRowID: "github",
	promptRowID:     "service_prompt",
	envRowID:        "environment_settings",
}}

func textsRowPath(id objectids.ConfigurationID) string { return textsRow + id.String() }

func textsMutationRoute(t *testing.T, g grants, mutator handler.CurrentConfigurationMutator) http.Handler {
	t.Helper()
	route, err := handler.NewCurrentConfigurationMutationRoute(mutator, textRows, centralAuth(), g.resolver(),
		testTracingRule(t, true))
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func textsReadRoute(t *testing.T, g grants) http.Handler {
	t.Helper()
	route, err := handler.NewCurrentConfigurationReadRoute(textRows, objectids.ProjectIDFromTestNumber(1), centralAuth(), g.resolver(),
		testTracingRule(t, true))
	if err != nil {
		t.Fatal(err)
	}
	return route
}

type textsWrite struct {
	name, method, path, body string
}

// every write path of the reviewed route, for both types.
func textsWrites() []textsWrite {
	return []textsWrite{
		{"create an AI instruction", http.MethodPost, textsList, createBody("service_prompt")},
		{"create a display setting", http.MethodPost, textsList, createBody("environment_settings")},
		{"create with a case variant", http.MethodPost, textsList, createBody("Service_Prompt")},
		{"create with a spaced variant", http.MethodPost, textsList, createBody(" environment_settings ")},
		{"update an AI instruction", http.MethodPut, textsRowPath(promptRowID), `{"data":{}}`},
		{"update a display setting", http.MethodPut, textsRowPath(envRowID), `{"data":{}}`},
		{"delete an AI instruction", http.MethodDelete, textsRowPath(promptRowID), ""},
		{"delete a display setting", http.MethodDelete, textsRowPath(envRowID), ""},
	}
}

func projectWriter() []string {
	return []string{
		handler.CurrentConfigurationCreatePermission, handler.CurrentConfigurationUpdatePermission,
		handler.CurrentConfigurationDeletePermission, handler.ProjectSettingsEditPermission,
	}
}

// Whoever writes configurations in a project, with every project right there
// is and models.project_settings.edit, does not write the two types: the
// refusal is the platform texts one, and the mutator is never reached.
func TestAProjectAdministratorWritesNoPlatformText(t *testing.T) {
	for _, caller := range []struct {
		name string
		g    grants
	}{
		{"member with every project right", grants{project: projectWriter()}},
		{"member whose central set has no platform texts name",
			grants{project: projectWriter(), central: []string{adminaccess.ProjectsSettingsManage, adminaccess.PlatformConfigManage}}},
		{"member who only views the platform texts",
			grants{project: projectWriter(), central: []string{adminaccess.PlatformTextsView}}},
	} {
		for _, write := range textsWrites() {
			t.Run(caller.name+"/"+write.name, func(t *testing.T) {
				mutator := &currentConfigurationMutatorStub{}
				response := httptest.NewRecorder()
				textsMutationRoute(t, caller.g, mutator).ServeHTTP(response,
					currentMutationRequest(write.method, write.path, write.body))
				if response.Code == http.StatusForbidden {
					assertCurrentMutationError(t, response, http.StatusForbidden, textsRefused, "type")
				} else {
					t.Fatalf("status=%d, want 403; body=%s", response.Code, response.Body.String())
				}
				if mutator.calls != 0 {
					t.Fatalf("the mutator was reached %d times by a refused write", mutator.calls)
				}
			})
		}
	}
}

// The same writes pass for a holder of platform.texts.manage: as a member of
// the project, and from outside it (the central branch).
func TestAPlatformTextsManagerWritesBothTypes(t *testing.T) {
	for _, caller := range []struct {
		name string
		g    grants
	}{
		{"not a member", grants{central: []string{adminaccess.PlatformTextsManage}}},
		{"a member", grants{project: projectWriter(), central: []string{adminaccess.PlatformTextsManage}}},
	} {
		for _, write := range textsWrites() {
			if strings.Contains(write.name, "variant") {
				// Not the catalogue's spelling: no type to write, so no pass.
				continue
			}
			t.Run(caller.name+"/"+write.name, func(t *testing.T) {
				mutator := &currentConfigurationMutatorStub{}
				response := httptest.NewRecorder()
				textsMutationRoute(t, caller.g, mutator).ServeHTTP(response,
					currentMutationRequest(write.method, write.path, write.body))
				if response.Code >= 400 || mutator.calls != 1 {
					t.Fatalf("status=%d calls=%d, want success; body=%s", response.Code, mutator.calls, response.Body.String())
				}
			})
		}
	}
}

// The two pairs do not open each other's types: the project settings manager
// writes no platform text, and the platform texts manager writes no guarded
// setting, no credential and no mixed change.
func TestThePlatformTextsAndTheGuardedSettingsAreSeparate(t *testing.T) {
	settingsManager := grants{central: []string{adminaccess.ProjectsSettingsManage}}
	textsManager := grants{central: []string{adminaccess.PlatformTextsManage}}
	for _, test := range []struct {
		name         string
		g            grants
		method, path string
		body         string
		want         int
	}{
		{"settings manager creates a prompt", settingsManager, http.MethodPost, textsList, createBody("service_prompt"), http.StatusForbidden},
		{"settings manager updates a display setting", settingsManager, http.MethodPut, textsRowPath(envRowID), `{"data":{}}`, http.StatusForbidden},
		{"settings manager deletes a prompt", settingsManager, http.MethodDelete, textsRowPath(promptRowID), "", http.StatusForbidden},
		{"texts manager creates a guarded setting", textsManager, http.MethodPost, textsList, createBody("cloud_executor"), http.StatusForbidden},
		{"texts manager updates a guarded setting", textsManager, http.MethodPut, textsRowPath(guardedRowID), `{"data":{}}`, http.StatusForbidden},
		{"texts manager deletes a guarded setting", textsManager, http.MethodDelete, textsRowPath(guardedRowID), "", http.StatusForbidden},
		{"texts manager updates a credential", textsManager, http.MethodPut, textsRowPath(credentialRowID), `{"data":{}}`, http.StatusForbidden},
		{"texts manager creates a credential", textsManager, http.MethodPost, textsList, createBody("github"), http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			mutator := &currentConfigurationMutatorStub{}
			response := httptest.NewRecorder()
			textsMutationRoute(t, test.g, mutator).ServeHTTP(response, currentMutationRequest(test.method, test.path, test.body))
			if response.Code != test.want || mutator.calls != 0 {
				t.Fatalf("status=%d calls=%d, want %d and no call; body=%s", response.Code, mutator.calls, test.want, response.Body.String())
			}
		})
	}
}

// The reads. The member gate is what it was: a member lists and reads the two
// types with the project's own list right and no platform texts name, so every
// project's features go on reading them. A caller who is not a member reads
// them through platform.texts.view or .manage, on those two types only.
func TestThePlatformTextsAreReadByMembersAndByTheViewHolders(t *testing.T) {
	member := grants{project: []string{handler.CurrentConfigurationListPermission, handler.CurrentConfigurationGetPermission}}
	viewer := grants{central: []string{adminaccess.PlatformTextsView}}
	manager := grants{central: []string{adminaccess.PlatformTextsManage}}
	settingsViewer := grants{central: []string{adminaccess.ProjectsSettingsView}}
	for _, test := range []struct {
		name string
		g    grants
		path string
		want int
	}{
		{"member lists the AI instructions", member, textsList + "?type=service_prompt", http.StatusOK},
		{"member lists the display settings", member, textsList + "?type=environment_settings", http.StatusOK},
		{"member reads an AI instruction", member, textsRowPath(promptRowID), http.StatusOK},
		{"viewer lists the AI instructions", viewer, textsList + "?type=service_prompt", http.StatusOK},
		{"viewer lists both types", viewer, textsList + "?type=service_prompt&type=environment_settings", http.StatusOK},
		{"viewer reads an AI instruction", viewer, textsRowPath(promptRowID), http.StatusOK},
		{"viewer reads a display setting", viewer, textsRowPath(envRowID), http.StatusOK},
		{"manager lists the AI instructions", manager, textsList + "?type=service_prompt", http.StatusOK},
		{"manager reads a display setting", manager, textsRowPath(envRowID), http.StatusOK},
		{"viewer lists with no type", viewer, textsList, http.StatusForbidden},
		{"viewer lists a prompt and a guarded type", viewer, textsList + "?type=service_prompt&type=cloud_executor", http.StatusForbidden},
		{"viewer lists a credential type", viewer, textsList + "?type=github", http.StatusForbidden},
		{"viewer reads a guarded row", viewer, textsRowPath(guardedRowID), http.StatusForbidden},
		{"viewer reads a credential row", viewer, textsRowPath(credentialRowID), http.StatusForbidden},
		{"viewer reads an absent row", viewer, textsRowPath(objectids.ConfigurationIDFromTestNumber(99)), http.StatusForbidden},
		{"settings viewer lists the AI instructions", settingsViewer, textsList + "?type=service_prompt", http.StatusForbidden},
		{"settings viewer reads a display setting", settingsViewer, textsRowPath(envRowID), http.StatusForbidden},
		{"no grant lists the AI instructions", grants{}, textsList + "?type=service_prompt", http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			textsReadRoute(t, test.g).ServeHTTP(response, currentReadRequest(http.MethodGet, test.path, "10.0.0.8:43120"))
			if response.Code != test.want {
				t.Fatalf("status=%d, want %d; body=%s", response.Code, test.want, response.Body.String())
			}
		})
	}
}

// A holder of platform.texts.view reads and does not write.
func TestThePlatformTextsViewHolderCannotWrite(t *testing.T) {
	viewer := grants{central: []string{adminaccess.PlatformTextsView}}
	for _, write := range textsWrites() {
		t.Run(write.name, func(t *testing.T) {
			mutator := &currentConfigurationMutatorStub{}
			response := httptest.NewRecorder()
			textsMutationRoute(t, viewer, mutator).ServeHTTP(response, currentMutationRequest(write.method, write.path, write.body))
			if response.Code != http.StatusForbidden || mutator.calls != 0 {
				t.Fatalf("status=%d calls=%d, want 403 and no call", response.Code, mutator.calls)
			}
		})
	}
}
