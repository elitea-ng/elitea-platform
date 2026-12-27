package admin

// The admin Roles surface: the permission matrix behind `admin_ui`'s RolesPage.
//
// ## What was here before unit A14
//
// One route — `GET /console/permissions/{scope}/{mode}` — and it had two defects
// that no status code would have revealed:
//
//  1. It IGNORED `{scope}` entirely. `/permissions/public/default` and
//     `/permissions/support/default` returned the CENTRAL administration matrix,
//     so two of the page's four tabs showed another scope's data while looking
//     perfectly healthy.
//  2. It listed only permissions that were ALREADY granted to some role
//     (`allPerms` was accumulated from `rp.permission`). A permission granted to
//     nobody never appeared as a row, so it could never be granted — the matrix
//     could lose a capability but never regain it.
//
// The PUT and the POST the page needs had no route at all.
//
// ## The contract is the legacy one, not invented
//
// `legacy/plugins/admin/api/v2/permissions.py` — its `url_params` put the
// legacy MODE in the first path segment and the target mode in the second,
// which is why the segment this file calls `scope` selects a handler:
//
//	administration → AdminAPI          (central auth_core__role rows for a mode)
//	public         → PublicProjectAPI  (per-project overrides, public project)
//	support        → SupportProjectAPI (per-project overrides, support project)
//
// and the client that already speaks it is
// `frontends/admin_ui/frontend/src/api/usersApi.js`. Guessing at a shape here is
// what #137 cost.
//
// ## Deliberate divergences from the legacy original
//
//   - `local_permissions` is a legacy RUNTIME registry, accumulated as plugins
//     declare permissions. Go has no plugin runtime, so the catalogue is the
//     union of two sources: every permission any role — central or project —
//     holds, plus every permission this service declares in code. The second
//     source is what keeps a name grantable when no role holds it. On the
//     reference deployment the two implementations agree (340 names).
//   - Every write runs in ONE transaction. The legacy PUT deletes every
//     override and then re-inserts, statement by statement; a failure between
//     the two leaves the project with no permissions at all.
//   - Unknown role names and unknown permission names are REJECTED with 400.
//     The legacy runtime silently drops them, which reports success for a save
//     that did not save — the #130/#180 shape this unit exists to stop
//     reproducing.
//   - `system` is not writable. The legacy runtime lets a caller PUT it if they
//     forge the request; the admin UI has always rendered that column disabled,
//     and the server is the gate.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

/* ── scopes ────────────────────────────────────────────────────────────── */

const (
	// scopeAdministration edits the CENTRAL matrix — auth_core__role and
	// auth_core__role_permission — for the target mode in the second segment.
	scopeAdministration = "administration"
	// scopePublic and scopeSupport edit ONE project's overrides in
	// auth_core__project_role_permission. Their target-mode segment is ignored,
	// exactly as the legacy runtime ignores it.
	scopePublic  = "public"
	scopeSupport = "support"
)

// roleSystem is never writable through this surface. It is the role the platform
// grants itself; a UI that renders its column disabled is a courtesy, and this
// constant is the enforcement.
const roleSystem = "system"

// centralFallbackMode is the mode a project with no overrides of its own shows,
// and the mode "Apply to Projects" pushes out. The legacy runtime hardcodes
// 'default' in both places.
const centralFallbackMode = "default"

// projectUserNameLikePattern matches the personal projects a sync must skip.
//
// The backslashes are load-bearing and are NOT the same choice `users.go` makes
// for `systemUserPredicate`. That predicate reproduces SQLAlchemy `.like()`,
// where `_` really is a wildcard. This one reproduces Python
// `name.startswith('project_user_')`, which is literal — so the underscores are
// escaped and a project called `project-user-1` does not match.
const projectUserNameLikePattern = `project\_user\_%`

/* ── read ──────────────────────────────────────────────────────────────── */

// AdminPermissions serves `GET /console/permissions/{scope}/{mode}`.
//
// Response body: {total, rows:[{name, <role>: bool, …}], catalogue:[{name,
// deprecated}]} — one row per known permission, one boolean column per role in
// the selected scope, and one catalogue entry per row. The central scope adds
// `roles`, one entry per column with its seed record (ADR-0059 R0.8c): the
// Users page lists the assignable roles from it.
func (h *Handler) AdminPermissions(w http.ResponseWriter, r *http.Request) {
	scope := consoleaddr.ModeOfURL(chi.URLParam(r, "scope"))
	if !isKnownScope(scope) {
		writeJSON(w, http.StatusNotFound,
			map[string]any{"error": "unknown permission scope " + strconv.Quote(scope)})
		return
	}
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}

	mode := consoleaddr.ModeOfURL(chi.URLParam(r, "mode"))
	matrix, err := h.readMatrix(r.Context(), scope, mode)
	if err != nil {
		writeMatrixError(w, err)
		return
	}
	if scope == scopeAdministration {
		// Only the read describes the columns; the writes diff the cells.
		if matrix.columns, err = h.centralColumns(r.Context(), mode, matrix.roles); err != nil {
			writeMatrixError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, matrix.response())
}

// permissionMatrix is the shape both the read and the writes work in: an
// ordered role list, an ordered permission catalogue, and the grants between.
type permissionMatrix struct {
	roles     []string
	catalogue []string
	granted   map[string]map[string]bool
	// inherited marks a PROJECT matrix that has no stored overrides at all and
	// is therefore displaying the central `default` matrix. Saving one has to
	// materialise the WHOLE submitted matrix, not a diff — see saveGrants.
	inherited bool
	// projectID is 0 for the central (administration) scope.
	projectID objectids.ProjectID
	// columns describes each role of a central matrix; nil for a project one.
	columns []matrixColumn
}

// matrixColumn is one role of the central matrix with its seed record
// (elitea_auth.admin_role_seeds, shared 0263): built-in is a recorded fact,
// not a name. The Users page hides a role marked `unassignable` (the legacy
// `system` role) and labels a built-in role by its display name.
type matrixColumn struct {
	Name    string `json:"name"`
	BuiltIn bool   `json:"built_in"`
	// Marker is the seed row's marker, null for a custom role.
	Marker *string `json:"marker"`
	// DisplayName is the registry's name for a built-in role, empty otherwise.
	DisplayName string `json:"display_name,omitempty"`
}

func (m permissionMatrix) response() map[string]any {
	rows := make([]map[string]any, 0, len(m.catalogue))
	for _, permission := range m.catalogue {
		row := map[string]any{"name": permission}
		for _, role := range m.roles {
			row[role] = m.granted[role][permission]
		}
		rows = append(rows, row)
	}
	// `total` counts the CATALOGUE, matching the legacy `len(all_permissions)`.
	// It is not a page count — this endpoint is never paginated.
	body := map[string]any{"total": len(rows), "rows": rows, "catalogue": catalogueEntries(m.catalogue)}
	if m.columns != nil {
		body["roles"] = m.columns
	}
	return body
}

// centralColumns describes the roles of a central mode with their seed rows.
// A database without the seed table records no built-in role.
func (h *Handler) centralColumns(ctx context.Context, mode string, roles []string) ([]matrixColumn, error) {
	markers := map[string]string{}
	present, err := h.seedRecordPresent(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	if present {
		rows, err := h.pool.Query(ctx, `
SELECT role.name, seed.marker
FROM elitea_auth.admin_role_seeds AS seed
JOIN public.auth_core__role AS role ON role.id = seed.role_id
WHERE role.mode = $1`, mode)
		if err != nil {
			return nil, fmt.Errorf("read the built-in roles: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var name, marker string
			if err := rows.Scan(&name, &marker); err != nil {
				return nil, fmt.Errorf("read the built-in roles: %w", err)
			}
			markers[name] = marker
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the built-in roles: %w", err)
		}
	}
	columns := make([]matrixColumn, 0, len(roles))
	for _, role := range roles {
		column := matrixColumn{Name: role}
		if marker, ok := markers[role]; ok {
			column.BuiltIn = true
			column.Marker = &marker
			if declared, ok := adminaccess.LookupBuiltInRole(role); ok {
				column.DisplayName = declared.DisplayName
			}
		}
		columns = append(columns, column)
	}
	return columns, nil
}

// catalogueEntry describes one permission of the catalogue. It is served
// beside `rows`, not in them: every key of a row other than `name` is a role
// column, and the page sends the rows back on a save.
type catalogueEntry struct {
	Name string `json:"name"`
	// Deprecated marks a legacy name (ADR-0059 decision 2, R0.14a): it keeps
	// working where it is granted until the sunset date, and a save that adds
	// it to a role answers 400 permission_deprecated.
	Deprecated bool `json:"deprecated"`
}

func catalogueEntries(catalogue []string) []catalogueEntry {
	entries := make([]catalogueEntry, 0, len(catalogue))
	for _, name := range catalogue {
		entries = append(entries, catalogueEntry{Name: name, Deprecated: adminaccess.IsLegacy(name)})
	}
	return entries
}

func (h *Handler) readMatrix(ctx context.Context, scope, mode string) (permissionMatrix, error) {
	catalogue, err := h.permissionCatalogue(ctx)
	if err != nil {
		return permissionMatrix{}, err
	}

	if scope == scopeAdministration {
		roles, err := h.centralRoles(ctx, mode)
		if err != nil {
			return permissionMatrix{}, err
		}
		granted, err := h.centralGrants(ctx, mode)
		if err != nil {
			return permissionMatrix{}, err
		}
		return permissionMatrix{roles: roles, catalogue: catalogue, granted: granted}, nil
	}

	projectID, err := h.scopeProjectID(ctx, scope)
	if err != nil {
		return permissionMatrix{}, err
	}
	if err := h.requireProject(ctx, projectID, scope); err != nil {
		return permissionMatrix{}, err
	}
	roles, err := h.projectRoles(ctx, projectID)
	if err != nil {
		return permissionMatrix{}, err
	}
	granted, inherited, err := h.projectGrants(ctx, projectID, roles)
	if err != nil {
		return permissionMatrix{}, err
	}
	return permissionMatrix{
		roles: roles, catalogue: catalogue, granted: granted,
		inherited: inherited, projectID: projectID,
	}, nil
}

// permissionCatalogue is the Go stand-in for the legacy
// `auth.local_permissions`.
//
// It has two sources, and it needs both.
//
//  1. Every permission name the database has recorded a grant for, central or
//     per-project.
//  2. Every permission name this service DECLARES — see declaredPermissions.
//
// Source 1 alone repeats the defect the header of this file records. A name
// that no role holds is not a row. `parseMatrixBody` then rejects it as an
// unknown permission. The operator has no path to grant it.
//
// That happens in two ways. A permission that no migration seeds is
// ungrantable from the first boot. A permission that ONE migration seeds
// becomes ungrantable the moment an operator unchecks its last holder.
// `applyGrantChanges` deletes the row the catalogue was derived from.
//
// The legacy runtime does not have this
// failure: `auth.local_permissions` is a declaration registry, not a set read
// back from the grants.
//
// The declared names are rows in the project matrices as well as the central
// one. A project role may hold a central configuration permission with no
// effect, which costs nothing; the alternative is a matrix whose rows change
// with the grants, which is the defect.
func (h *Handler) permissionCatalogue(ctx context.Context) ([]string, error) {
	rows, err := h.pool.Query(ctx, `
SELECT permission FROM public.auth_core__role_permission WHERE permission IS NOT NULL
UNION
SELECT permission FROM public.auth_core__project_role_permission
ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("read permission catalogue: %w", err)
	}
	defer rows.Close()
	granted, err := scanNames(rows, "permission")
	if err != nil {
		return nil, err
	}
	return catalogueFrom(granted), nil
}

// catalogueFrom composes the matrix catalogue from the names the database
// holds a grant for. It is the whole composition, so a test can build the
// catalogue the handler builds without a database.
//
// A retired name is left out even when a row still carries it. Shared
// migrations 0136 and 0172 delete those rows, and leaving the name out of the
// catalogue keeps a save from writing one back: parseMatrixBody refuses a save
// that names a string the catalogue does not hold.
func catalogueFrom(granted []string) []string {
	live := make([]string, 0, len(granted))
	for _, name := range granted {
		if _, retired := retiredPermissions[name]; !retired {
			live = append(live, name)
		}
	}
	return mergePermissionCatalogue(live, declaredPermissions())
}

// retiredPermissions are permission strings that no code in this repository
// checks (#6874): no Go route, no elitea-web gate and no worker.
//
// The resolver matches exact strings and does no prefix matching, so each of
// these rows grants nothing here. They are bare section nodes that the legacy
// admin module registered, prefix nodes the legacy Roles matrix saved when an
// operator clicked a group toggle, and strings a legacy migration seeded for
// features that never checked them.
//
// Shared migrations 0136 and 0172 delete the rows. This list MUST equal the
// union of the lists in those files;
// internal/api/router_permission_retired_gate_test.go checks both that, and
// that no route gate checks any name here.
var retiredPermissions = map[string]struct{}{
	"projects":                              {},
	"configuration":                         {},
	"runtime":                               {},
	"modes":                                 {},
	"migration":                             {},
	"invites":                               {},
	"invites.platform":                      {},
	"admin":                                 {},
	"configurations":                        {},
	"models.chat.conversations.list_custom": {},
	"models.promptlib_shared.collection.details":        {},
	"models.promptlib_shared.collections.list":          {},
	"models.promptlib_shared.public_collection.details": {},
	"models.promptlib_shared.approve_collection.post":   {},
	"models.promptlib_shared.reject_collection.delete":  {},
	// 0172: the legacy admin module's Roles and Projects section names.
	"configuration.roles": {},
	"projects.projects":   {},
}

// RetiredPermissions returns the retired names, sorted. It exists for the
// source gate in internal/api, which compares it with the shared migrations
// that retire names (0136, 0172).
func RetiredPermissions() []string {
	names := make([]string, 0, len(retiredPermissions))
	for name := range retiredPermissions {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// declaredPermissions lists the permission names this service enforces itself.
//
// The administration-mode names come from the permission table of
// internal/adminaccess (ADR-0059 R0.1), which every central gate and every
// Configuration section's `required_permission` names. A name stays grantable
// even when no role holds it: `configuration.service_descriptors` is seeded by
// no migration, and an operator who unchecks the last holder of a
// middleware-gated name can grant it again.
//
// A `seeded_only` row is not declared: only a migration grants it, so the
// matrix has no business offering it where no role holds it. On a seeded
// database it is a row anyway, from its grant.
//
// The governed credential permissions are default-mode names, so they are not
// rows of the administration table and are declared beside it.
func declaredPermissions() []string {
	registered := adminaccess.Registry().Rows()
	declared := make([]string, 0, len(registered)+len(credentialgrant.Permissions()))
	// The five governed credential permissions (#1116). No migration grants
	// them, by requirement, so without this declaration an operator could
	// never grant them.
	declared = append(declared, credentialgrant.Permissions()...)
	for _, row := range registered {
		if row.Grantable == adminaccess.GrantableSeededOnly {
			continue
		}
		declared = append(declared, row.Name)
	}
	return declared
}

// mergePermissionCatalogue returns the sorted union of the granted names and
// the declared names, with no duplicate.
func mergePermissionCatalogue(granted, declared []string) []string {
	merged := make([]string, 0, len(granted)+len(declared))
	seen := make(map[string]bool, len(granted)+len(declared))
	for _, name := range append(append([]string{}, granted...), declared...) {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		merged = append(merged, name)
	}
	sort.Strings(merged)
	return merged
}

func (h *Handler) centralRoles(ctx context.Context, mode string) ([]string, error) {
	rows, err := h.pool.Query(ctx,
		`SELECT name FROM public.auth_core__role WHERE mode = $1 ORDER BY seq`, mode)
	if err != nil {
		return nil, fmt.Errorf("read roles: %w", err)
	}
	defer rows.Close()
	return scanNames(rows, "role")
}

func (h *Handler) projectRoles(ctx context.Context, projectID objectids.ProjectID) ([]string, error) {
	rows, err := h.pool.Query(ctx,
		`SELECT name FROM public.auth_core__project_role WHERE project_id = $1 ORDER BY seq`, projectID)
	if err != nil {
		return nil, fmt.Errorf("read project roles: %w", err)
	}
	defer rows.Close()
	return scanNames(rows, "project role")
}

func scanNames(rows pgx.Rows, what string) ([]string, error) {
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan %s: %w", what, err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// centralGrants reads role → permission set for one mode.
//
// It is a plain join over role_permission and cannot multiply rows out the way
// the pre-A14 user listing did, because the result is collected into a SET per
// role rather than into one output row per join row.
func (h *Handler) centralGrants(ctx context.Context, mode string) (map[string]map[string]bool, error) {
	rows, err := h.pool.Query(ctx, `
SELECT role.name, grant_row.permission
FROM public.auth_core__role role
JOIN public.auth_core__role_permission grant_row ON grant_row.role_id = role.id
WHERE role.mode = $1 AND grant_row.permission IS NOT NULL`, mode)
	if err != nil {
		return nil, fmt.Errorf("read central grants: %w", err)
	}
	defer rows.Close()
	return scanGrants(rows)
}

// projectGrants reads one project's overrides — and reproduces the legacy
// fallback exactly: a project with NO override rows shows the CENTRAL `default`
// matrix instead, because that is what its members effectively have.
//
// The second return value says which of the two happened. It matters: a save
// against an inherited matrix must write the whole thing (see saveGrants).
func (h *Handler) projectGrants(
	ctx context.Context, projectID objectids.ProjectID, roles []string,
) (map[string]map[string]bool, bool, error) {
	rows, err := h.pool.Query(ctx, `
SELECT role.name, override.permission
FROM public.auth_core__project_role role
JOIN public.auth_core__project_role_permission override ON override.role_id = role.id
WHERE role.project_id = $1`, projectID)
	if err != nil {
		return nil, false, fmt.Errorf("read project grants: %w", err)
	}
	defer rows.Close()

	granted, err := scanGrants(rows)
	if err != nil {
		return nil, false, err
	}
	if len(granted) > 0 {
		return granted, false, nil
	}

	central, err := h.centralGrants(ctx, centralFallbackMode)
	if err != nil {
		return nil, false, err
	}
	// Only the roles this project actually has get a column.
	inherited := make(map[string]map[string]bool, len(roles))
	for _, role := range roles {
		if permissions, ok := central[role]; ok {
			inherited[role] = permissions
		}
	}
	return inherited, true, nil
}

func scanGrants(rows pgx.Rows) (map[string]map[string]bool, error) {
	granted := map[string]map[string]bool{}
	for rows.Next() {
		var role, permission string
		if err := rows.Scan(&role, &permission); err != nil {
			return nil, fmt.Errorf("scan grant: %w", err)
		}
		if granted[role] == nil {
			granted[role] = map[string]bool{}
		}
		granted[role][permission] = true
	}
	return granted, rows.Err()
}

/* ── write: PUT ────────────────────────────────────────────────────────── */

// AdminPermissionsSave serves `PUT /console/permissions/{scope}/{mode}`.
//
// The body is the matrix the page is showing: an array of
// `{"name": "<permission>", "<role>": true|false, …}` objects, exactly what the
// GET returned.
func (h *Handler) AdminPermissionsSave(w http.ResponseWriter, r *http.Request) {
	scope := consoleaddr.ModeOfURL(chi.URLParam(r, "scope"))
	if !isKnownScope(scope) {
		writeJSON(w, http.StatusNotFound,
			map[string]any{"error": "unknown permission scope " + strconv.Quote(scope)})
		return
	}
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}

	var body []map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusBadRequest, faults.New(faults.ApiInvalidRequest, err))
		return
	}

	ctx := r.Context()
	mode := consoleaddr.ModeOfURL(chi.URLParam(r, "mode"))
	current, err := h.readMatrix(ctx, scope, mode)
	if err != nil {
		writeMatrixError(w, err)
		return
	}

	submission, err := parseMatrixBody(body, current)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	granted, revoked, err := h.saveGrants(r, scope, mode, current, submission)
	if err != nil {
		writeRoleWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "granted": granted, "revoked": revoked,
	})
}

// grant is one (role, permission) cell of the matrix.
type grant struct {
	role       string
	permission string
}

// matrixSubmission is a parsed PUT body: the cells the caller wants TRUE, and
// which permission rows they sent at all.
type matrixSubmission struct {
	desired map[grant]bool
	// rows names every permission the body carried. Revocation is scoped to it,
	// so a client that submits a SUBSET of the matrix cannot silently revoke
	// everything it did not mention.
	rows map[string]bool
}

// parseMatrixBody turns the submitted rows into a matrixSubmission, rejecting
// anything the current matrix does not contain.
//
// Rejecting is the point. The legacy runtime ignores an unknown role or
// permission and still answers `{"ok": true}`, so a client that misspells a
// role name is told its save succeeded. Here the save fails and says which name
// was wrong.
func parseMatrixBody(body []map[string]json.RawMessage, current permissionMatrix) (matrixSubmission, error) {
	knownRoles := make(map[string]bool, len(current.roles))
	for _, role := range current.roles {
		knownRoles[role] = true
	}
	knownPermissions := make(map[string]bool, len(current.catalogue))
	for _, permission := range current.catalogue {
		knownPermissions[permission] = true
	}

	submission := matrixSubmission{desired: map[grant]bool{}, rows: map[string]bool{}}
	for index, row := range body {
		name, err := rowPermissionName(row, index)
		if err != nil {
			return matrixSubmission{}, err
		}
		if !knownPermissions[name] {
			return matrixSubmission{}, fmt.Errorf("unknown permission %q", name)
		}
		submission.rows[name] = true
		if err := readRoleCells(row, index, name, knownRoles, submission.desired); err != nil {
			return matrixSubmission{}, err
		}
	}
	return submission, nil
}

func readRoleCells(
	row map[string]json.RawMessage,
	index int,
	permission string,
	knownRoles map[string]bool,
	desired map[grant]bool,
) error {
	for column, raw := range row {
		if column == "name" {
			continue
		}
		if !knownRoles[column] {
			return fmt.Errorf("unknown role %q", column)
		}
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("row %d: %q must be a boolean", index, column)
		}
		// `system` is present in every row the GET produced, so its presence is
		// not an error — but it is never applied. See roleSystem.
		if value && column != roleSystem {
			desired[grant{role: column, permission: permission}] = true
		}
	}
	return nil
}

func rowPermissionName(row map[string]json.RawMessage, index int) (string, error) {
	raw, ok := row["name"]
	if !ok {
		return "", fmt.Errorf("row %d has no \"name\"", index)
	}
	var name string
	if err := json.Unmarshal(raw, &name); err != nil || name == "" {
		return "", fmt.Errorf("row %d has an invalid \"name\"", index)
	}
	return name, nil
}

// saveGrants applies a submission and reports how many cells moved.
//
// ## The inherited-matrix trap
//
// A project with no overrides DISPLAYS the central matrix. Diffing a save
// against what is displayed would write only the cell the operator toggled — and
// because the project then HAS an override row, the next GET stops falling back
// and shows a matrix with exactly one permission in it. Every other permission
// the project appeared to have would be gone, without a single failed request.
//
// So an inherited matrix is MATERIALISED: the whole submitted set is written.
//
// ## The no-escalation rule (issue 2488)
//
// The diff is checked before anything is written, against the CALLER's own
// set read from the database (internal/adminaccess). A refusal comes back as a
// *adminaccess.Refusal and nothing is written. The materialised cells of an
// inherited matrix count as grants: they are new rows.
func (h *Handler) saveGrants(
	r *http.Request, scope, mode string, current permissionMatrix, submission matrixSubmission,
) (granted, revoked int, err error) {
	baseline := current.granted
	if current.inherited {
		baseline = map[string]map[string]bool{}
	}

	toGrant, toRevoke := diffGrants(baseline, submission)
	if len(toGrant) == 0 && len(toRevoke) == 0 {
		return 0, 0, nil
	}
	// A legacy name is added to no role (ADR-0059 decision 2, R0.14a). It is
	// decided first, before the caller is read, so a global administrator
	// gets the 400 too. The materialised cells of an inherited project matrix
	// are cells the project already had, so they are not new grants.
	if refusal := adminaccess.CheckDeprecated(policyCells(newCells(current, toGrant))); refusal != nil {
		return 0, 0, refusal
	}
	caller, refusal := adminaccess.ResolveCaller(r, h.resolver)
	if refusal != nil {
		return 0, 0, refusal
	}
	centralPlane := scope == scopeAdministration && adminaccess.AdministrationPlane(mode)
	check := func(ctx context.Context, q adminaccess.Querier) error {
		return h.checkMatrixEdit(ctx, q, caller, centralPlane, mode, current, toGrant, toRevoke)
	}
	if err := h.applyGrantChanges(r, scope, mode, toGrant, toRevoke, caller, !centralPlane, check); err != nil {
		return 0, 0, err
	}
	return len(toGrant), len(toRevoke), nil
}

// checkMatrixEdit applies the rule of the plane the edited roles resolve in.
//
// An administration-plane matrix (the central `administration` or `developer`
// mode) gets the full rule: the reserved super_admin permission, the own-role
// lock and the subset rule. A project-plane matrix (the central `default`
// template, the public and support projects) gets the reserved permission
// here, and the effect guard inside the write transaction: those roles never
// resolve in the administration plane, so the risk there is a caller who
// widens the caller's own project set.
//
// The materialised cells of an inherited project matrix are the cells the
// project already HAD through the central fallback, so they are not checked
// as new grants of the reserved permission. The effect guard still measures
// them.
//
// It runs inside the write transaction, after adminaccess.LockRoleWrites, and
// reads the caller again there.
func (h *Handler) checkMatrixEdit(
	ctx context.Context, q adminaccess.Querier, caller adminaccess.Caller, centralPlane bool, mode string,
	current permissionMatrix, toGrant, toRevoke []grant,
) error {
	if !centralPlane {
		if refusal := adminaccess.CheckReserved("", policyCells(newCells(current, toGrant))); refusal != nil {
			return refusal
		}
		return nil
	}
	caller, err := caller.Reload(ctx)
	if err != nil {
		return adminaccess.Unresolved("your own permissions could not be read, so the role change was refused")
	}
	callerSet, err := caller.CentralSet(ctx, mode)
	if err != nil {
		return fmt.Errorf("read the caller's %s permissions: %w", mode, err)
	}
	held, err := adminaccess.HeldCentralRoles(ctx, q, caller.UserID, mode)
	if err != nil {
		return err
	}
	if refusal := adminaccess.CheckCentralEdit(adminaccess.CentralEdit{
		Caller:     callerSet,
		SuperAdmin: caller.SuperAdmin,
		HeldRoles:  held,
		Mode:       mode,
		Granted:    policyCells(toGrant),
		Revoked:    policyCells(toRevoke),
	}); refusal != nil {
		return refusal
	}
	// Last, so a caller the escalation rules refuse keeps their stable 403
	// code; what remains is a caller who could otherwise make the edit.
	return h.refuseSeededCells(ctx, q, mode, toGrant, toRevoke)
}

// refuseSeededCells refuses a matrix edit that touches the set of a built-in
// role (ADR-0059 decision 3, rule 5: the built-in sets are locked, for a
// global administrator too) with the 403 adminaccess.CodeSetLocked. The repair path for a damaged set is the
// operator command `elitea-main admin-role reset` (story R0.12a).
func (h *Handler) refuseSeededCells(ctx context.Context, q adminaccess.Querier, mode string, toGrant, toRevoke []grant) error {
	touched := map[string]bool{}
	var names []string
	for _, cell := range append(append([]grant(nil), toGrant...), toRevoke...) {
		if !touched[cell.role] {
			touched[cell.role] = true
			names = append(names, cell.role)
		}
	}
	seeded, err := h.seededRoles(ctx, q, mode, names)
	if err != nil {
		return err
	}
	if len(seeded) > 0 {
		return adminaccess.SetLocked(seeded)
	}
	return nil
}

// newCells is toGrant without the materialised cells of an inherited project
// matrix: those the project already had through the central fallback.
func newCells(current permissionMatrix, toGrant []grant) []grant {
	if !current.inherited {
		return toGrant
	}
	var added []grant
	for _, cell := range toGrant {
		if !current.granted[cell.role][cell.permission] {
			added = append(added, cell)
		}
	}
	return added
}

func policyCells(cells []grant) []adminaccess.Cell {
	converted := make([]adminaccess.Cell, 0, len(cells))
	for _, cell := range cells {
		converted = append(converted, adminaccess.Cell{Role: cell.role, Permission: cell.permission})
	}
	return converted
}

// writeRoleWriteError answers a refusal of the no-escalation rule as a 403
// with its code and audit annotation, and any other error as writeMatrixError
// does.
func writeRoleWriteError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *adminaccess.Refusal
	if errors.As(err, &refusal) {
		adminaccess.Write(w, r, refusal)
		return
	}
	writeMatrixError(w, err)
}

// diffGrants returns the cells to add and the cells to remove.
func diffGrants(
	baseline map[string]map[string]bool, submission matrixSubmission,
) (granted, revoked []grant) {
	for cell := range submission.desired {
		if !baseline[cell.role][cell.permission] {
			granted = append(granted, cell)
		}
	}
	for role, permissions := range baseline {
		if role == roleSystem {
			continue
		}
		for permission := range permissions {
			// Only permissions the body carried are candidates for revocation.
			if !submission.rows[permission] {
				continue
			}
			if !submission.desired[grant{role: role, permission: permission}] {
				revoked = append(revoked, grant{role: role, permission: permission})
			}
		}
	}
	sortGrants(granted)
	sortGrants(revoked)
	return granted, revoked
}

func sortGrants(cells []grant) {
	sort.Slice(cells, func(a, b int) bool {
		if cells[a].role != cells[b].role {
			return cells[a].role < cells[b].role
		}
		return cells[a].permission < cells[b].permission
	})
}

// applyGrantChanges writes both halves of the diff inside ONE transaction.
//
// The legacy runtime does not: its PUT issues an unbounded series of individual
// add/remove calls, and its public/support PUT deletes every override before
// inserting any. A failure part-way through that leaves a project with a matrix
// nobody asked for — including, in the delete-then-insert case, an empty one.
//
// A project-plane write (guardSelf) runs the effect guard of the
// no-escalation rule on the same transaction: the caller's own per-project
// sets are read before the first statement and again before the commit, and a
// gain rolls the whole write back.
//
// `check` is the no-escalation check of the edit. It runs after
// adminaccess.LockRoleWrites and before the first statement, so no concurrent
// role write can outdate it before the commit.
func (h *Handler) applyGrantChanges(
	r *http.Request, scope, mode string, granted, revoked []grant,
	caller adminaccess.Caller, guardSelf bool, check func(context.Context, adminaccess.Querier) error,
) error {
	ctx := r.Context()
	insertSQL, deleteSQL, scopeArg, err := h.grantStatements(ctx, scope, mode)
	if err != nil {
		return err
	}

	transaction, err := h.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin permission update: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	if err := adminaccess.LockRoleWrites(ctx, transaction); err != nil {
		return err
	}
	if check != nil {
		if err := check(ctx, transaction); err != nil {
			return err
		}
	}
	var guard *adminaccess.SelfGuard
	if guardSelf {
		if guard, err = adminaccess.BeginSelfGuard(ctx, transaction, caller); err != nil {
			return err
		}
	}
	// The permission set of every role the edit touches, before it: the
	// admin.access.changed event of each names the sets before and after
	// (ADR-0059 R1.5).
	roleSets, err := h.readRoleSets(ctx, transaction, scope, scopeArg, granted, revoked)
	if err != nil {
		return err
	}
	for _, cell := range granted {
		if _, err := transaction.Exec(ctx, insertSQL, scopeArg, cell.role, cell.permission); err != nil {
			return fmt.Errorf("grant %s to %s: %w", cell.permission, cell.role, err)
		}
	}
	for _, cell := range revoked {
		if _, err := transaction.Exec(ctx, deleteSQL, scopeArg, cell.role, cell.permission); err != nil {
			return fmt.Errorf("revoke %s from %s: %w", cell.permission, cell.role, err)
		}
	}
	if err := guard.Check(ctx, transaction); err != nil {
		return err
	}
	if err := h.appendRolePermissionChanges(r, transaction, caller, scope, mode, scopeArg, roleSets); err != nil {
		return fmt.Errorf("record permission update: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit permission update: %w", err)
	}
	return nil
}

// readRoleSets reads, in the write transaction, the permission set of each
// role a matrix edit touches: the central role of the mode (scope
// administration) or the project role (scopeArg is the project id).
func (h *Handler) readRoleSets(
	ctx context.Context, q adminaccess.Querier, scope string, scopeArg any, granted, revoked []grant,
) (map[string][]string, error) {
	sets := map[string][]string{}
	for _, cell := range append(append([]grant(nil), granted...), revoked...) {
		if _, read := sets[cell.role]; read {
			continue
		}
		set, err := roleSet(ctx, q, scope, scopeArg, cell.role)
		if err != nil {
			return nil, err
		}
		sets[cell.role] = set
	}
	return sets, nil
}

func roleSet(ctx context.Context, q adminaccess.Querier, scope string, scopeArg any, role string) ([]string, error) {
	statement := `
SELECT grant_row.permission FROM public.auth_core__role_permission grant_row
JOIN public.auth_core__role role ON role.id = grant_row.role_id
WHERE role.mode = $1 AND role.name = $2
ORDER BY 1`
	if scope != scopeAdministration {
		statement = `
SELECT override.permission FROM public.auth_core__project_role_permission override
JOIN public.auth_core__project_role role ON role.id = override.role_id
WHERE role.project_id = $1 AND role.name = $2
ORDER BY 1`
	}
	rows, err := q.Query(ctx, statement, scopeArg, role)
	if err != nil {
		return nil, fmt.Errorf("read the permissions of %s: %w", role, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the permissions of %s: %w", role, err)
	}
	return names, nil
}

// appendRolePermissionChanges appends one role_permissions event per role
// whose set the edit changed, in name order, in the edit's transaction. A
// central role is the subject "<mode>:<name>" on the platform partition; a
// project role is "<project>:<name>" on the project's partition.
func (h *Handler) appendRolePermissionChanges(
	r *http.Request, tx pgx.Tx, caller adminaccess.Caller,
	scope, mode string, scopeArg any, before map[string][]string,
) error {
	ctx := r.Context()
	roles := make([]string, 0, len(before))
	for role := range before {
		roles = append(roles, role)
	}
	slices.Sort(roles)
	for _, role := range roles {
		after, err := roleSet(ctx, tx, scope, scopeArg, role)
		if err != nil {
			return err
		}
		if slices.Equal(sortedSet(before[role]), sortedSet(after)) {
			continue
		}
		change := securityaudit.AdminAccessChanged{
			ActorUserID: caller.UserID,
			SubjectType: "role",
			SubjectID:   adminaccess.RoleSubjectID(mode, role),
			Change: securityaudit.AccessChange{
				Kind: securityaudit.AccessRolePermissions, Mode: mode,
				Before: sortedSet(before[role]), After: sortedSet(after),
			},
		}
		if projectID, ok := scopeArg.(objectids.ProjectID); ok {
			change.SubjectType = "project_role"
			change.SubjectID = projectID.String() + ":" + role
			change.TenantProjectID = projectID
			// As roleLifecycleChange: a project role has no central mode.
			change.Change.Mode = ""
		}
		if err := h.appendAccessChange(ctx, tx, r, change); err != nil {
			return err
		}
	}
	return nil
}

// grantStatements picks the pair of statements for the scope. Both are
// parameterised on ($1 scope key, $2 role name, $3 permission) so the caller
// does not branch per cell.
func (h *Handler) grantStatements(
	ctx context.Context, scope, mode string,
) (insertSQL, deleteSQL string, scopeArg any, err error) {
	if scope == scopeAdministration {
		return `
INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT role.id, $3 FROM public.auth_core__role role
WHERE role.mode = $1 AND role.name = $2
ON CONFLICT (role_id, permission) DO NOTHING`, `
DELETE FROM public.auth_core__role_permission grant_row
USING public.auth_core__role role
WHERE role.id = grant_row.role_id
  AND role.mode = $1 AND role.name = $2 AND grant_row.permission = $3`, mode, nil
	}

	projectID, err := h.scopeProjectID(ctx, scope)
	if err != nil {
		return "", "", nil, err
	}
	return `
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
SELECT role.project_id, role.id, $3 FROM public.auth_core__project_role role
WHERE role.project_id = $1 AND role.name = $2
ON CONFLICT (project_id, role_id, permission) DO NOTHING`, `
DELETE FROM public.auth_core__project_role_permission override
USING public.auth_core__project_role role
WHERE role.id = override.role_id
  AND role.project_id = $1 AND role.name = $2 AND override.permission = $3`, projectID, nil
}

/* ── write: POST (sync to projects) ────────────────────────────────────── */

// AdminPermissionsSync serves `POST /console/permissions/console/default`
// — the page's "Apply to Projects" button.
//
// It pushes the central `default` matrix onto every SHARED project's per-project
// override tables, skipping personal projects and the public project, exactly as
// `permissions.py`'s `post` does.
//
// Where it differs is shape, not outcome: the legacy runtime walks every
// project over RPC and issues one call per (role, permission) it adds or
// removes — on the reference deployment that is 15k projects × ~1.7k cells. The
// three set-based statements below reach the same end state in one transaction,
// so an interrupted sync cannot leave half the estate on the old matrix.
func (h *Handler) AdminPermissionsSync(w http.ResponseWriter, r *http.Request) {
	if consoleaddr.ModeOfURL(chi.URLParam(r, "scope")) != scopeAdministration {
		writeJSON(w, http.StatusNotFound,
			map[string]any{"error": "sync is only defined for the administration scope"})
		return
	}
	if consoleaddr.ModeOfURL(chi.URLParam(r, "mode")) != centralFallbackMode {
		// The legacy guard, kept verbatim in meaning: the central matrix for
		// `administration`/`developer` has no per-project counterpart to sync to.
		writeJSON(w, http.StatusBadRequest,
			map[string]any{"error": "Sync is only supported for default mode"})
		return
	}
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}

	caller, refusal := adminaccess.ResolveCaller(r, h.resolver)
	if refusal != nil {
		adminaccess.Write(w, r, refusal)
		return
	}
	result, err := h.syncDefaultPermissionsToProjects(r, caller)
	if err != nil {
		writeRoleWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"message":       "Successfully synced permissions to shared projects",
		"roles_created": result.rolesCreated,
		"granted":       result.granted,
		"revoked":       result.revoked,
	})
}

// syncScopePredicate selects the projects a sync touches. Kept in one constant
// so the three statements below cannot drift into disagreeing about which
// projects are in scope — which would show up as a project that gets roles but
// no permissions, or permissions that are never pruned.
//
// The admin assistant's hidden project is outside it: it holds no role the
// sync could give it and no permission it could grant (ADR-0064 section 4).
var syncScopePredicate = `
    project.name NOT LIKE '` + projectUserNameLikePattern + `' ESCAPE '\'
    AND project.id <> $1
    AND ` + assistantproject.NotHidden("project.id")

type syncResult struct {
	rolesCreated int64
	granted      int64
	revoked      int64
}

// The sync rewrites the caller's own project roles too, wherever the caller is
// a member of a shared project, so it runs the effect guard of the
// no-escalation rule on its transaction (issue 2488).
//
// The sync appends one project_permissions_pushed event per role it changed,
// in this transaction (permission_push_events.go).
func (h *Handler) syncDefaultPermissionsToProjects(r *http.Request, caller adminaccess.Caller) (syncResult, error) {
	ctx := r.Context()
	publicProjectID, err := h.scopeProjectID(ctx, scopePublic)
	if err != nil {
		return syncResult{}, err
	}

	transaction, err := h.pool.Begin(ctx)
	if err != nil {
		return syncResult{}, fmt.Errorf("begin sync: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	guard, err := adminaccess.BeginSelfGuard(ctx, transaction, caller)
	if err != nil {
		return syncResult{}, err
	}

	// 1. Every in-scope project gets a project_role row for each central role.
	createdTag, err := transaction.Exec(ctx, `
INSERT INTO public.auth_core__project_role (project_id, name)
SELECT project.id, role.name
FROM centry.project project
CROSS JOIN (SELECT name FROM public.auth_core__role WHERE mode = 'default') role
WHERE `+syncScopePredicate+`
ON CONFLICT (project_id, name) DO NOTHING`, publicProjectID)
	if err != nil {
		return syncResult{}, fmt.Errorf("sync project roles: %w", err)
	}

	// 2. Grant everything the central matrix has.
	changes := pushChanges{}
	granted, err := changes.changedPermissionsByRole(ctx, transaction, true, `
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
SELECT project_role.project_id, project_role.id, central_grant.permission
FROM public.auth_core__project_role project_role
JOIN centry.project project ON project.id = project_role.project_id
JOIN public.auth_core__role central_role
  ON central_role.name = project_role.name AND central_role.mode = 'default'
JOIN public.auth_core__role_permission central_grant
  ON central_grant.role_id = central_role.id AND central_grant.permission IS NOT NULL
WHERE `+syncScopePredicate+`
ON CONFLICT (project_id, role_id, permission) DO NOTHING
RETURNING role_id, permission`, publicProjectID)
	if err != nil {
		return syncResult{}, fmt.Errorf("sync project permissions: %w", err)
	}

	// 3. Revoke everything it does not. Without this the sync could only ever
	//    add, so a permission removed centrally would live on in every project —
	//    the failure mode that matters most here, because it is a privilege the
	//    operator believes they revoked.
	revoked, err := changes.changedPermissionsByRole(ctx, transaction, false, `
DELETE FROM public.auth_core__project_role_permission override
USING public.auth_core__project_role project_role, centry.project project
WHERE project_role.id = override.role_id
  AND project.id = override.project_id
  AND `+syncScopePredicate+`
  AND NOT EXISTS (
    SELECT 1
    FROM public.auth_core__role central_role
    JOIN public.auth_core__role_permission central_grant ON central_grant.role_id = central_role.id
    WHERE central_role.mode = 'default'
      AND central_role.name = project_role.name
      AND central_grant.permission = override.permission
  )
RETURNING override.role_id, override.permission`, publicProjectID)
	if err != nil {
		return syncResult{}, fmt.Errorf("prune project permissions: %w", err)
	}

	if err := guard.Check(ctx, transaction); err != nil {
		return syncResult{}, err
	}
	if err := h.appendPushEvents(ctx, transaction, r, caller.UserID, pushTargetTeam, centralFallbackMode, changes); err != nil {
		return syncResult{}, fmt.Errorf("record the permission sync: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return syncResult{}, fmt.Errorf("commit sync: %w", err)
	}
	return syncResult{
		rolesCreated: createdTag.RowsAffected(),
		granted:      granted,
		revoked:      revoked,
	}, nil
}

/* ── scope resolution and errors ───────────────────────────────────────── */

func isKnownScope(scope string) bool {
	return scope == scopeAdministration || scope == scopePublic || scope == scopeSupport
}

// matrixError carries an HTTP status alongside the message, so the read and the
// two writes report "the support project is not configured" identically instead
// of each inventing a status.
type matrixError struct {
	status  int
	message string
}

func (e matrixError) Error() string { return e.message }

func writeMatrixError(w http.ResponseWriter, err error) {
	var typed matrixError
	if errors.As(err, &typed) {
		writeJSON(w, typed.status, map[string]any{"error": typed.message})
		return
	}
	slog.Error("admin: the permission matrix could not be read or written", "err", err)
	apierr.WriteStatus(w, http.StatusInternalServerError, "the permission matrix could not be read or written")
}

// scopeProjectID resolves which project a project-scoped request edits.
//
// The PUBLIC project comes from the environment through internal/publicproject,
// the one reader of that setting. There is no default project: unset is no
// public project.
//
// The SUPPORT project does NOT, and the difference is not stylistic. The legacy
// runtime read it from the support_assistant module's `support_project_id`, and
// so does this platform now: the admin Features page writes that key into
// `centry.platform_config`, and `internal/api/v2/supportassistant` BOOTSTRAPS
// the hidden project lazily — on the first support request after an operator
// turns the assistant on — and writes the id it created back to the same key.
// Nobody types that id anywhere.
//
// An environment variable therefore cannot be the source of truth: it would be
// a second, hand-maintained copy of an id the service itself mints, and the
// moment they disagree this tab edits the permissions of a project the
// assistant is not using. It stays supported as a fallback for a deployment
// that pins the project by hand, but the stored value wins.
//
// The SUPPORT project has NO default. The legacy runtime answers 404 "Support
// project not configured" when its id is unset, and so does this; inventing a
// default would point that tab at some unrelated project's permissions.
func (h *Handler) scopeProjectID(ctx context.Context, scope string) (objectids.ProjectID, error) {
	switch scope {
	case scopePublic:
		if public := publicproject.ID(); public.Valid() {
			return public, nil
		}
		return objectids.ProjectID{}, matrixError{
			status:  http.StatusNotFound,
			message: "project not configured: set " + publicproject.Canonical,
		}
	case scopeSupport:
		return h.supportProjectID(ctx)
	default:
		return objectids.ProjectID{}, matrixError{status: http.StatusNotFound, message: "unknown permission scope"}
	}
}

// supportProjectID reads the bootstrapped hidden project, falling back to the
// environment.
//
// A store that cannot be read is NOT treated as "unset". Answering 404 there
// would tell the operator the assistant is not configured, when the truth is
// that this process could not find out — and the next thing they would do is
// set the environment variable this function is trying to make unnecessary.
func (h *Handler) supportProjectID(ctx context.Context) (objectids.ProjectID, error) {
	settings, err := platformconfig.LoadSupportAssistant(ctx, h.pool)
	switch {
	case err == nil:
		if settings.ProjectID.Valid() {
			return settings.ProjectID, nil
		}
	case supportConfigTableMissing(err):
		// A MISSING TABLE is a schema gap, not an outage, and the two want
		// opposite answers. centry.platform_config is created by the bootstrap
		// schema (internal/infra/db/migrations/001_initial.sql) and by nothing
		// under migrations/shared/, so a deployment brought up by
		// elitea-migrate alone genuinely has no such relation. Reporting 503
		// there would replace the one message an operator can act on with an
		// outage they cannot, so this case falls through to the environment
		// exactly as an empty store does.
	default:
		return objectids.ProjectID{}, matrixError{
			status:  http.StatusServiceUnavailable,
			message: "the support project could not be read",
		}
	}
	// Unset, not unreadable. The assistant has never been enabled, so its
	// project has never been created — the same answer the legacy runtime
	// gives.
	return envSupportProjectID()
}

// supportConfigTableMissing reports the schema-gap failures, in the same shape
// and for the same reason as configurations.configurationSchemaMissing: a
// missing relation must not be read as a working store that holds nothing, nor
// as a database that has fallen over.
func supportConfigTableMissing(err error) bool {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return false
	}
	// 3F000 invalid_schema_name, 42P01 undefined_table.
	return postgresError.Code == "3F000" || postgresError.Code == "42P01"
}

// envSupportProjectID reads SUPPORT_PROJECT_ID, which holds a project GUID. A
// number or other text is a misconfiguration, not an unknown project.
func envSupportProjectID() (objectids.ProjectID, error) {
	const variable = "SUPPORT_PROJECT_ID"
	raw := strings.TrimSpace(os.Getenv(variable))
	if raw == "" {
		return objectids.ProjectID{}, matrixError{
			status:  http.StatusNotFound,
			message: "project not configured: set " + variable,
		}
	}
	id, ok := objectids.Param[objectids.ProjectID](raw)
	if !ok {
		return objectids.ProjectID{}, matrixError{
			status:  http.StatusInternalServerError,
			message: variable + " is not a valid project id",
		}
	}
	return id, nil
}

// requireProject refuses a project id that names no project. Without it a
// mis-set AI_PROJECT_ID would render an empty matrix that looks like "this
// project grants nothing" — and a PUT against it would silently write nothing.
func (h *Handler) requireProject(ctx context.Context, projectID objectids.ProjectID, scope string) error {
	var exists bool
	err := h.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, projectID).Scan(&exists)
	if err != nil {
		return fmt.Errorf("look up %s project: %w", scope, err)
	}
	if !exists {
		return matrixError{
			status:  http.StatusNotFound,
			message: fmt.Sprintf("the %s project (id %s) does not exist", scope, projectID),
		}
	}
	return nil
}
