package admin

// Who may open a Configuration section (ADR-0059 decision 2, story R0.5; the
// legacy path ended with the sunset removal, R4.7).
//
// A request passes on the section's NARROW permission alone: its narrow read
// permission (a GET) or its write permission (a PUT). A write permission also
// reads: a section its holder may save is a section its holder may see.
//
// A section declares its console area and its pair in an `access` value. The
// agent governance sections declare `agents.governance.view` and `.manage`
// (R0.15). Until the removal a request also passed on the legacy path, the
// retired runtime.plugins together with the section's own required
// permission; that path and the `required_permission` of the sections that
// named a retired name are gone.
//
// # The route gate is computed from the declarations
//
// The three Configuration routes admit ANY narrow name a section declares
// (configurationRoutePermissions), and the handler then decides per section.
// The list is read from the sections, not kept by hand, so a new section's
// permission cannot be forgotten at the route. That is also why the gate is a
// method here rather than a middleware call in router.go with literal
// arguments: a computed argument list is one the source-reading grant test
// cannot resolve. The names it admits are held to the registry by
// TestEverySectionDeclaresAnAreaAndARegisteredPair.

import (
	"net/http"
	"slices"
	"sync"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// sectionAccessKey is the key of a section's access declaration.
const sectionAccessKey = "access"

// sectionAccess is what a Configuration section declares about its narrow
// path. It is served in the schema list as `access`.
type sectionAccess struct {
	// Area is the console area of decision 6 the section belongs to.
	Area adminaccess.Area `json:"area"`
	// Read and Write are the narrow pair. A section that keeps an existing
	// single permission names it for both halves.
	Read  string `json:"read_permission,omitempty"`
	Write string `json:"write_permission,omitempty"`
}

// narrowAccess declares a read and a write permission.
func narrowAccess(area adminaccess.Area, read, write string) sectionAccess {
	return sectionAccess{Area: area, Read: read, Write: write}
}

// singleAccess declares a section that keeps its existing single permission
// for both halves: no `view` half is added for it.
func singleAccess(area adminaccess.Area, permission string) sectionAccess {
	return narrowAccess(area, permission, permission)
}

// platformConfigAccess declares a section with no narrower permission:
// platform.config.view and platform.config.manage.
func platformConfigAccess(area adminaccess.Area) sectionAccess {
	return narrowAccess(area, adminaccess.PlatformConfigView, adminaccess.PlatformConfigManage)
}

// agentGovernanceAccess declares an agent governance section: the pair of
// ADR-0059 R0.15, agents.governance.view and agents.governance.manage, beside
// the legacy path.
func agentGovernanceAccess() sectionAccess {
	return narrowAccess(adminaccess.AreaAgentsGovernance,
		adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage)
}

// The pairs the sections share.
var (
	guardrailSectionAccess = narrowAccess(adminaccess.AreaModelsSpend,
		adminaccess.LLMPolicyView, adminaccess.LLMGuardrailsManage)
	llmPolicySectionAccess = narrowAccess(adminaccess.AreaModelsSpend,
		adminaccess.LLMPolicyView, adminaccess.LLMPolicyManage)
	identitySectionAccess = narrowAccess(adminaccess.AreaPeopleAccess,
		adminaccess.IdentitySSOView, adminaccess.IdentitySSOSettingsManage)
	nativeClientsSectionAccess = singleAccess(adminaccess.AreaPlatform, adminaccess.ConfigurationNativeClients)
)

// narrowPermissions answers the narrow names that admit a verb: the write
// permission for a write, either half for a read. Nil for an incomplete
// declaration (no area, or half a pair, or none: a section that forgot its
// `access`), so an omission fails closed and admits no one rather than
// admitting an empty name. The registry test fails on such a section.
func (a sectionAccess) narrowPermissions(write bool) []string {
	if a.Area == "" || a.Read == "" || a.Write == "" {
		return nil
	}
	if write {
		return []string{a.Write}
	}
	if a.Read == a.Write {
		return []string{a.Read}
	}
	return []string{a.Read, a.Write}
}

// configurationSections answers every section, resolved.
func configurationSections() []configSection {
	raws := configSections()
	sections := make([]configSection, 0, len(raws))
	for _, raw := range raws {
		sections = append(sections, newConfigSection(raw))
	}
	return sections
}

func newConfigSection(raw map[string]any) configSection {
	id, _ := raw["id"].(string)
	fields, _ := raw["fields"].([]map[string]any)
	access, _ := raw[sectionAccessKey].(sectionAccess)
	return configSection{id: id, fields: fields, raw: raw, access: access}
}

// configurationRoutePermissions answers the names the three Configuration
// routes admit: every narrow name a section declares.
func configurationRoutePermissions() []string {
	var names []string
	for _, section := range configurationSections() {
		for _, name := range section.access.narrowPermissions(false) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// readableBy reports whether a caller holding held may read the section.
func (s configSection) readableBy(held []string) bool {
	return s.openTo(held, false)
}

// writableBy reports whether a caller holding held may save the section: on
// the narrow write permission.
func (s configSection) writableBy(held []string) bool {
	return s.openTo(held, true)
}

func (s configSection) openTo(held []string, write bool) bool {
	return slices.ContainsFunc(s.access.narrowPermissions(write), func(name string) bool {
		return slices.Contains(held, name)
	})
}

// Values of a listed section's `level` in the schema list (R3.7, issue
// 2538): what the caller may do with it. The page disables a `read`
// section's save; the PUT refuses it on its own account either way.
const (
	sectionLevelKey   = "level"
	sectionLevelRead  = "read"
	sectionLevelWrite = "write"
)

// levelFor answers the section's `level` for a caller holding held.
func (s configSection) levelFor(held []string) string {
	if s.writableBy(held) {
		return sectionLevelWrite
	}
	return sectionLevelRead
}

// RequireConfigurationAccess is the route gate of the three Configuration
// routes: any narrow section name. Like every administration-mode gate it
// refuses a native device session (ADR-0059 decision 7), and it fails closed
// when no resolver is wired.
func (h *Handler) RequireConfigurationAccess(next http.Handler) http.Handler {
	admitted := configurationRoutePermissions()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if principal, known := auth.UserFromContext(r.Context()); known && apimw.AdministrationGatesRefuse(principal) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied"})
			return
		}
		held, ok := h.administrationSet(r)
		if !ok || !slices.ContainsFunc(admitted, func(name string) bool { return slices.Contains(held, name) }) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authorizeSection decides one request for one section: the narrow path.
func (h *Handler) authorizeSection(r *http.Request, section configSection, write bool) bool {
	return h.holdsNarrowSectionPermission(r, section.access.narrowPermissions(write))
}

// holdsNarrowSectionPermission is the narrow path: any of names alone. No
// name (an incomplete declaration) is a refusal.
func (h *Handler) holdsNarrowSectionPermission(r *http.Request, names []string) bool {
	if len(names) == 0 || h.resolver == nil {
		return false
	}
	principal, ok := auth.UserFromContext(r.Context())
	if !ok {
		return false
	}
	resolution, err := h.resolver.ResolvePermissions(r.Context(), principal, auth.PermissionModeAdministration, "")
	if err != nil {
		return false
	}
	return slices.ContainsFunc(names, func(name string) bool { return slices.Contains(resolution.Permissions, name) })
}

// administrationSet answers the caller's administration set, for the route
// gate, the schema list and the suggestions. It fails closed: no resolver,
// no principal or a failed resolution is no set.
func (h *Handler) administrationSet(r *http.Request) ([]string, bool) {
	if h.resolver == nil {
		return nil, false
	}
	principal, ok := auth.UserFromContext(r.Context())
	if !ok {
		return nil, false
	}
	resolution, err := h.resolver.ResolvePermissions(r.Context(), principal, auth.PermissionModeAdministration, "")
	if err != nil {
		return nil, false
	}
	return resolution.Permissions, true
}

// readableSections answers the sections the caller may read, in order, and
// the caller's set they were decided on.
func (h *Handler) readableSections(r *http.Request) ([]configSection, []string) {
	held, ok := h.administrationSet(r)
	if !ok {
		return nil, nil
	}
	var readable []configSection
	for _, section := range configurationSections() {
		if section.readableBy(held) {
			readable = append(readable, section)
		}
	}
	return readable, held
}

// suggestionSourceSections indexes, once, the sections that declare each
// suggestion source. The declarations are static, so the index is built from
// the first call of configSections and a suggestion request does not rebuild
// every section to answer a name lookup. The index is read only: its raw maps
// are never served.
var suggestionSourceSections = sync.OnceValue(func() map[string][]configSection {
	index := map[string][]configSection{}
	for _, section := range configurationSections() {
		for _, field := range section.fields {
			for _, key := range []string{"enum_source", "enum_source_keys", "enum_source_values"} {
				source, _ := field[key].(string)
				if source == "" || slices.ContainsFunc(index[source], func(s configSection) bool { return s.id == section.id }) {
					continue
				}
				index[source] = append(index[source], section)
			}
		}
	}
	return index
})

// mayReadSuggestionSource reports whether the caller may read a section that
// declares source. A source no section declares is refused before the
// caller's set is read: no permission could change that answer.
func (h *Handler) mayReadSuggestionSource(r *http.Request, source string) bool {
	declaring := suggestionSourceSections()[source]
	if len(declaring) == 0 {
		return false
	}
	held, ok := h.administrationSet(r)
	return ok && slices.ContainsFunc(declaring, func(s configSection) bool { return s.readableBy(held) })
}
