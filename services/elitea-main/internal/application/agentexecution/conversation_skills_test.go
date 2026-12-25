package agentexecution

// Conversation skills (ADR-0050 amendment 1, A1.2; skills epic story S3): the
// skills pinned to a conversation join every turn of that conversation, on both
// start contracts, ahead of the message's own picks.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type conversationSkillsStub struct {
	pinned map[string]ConversationSkills
	err    error
	calls  int
	asked  string
}

func (stub *conversationSkillsStub) ResolveConversationSkills(_ context.Context, _ objectids.ProjectID, conversationUUID string) (ConversationSkills, error) {
	stub.calls++
	stub.asked = conversationUUID
	if stub.err != nil {
		return ConversationSkills{}, stub.err
	}
	return stub.pinned[conversationUUID], nil
}

func pinnedConversation(request CurrentAdhocStartRequest, pins ConversationSkills) *conversationSkillsStub {
	return &conversationSkillsStub{pinned: map[string]ConversationSkills{request.ConversationUUID: pins}}
}

func listingSkill(listing, version uint64, name, instructions string) CurrentListingSkill {
	return CurrentListingSkill{ListingID: objectids.V4FromTestNumber[objectids.ListingID](listing), VersionID: objectids.SkillVersionIDFromTestNumber(version), Name: name, Description: name + " d", Instructions: instructions}
}

func TestAConversationPinAppliesToTheTurnWithoutBeingPicked(t *testing.T) {
	stub := &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1), skills: map[objectids.SkillID]CurrentProjectSkill{
		objectids.SkillIDFromTestNumber(4): projectSkill(4, "Triage", "Triage steps"), objectids.SkillIDFromTestNumber(5): projectSkill(5, "Release", "Release steps"),
	}}
	service, admissions := adhocSkillsService(t, stub)
	request := adhocRequestWithPicks("what now?", objectids.SkillIDFromTestNumber(5))
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	pins := pinnedConversation(request, ConversationSkills{ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(4)}})
	service.WithConversationSkills(pins)

	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatalf("StartCurrentAdhoc() error = %v", err)
	}
	invoked := skillObjects(t, admissions.requests[0].Input.GetInvokedSkills())
	if len(invoked) != 2 || invoked[0]["name"] != "Triage" || invoked[1]["name"] != "Release" {
		t.Fatalf("the pin comes first, then the pick: %#v", invoked)
	}
	if pins.asked != request.ConversationUUID {
		t.Fatalf("the pins were read for %q", pins.asked)
	}
	if !bytes.Equal(admissions.requests[0].Input.GetUserInput(), []byte(`"what now?"`)) {
		t.Fatalf("worker input = %s", admissions.requests[0].Input.GetUserInput())
	}
}

func TestAPinThatIsAlsoPickedIsAppliedOnce(t *testing.T) {
	stub := &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1), skills: map[objectids.SkillID]CurrentProjectSkill{objectids.SkillIDFromTestNumber(4): projectSkill(4, "Triage", "Triage steps")}}
	service, admissions := adhocSkillsService(t, stub)
	request := adhocRequestWithPicks("use ~Triage", objectids.SkillIDFromTestNumber(4))
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	service.WithConversationSkills(pinnedConversation(request, ConversationSkills{ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(4)}}))

	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if invoked := skillObjects(t, admissions.requests[0].Input.GetInvokedSkills()); len(invoked) != 1 {
		t.Fatalf("invoked = %#v", invoked)
	}
}

// #4091: `first` is pinned and the message is "~first hi". The skill's text
// goes to the worker once, as an invoked skill; the message goes without the `~`.
func TestAPinnedSkillCalledByNameReachesTheWorkerWithItsInstructions(t *testing.T) {
	stub := &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1), skills: map[objectids.SkillID]CurrentProjectSkill{objectids.SkillIDFromTestNumber(4): projectSkill(4, "first", "Start each answer with FIRST-SKILL.")}}
	service, admissions := adhocSkillsService(t, stub)
	request := adhocRequestWithPicks("~first hi", objectids.SkillIDFromTestNumber(4))
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	service.WithConversationSkills(pinnedConversation(request, ConversationSkills{ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(4)}}))

	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	input := admissions.requests[0].Input
	invoked := skillObjects(t, input.GetInvokedSkills())
	if len(invoked) != 1 || invoked[0]["name"] != "first" || invoked[0]["instructions"] != "Start each answer with FIRST-SKILL." {
		t.Fatalf("invoked = %#v", invoked)
	}
	if !bytes.Equal(input.GetUserInput(), []byte(`"first hi"`)) {
		t.Fatalf("worker input = %s", input.GetUserInput())
	}
}

// A pinned listing version is frozen from the listing, untrusted, with an id
// that names the listing and the version; nothing about it is a project skill.
func TestAPinnedListingVersionIsFrozenUntrusted(t *testing.T) {
	service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1)})
	request := adhocRequestWithPicks("go")
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	service.WithConversationSkills(pinnedConversation(request, ConversationSkills{
		Listing: []CurrentListingSkill{listingSkill(9, 12, "Reviewer", "Review steps")},
	}))

	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatalf("StartCurrentAdhoc() error = %v", err)
	}
	invoked := skillObjects(t, admissions.requests[0].Input.GetInvokedSkills())
	if len(invoked) != 1 {
		t.Fatalf("invoked = %#v", invoked)
	}
	got := invoked[0]
	listing := objectids.V4FromTestNumber[objectids.ListingID](9).String()
	if got["id"] != "listing:"+listing+":version:"+objectids.SkillVersionIDFromTestNumber(12).String() || got["scope"] != "marketplace:"+listing+":"+objectids.SkillVersionIDFromTestNumber(12).String() || got["trust"] != "untrusted" ||
		got["instructions"] != "Review steps" || got["revision"] != currentInstructionRevision("Review steps") ||
		got["skill_id"] != nil {
		t.Fatalf("listing snapshot = %#v", got)
	}
	if _, leaked := got["pinned"]; leaked {
		t.Fatalf("the internal pin marker must not reach the worker: %#v", got)
	}
}

// projectSkillsNamed are project skills 1..count, named Skill-1 and so on.
func projectSkillsNamed(count int64, instructions string) map[objectids.SkillID]CurrentProjectSkill {
	skills := make(map[objectids.SkillID]CurrentProjectSkill, count)
	for id := int64(1); id <= count; id++ {
		skills[objectids.SkillIDFromTestNumber(uint64(id))] = projectSkill(id, fmt.Sprintf("Skill-%d", id), instructions)
	}
	return skills
}

func invokedNames(t *testing.T, raw []byte) []string {
	t.Helper()
	var names []string
	for _, skill := range skillObjects(t, raw) {
		name, _ := skill["name"].(string)
		names = append(names, name)
	}
	return names
}

// #4090: five pins do not block a skill the message names; five pins and five
// named skills all reach the worker, and the sixth named skill is refused.
func TestFivePinsAndFiveNamedSkillsAreApplied(t *testing.T) {
	service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1), skills: projectSkillsNamed(11, "steps")})
	request := adhocRequestWithPicks("~Skill-6 say hello", objectids.SkillIDFromTestNumber(6))
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	service.WithConversationSkills(pinnedConversation(request, ConversationSkills{
		ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(1), objectids.SkillIDFromTestNumber(2), objectids.SkillIDFromTestNumber(3), objectids.SkillIDFromTestNumber(4)},
		Listing:         []CurrentListingSkill{listingSkill(9, 12, "Reviewer", "Review steps")},
	}))
	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatalf("five pins and one named skill: error = %v", err)
	}
	if got := invokedNames(t, admissions.requests[0].Input.GetInvokedSkills()); len(got) != 6 || got[0] != "Skill-6" {
		t.Fatalf("invoked = %v", got)
	}

	request.ProjectSkillIDs = []objectids.SkillID{objectids.SkillIDFromTestNumber(6), objectids.SkillIDFromTestNumber(7), objectids.SkillIDFromTestNumber(8), objectids.SkillIDFromTestNumber(9), objectids.SkillIDFromTestNumber(10)}
	request.QuestionID = "00000000-0000-4000-8000-0000000000b2"
	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatalf("five pins and five named skills: error = %v", err)
	}
	if got := invokedNames(t, admissions.requests[1].Input.GetInvokedSkills()); len(got) != 10 {
		t.Fatalf("invoked = %v, want all ten", got)
	}

	// `~Reviewer` names a pinned listing: with five picks it is the sixth
	// named skill.
	request.UserInput = "~Reviewer look"
	request.QuestionID = "00000000-0000-4000-8000-0000000000b3"
	_, err := service.StartCurrentAdhoc(context.Background(), request)
	var limit *SkillInvocationLimitError
	if !errors.As(err, &limit) || limit.Count != 6 || limit.Pinned {
		t.Fatalf("six named skills: error = %v", err)
	}
	if len(admissions.requests) != 2 {
		t.Fatal("nothing more may be admitted over the limit")
	}
}

// A skill that is pinned and named counts once, as named, and is held to the
// rules of a named skill: one the caller cannot read refuses the message.
func TestAPinThatIsAlsoNamedCountsAsNamed(t *testing.T) {
	service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1), skills: projectSkillsNamed(9, "steps")})
	request := adhocRequestWithPicks("go", objectids.SkillIDFromTestNumber(5), objectids.SkillIDFromTestNumber(6), objectids.SkillIDFromTestNumber(7), objectids.SkillIDFromTestNumber(8), objectids.SkillIDFromTestNumber(9))
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	pins := pinnedConversation(request, ConversationSkills{ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(1), objectids.SkillIDFromTestNumber(2), objectids.SkillIDFromTestNumber(3), objectids.SkillIDFromTestNumber(4), objectids.SkillIDFromTestNumber(5)}})
	service.WithConversationSkills(pins)
	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatalf("error = %v", err)
	}
	if got := invokedNames(t, admissions.requests[0].Input.GetInvokedSkills()); len(got) != 9 {
		t.Fatalf("invoked = %v, want nine skills, each once", got)
	}

	request.ProjectSkillIDs = []objectids.SkillID{objectids.SkillIDFromTestNumber(77)}
	request.QuestionID = "00000000-0000-4000-8000-0000000000b2"
	pins.pinned[request.ConversationUUID] = ConversationSkills{ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(77)}}
	if _, err := service.StartCurrentAdhoc(context.Background(), request); !errors.Is(err, ErrProjectSkillUnknown) {
		t.Fatalf("a named skill the caller cannot read: error = %v", err)
	}
}

// The runtime holds one skill per name: the named one is applied, not the pin.
func TestAPinGivesWayToANamedSkillOfItsName(t *testing.T) {
	service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1), skills: map[objectids.SkillID]CurrentProjectSkill{
		objectids.SkillIDFromTestNumber(4): projectSkill(4, "reviewer", "Project steps"),
	}})
	request := adhocRequestWithPicks("~reviewer go", objectids.SkillIDFromTestNumber(4))
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	service.WithConversationSkills(pinnedConversation(request, ConversationSkills{
		Listing: []CurrentListingSkill{listingSkill(9, 12, "Reviewer", "Listing steps")},
	}))
	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatalf("error = %v", err)
	}
	invoked := skillObjects(t, admissions.requests[0].Input.GetInvokedSkills())
	if len(invoked) != 1 || invoked[0]["instructions"] != "Project steps" {
		t.Fatalf("invoked = %#v", invoked)
	}
}

// Pinned and named skills share 64 KiB of text. Over it the turn is refused,
// never cut, and the refusal names the largest skill.
func TestPinnedAndNamedSkillsShareTheTextLimit(t *testing.T) {
	skills := projectSkillsNamed(10, strings.Repeat("x", 6*1024))
	skills[objectids.SkillIDFromTestNumber(3)] = projectSkill(3, "Skill-3", strings.Repeat("x", 20*1024))
	service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1), skills: skills})
	request := adhocRequestWithPicks("go", objectids.SkillIDFromTestNumber(6), objectids.SkillIDFromTestNumber(7), objectids.SkillIDFromTestNumber(8), objectids.SkillIDFromTestNumber(9), objectids.SkillIDFromTestNumber(10))
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	service.WithConversationSkills(pinnedConversation(request, ConversationSkills{ProjectSkillIDs: []objectids.SkillID{objectids.SkillIDFromTestNumber(1), objectids.SkillIDFromTestNumber(2), objectids.SkillIDFromTestNumber(3), objectids.SkillIDFromTestNumber(4), objectids.SkillIDFromTestNumber(5)}}))
	_, err := service.StartCurrentAdhoc(context.Background(), request)
	var limit *SkillTextLimitError
	if !errors.As(err, &limit) || !errors.Is(err, ErrProjectSkillsTooLarge) || limit.Bytes != 74*1024 ||
		limit.Largest != "Skill-3" || limit.LargestBytes != 20*1024 || !limit.LargestPinned {
		t.Fatalf("error = %#v", err)
	}
	if len(admissions.requests) != 0 {
		t.Fatal("nothing may be admitted")
	}
}

// A pin of the agent's own skill is still only a pin: it leaves room for five
// named skills on an agent turn.
func TestAPinOfTheAgentsOwnSkillDoesNotCountAsNamed(t *testing.T) {
	picks := make([]CurrentProjectSkill, 0, 5)
	for id := int64(10); id < 15; id++ {
		picks = append(picks, projectSkill(id, fmt.Sprintf("Pick-%d", id), "steps"))
	}
	pin := map[string]any{
		"skill_id": "00000000-0000-0000-0000-000000000001", "skill_version_id": "00000000-0000-0000-0000-000000000011", "id": "skill:00000000-0000-0000-0000-000000000001:version:00000000-0000-0000-0000-000000000011", "name": "Release",
		"instructions": "Release steps", "revision": "r", "scope": "project:00000000-0000-0000-0000-000000000007", "pinned": true,
	}
	skills := append([]map[string]any{pin}, frozenSnapshot(t, context.Background(), picks...)...)
	projection, err := projectCurrentApplicationSkills("hello", []byte(versionWithOneSkill), skills)
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	if invoked := decodeCurrentSkillList(t, projection.invoked); len(invoked) != 6 {
		t.Fatalf("invoked = %#v", invoked)
	}
	if strings.Contains(string(projection.invoked)+string(projection.attached), "pinned") {
		t.Fatal("the internal pin marker must not reach the worker")
	}
	if _, err := projectCurrentApplicationSkills("~Release hello", []byte(versionWithOneSkill), skills); !errors.Is(err, ErrProjectSkillsTooMany) {
		t.Fatalf("six named skills: error = %v", err)
	}
}

func TestAPinThatCannotBeReadRefusesTheTurn(t *testing.T) {
	service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1)})
	request := adhocRequestWithPicks("go")
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	service.WithConversationSkills(&conversationSkillsStub{err: ErrProjectSkillUnknown})

	if _, err := service.StartCurrentAdhoc(context.Background(), request); !errors.Is(err, ErrProjectSkillUnknown) {
		t.Fatalf("error = %v", err)
	}
	if len(admissions.requests) != 0 {
		t.Fatal("nothing may be admitted")
	}
}

func TestAConversationWithoutPinsReadsNothingExtra(t *testing.T) {
	service, admissions := adhocSkillsService(t, &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(1)})
	request := adhocRequestWithPicks("follow up")
	request.ProjectID = objectids.ProjectIDFromTestNumber(1)
	stub := &conversationSkillsStub{pinned: map[string]ConversationSkills{}}
	service.WithConversationSkills(stub)

	if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if got := admissions.requests[0].Input.GetInvokedSkills(); !bytes.Equal(got, []byte(`[]`)) {
		t.Fatalf("invoked = %s", got)
	}
	if stub.calls != 1 {
		t.Fatalf("the pins are read once per turn, calls = %d", stub.calls)
	}
}

// On an agent turn a pin never refuses the conversation: a name the agent's
// own skill already holds drops the PIN, while a message's PICK of such a name
// still refuses, as before.
func TestAPinWhoseNameTheAgentAlreadyHoldsIsDroppedNotRefused(t *testing.T) {
	other := projectSkill(77, "Release", "Project release steps")
	pin := map[string]any{
		"skill_id": other.SkillID, "skill_version_id": other.BaseVersionID, "name": other.Name, "version_name": "base",
		"description": other.Description, "icon_meta": nil, "instructions": other.Instructions,
		"id": "skill:00000000-0000-0000-0000-000000000077:version:00000000-0000-0000-0000-000000001077", "revision": currentInstructionRevision(other.Instructions), "scope": "project:00000000-0000-0000-0000-000000000007",
		"pinned": true,
	}
	projection, err := projectCurrentApplicationSkills("hello", []byte(versionWithOneSkill), []map[string]any{pin})
	if err != nil {
		t.Fatalf("a conflicting pin must not refuse the turn: %v", err)
	}
	if strings.Contains(string(projection.invoked), "Project release steps") {
		t.Fatalf("the dropped pin was applied: %s", projection.invoked)
	}

	pick := map[string]any{}
	for key, value := range pin {
		pick[key] = value
	}
	delete(pick, "pinned")
	if _, err := projectCurrentApplicationSkills("hello", []byte(versionWithOneSkill), []map[string]any{pick}); !errors.Is(err, ErrProjectSkillNameConflict) {
		t.Fatalf("a conflicting pick still refuses: %v", err)
	}
}
