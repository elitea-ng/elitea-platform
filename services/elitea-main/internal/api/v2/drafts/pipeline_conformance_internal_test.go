package drafts

// A1.6 check 8, second sentence: a draft cannot create a toolkit, secret, rule
// or agent. The proof is by shape, not by one scenario: the handler holds a
// model call, a permission lookup and readers, and a reader has no method that
// writes. A new dependency that can write (a repository with Create, a
// database pool, a client) fails this test before any behaviour test could
// notice it.

import (
	"reflect"
	"strings"
	"testing"
)

// writeVerbs start the name of a method that changes platform state.
var writeVerbs = []string{
	"Create", "Insert", "Update", "Upsert", "Save", "Store", "Put", "Set", "Add", "Append", "Write", "Delete", "Remove",
	"Archive", "Publish", "Rename", "Patch", "Grant", "Revoke", "Enable", "Disable", "Rotate", "Run", "Execute", "Send",
}

// allowedNonInterfaces are the only fields that are not interfaces: a check
// the save runs on the draft (cycles and depth), which reads and answers an error.
var allowedNonInterfaces = map[string]bool{"CompositionCheck": true}

func TestTheDraftHandlerHoldsNoCapabilityThatCanWrite(t *testing.T) {
	handler := reflect.TypeOf(Handler{})
	for i := 0; i < handler.NumField(); i++ {
		field := handler.Field(i)
		if field.Type.Kind() != reflect.Interface && allowedNonInterfaces[field.Type.Name()] {
			continue
		}
		if field.Type.Kind() != reflect.Interface {
			t.Errorf("field %s is a %s: a draft handler holds interfaces and the composition check only, so a repository or a pool cannot hide in it", field.Name, field.Type)
			continue
		}
		for m := 0; m < field.Type.NumMethod(); m++ {
			name := field.Type.Method(m).Name
			for _, verb := range writeVerbs {
				if strings.HasPrefix(name, verb) {
					t.Errorf("field %s (%s) has the method %s: a draft would be able to write", field.Name, field.Type, name)
				}
			}
		}
	}
	if handler.NumField() == 0 {
		t.Fatal("the handler has no fields to check")
	}
}

// The check above only means something if it can fail.
func TestTheWriteCheckSeesAWritingMethod(t *testing.T) {
	type writer interface{ CreateToolkit() }
	method := reflect.TypeOf((*writer)(nil)).Elem().Method(0).Name
	found := false
	for _, verb := range writeVerbs {
		found = found || strings.HasPrefix(method, verb)
	}
	if !found {
		t.Fatalf("%s is not recognised as a write", method)
	}
}
