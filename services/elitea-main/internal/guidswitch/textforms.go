package guidswitch

import (
	"fmt"
	"strconv"
	"strings"
)

// PrefixedIDRewriter is the Rules.Text rewriter for a text column that holds an
// id of a global kind after a prefix: "user:<number>" in a column such as
// proposed_by or created_by. The number becomes the GUID of the object of the
// kind ("user:<guid>"). A value without the prefix ("system", "agent:<guid>")
// stays as it is, and so does a value that has the GUID already. A number that
// names no object returns ErrNoObject, and on_deleted of the line decides. After
// the prefix, anything that is neither a number nor a GUID is a shape the code
// does not know, and stops the switch.
func PrefixedIDRewriter(prefix, kind string) TextRewriter {
	return func(old string, resolve Resolver) (string, error) {
		rest, ok := strings.CutPrefix(old, prefix)
		if !ok {
			return old, nil
		}
		spec, known := lookupKind(kind)
		if !known || !spec.Global {
			return "", fmt.Errorf("%w: %q is not a global kind, so a text key has no project to read it in", ErrShape, kind)
		}
		switch {
		case guidText.MatchString(rest):
			return old, nil
		case digitsText.MatchString(rest):
			number, err := strconv.ParseInt(rest, 10, 64)
			if err != nil {
				return "", fmt.Errorf("%w: %q", ErrShape, old)
			}
			guid, found, err := resolve(kind, mapProjectOf(spec, 0, number), number)
			if err != nil {
				return "", err
			}
			if !found {
				return "", fmt.Errorf("%w: %s %d", ErrNoObject, kind, number)
			}
			return prefix + guid, nil
		}
		return "", fmt.Errorf("%w: %q has the prefix %q and then neither a number nor a GUID", ErrShape, old, prefix)
	}
}

// KindWhen is a rule for Rules.Kind: the row holds an id of the kind when the
// column of the same row has the value, and no id otherwise. A participant of a
// chat names a user or an agent in the same JSON path, and the column
// entity_name says which: KindWhen("entity_name", "user", KindUser). The id of
// another row is left as it is.
func KindWhen(column, value, kind string) string {
	return fmt.Sprintf(`CASE WHEN %s = '%s' THEN '%s' END`, quoteIdent(column), strings.ReplaceAll(value, "'", "''"), strings.ReplaceAll(kind, "'", "''"))
}

func quoteIdent(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
