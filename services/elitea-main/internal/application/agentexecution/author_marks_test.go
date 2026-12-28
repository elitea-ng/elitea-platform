package agentexecution

// ADR-0058 E1.18a (#2566): Main marks each part the worker envelopes with
// its source record and whether its author is the asking user, from its
// own records, never from the request body.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

func TestUntrustedSkillSnapshotCarriesItsAuthorMarks(t *testing.T) {
	mine := projectSkill(4, "Triage", "Triage steps")
	mine.Untrusted, mine.PublisherProjectID, mine.AuthorID = true, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(12)
	theirs := projectSkill(5, "Deploy", "Deploy steps")
	theirs.Untrusted, theirs.PublisherProjectID, theirs.AuthorID = true, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(99)
	stub := &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(7), skills: map[objectids.SkillID]CurrentProjectSkill{objectids.SkillIDFromTestNumber(4): mine, objectids.SkillIDFromTestNumber(5): theirs}}
	service := (&CurrentApplicationStartService{}).WithProjectSkills(stub)

	snapshots, err := service.resolveProjectSkillIDs(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(12), []objectids.SkillID{objectids.SkillIDFromTestNumber(4), objectids.SkillIDFromTestNumber(5)})
	if err != nil || len(snapshots) != 2 {
		t.Fatalf("snapshots=%#v err=%v", snapshots, err)
	}
	if snapshots[0]["record"] != objectids.SkillVersionIDFromTestNumber(1004).String() || snapshots[0]["author_is_actor"] != true {
		t.Fatalf("a skill the asker wrote in another project: %#v", snapshots[0])
	}
	if snapshots[1]["record"] != objectids.SkillVersionIDFromTestNumber(1005).String() || snapshots[1]["author_is_actor"] != false {
		t.Fatalf("a skill another person wrote: %#v", snapshots[1])
	}
}

// A trusted snapshot keeps the bytes (and so the digest) every earlier turn
// froze: no author marks, whoever asks. The fixture is the frozen shape.
func TestTrustedSkillSnapshotKeepsItsFrozenBytes(t *testing.T) {
	skill := projectSkill(4, "Triage", "Triage steps")
	skill.AuthorID = objectids.UserIDFromTestNumber(12)
	stub := &projectSkillResolverStub{project: objectids.ProjectIDFromTestNumber(7), skills: map[objectids.SkillID]CurrentProjectSkill{objectids.SkillIDFromTestNumber(4): skill}}
	service := (&CurrentApplicationStartService{}).WithProjectSkills(stub)

	snapshots, err := service.resolveProjectSkillIDs(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(12), []objectids.SkillID{objectids.SkillIDFromTestNumber(4)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(snapshots[0])
	if err != nil {
		t.Fatal(err)
	}
	want := `{"description":"Triage d","icon_meta":null,"id":"skill:00000000-0000-0000-0000-000000000004:version:00000000-0000-0000-0000-000000001004","instructions":"Triage steps",` +
		`"name":"Triage","revision":"` + currentInstructionRevision("Triage steps") +
		`","scope":"project:00000000-0000-0000-0000-000000000007","skill_id":"00000000-0000-0000-0000-000000000004","skill_version_id":"00000000-0000-0000-0000-000000001004","version_name":"base"}`
	if string(got) != want {
		t.Fatalf("trusted snapshot changed:\n got %s\nwant %s", got, want)
	}
}

func TestCurrentTurnAttachmentMarksComeFromTheAdmittedTurn(t *testing.T) {
	const question = "11111111-1111-4111-8111-111111111111"
	const person = "22222222-2222-4222-8222-222222222222"
	cases := []struct {
		name  string
		floor *FloorTurn
		want  attachmentAuthorMarks
	}{
		{"the asker's question", nil, attachmentAuthorMarks{Record: question, AuthorIsActor: true}},
		{"an addressed agent answers the person's question", &FloorTurn{Cause: turntaking.CauseHumanMessage, ReplyToQuestionID: person}, attachmentAuthorMarks{Record: person, AuthorIsActor: true}},
		{"an agent mention's question is the agent's", &FloorTurn{Cause: turntaking.CauseAgentMention, FromParticipantID: objectids.ParticipantIDFromTestNumber(3)}, attachmentAuthorMarks{Record: question}},
	}
	for _, tc := range cases {
		if got := currentTurnAttachmentMarks(question, tc.floor); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestInputAttachmentMarksRideOnlyTheMarkerAndNeverTheStoredContent(t *testing.T) {
	const question = "11111111-1111-4111-8111-111111111111"
	attachments, err := currentTurnAttachments(question, "33333333-3333-4333-8333-333333333333",
		[]CurrentTurnAttachmentRef{{Bucket: "chat-attachments", Name: "33333333-3333-4333-8333-333333333333/plan.pdf"}})
	if err != nil {
		t.Fatal(err)
	}
	stored := string(attachments[0].Content)
	var chunks []map[string]any
	if err := json.Unmarshal(currentTurnInputAttachments(attachments, attachmentAuthorMarks{Record: question, AuthorIsActor: true}), &chunks); err != nil {
		t.Fatal(err)
	}
	marker, _ := chunks[0][attachmentExtractionMarkerKey].(map[string]any)
	if marker["record"] != question || marker["author_is_actor"] != true || marker["item_id"] != attachments[0].ItemID {
		t.Fatalf("marker = %#v", marker)
	}
	if string(attachments[0].Content) != stored {
		t.Fatal("the stored content changed")
	}
	var storedChunks []map[string]any
	_ = json.Unmarshal(attachments[0].Content, &storedChunks)
	if storedMarker, _ := storedChunks[0][attachmentExtractionMarkerKey].(map[string]any); storedMarker["record"] != nil || storedMarker["author_is_actor"] != nil {
		t.Fatalf("the stored marker carries author marks: %#v", storedMarker)
	}
	// A chunk without a marker is unchanged.
	plain := json.RawMessage(`{"type":"text","text":"x"}`)
	if got := (attachmentAuthorMarks{Record: question, AuthorIsActor: true}).mark(plain); string(got) != string(plain) {
		t.Fatalf("plain chunk = %s", got)
	}
}

// Review of #3253: the marker keeps the bytes of every other value (a large
// integer is not round-tripped through float64), and a record the worker
// would refuse adds no marks rather than failing the turn.
func TestInputAttachmentMarksKeepOtherBytesAndDropABadRecord(t *testing.T) {
	chunk := json.RawMessage(`{"type":"text","text":"h","elitea_attachment":{"item_id":12345678901234567890,"name":"a/b.pdf"}}`)
	got := (attachmentAuthorMarks{Record: "g-1", AuthorIsActor: true}).mark(chunk)
	if !strings.Contains(string(got), `"item_id":12345678901234567890`) ||
		!strings.Contains(string(got), `"record":"g-1"`) || !strings.Contains(string(got), `"author_is_actor":true`) {
		t.Fatalf("marked = %s", got)
	}
	for _, bad := range []string{"", "a b", "x\"y", strings.Repeat("a", 129)} {
		if out := (attachmentAuthorMarks{Record: bad, AuthorIsActor: true}).mark(chunk); string(out) != string(chunk) {
			t.Fatalf("record %q: %s", bad, out)
		}
	}
	if !validAuthorRecord(strings.Repeat("a", 128)) || !validAuthorRecord("11111111-1111-4111-8111-111111111111") {
		t.Fatal("a valid record refused")
	}
}

// The snapshot is built in Go and goes to the runtime items without a JSON
// round trip, so its ids must be numbers the item builder reads (typed ids in
// the map were read as 0).
func TestProjectSkillSnapshotIDsReachTheRuntimeItems(t *testing.T) {
	skill := projectSkill(4, "Triage", "Triage steps")
	skill.Untrusted, skill.PublisherProjectID, skill.AuthorID = true, objectids.ProjectIDFromTestNumber(3), objectids.UserIDFromTestNumber(12)
	snapshot, err := buildCurrentProjectSkillSnapshot("project:00000000-0000-0000-0000-000000000007", objectids.UserIDFromTestNumber(12), skill)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"skill_id", "skill_version_id", "publisher_project_id"} {
		if _, ok := snapshot[key].(string); !ok {
			t.Fatalf("%s is %T, want string (GUID text)", key, snapshot[key])
		}
	}
	items := buildSkillExecutionItems([]map[string]any{snapshot}, nil, nil)
	if len(items) != 1 {
		t.Fatalf("items=%v", items)
	}
	if items[0].GetSkillId() != objectids.SkillIDFromTestNumber(4).String() || items[0].GetSkillVersionId() != objectids.SkillVersionIDFromTestNumber(1004).String() || items[0].GetPublisherProjectId() != objectids.ProjectIDFromTestNumber(3).String() {
		t.Fatalf("ids lost: skill=%s version=%s publisher=%s",
			items[0].GetSkillId(), items[0].GetSkillVersionId(), items[0].GetPublisherProjectId())
	}
}
