package agentexecution

// The skill catalogue of agent and model chat turns (ADR-0050 amendment 3,
// issue 3642): which turns get it (decision 3), whose access it lists
// (decision 4) and what it never offers (decision 5).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
)

// catalogueSkillsStub is a project skill store: picks and pins resolve from
// skills, and the catalogue lists visible per person.
type catalogueSkillsStub struct {
	skills  map[objectids.SkillID]CurrentProjectSkill
	visible map[objectids.UserID][]CurrentProjectSkill
	asked   []objectids.UserID
}

func (stub *catalogueSkillsStub) ResolveCurrentProjectSkills(_ context.Context, _ objectids.ProjectID, ids []objectids.SkillID) ([]CurrentProjectSkill, error) {
	out := make([]CurrentProjectSkill, 0, len(ids))
	for _, id := range ids {
		skill, ok := stub.skills[id]
		if !ok {
			return nil, ErrProjectSkillUnknown
		}
		out = append(out, skill)
	}
	return out, nil
}

func (stub *catalogueSkillsStub) ListActorVisibleProjectSkills(_ context.Context, _ objectids.ProjectID, person objectids.UserID, _ int) ([]CurrentProjectSkill, error) {
	stub.asked = append(stub.asked, person)
	return stub.visible[person], nil
}

func catalogueStore() *catalogueSkillsStub {
	deploy := projectSkill(11, "DeployCheck", "Run the deploy checks")
	hidden := projectSkill(12, "HiddenSkill", "Only for people")
	hidden.DisableModelInvocation = true
	foreign := projectSkill(13, "ForeignSkill", "From another project")
	foreign.Untrusted = true
	pinned := projectSkill(14, "Pinned", "Pinned steps")
	return &catalogueSkillsStub{
		skills: map[objectids.SkillID]CurrentProjectSkill{objectids.SkillIDFromTestNumber(14): pinned},
		visible: map[objectids.UserID][]CurrentProjectSkill{
			// The caller (11) reads all four; another person (55) reads one.
			objectids.UserIDFromTestNumber(11): {deploy, hidden, foreign, pinned},
			objectids.UserIDFromTestNumber(55): {projectSkill(21, "OnlyFor55", "steps")},
		},
	}
}

func catalogueNames(t *testing.T, raw []byte) []string {
	t.Helper()
	var names []string
	for _, skill := range skillObjects(t, raw) {
		if skill[skillCatalogueSnapshotKey] == true {
			names = append(names, skill["name"].(string))
		}
	}
	return names
}

func catalogueAgentService(t *testing.T, versionMeta string, store *catalogueSkillsStub) (*CurrentApplicationStartService, *currentApplicationAdmissionStub) {
	t.Helper()
	resolver := &currentApplicationResolverStub{target: CurrentApplicationTarget{
		ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
		Variables: json.RawMessage(`[]`),
		VersionDetails: json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"x",` +
			`"llm_settings":{"model_name":"test"},"meta":` + versionMeta + `,"tools":[]}`),
		ChatHistory: json.RawMessage(`[]`),
	}}
	admittedAt := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	admissions := &currentApplicationAdmissionStub{outcome: executionapp.AdmissionOutcome{
		ExecutionID: "execution-catalogue", CommandID: "command-catalogue", Created: true,
		AdmittedAt: admittedAt, Deadline: admittedAt.Add(time.Minute),
	}}
	service, err := NewCurrentApplicationStartService(resolver, resolver, resolver, resolver,
		&currentAgentGuardrailStub{}, &currentApplicationVersionFreezerStub{}, admissions)
	if err != nil {
		t.Fatal(err)
	}
	return service.WithProjectSkills(store), admissions
}

func TestAnAgentVersionWithUseProjectSkillsGetsTheCatalogue(t *testing.T) {
	service, admissions := catalogueAgentService(t, `{"use_project_skills":true}`, catalogueStore())
	if _, err := service.StartCurrentApplication(context.Background(), validCurrentApplicationStartRequest()); err != nil {
		t.Fatal(err)
	}
	input := admissions.requests[0].Input
	// Decision 5: never a disable_model_invocation skill, never an untrusted one.
	if got := catalogueNames(t, input.GetAttachedSkills()); len(got) != 2 || got[0] != "DeployCheck" || got[1] != "Pinned" {
		t.Fatalf("catalogue = %v", got)
	}
	if len(input.GetSkillItems()) != 2 {
		t.Fatalf("skill items = %d", len(input.GetSkillItems()))
	}
	// Decision 2: the catalogue is not applied; nothing enters the turn as active.
	if invoked := skillObjects(t, input.GetInvokedSkills()); len(invoked) != 0 {
		t.Fatalf("invoked = %#v", invoked)
	}
}

// Decision 3: a version from before the amendment (no key), a version or a
// draft that has it off, and a pipeline all get pins and picks only.
func TestAVersionWithoutUseProjectSkillsGetsNoCatalogue(t *testing.T) {
	for name, meta := range map[string]string{
		"from before the amendment": `{}`,
		"turned off":                `{"use_project_skills":false}`,
		"not a boolean":             `{"use_project_skills":"true"}`,
	} {
		service, admissions := catalogueAgentService(t, meta, catalogueStore())
		if _, err := service.StartCurrentApplication(context.Background(), validCurrentApplicationStartRequest()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := catalogueNames(t, admissions.requests[0].Input.GetAttachedSkills()); len(got) != 0 {
			t.Errorf("%s: catalogue = %v", name, got)
		}
	}
}

// Decision 1: a pin applies first, and the catalogue leaves it out. The
// conversation setting off gives pins and picks only, even on a version that
// has the setting on.
func TestTheCatalogueLeavesOutPinsAndObeysTheConversationSetting(t *testing.T) {
	store := catalogueStore()
	service, admissions := catalogueAgentService(t, `{"use_project_skills":true}`, store)
	request := validCurrentApplicationStartRequest()
	service.WithConversationSkills(&conversationSkillsStub{pinned: map[string]ConversationSkills{
		request.ConversationUUID: {ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(14)}},
	}})
	if _, err := service.StartCurrentApplication(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	input := admissions.requests[0].Input
	if got := catalogueNames(t, input.GetAttachedSkills()); len(got) != 1 || got[0] != "DeployCheck" {
		t.Fatalf("catalogue with a pin = %v", got)
	}
	if invoked := skillObjects(t, input.GetInvokedSkills()); len(invoked) != 1 || invoked[0]["name"] != "Pinned" {
		t.Fatalf("the pin applies: %#v", invoked)
	}

	off, offAdmissions := catalogueAgentService(t, `{"use_project_skills":true}`, catalogueStore())
	off.WithConversationSkills(&conversationSkillsStub{pinned: map[string]ConversationSkills{
		request.ConversationUUID: {ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(14)}, CatalogueOff: true},
	}})
	if _, err := off.StartCurrentApplication(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	offInput := offAdmissions.requests[0].Input
	if got := catalogueNames(t, offInput.GetAttachedSkills()); len(got) != 0 {
		t.Fatalf("conversation off: catalogue = %v", got)
	}
	if invoked := skillObjects(t, offInput.GetInvokedSkills()); len(invoked) != 1 {
		t.Fatalf("conversation off keeps the pin: %#v", invoked)
	}
}

// Decision 4: an unattended or heartbeat turn lists the mandate holder's
// skills, never the caller's (the agent owner's) access.
func TestAMandatedTurnListsTheMandateHoldersSkills(t *testing.T) {
	store := catalogueStore()
	service, admissions := catalogueAgentService(t, `{"use_project_skills":true}`, store)
	ctx := securitycontext.WithRunAuthority(context.Background(), securitycontext.RunAuthority{MandateID: "mandate-1", SubjectUserID: objectids.UserIDFromTestNumber(55)})
	if _, err := service.StartCurrentApplication(ctx, validCurrentApplicationStartRequest()); err != nil {
		t.Fatal(err)
	}
	if got := catalogueNames(t, admissions.requests[0].Input.GetAttachedSkills()); len(got) != 1 || got[0] != "OnlyFor55" {
		t.Fatalf("catalogue = %v", got)
	}
	if len(store.asked) != 1 || store.asked[0] != objectids.UserIDFromTestNumber(55) {
		t.Fatalf("listed for %v, want the mandate holder 55", store.asked)
	}
	// A mandate that acts for nobody gets no catalogue.
	nobody, nobodyAdmissions := catalogueAgentService(t, `{"use_project_skills":true}`, catalogueStore())
	ctx = securitycontext.WithRunAuthority(context.Background(), securitycontext.RunAuthority{MandateID: "mandate-autonomous"})
	if _, err := nobody.StartCurrentApplication(ctx, validCurrentApplicationStartRequest()); err != nil {
		t.Fatal(err)
	}
	if got := catalogueNames(t, nobodyAdmissions.requests[0].Input.GetAttachedSkills()); len(got) != 0 {
		t.Fatalf("no subject: catalogue = %v", got)
	}
}

// Decision 3, model chat: no version, so the conversation setting alone.
func TestAModelChatGetsTheCatalogueUnderTheConversationSetting(t *testing.T) {
	store := catalogueStore()
	resolverStore := &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(7)}
	service, admissions := adhocSkillsService(t, resolverStore)
	service.WithProjectSkills(store)
	request := adhocRequestWithPicks("hello")
	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if got := catalogueNames(t, admissions.requests[0].Input.GetAttachedSkills()); len(got) != 2 {
		t.Fatalf("model chat catalogue = %v", got)
	}

	off, offAdmissions := adhocSkillsService(t, resolverStore)
	off.WithProjectSkills(catalogueStore()).WithConversationSkills(&conversationSkillsStub{pinned: map[string]ConversationSkills{
		request.ConversationUUID: {CatalogueOff: true},
	}})
	if _, err := off.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if got := catalogueNames(t, offAdmissions.requests[0].Input.GetAttachedSkills()); len(got) != 0 {
		t.Fatalf("model chat, setting off: catalogue = %v", got)
	}
}

// A project that has only skills has nothing for Auto-discovery to find
// (ADR-0080): the turn is a plain model chat, and that chat has the skills.
func TestAProjectWithOnlySkillsReachesThemInAPlainChat(t *testing.T) {
	for _, mode := range []chatdiscovery.Mode{chatdiscovery.ModeGoverned, chatdiscovery.ModeGovernedToolkits} {
		service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(7)})
		service.WithProjectSkills(catalogueStore())
		service.WithDiscovery(chatdiscoveryapp.NewGate(modeSetting{mode: mode}).WithFindable(emptyLibrary{}))
		request := adhocRequestWithPicks("hello")
		request.OrchestratorEnabled = true
		if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		input := admissions.requests[0].Input
		if input.GetOrchestratorConfig() != nil {
			t.Errorf("%s: a project without a findable item got the Orchestrator", mode)
		}
		if got := catalogueNames(t, input.GetAttachedSkills()); len(got) != 2 {
			t.Errorf("%s: the plain chat has the skills %v, want both", mode, got)
		}
	}
}

// Decision 6: the Orchestrator's capability index loses its skills when the
// conversation turns the catalogue off, and never holds an untrusted skill.
func TestTheOrchestratorIndexObeysTheCatalogueRules(t *testing.T) {
	entries := []CapabilityEntry{
		{ID: objectids.ObjectIDFromTestNumber(1), Kind: "skill", Name: "Trusted", Trust: "trusted"},
		{ID: objectids.ObjectIDFromTestNumber(2), Kind: "skill", Name: "Foreign", Trust: "untrusted"},
		{ID: objectids.ObjectIDFromTestNumber(3), Kind: "agent", Name: "Helper"},
	}
	on := catalogueCapabilities(entries, true)
	if len(on) != 2 || on[0].Name != "Trusted" || on[1].Name != "Helper" {
		t.Fatalf("on = %+v", on)
	}
	off := catalogueCapabilities(entries, false)
	if len(off) != 1 || off[0].Name != "Helper" {
		t.Fatalf("off = %+v", off)
	}
}

type searchBackendStub struct {
	seen    SearchCapabilitiesRequest
	entries []CapabilityEntry
	out     *SearchCapabilitiesOutcome
}

func (s *searchBackendStub) SearchCapabilities(_ context.Context, req SearchCapabilitiesRequest) (SearchCapabilitiesOutcome, error) {
	s.seen = req
	if s.out != nil {
		return *s.out, nil
	}
	items, total := FilterAndRankCapabilities(s.entries, req)
	return SearchCapabilitiesOutcome{Items: items, TotalMatching: total}, nil
}

func (s *searchBackendStub) DescribeCapability(context.Context, DescribeCapabilityRequest) (DescribeCapabilityOutcome, error) {
	return DescribeCapabilityOutcome{}, ErrCapabilityNotFound
}

func (s *searchBackendStub) AdmitDelegatedLaunch(context.Context, AdmitDelegatedLaunchRequest) (AdmitDelegatedLaunchOutcome, error) {
	return AdmitDelegatedLaunchOutcome{}, ErrCapabilityNotFound
}

// ADR-0050 amendment 3: the Orchestrator's search ranks no skill, so its
// limit and its total count only what it returns.
func TestSearchCapabilitiesRanksNoSkill(t *testing.T) {
	backend := &searchBackendStub{entries: []CapabilityEntry{
		{ID: objectids.ObjectIDFromTestNumber(1), VersionID: objectids.ObjectIDFromTestNumber(1), Kind: "skill", Name: "Deploy skill", Trust: "trusted"},
		{ID: objectids.ObjectIDFromTestNumber(2), VersionID: objectids.ObjectIDFromTestNumber(1), Kind: "agent", Name: "Deploy agent", Trust: "not_required"},
	}}
	service, err := NewOrchestratorCapabilityService(backend)
	if err != nil {
		t.Fatal(err)
	}
	out, err := service.SearchCapabilities(context.Background(), SearchCapabilitiesRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), Query: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].Kind != "agent" || out.TotalMatching != 1 {
		t.Fatalf("items=%+v total=%d", out.Items, out.TotalMatching)
	}
	only, err := service.SearchCapabilities(context.Background(), SearchCapabilitiesRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), Kinds: []string{"skill"}})
	if err != nil || len(only.Items) != 0 || only.TotalMatching != 0 {
		t.Fatalf("a skills-only search must answer nothing: %+v %v", only, err)
	}
	if got := searchableCapabilityKinds([]string{"bogus"}); len(got) != 3 {
		t.Fatalf("an invalid-only filter reads as every kind but skill, got %v", got)
	}
}

type windowListerStub struct {
	limit int
	rows  []CurrentProjectSkill
}

func (s *windowListerStub) ResolveCurrentProjectSkills(context.Context, objectids.ProjectID, []objectids.SkillID) ([]CurrentProjectSkill, error) {
	return nil, nil
}

func (s *windowListerStub) ListActorVisibleProjectSkills(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, limit int) ([]CurrentProjectSkill, error) {
	s.limit = limit
	return s.rows, nil
}

// The catalogue reads a wider window than it holds, and a skill too large for
// the budget left is skipped, not the end of the list.
func TestCatalogueSkipsTooLargeSkillAndReadsAWiderWindow(t *testing.T) {
	big := strings.Repeat("x", 400)
	lister := &windowListerStub{rows: []CurrentProjectSkill{
		{SkillID: objectids.SkillIDFromTestNumber(1), BaseVersionID: objectids.SkillVersionIDFromTestNumber(11), Name: "Huge", Instructions: big},
		{SkillID: objectids.SkillIDFromTestNumber(2), BaseVersionID: objectids.SkillVersionIDFromTestNumber(12), Name: "Small", Instructions: "short"},
	}}
	service := &CurrentApplicationStartService{projectSkills: lister}
	got, err := service.resolveSkillCatalogue(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), nil, catalogueBudget{skills: 10, bytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	if lister.limit <= currentCatalogueMaxSkills {
		t.Fatalf("read window %d must exceed the catalogue's %d", lister.limit, currentCatalogueMaxSkills)
	}
	if len(got) != 1 || got[0]["name"] != "Small" {
		t.Fatalf("want only Small, got %+v", got)
	}
}

func TestDecodeSkillSnapshotsTakesEmptyAndKeepsDigits(t *testing.T) {
	none, err := decodeSkillSnapshots(nil)
	if err != nil || none != nil {
		t.Fatalf("empty bytes are no snapshots: %v %v", none, err)
	}
	got, err := decodeSkillSnapshots([]byte(`[{"skill_id":"00000000-0000-0000-0000-9007199254740993"}]`))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(got)
	if !strings.Contains(string(encoded), "9007199254740993") {
		t.Fatalf("an id lost its digits: %s", encoded)
	}
}
