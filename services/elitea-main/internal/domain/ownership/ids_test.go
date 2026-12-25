package ownership_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
)

// The point of the package: the two meanings are two TYPES, not two ints.
//
// Issue #533 measured what one shared type costs. `owner_id` holds a project in
// one tenant table and a user in the next, both are INTEGER, and the compiler
// accepted either number in either place. A wrong value reached a row and was
// visible only to a reader who joined the column.
func TestProjectIDAndUserIDAreDifferentTypes(t *testing.T) {
	t.Parallel()

	project := reflect.TypeOf(ownership.ProjectID{})
	user := reflect.TypeOf(ownership.UserID{})

	if project == user {
		t.Fatal("ProjectID and UserID are the same type, so one can be passed where the other belongs")
	}
	// A GUID and a number are not even convertible: a user id cannot reach a
	// project column by a conversion either.
	if project.ConvertibleTo(user) || user.ConvertibleTo(project) {
		t.Error("the two types are convertible to each other")
	}
	// Assignment without a conversion is what must fail, and it does: the two
	// named types are not assignable to each other. reflect states the same
	// rule the compiler applies at every call site.
	if project.AssignableTo(user) || user.AssignableTo(project) {
		t.Error("one id type is assignable to the other, so a swapped argument still compiles")
	}
}

func TestNewProjectIDRefusesWhatCannotNameAProject(t *testing.T) {
	t.Parallel()

	// The zero id and the nil GUID are the same value: no project.
	if _, err := ownership.NewProjectID(objectids.ProjectID{}); !errors.Is(err, ownership.ErrNotAProjectID) {
		t.Errorf("NewProjectID(zero) = %v, want ErrNotAProjectID", err)
	}
	project := objectids.ProjectIDFromTestNumber(42)
	id, err := ownership.NewProjectID(project)
	if err != nil {
		t.Fatalf("NewProjectID(42): %v", err)
	}
	if id.ID() != project || id.String() != "00000000-0000-0000-0000-000000000042" {
		t.Errorf("NewProjectID(42) = %s / %q", id.ID(), id.String())
	}
}

func TestNewUserIDRefusesWhatCannotNameAUser(t *testing.T) {
	t.Parallel()

	for _, value := range []objectids.UserID{{}} {
		if _, err := ownership.NewUserID(value); !errors.Is(err, ownership.ErrNotAUserID) {
			t.Errorf("NewUserID(%s) = %v, want ErrNotAUserID", value, err)
		}
	}
	id, err := ownership.NewUserID(objectids.UserIDFromTestNumber(7))
	if err != nil {
		t.Fatalf("NewUserID(7): %v", err)
	}
	if id.ID() != objectids.UserIDFromTestNumber(7) || id.String() != "00000000-0000-0000-0000-000000000007" {
		t.Errorf("NewUserID(7) = %s / %q", id.ID(), id.String())
	}
}
