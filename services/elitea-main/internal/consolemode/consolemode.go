// Package consolemode translates the administration mode between a URL and
// storage. It is apart from package consoleaddr, which mails and notices use
// too: the internal gRPC listeners never decide by the administration mode, and
// TestInternalHandlersNeverResolveTheAdministrationMode refuses its name in
// every package they import. Only handlers of HTTP routes import this one.
package consolemode

// The administration mode in a URL and in storage. Today they are spelled the
// same. They are two constants because the URL value is the part of the
// address that the rename changes, and the stored mode (roles, grants, tokens,
// request bodies) never changes: see the epic 4671 and
// docs/console-rename-inventory.md, finding 2 and decision D1.
const (
	// URLAdministration is how a URL names the administration mode.
	URLAdministration = "administration"

	// StoredAdministration is the mode that roles, grants and rows
	// carry. adminaccess.ModeAdministration must equal it
	// (TestStoredModeIsThePermissionMode in internal/adminaccess).
	StoredAdministration = "administration"
)

// OfURL answers the stored mode that the value of a `{mode}` or `{scope}`
// path parameter names. Only the URL spelling of the administration mode is
// translated. Every other value (`default`, `developer`, an unknown word, the
// empty string) is answered unchanged, so a route that did not know it keeps
// its answer. When the URL spelling differs from the stored one, the stored
// spelling is no longer a URL value and is answered as "", a mode nothing
// holds; it is never carried to the stored mode.
func OfURL(value string) string {
	if value == URLAdministration {
		return StoredAdministration
	}
	if value == StoredAdministration {
		return ""
	}
	return value
}

// IsAdministrationURL reports whether a path parameter value names the
// administration mode.
func IsAdministrationURL(value string) bool {
	return OfURL(value) == StoredAdministration
}
