package applications

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// An invalid optional source must not prevent version creation. The id is the
// GUID text of the source version; any other value (a number, a boolean, text
// that is not a GUID) names no version, so nothing is copied.
func optionalSkillSourceVersionID[T ~[16]byte](raw any) T {
	text, ok := raw.(string)
	if !ok {
		var none T
		return none
	}
	id, _ := objectids.Param[T](strings.TrimSpace(text))
	return id
}
