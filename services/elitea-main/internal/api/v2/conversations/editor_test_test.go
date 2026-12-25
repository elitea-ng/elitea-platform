package conversations

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The ids of a saved application in the project: GUIDs (ADR-0068).
const (
	editorTestProject      = "00000000-0000-0000-0000-000000000007"
	editorTestOtherProject = "00000000-0000-0000-0000-000000000008"
	editorTestApplication  = "00000000-0000-4000-8000-000000000012"
	editorTestVersion      = "00000000-0000-4000-8000-000000000019"
)

func testConversation() Conversation {
	return Conversation{Source: EditorTestSource, Participants: []Participant{{EntityName: "application", EntityMeta: map[string]any{"id": editorTestApplication, "project_id": editorTestProject}, EntitySettings: map[string]any{"version_id": editorTestVersion}}}}
}
func TestEditorTestIdentityServerAuthority(t *testing.T) {
	identity, err := EditorTestIdentity(testConversation(), objectids.UserIDFromTestNumber(41), editorTestProject)
	if err != nil || identity.ActorID != "00000000-0000-0000-0000-000000000041" || identity.ProjectID != editorTestProject || identity.ApplicationID != editorTestApplication || identity.ApplicationVersionID != editorTestVersion {
		t.Fatalf("identity=%+v err=%v", identity, err)
	}
	cases := map[string]func(*Conversation){
		"actor spoof":                 func(c *Conversation) { c.Meta = map[string]any{EditorTestSource: map[string]any{"actor_id": "99"}} },
		"foreign project":             func(c *Conversation) { c.Participants[0].EntityMeta["project_id"] = editorTestOtherProject },
		"missing version":             func(c *Conversation) { delete(c.Participants[0].EntitySettings, "version_id") },
		"fractional version":          func(c *Conversation) { c.Participants[0].EntitySettings["version_id"] = 1.5 },
		"extra user":                  func(c *Conversation) { c.Participants = append(c.Participants, Participant{EntityName: "user"}) },
		"a number as the application": func(c *Conversation) { c.Participants[0].EntityMeta["id"] = "12" },
		"unsaved application":         func(c *Conversation) { c.Participants[0].EntityMeta["id"] = "00000000-0000-0000-0000-000000000000" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			c := testConversation()
			change(&c)
			if _, err := EditorTestIdentity(c, objectids.UserIDFromTestNumber(41), editorTestProject); err == nil {
				t.Fatal("accepted invalid identity")
			}
		})
	}
}
func TestEditorTestIdentityImmutableUpdate(t *testing.T) {
	current := testConversation()
	identity, _ := EditorTestIdentity(current, objectids.UserIDFromTestNumber(41), editorTestProject)
	encoded, _ := json.Marshal(identity)
	var decoded any
	_ = json.Unmarshal(encoded, &decoded)
	current.Meta = map[string]any{EditorTestSource: decoded, "is_hidden": true, "single_participant": map[string]any{"id": editorTestApplication}}
	update := Conversation{Meta: map[string]any{"steps_limit": float64(10)}}
	if err := PreserveEditorTestUpdate(current, &update); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(update.Meta[EditorTestSource], decoded) || update.Meta["is_hidden"] != true {
		t.Fatal("reserved context lost")
	}
	for _, key := range []string{EditorTestSource, "single_participant", "is_hidden"} {
		update = Conversation{Meta: map[string]any{key: false}}
		if err := PreserveEditorTestUpdate(current, &update); err == nil {
			t.Fatalf("changed %s accepted", key)
		}
	}
	public := false
	update = Conversation{IsPrivate: &public}
	if err := PreserveEditorTestUpdate(current, &update); err == nil {
		t.Fatal("published Test accepted")
	}
	ordinary := Conversation{Source: "elitea"}
	update = Conversation{Meta: map[string]any{EditorTestSource: decoded}}
	if err := PreserveEditorTestUpdate(ordinary, &update); err == nil {
		t.Fatal("ordinary row acquired Test authority")
	}
	update = Conversation{Name: "renamed"}
	if err := PreserveEditorTestUpdate(ordinary, &update); err != nil {
		t.Fatal(err)
	}
}
