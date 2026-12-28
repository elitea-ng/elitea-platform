// Package userref holds the two text forms that carry a user id inside a string
// (ADR-0068, epic #4672). Everything that builds or reads one of them calls this
// package; nobody writes the literal.
//
//   - the principal reference "user:<GUID>" (audit rows, run steps, owner refs,
//     "created by" columns), and
//   - the name of the personal project of a person, "project_user_<GUID>".
//
// The GUID is the canonical lower-case text. A number, upper case, the nil GUID
// and any other text are refused by the parse functions, so an old form never
// reads as a person.
package userref

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	// RefPrefix starts the principal reference of a person.
	RefPrefix = "user:"
	// PersonalProjectPrefix starts the name of a personal project.
	PersonalProjectPrefix = "project_user_"
	// PersonalProjectNamePattern matches a whole personal project name, for a
	// PostgreSQL `~` operator.
	PersonalProjectNamePattern = `^project_user_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
)

// Ref is the principal reference of a person: "user:<GUID>".
func Ref(id objectids.UserID) string { return RefPrefix + id.String() }

// ParseRef reads a reference written by Ref. The text of an old number
// ("user:7") is refused.
func ParseRef(s string) (objectids.UserID, bool) {
	text, found := strings.CutPrefix(s, RefPrefix)
	if !found {
		return objectids.UserID{}, false
	}
	return parse(text)
}

// PersonalProjectName is the name of the personal project of a person.
func PersonalProjectName(id objectids.UserID) string { return PersonalProjectPrefix + id.String() }

// ParsePersonalProjectName reads the person out of a personal project name
// written by PersonalProjectName.
func ParsePersonalProjectName(name string) (objectids.UserID, bool) {
	text, found := strings.CutPrefix(name, PersonalProjectPrefix)
	if !found {
		return objectids.UserID{}, false
	}
	return parse(text)
}

func parse(text string) (objectids.UserID, bool) {
	id, ok := objectids.Param[objectids.UserID](text)
	return id, ok
}
