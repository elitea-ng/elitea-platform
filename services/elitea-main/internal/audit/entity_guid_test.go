package audit

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestGUIDNamesTheEntityOfAnyTypedIDAndTheZeroIDNamesNone(t *testing.T) {
	if GUID(objectids.ApplicationID{}) != nil || GUID(objectids.ProjectID{}) != nil {
		t.Fatal("the zero id must give nil")
	}
	agent := objectids.ApplicationIDFromTestNumber(7)
	got := GUID(agent)
	if got == nil || got.String() != agent.String() {
		t.Fatalf("GUID(agent) = %v, want %s", got, agent)
	}
	if GUID(objectids.ToolkitIDFromTestNumber(3)) == nil || GUID(objectids.SkillVersionIDFromTestNumber(3)) == nil ||
		GUID(objectids.ConversationIDFromTestNumber(3)) == nil || GUID(objectids.ProjectIDFromTestNumber(3)) == nil {
		t.Fatal("every typed id gives a GUID")
	}
}

func TestAnnotateKeepsTheEntityGUIDAndAnEmptyOneChangesNothing(t *testing.T) {
	ctx, slot := ContextWithAnnotationSlot(context.Background())
	skill := objectids.SkillIDFromTestNumber(9)
	Annotate(ctx, Annotation{EntityType: "skill", EntityGUID: GUID(skill)})
	Annotate(ctx, Annotation{Action: "x"})
	annotation, ok := slot.Read()
	if !ok || annotation.EntityGUID == nil || annotation.EntityGUID.String() != skill.String() {
		t.Fatalf("annotation = %+v", annotation)
	}
}

func TestAnEntityGUIDRowUsesTheGUIDStatementAndDropsTheNumber(t *testing.T) {
	number := int64(5)
	toolkit := objectids.ToolkitIDFromTestNumber(4)
	e := normalize(context.Background(), Event{EventType: EventTypeAPI, Action: "a", EntityType: "toolkit", EntityID: &number, EntityGUID: GUID(toolkit)})
	statement, arguments := insertStatement(e)
	if statement != insertGUIDSQL {
		t.Fatal("a row with an entity GUID must use the GUID statement")
	}
	if len(arguments) != 35 {
		t.Fatalf("%d arguments, want 35", len(arguments))
	}
	if arguments[3] != nil {
		t.Fatalf("no project: project_guid argument = %v", arguments[3])
	}
	if got := arguments[12]; got != (*int64)(nil) {
		t.Fatalf("entity_id argument = %v, want NULL beside a GUID", got)
	}
	if got, ok := arguments[34].([16]byte); !ok || got != [16]byte(toolkit) {
		t.Fatalf("entity_guid argument = %v", arguments[34])
	}
	plain := normalize(context.Background(), Event{EventType: EventTypeAPI, Action: "a", EntityType: "user", EntityID: &number})
	if statement, arguments = insertStatement(plain); statement != insertSQL || len(arguments) != 25 {
		t.Fatal("a row of a number keeps the old statement")
	}
}
