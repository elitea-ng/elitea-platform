package toolkits_test

// RuntimeCapabilities (#865, #866): which worker this deployment runs, which
// of the toggleable internal chat tools it actually runs, and which
// catalogued toolkit types it hides for capability reasons.
//
// getCapabilities below reuses catalogueOptions (type_catalogue_test.go),
// the exact wiring the composition root uses for ListTypeSchemas, so a test
// here and TestRustWorkerCapabilityWithholdsTheFamiliesItCannotMaterialize
// read the
// SAME pinned snapshots and cannot silently drift apart.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
)

func getCapabilities(t *testing.T, opts ...toolkits.Option) toolkits.RuntimeCapabilitiesResponse {
	t.Helper()
	handler := toolkits.NewHandlerWithRepo(&mockRepo{}, opts...)
	response := httptest.NewRecorder()
	handler.RuntimeCapabilities(response, httptest.NewRequest(http.MethodGet, "/runtime_capabilities", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200: %s", response.Code, response.Body.String())
	}
	var body toolkits.RuntimeCapabilitiesResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v (%s)", err, response.Body.String())
	}
	return body
}

// The internal-tool toggles (apps/elitea-web's internalTools.ts) #866 named,
// split by what the Rust worker does with them today: skipped, or served.
var (
	// Still skipped by internal_tools.rs's PLATFORM_INTERNAL_TOOLS.
	rustSkippedInternalTools = []string{
		"image_generation", "swarm",
	}
	// Served natively since the planner / Smart Tools Selection / attachments
	// port (libs/rust/agent-runtime planner.rs and lazy_tools.rs, the
	// worker's attachment_tools.rs) and unified internal_mcp builder bridge.
	rustServedInternalTools = []string{
		"internal_mcp", "planner", "lazy_tools_mode", "attachments", "data_analysis",
		"skills_builder", "project_context_builder", "subagents",
	}
)

func TestRuntimeCapabilitiesReportsTheConfiguredWorker(t *testing.T) {
	t.Parallel()

	for _, implementation := range []string{"rust"} {
		implementation := implementation
		t.Run(implementation, func(t *testing.T) {
			t.Parallel()
			body := getCapabilities(t, append(
				catalogueOptions(t, implementation),
				toolkits.WithWorkerImplementation(implementation),
			)...)
			if body.Worker != implementation {
				t.Errorf("worker=%q, want %q", body.Worker, implementation)
			}
		})
	}
}

// #866's core claim: a toggle the Rust worker skips is a no-op there, and this
// endpoint is the one place that says so. The four it still skips are
// reported false; the three it now serves (planner, Smart Tools Selection,
// attachments) are reported true, so the form stops marking them unavailable.
func TestRuntimeCapabilitiesInternalToolsOnRust(t *testing.T) {
	t.Parallel()

	body := getCapabilities(t, append(
		catalogueOptions(t, "rust"),
		toolkits.WithWorkerImplementation("rust"),
	)...)

	for _, name := range rustSkippedInternalTools {
		available, found := body.InternalTools[name]
		if !found {
			t.Errorf("internal_tools has no entry for %q", name)
			continue
		}
		if available {
			t.Errorf("internal_tools[%q]=true on rust, want false (#866)", name)
		}
	}
	for _, name := range rustServedInternalTools {
		available, found := body.InternalTools[name]
		if !found {
			t.Errorf("internal_tools has no entry for %q", name)
			continue
		}
		if !available {
			t.Errorf("internal_tools[%q]=false on rust, want true: the native runtime serves it", name)
		}
	}
}

// #1969: image_generation is available exactly when the deployment names an
// image model, the same value the worker reads. A blank value is none.
func TestRuntimeCapabilitiesImageGenerationFollowsTheConfiguredModel(t *testing.T) {
	t.Parallel()

	for model, want := range map[string]bool{"": false, "   ": false, " img-1 ": true} {
		body := getCapabilities(t, append(
			catalogueOptions(t, "rust"),
			toolkits.WithWorkerImplementation("rust"),
			toolkits.WithImageGenerationModel(model),
		)...)
		if got := body.InternalTools["image_generation"]; got != want {
			t.Errorf("image model %q: internal_tools[image_generation]=%v, want %v", model, got, want)
		}
	}
}

// The Code sandbox toggle (pyodide) is available exactly when the deployment
// says its code sandbox serves a language, and unavailable by default: run_code
// is served through the platform's code sandbox, which not every deployment
// runs. The languages it serves are reported alongside.
func TestRuntimeCapabilitiesPyodideFollowsTheCodeSandbox(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		languages []string
		want      []string
	}{
		{"none", nil, []string{}},
		{"blank entries only", []string{"", "  "}, []string{}},
		{"unknown languages never turn it on", []string{"go", "cobol"}, []string{}},
		{"python", []string{"python"}, []string{"python"}},
		{
			"all four, normalised",
			[]string{"python", " JavaScript ", "typescript", "rust", "python"},
			[]string{"python", "javascript", "typescript", "rust"},
		},
	}
	for _, tc := range cases {
		body := getCapabilities(t, append(
			catalogueOptions(t, "rust"),
			toolkits.WithWorkerImplementation("rust"),
			toolkits.WithCodeSandbox(tc.languages),
		)...)
		got, found := body.InternalTools["pyodide"]
		if !found {
			t.Fatalf("%s: internal_tools has no entry for pyodide", tc.name)
		}
		if got != (len(tc.want) > 0) {
			t.Errorf("%s: internal_tools[pyodide]=%v, want %v", tc.name, got, len(tc.want) > 0)
		}
		if !reflect.DeepEqual(body.CodeSandboxLanguages, tc.want) {
			t.Errorf("%s: code_sandbox_languages=%#v, want %#v", tc.name, body.CodeSandboxLanguages, tc.want)
		}
	}

	// Never wired: the rust worker reports false and an empty list rather
	// than guessing.
	body := getCapabilities(t, append(
		catalogueOptions(t, "rust"),
		toolkits.WithWorkerImplementation("rust"),
	)...)
	if body.InternalTools["pyodide"] {
		t.Error("internal_tools[pyodide]=true with no code sandbox stated, want false")
	}
	if body.CodeSandboxLanguages == nil || len(body.CodeSandboxLanguages) != 0 {
		t.Errorf("code_sandbox_languages=%#v, want an empty array", body.CodeSandboxLanguages)
	}
}

// ask_user (the Rust worker's clarification tool, not a Modules toggle) is
// deliberately not reported on.
func TestRuntimeCapabilitiesInternalToolsExcludesOutOfScopeNames(t *testing.T) {
	t.Parallel()

	body := getCapabilities(t, append(
		catalogueOptions(t, "rust"),
		toolkits.WithWorkerImplementation("rust"),
	)...)

	for _, name := range []string{"ask_user"} {
		if _, found := body.InternalTools[name]; found {
			t.Errorf("internal_tools unexpectedly reports on %q", name)
		}
	}
}

// #865's 17: exactly the types materialize.rs has no arm for, restated flat.
func TestRuntimeCapabilitiesHiddenToolkitTypesOnRust(t *testing.T) {
	t.Parallel()

	body := getCapabilities(t, append(
		catalogueOptions(t, "rust"),
		toolkits.WithWorkerImplementation("rust"),
	)...)

	// The catalogue's own type keys, which is not always the issue's prose
	// name: powerpoint is catalogued as "pptx", xray as "xray_cloud", testIO
	// as "testio" (verified directly against
	// current_toolkit_catalogue_snapshot.json, not assumed from #865's text).
	// A family leaves this list when the Rust worker starts materializing
	// it (even partially); the served check below then covers it. Of #865's
	// named types none is left: pptx, the last, joined with ADR-0032 P3 (the
	// host lends it a model). localgit has no native family. delta_lake left
	// the list with #2262: the worker serves it (it stays hidden from the
	// create pickers by its own catalogue metadata, as upstream hides it).
	want := []string{
		"localgit",
	}
	sort.Strings(want)
	got := append([]string(nil), body.HiddenToolkitTypes...)
	sort.Strings(got)

	gotSet := make(map[string]bool, len(got))
	for _, t := range got {
		gotSet[t] = true
	}
	for _, w := range want {
		if !gotSet[w] {
			t.Errorf("hidden_toolkit_types is missing %q", w)
		}
	}
	// Families the Rust worker DOES materialize must not appear hidden. A
	// partial family (no indexing tools) is supported per tool, not hidden.
	for _, served := range []string{
		"sql", "aha", "ado_boards", "ado_plans", "ado_repos", "ado_wiki",
		"bigquery", "bitbucket", "carrier", "confluence", "figma", "gitlab",
		"jira", "qtest", "testio", "testrail", "xray_cloud",
		"zephyr_enterprise", "zephyr_essential", "zephyr_scale", "delta_lake",
	} {
		if gotSet[served] {
			t.Errorf("hidden_toolkit_types contains %q, which materialize.rs supports", served)
		}
	}
}

// Unset entirely (no WithWorkerImplementation), the endpoint reports an
// honest "" rather than guessing which worker is running.
func TestRuntimeCapabilitiesWorkerUnsetReportsEmpty(t *testing.T) {
	t.Parallel()

	body := getCapabilities(t, catalogueOptions(t, "")...)
	if body.Worker != "" {
		t.Errorf("worker=%q, want empty when never configured", body.Worker)
	}
}

// fakeProjectImageModels names an image model per project, as the project's
// catalogue would, and records which projects were asked.
type fakeProjectImageModels struct {
	byProject map[objectids.ProjectID]string
	err       error
	asked     []objectids.ProjectID
}

func (f *fakeProjectImageModels) ProjectImageModel(_ context.Context, projectID objectids.ProjectID) (string, error) {
	f.asked = append(f.asked, projectID)
	return f.byProject[projectID], f.err
}

func getProjectCapabilities(t *testing.T, target string, opts ...toolkits.Option) toolkits.RuntimeCapabilitiesResponse {
	t.Helper()
	handler := toolkits.NewHandlerWithRepo(&mockRepo{}, append(catalogueOptions(t, "rust"), opts...)...)
	response := httptest.NewRecorder()
	handler.RuntimeCapabilities(response, httptest.NewRequest(http.MethodGet, target, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200: %s", response.Code, response.Body.String())
	}
	var body toolkits.RuntimeCapabilitiesResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v (%s)", err, response.Body.String())
	}
	return body
}

var (
	seven = objectids.ProjectIDFromTestNumber(7)
	eight = objectids.ProjectIDFromTestNumber(8)
)

func capabilitiesOf(project objectids.ProjectID) string {
	return "/runtime_capabilities?project_id=" + project.String()
}

// Issue 4233: an image model added only to a project turns the project's
// image_generation module on. With no deployment model the answer depends on
// the project the request names; the deployment's own answer (no project_id)
// stays off, and nothing else in the answer moves with the project.
func TestRuntimeCapabilitiesImageGenerationFollowsTheProjectsOwnModel(t *testing.T) {
	t.Parallel()

	projects := &fakeProjectImageModels{byProject: map[objectids.ProjectID]string{seven: "team-images"}}
	options := []toolkits.Option{
		toolkits.WithWorkerImplementation("rust"),
		toolkits.WithProjectImageModels(projects),
	}
	// A number is no project id: it answers like the deployment (off).
	cases := map[string]bool{
		"/runtime_capabilities":                false,
		capabilitiesOf(seven):                  true,
		capabilitiesOf(eight):                  false,
		"/runtime_capabilities?project_id=7":   false,
		"/runtime_capabilities?project_id=abc": false,
	}
	for target, want := range cases {
		body := getProjectCapabilities(t, target, options...)
		if got := body.InternalTools["image_generation"]; got != want {
			t.Errorf("%s: internal_tools[image_generation]=%v, want %v", target, got, want)
		}
	}
	without := getProjectCapabilities(t, "/runtime_capabilities", options...)
	with := getProjectCapabilities(t, capabilitiesOf(seven), options...)
	with.InternalTools["image_generation"] = without.InternalTools["image_generation"]
	if !reflect.DeepEqual(without, with) {
		t.Errorf("the project changed more than image_generation:\n%+v\n%+v", without, with)
	}
	for _, id := range projects.asked {
		if id != seven && id != eight {
			t.Errorf("asked for project %s, a project the request did not name", id)
		}
	}
}

// A deployment that names an image model answers the same for every project,
// and never reads a project's models.
func TestRuntimeCapabilitiesDeploymentImageModelDoesNotAskTheProject(t *testing.T) {
	t.Parallel()

	projects := &fakeProjectImageModels{}
	body := getProjectCapabilities(t, capabilitiesOf(seven),
		toolkits.WithWorkerImplementation("rust"),
		toolkits.WithImageGenerationModel("gpt-image-1"),
		toolkits.WithProjectImageModels(projects),
	)
	if !body.InternalTools["image_generation"] {
		t.Error("a deployment image model must keep the module on")
	}
	if len(projects.asked) != 0 {
		t.Errorf("the project's models were read although the deployment names one: %v", projects.asked)
	}
}

// A failed read of the project's models is the deployment's answer, not an
// error: the Modules menu must not break on a transient catalogue failure.
func TestRuntimeCapabilitiesProjectModelReadFailureKeepsTheDeploymentAnswer(t *testing.T) {
	t.Parallel()

	body := getProjectCapabilities(t, capabilitiesOf(seven),
		toolkits.WithWorkerImplementation("rust"),
		toolkits.WithProjectImageModels(&fakeProjectImageModels{err: errors.New("catalogue down")}),
	)
	if body.InternalTools["image_generation"] {
		t.Error("an unreadable project catalogue must not turn the module on")
	}
}

// The project-own-LLM policy (issues 4234, 4235): the field is the deployment's
// setting when the composition root states one, and absent otherwise, so a
// client that finds no field keeps offering "Add model".
func TestRuntimeCapabilitiesReportsTheProjectOwnLLMPolicy(t *testing.T) {
	t.Parallel()

	rawBody := func(opts ...toolkits.Option) map[string]any {
		t.Helper()
		handler := toolkits.NewHandlerWithRepo(&mockRepo{}, opts...)
		response := httptest.NewRecorder()
		handler.RuntimeCapabilities(response, httptest.NewRequest(http.MethodGet, "/runtime_capabilities", nil))
		var body map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v (%s)", err, response.Body.String())
		}
		return body
	}

	if _, present := rawBody()["allow_project_own_llms"]; present {
		t.Fatal("allow_project_own_llms is present although the deployment stated no policy; a client would read it as a decision")
	}
	for _, allowed := range []bool{false, true} {
		if got := rawBody(toolkits.WithAllowProjectOwnLLMs(allowed))["allow_project_own_llms"]; got != allowed {
			t.Fatalf("allow_project_own_llms = %v, want %v", got, allowed)
		}
	}
}

// ADR-0073, issue 4812: the answer carries about how many tokens each module's
// definitions cost, from the one formula of the keepready package.
func TestRuntimeCapabilitiesServesTheTokensOfEachModuleFromTheOneFormula(t *testing.T) {
	t.Parallel()
	body := getCapabilities(t)
	if body.InternalToolTokens == nil {
		t.Fatal("internal_tool_tokens is absent")
	}
	for name, tokens := range body.InternalToolTokens {
		if tokens <= 0 || tokens != keepready.TokensOfBytes(keepready.ModuleBytes()[name]) {
			t.Errorf("%s: %d tokens", name, tokens)
		}
		// ask_user is a switch of the agent page that the capabilities do not
		// list as a tool the worker may skip (see platformInternalTools).
		if _, known := body.InternalTools[name]; !known && name != "ask_user" {
			t.Errorf("%s has a size and is not an internal tool", name)
		}
	}
}

// fakeWebSearch says, per project, whether a search provider is usable; the
// zero project is the deployment's own question.
type fakeWebSearch struct {
	connected map[objectids.ProjectID]bool
	// blocked lists the projects whose policy does not allow the web toolkit type.
	blocked map[objectids.ProjectID]bool
	err     error
	typeErr error
}

func (f *fakeWebSearch) ProjectWebToolkitAllowed(_ context.Context, project objectids.ProjectID) (bool, error) {
	return !f.blocked[project], f.typeErr
}

func (f *fakeWebSearch) ProjectWebSearchConnected(_ context.Context, project objectids.ProjectID) (bool, error) {
	return f.connected[project], f.err
}

// The Web search module needs positive proof: no source, an unreadable source,
// a project without a provider and a malformed project all read false, and
// only a project (or the deployment) with a usable provider reads true. The
// answer is the same whichever worker is stated, and it names no provider.
func TestRuntimeCapabilitiesWebSearchFollowsTheProjectsProviders(t *testing.T) {
	t.Parallel()

	source := &fakeWebSearch{connected: map[objectids.ProjectID]bool{seven: true}}
	for _, worker := range []string{"rust", ""} {
		options := []toolkits.Option{toolkits.WithWorkerImplementation(worker), toolkits.WithProjectWebSearch(source)}
		cases := map[string]bool{
			capabilitiesOf(seven):                  true,
			capabilitiesOf(eight):                  false,
			"/runtime_capabilities":                false,
			"/runtime_capabilities?project_id=7":   false,
			"/runtime_capabilities?project_id=abc": false,
		}
		for target, want := range cases {
			body := getProjectCapabilities(t, target, options...)
			if got, found := body.InternalTools["web_search"]; !found || got != want {
				t.Errorf("worker %q %s: internal_tools[web_search]=%v (present=%v), want %v", worker, target, got, found, want)
			}
		}
	}
	deployment := getProjectCapabilities(t, "/runtime_capabilities", toolkits.WithProjectWebSearch(
		&fakeWebSearch{connected: map[objectids.ProjectID]bool{{}: true}}))
	if !deployment.InternalTools["web_search"] {
		t.Error("a deployment with a shared provider must read web_search=true without a project")
	}
	if getProjectCapabilities(t, capabilitiesOf(seven)).InternalTools["web_search"] {
		t.Error("with no source wired the module must read unavailable")
	}
	failing := getProjectCapabilities(t, capabilitiesOf(seven), toolkits.WithProjectWebSearch(&fakeWebSearch{err: errors.New("down")}))
	if failing.InternalTools["web_search"] {
		t.Error("an unreadable provider source must not turn the module on")
	}
}

// A platform or project that does not allow the `web` toolkit type cannot run
// the module whatever providers it has: web_search reads false with its own
// reason, which is not the "no provider" one (that carries no reason). A
// project that allows the type and has no provider carries no reason, and an
// unreadable policy reads false without claiming a reason.
func TestRuntimeCapabilitiesWebSearchSaysWhenTheToolkitTypeIsNotAllowed(t *testing.T) {
	t.Parallel()

	source := &fakeWebSearch{
		connected: map[objectids.ProjectID]bool{seven: true, eight: true, {}: true},
		blocked:   map[objectids.ProjectID]bool{eight: true, {}: true},
	}
	options := []toolkits.Option{toolkits.WithWorkerImplementation("rust"), toolkits.WithProjectWebSearch(source)}

	allowed := getProjectCapabilities(t, capabilitiesOf(seven), options...)
	if !allowed.InternalTools["web_search"] || len(allowed.InternalToolReasons) != 0 {
		t.Errorf("a project that allows the type and has a provider: tools=%v reasons=%v", allowed.InternalTools, allowed.InternalToolReasons)
	}
	for _, target := range []string{capabilitiesOf(eight), "/runtime_capabilities"} {
		blocked := getProjectCapabilities(t, target, options...)
		if blocked.InternalTools["web_search"] {
			t.Errorf("%s: a project that does not allow the web toolkit type must read web_search=false", target)
		}
		if blocked.InternalToolReasons["web_search"] != "toolkit_type_not_allowed" {
			t.Errorf("%s: the answer must carry the reason, got %v", target, blocked.InternalToolReasons)
		}
	}
	noProvider := getProjectCapabilities(t, capabilitiesOf(objectids.ProjectIDFromTestNumber(9)), options...)
	if noProvider.InternalTools["web_search"] || len(noProvider.InternalToolReasons) != 0 {
		t.Errorf("no provider is no reason: tools=%v reasons=%v", noProvider.InternalTools, noProvider.InternalToolReasons)
	}
	unreadable := getProjectCapabilities(t, capabilitiesOf(seven), toolkits.WithProjectWebSearch(&fakeWebSearch{
		connected: map[objectids.ProjectID]bool{seven: true}, typeErr: errors.New("down"),
	}))
	if unreadable.InternalTools["web_search"] || len(unreadable.InternalToolReasons) != 0 {
		t.Error("an unreadable policy must not turn the module on, and must not claim a reason")
	}
}

type fakeChatDiscovery struct {
	platform string
	projects map[objectids.ProjectID]string
}

func (f fakeChatDiscovery) PlatformReason(context.Context) string { return f.platform }
func (f fakeChatDiscovery) Reason(_ context.Context, project objectids.ProjectID) string {
	if f.platform != "" {
		return f.platform
	}
	return f.projects[project]
}

// chat_discovery answers for the request's project, or for the installation
// alone without one, and is absent when nothing is wired.
func TestRuntimeCapabilitiesChatDiscoveryNamesWhyItIsOff(t *testing.T) {
	t.Parallel()

	source := fakeChatDiscovery{projects: map[objectids.ProjectID]string{eight: "project_off", seven: "nothing_to_find"}}
	cases := map[string]toolkits.ChatDiscoveryAnswer{
		capabilitiesOf(eight):                                {Available: false, Reason: "project_off"},
		capabilitiesOf(seven):                                {Available: false, Reason: "nothing_to_find"},
		capabilitiesOf(objectids.ProjectIDFromTestNumber(9)): {Available: true},
		"/runtime_capabilities":                              {Available: true},
		"/runtime_capabilities?project_id=abc":               {Available: true},
	}
	for target, want := range cases {
		got := getProjectCapabilities(t, target, toolkits.WithChatDiscovery(source)).ChatDiscovery
		if got == nil || *got != want {
			t.Errorf("%s: chat_discovery = %+v, want %+v", target, got, want)
		}
	}
	forbidden := getProjectCapabilities(t, capabilitiesOf(eight), toolkits.WithChatDiscovery(fakeChatDiscovery{platform: "platform_forbidden"})).ChatDiscovery
	if forbidden == nil || forbidden.Available || forbidden.Reason != "platform_forbidden" {
		t.Errorf("an installation that forbids it: %+v", forbidden)
	}
	if getProjectCapabilities(t, capabilitiesOf(eight)).ChatDiscovery != nil {
		t.Error("with no source wired the field must be absent")
	}
}
