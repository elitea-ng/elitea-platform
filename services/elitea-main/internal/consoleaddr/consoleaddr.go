// Package consoleaddr names the two addresses of the administration console in
// one place: where the console is served in the browser, and the prefix of its
// API. It imports nothing, so that every package that builds or compares one
// of these addresses can use it without a cycle.
//
// Before this package, the browser address was written out in twelve places
// (the mount, the sealed sign-in landing, plan pages, access notices, mails)
// and the API prefix in six (audit, maintenance, the surface finders). A
// prefix that one of them missed would not fail: audit rows would stop, or
// the console would be refused during maintenance. One constant each keeps
// them equal, and TestAddressesAreWhatShippedClientsExpect pins the values.
package consoleaddr

import "strings"

const (
	// UIBase is where elitea-main serves the console build, without a
	// trailing slash. A deep link is UIBase + "/" + page.
	UIBase = "/admin/app"

	// APIVersion is the prefix of the whole API.
	APIVersion = "/api/v2"

	// APIGroup is the first segment of the console's API below APIVersion
	// (the router mounts one group under it).
	APIGroup = "/admin"

	// APIPrefix is the full prefix of the console's API.
	APIPrefix = APIVersion + APIGroup
)

// InAPI reports whether a route pattern or a request path is the console's
// API prefix or below it. "/api/v2/administrator" is not: the prefix ends at a
// segment.
func InAPI(pattern string) bool {
	return pattern == APIPrefix || strings.HasPrefix(pattern, APIPrefix+"/")
}

// UIPath is the browser address of a console page. page starts with "/".
func UIPath(page string) string { return UIBase + page }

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

// ModeOfURL answers the stored mode that the value of a `{mode}` or `{scope}`
// path parameter names. Only the URL spelling of the administration mode is
// translated. Every other value (`default`, `developer`, an unknown word, the
// empty string) is answered unchanged, so a route that did not know it keeps
// its answer. When the URL spelling differs from the stored one, the stored
// spelling is no longer a URL value and is answered as "", a mode nothing
// holds; it is never carried to the stored mode.
func ModeOfURL(value string) string {
	if value == URLModeAdministration {
		return StoredModeAdministration
	}
	if value == StoredModeAdministration {
		return ""
	}
	return value
}

// IsAdministrationURLMode reports whether a path parameter value names the
// administration mode.
func IsAdministrationURLMode(value string) bool {
	return ModeOfURL(value) == StoredModeAdministration
}
