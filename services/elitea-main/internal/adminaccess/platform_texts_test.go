package adminaccess

import (
	"bufio"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

const reviewedPlatformTexts = "testdata/platform_text_override.reviewed"

func readReviewedPlatformTexts(t *testing.T) []string {
	t.Helper()
	file, err := os.Open(reviewedPlatformTexts)
	if err != nil {
		t.Fatalf("open %s: %v", reviewedPlatformTexts, err)
	}
	defer func() { _ = file.Close() }()
	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

// Every pair of the platform texts has a reviewed line, and the file has no
// line the code lacks.
func TestEveryPlatformTextPairIsReviewed(t *testing.T) {
	reviewed := readReviewedPlatformTexts(t)
	pairs := PlatformTextPairs()
	if len(pairs) == 0 {
		t.Fatal("no pair; the check would pass on nothing")
	}
	listed := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		listed = append(listed, pair.String())
		if !slices.Contains(reviewed, pair.String()) {
			t.Errorf("the pair %q is not in %s: add it only after a security review", pair, reviewedPlatformTexts)
		}
	}
	for _, line := range reviewed {
		if !slices.Contains(listed, line) {
			t.Errorf("%s lists %q, which the code does not have", reviewedPlatformTexts, line)
		}
	}
}

// The platform text pairs reach the two types and nothing else, and the guarded
// settings stay on their own list with their own permissions.
func TestThePlatformTextOverrideReachesOnlyItsTwoTypes(t *testing.T) {
	update := configurationsPrefix + "/configuration/{projectID}/{configID}"
	for _, other := range []string{"github", "llm_model", "cloud_executor", "project_context", "", " service_prompt", "SERVICE_PROMPT"} {
		if PlatformTextOverrideAllows(http.MethodPut, update, other) {
			t.Errorf("the platform text override allows an update of %q", other)
		}
		if PlatformTextOverrideAllows(http.MethodPut, update, "service_prompt", other) {
			t.Errorf("the platform text override allows service_prompt to become %q", other)
		}
	}
	if !PlatformTextOverrideAllows(http.MethodPut, update, "service_prompt", "environment_settings") {
		t.Error("a change between the two platform text types is refused")
	}
	if PlatformTextOverrideAllows(http.MethodPut, update) {
		t.Error("a request that names no type is allowed")
	}
	// The two lists do not overlap: the project settings override never
	// admits a platform text type, and the other way round.
	for _, typeName := range PlatformTextTypes() {
		if OverrideAllows(http.MethodPut, update, typeName) {
			t.Errorf("the guarded settings override allows %q", typeName)
		}
	}
	for _, typeName := range GuardedSettingTypes() {
		if PlatformTextOverrideAllows(http.MethodPut, update, typeName) {
			t.Errorf("the platform text override allows %q", typeName)
		}
	}
	if got := PlatformTextRoutePermissions(http.MethodGet, configurationsPrefix+"/configurations/{projectID}"); !slices.Equal(got,
		[]string{PlatformTextsView, PlatformTextsManage}) {
		t.Errorf("the list admits %v, want view or manage", got)
	}
	if got := PlatformTextRoutePermissions(http.MethodDelete, update); !slices.Equal(got, []string{PlatformTextsManage}) {
		t.Errorf("the delete admits %v, want manage only", got)
	}
	if PlatformTextRoutePermissions(http.MethodGet, configurationsPrefix+"/models/{projectID}") != nil {
		t.Error("a route outside the allowlist has platform text permissions")
	}
}

// The refusal matches a spelling the override does not.
func TestIsPlatformTextTypeIsWiderThanTheOverride(t *testing.T) {
	for _, name := range []string{"service_prompt", "environment_settings", " Service_Prompt ", "ENVIRONMENT_SETTINGS"} {
		if !IsPlatformTextType(name) {
			t.Errorf("%q is not refused as a platform text type", name)
		}
	}
	for _, name := range []string{"", "project_context", "service_prompts", "llm_model"} {
		if IsPlatformTextType(name) {
			t.Errorf("%q is taken for a platform text type", name)
		}
	}
}

// The registry holds the pair, in the platform area, and the built-in
// administrators hold both.
func TestThePlatformTextPermissionsAreRegistered(t *testing.T) {
	for _, name := range []string{PlatformTextsView, PlatformTextsManage} {
		permission, ok := Lookup(name)
		if !ok {
			t.Fatalf("%s is not in the registry", name)
		}
		if permission.Area != AreaPlatform {
			t.Errorf("%s is in area %s, want platform", name, permission.Area)
		}
	}
	for _, role := range []string{RoleSuperAdmin, RoleAdmin} {
		built, _ := LookupBuiltInRole(role)
		for _, name := range []string{PlatformTextsView, PlatformTextsManage} {
			if !slices.Contains(built.Set(), name) {
				t.Errorf("%s does not hold %s", role, name)
			}
		}
	}
	for _, role := range []string{RoleLLMManager, RoleProjectAdministrator, RoleSecurityAuditor, RoleEmergencyAccess} {
		built, _ := LookupBuiltInRole(role)
		for _, name := range []string{PlatformTextsView, PlatformTextsManage} {
			if slices.Contains(built.Set(), name) {
				t.Errorf("%s holds %s: the narrow roles are unchanged", role, name)
			}
		}
	}
}
