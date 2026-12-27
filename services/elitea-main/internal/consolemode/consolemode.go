// Package consolemode translates the administration mode between a URL and
// storage. It is apart from package consoleaddr, which mails and notices use
// too: what reads this package decides about a {mode} route of the public HTTP
// API, and the reviewed list of the internal listeners names it for that reason
// (internal/transport/internal_listener_allowlist.txt).
package consolemode

// The administration mode in a URL and in storage. Today they are spelled the
// same. They are two constants because the URL value is the part of the
// address that the rename changes, and the stored mode (roles, grants, tokens,
// request bodies) never changes: see the epic 4671 and
// docs/console-rename-inventory.md, finding 2 and decision D1.
const (
	// URLModeAdministration is how a URL names the administration mode.
	URLModeAdministration = "administration"

	// StoredModeAdministration is the mode that roles, grants and rows
	// carry. adminaccess.ModeAdministration must equal it
	// (TestStoredModeIsThePermissionMode in internal/adminaccess).
	StoredModeAdministration = "administration"
)

// OfURL answers the stored mode that the value of a `{mode}` or `{scope}`
// path parameter names. Only the URL spelling of the administration mode is
// translated. Every other value (`default`, `developer`, an unknown word, the
// empty string) is answered unchanged, so a route that did not know it keeps
// its answer. When the URL spelling differs from the stored one, the stored
// spelling is no longer a URL value and is answered as "", a mode nothing
// holds; it is never carried to the stored mode.
func OfURL(value string) string {
	if value == URLModeAdministration {
		return StoredModeAdministration
	}
	if value == StoredModeAdministration {
		return ""
	}
	return value
}

// IsAdministrationURL reports whether a path parameter value names the
// administration mode.
func IsAdministrationURL(value string) bool {
	return OfURL(value) == StoredModeAdministration
}
