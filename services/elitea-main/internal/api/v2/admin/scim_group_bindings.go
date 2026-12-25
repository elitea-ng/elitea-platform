package admin

// The admin surface of the SCIM GROUP BINDING — the half of a group push that
// an identity provider cannot carry.
//
// # Why a binding exists at all
//
// Membership on this platform is always (user, PROJECT, ROLE). A SCIM group
// carries a name and a list of members and says nothing about either. The first
// revision of the SCIM tree refused `/Groups` for exactly that reason; this
// surface is what removes the refusal, by making the missing half something an
// administrator AUTHORS here rather than something a push invents.
//
// One binding names one group, one project and one role. A push then supplies
// only the members, and:
//
//   - it cannot create a project — an unbound group is refused by name;
//   - it cannot choose a role — the role is on this row;
//   - it cannot delete a project — a group deletion withdraws the access the
//     group granted and removes the binding, nothing else.
//
// # The permission is the one that already governs project membership
//
// `configuration.roles.user_project_permissions.edit` — the string
// `user_project_permissions.py` declares, and the same one the project
// permission editor beside this file carries. Writing a binding is authorising
// a directory to put people into a project with a role, which is what that
// permission governs; the read is gated on the `.view` half. No new permission
// string arrives, so the grant gate in
// `internal/api/router_permission_grant_gate_test.go` stays untripped.
//
// The SCIM tree itself keeps `admin.auth.users`: an identity provider presents
// ONE credential for `/Users` and `/Groups`, and splitting the gate would stop
// every SCIM client already configured against this deployment.
//
// # Every value is verified against the table that owns it
//
// A binding that named a missing project, or a role the project does not have,
// would be accepted here and refused later — during a push, in a log an
// operator does not read. Both are checked at the write, and the refusal names
// what was wrong.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimdirectory"
)

// bindingPair is the (project, role) a project binding gives its members.
type bindingPair struct {
	projectID objectids.ProjectID
	roleName  string
}

// errBindingModeRequired refuses a change of an administration binding whose
// body does not name the mode.
var errBindingModeRequired = errors.New("admin: a change of an administration binding names its mode")

// bindingWriteCheck resolves the caller of a binding write and returns the
// check the store runs inside its transaction, under the role-writes lock,
// with the binding as stored (scimdirectory.BindingCheck). `next` is what the
// write gives, nil for a delete.
//
// Two rules decide, by what the write gives and what the stored binding gave:
//
//   - A PROJECT binding: the subset rule of the no-escalation rule (issue
//     2488). A binding ASSIGNS its role in its project to every member the
//     directory pushes, so writing one is assigning that role, and moving or
//     deleting one is removing the old role. The caller must hold every
//     permission of each pair it gives or takes, in that pair's project.
//     Checking only the bindings the caller is a member of would not do: the
//     caller can author a binding for a group it is in before the directory
//     pushes it. A super_admin holder is exempt.
//   - An ADMINISTRATION binding (ADR-0059 R4.4a): administrationBindingRule.
//     Creating, changing or deleting one needs identity.sso.trust.manage by a
//     standing role, and no elevation may do it.
//
// The administration rule is also applied here, before the transaction, so a
// refused caller is answered without a database. The check applies both
// again under the lock, with the caller read again, so a concurrent role
// write cannot outdate it before the commit.
//
// It answers the request itself when the write is refused.
func (h *Handler) bindingWriteCheck(
	w http.ResponseWriter, r *http.Request, next *scimGroupBindingBody,
) (adminaccess.Caller, scimdirectory.BindingCheck, bool) {
	caller, refusal := adminaccess.ResolveCaller(r, h.resolver)
	if refusal != nil {
		adminaccess.Write(w, r, refusal)
		return adminaccess.Caller{}, nil, false
	}
	if next != nil && next.administration() {
		if refusal := administrationBindingRule(caller, next.RoleName); refusal != nil {
			writeBindingRefusal(w, r, refusal)
			return adminaccess.Caller{}, nil, false
		}
	}
	if h.pool == nil && !caller.SuperAdmin {
		// Only a super_admin, which the subset rule exempts, writes without a
		// database to check against (the store seam's own tests).
		adminaccess.Write(w, r, adminaccess.Unresolved("the binding could not be read, so the change was refused"))
		return adminaccess.Caller{}, nil, false
	}
	check := func(ctx context.Context, tx pgx.Tx, current *scimdirectory.Group) error {
		reloaded, err := caller.Reload(ctx)
		if err != nil {
			return adminaccess.Unresolved("your own permissions could not be read, so the change was refused")
		}
		var pairs []bindingPair
		if next != nil {
			if next.administration() {
				if refusal := administrationBindingRule(reloaded, next.RoleName); refusal != nil {
					return refusal
				}
			} else {
				pairs = append(pairs, bindingPair{projectID: next.ProjectID, roleName: next.RoleName})
			}
		}
		if current != nil {
			if current.Mode == scimdirectory.BindingModeAdministration {
				// Changing or deleting an administration binding takes the role
				// from its members: the same trust decision as writing it.
				if refusal := administrationBindingRule(reloaded, ""); refusal != nil {
					return refusal
				}
				if next != nil && !next.modeSent {
					// A client that does not know the mode (the console before
					// #2622) would move the binding to a project, and take the
					// role from every member, without saying so.
					return errBindingModeRequired
				}
			} else {
				pairs = append(pairs, bindingPair{projectID: current.ProjectID, roleName: current.RoleName})
			}
		}
		if refusal := checkBindingPairs(ctx, tx, reloaded, pairs); refusal != nil {
			return refusal
		}
		return nil
	}
	return caller, check, true
}

// checkBindingPairs applies the subset rule to each project pair a write
// gives or takes. A super_admin holder is exempt.
func checkBindingPairs(
	ctx context.Context, q adminaccess.Querier, caller adminaccess.Caller, pairs []bindingPair,
) *adminaccess.Refusal {
	if caller.SuperAdmin {
		return nil
	}
	unreadable := adminaccess.Unresolved("the binding could not be read, so the change was refused")
	for _, pair := range pairs {
		var roleID objectids.RoleID
		err := q.QueryRow(ctx,
			`SELECT id FROM public.auth_core__project_role WHERE project_id = $1 AND name = $2`,
			pair.projectID, pair.roleName).Scan(&roleID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// The store refuses a role the project does not have, by name.
			continue
		case err != nil:
			return unreadable
		}
		required, err := adminaccess.ProjectRolesPermissions(ctx, q, pair.projectID, []objectids.RoleID{roleID})
		if err != nil {
			return unreadable
		}
		held, err := caller.ProjectSet(ctx, pair.projectID)
		if err != nil {
			return adminaccess.Unresolved("your own permissions could not be read, so the change was refused")
		}
		if missing := adminaccess.Missing(held, required); len(missing) > 0 {
			refusal := adminaccess.NotHeld(
				"a group binding assigns its role, so you can bind, move or remove only a role whose "+
					"permissions you all hold in its project", pair.roleName, missing)
			refusal.ProjectID = pair.projectID
			return refusal
		}
	}
	return nil
}

// SCIMGroupBindingStore is the store seam.
//
// An INTERFACE rather than the concrete `*scimdirectory.Store`, for the reason
// identity_providers.go states beside it: this handler's contract includes the
// ORDER of its refusals, and a concrete store over a nil pool can only prove
// the ones that come before the database is read.
type SCIMGroupBindingStore interface {
	ListGroups(ctx context.Context, filter scimdirectory.Filter, startIndex, count int) ([]scimdirectory.Group, int, error)
	ProjectRoleNames(ctx context.Context, projectID objectids.ProjectID) ([]string, error)
	CreateBindingChecked(ctx context.Context, spec scimdirectory.BindingSpec, check scimdirectory.BindingCheck) (scimdirectory.Group, error)
	UpdateBindingChecked(ctx context.Context, id objectids.ScimGroupID, spec scimdirectory.BindingSpec, check scimdirectory.BindingCheck) (scimdirectory.Group, error)
	DeleteBindingChecked(ctx context.Context, id objectids.ScimGroupID, actor objectids.UserID, check scimdirectory.BindingCheck) error
}

// WithSCIMGroupBindings supplies the binding store. Without it every route here
// answers 503 rather than an empty list: an empty list would read as "no group
// is bound", which is the answer that sends an operator to author bindings that
// already exist.
func WithSCIMGroupBindings(store SCIMGroupBindingStore) Option {
	return func(h *Handler) {
		// A nil interface is not stored; see WithIdentityProviders for why the
		// check is here and not at the call site.
		if store == nil {
			return
		}
		h.scimGroupBindings = store
	}
}

// scimGroupBindingPageSize is the DEFAULT page, and scimGroupBindingMaxPage the
// largest one a caller may ask for. The maximum is the SCIM directory's own, so
// this screen and a SCIM client see the same set.
//
// The listing is PAGED rather than capped. A capped listing renders its first
// page and reports a larger total, and every binding past the cap is then
// unreachable from any screen — an operator looking for one concludes it does
// not exist and authors a duplicate, which the unique index refuses for a
// reason they cannot see.
const (
	scimGroupBindingPageSize = 100
	scimGroupBindingMaxPage  = 500
)

// scimGroupBindingBody is the wire shape of one authored binding.
//
// `mode` is `project` (the default when absent) or `administration` (ADR-0059
// R4.4a). An administration binding names no project: `project_id` is absent,
// null or 0, and `role_name` is a built-in administration role other than
// super_admin and admin.
type scimGroupBindingBody struct {
	DisplayName string              `json:"display_name"`
	Mode        string              `json:"mode"`
	ProjectID   objectids.ProjectID `json:"project_id"`
	RoleName    string              `json:"role_name"`
	// modeSent: the body named the mode. A body without it is a project
	// binding, except as a change of an administration binding, which is
	// refused (errBindingModeRequired).
	modeSent bool
}

func (b scimGroupBindingBody) administration() bool {
	return b.Mode == scimdirectory.BindingModeAdministration
}

func (b scimGroupBindingBody) spec(actor objectids.UserID) scimdirectory.BindingSpec {
	return scimdirectory.BindingSpec{
		DisplayName: b.DisplayName, Mode: b.Mode, ProjectID: b.ProjectID,
		RoleName: b.RoleName, ActorUserID: actor,
	}
}

// scimGroupBindingView is what a read returns.
//
// `members` is included because it is the only place an operator can see what a
// push actually did — the project's own members screen shows the membership but
// not which group granted it. `granted` distinguishes a membership this group
// created from one it merely found, which is the difference between a person
// who loses access when they leave the group and one who does not.
type scimGroupBindingView struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	ExternalID  string `json:"external_id,omitempty"`
	// Mode is `project` or `administration`. An administration binding has
	// project_id 0 and no project_name.
	Mode string `json:"mode"`
	// ProjectID is null for an administration binding: it names no project.
	ProjectID   *objectids.ProjectID `json:"project_id"`
	ProjectName string               `json:"project_name,omitempty"`
	RoleName    string               `json:"role_name"`
	Members     []struct {
		UserID      objectids.UserID `json:"user_id"`
		UserName    string           `json:"user_name"`
		DisplayName string           `json:"display_name,omitempty"`
		Granted     bool             `json:"granted"`
	} `json:"members"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

func scimGroupBindingToView(group scimdirectory.Group) scimGroupBindingView {
	view := scimGroupBindingView{
		ID:          group.ID.String(),
		DisplayName: group.DisplayName,
		ExternalID:  group.ExternalID,
		Mode:        group.Mode,
		ProjectName: group.ProjectName,
		RoleName:    group.RoleName,
	}
	if group.ProjectID.Valid() {
		project := group.ProjectID
		view.ProjectID = &project
	}
	view.Members = make([]struct {
		UserID      objectids.UserID `json:"user_id"`
		UserName    string           `json:"user_name"`
		DisplayName string           `json:"display_name,omitempty"`
		Granted     bool             `json:"granted"`
	}, 0, len(group.Members))
	for _, member := range group.Members {
		view.Members = append(view.Members, struct {
			UserID      objectids.UserID `json:"user_id"`
			UserName    string           `json:"user_name"`
			DisplayName string           `json:"display_name,omitempty"`
			Granted     bool             `json:"granted"`
		}{
			UserID: member.UserID, UserName: member.UserName,
			DisplayName: member.DisplayName, Granted: member.Granted,
		})
	}
	if !group.UpdatedAt.IsZero() {
		view.UpdatedAt = group.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return view
}

func (h *Handler) scimGroupBindingsReady(w http.ResponseWriter) bool {
	if h.scimGroupBindings != nil {
		return true
	}
	writeJSON(w, http.StatusServiceUnavailable,
		map[string]any{"error": "SCIM group provisioning is not available on this deployment"})
	return false
}

// SCIMGroupBindingList answers `GET /admin/scim_group_bindings/administration`.
//
// `limit` and `offset` page it, and the response carries `total`, `limit` and
// `offset` so the caller can tell a full listing from a page of one.
func (h *Handler) SCIMGroupBindingList(w http.ResponseWriter, r *http.Request) {
	if !h.scimGroupBindingsReady(w) {
		return
	}
	limit, offset := scimGroupBindingPaging(r)
	// The store's index is ONE-BASED, as SCIM's is.
	groups, total, err := h.scimGroupBindings.ListGroups(
		r.Context(), scimdirectory.Filter{}, offset+1, limit)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable,
			map[string]any{"error": "the group bindings could not be read"})
		return
	}
	views := make([]scimGroupBindingView, 0, len(groups))
	for _, group := range groups {
		views = append(views, scimGroupBindingToView(group))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bindings": views, "total": total, "limit": limit, "offset": offset,
	})
}

// scimGroupBindingPaging reads `limit` and `offset`, clamped.
//
// An unreadable or negative value falls back to the default rather than
// refusing: a paging parameter is the caller's convenience, and a 400 here
// would make the screen unusable over a typo in a URL.
func scimGroupBindingPaging(r *http.Request) (limit, offset int) {
	limit, offset = scimGroupBindingPageSize, 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = min(parsed, scimGroupBindingMaxPage)
		}
	}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			offset = parsed
		}
	}
	return limit, offset
}

// SCIMGroupBindingProjectRoles answers
// `GET /admin/scim_group_bindings/administration/project_roles/{projectID}`.
//
// # Why this exists beside `/admin/roles/{mode}/{projectID}`
//
// That listing answers a HARDCODED admin/editor/viewer when a project carries
// no role rows (internal/api/v2/eliteacore/handler.go). It is a reasonable
// default where it came from, and it is the wrong source for this screen: a
// picker fed by it offers a role the project does not have, the operator
// chooses it, and the save is refused by a value the control supplied.
//
// This route answers what the project HAS, empty list included.
func (h *Handler) SCIMGroupBindingProjectRoles(w http.ResponseWriter, r *http.Request) {
	if !h.scimGroupBindingsReady(w) {
		return
	}
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such project"})
		return
	}
	roles, err := h.scimGroupBindings.ProjectRoleNames(r.Context(), projectID)
	if err != nil {
		var unknownProject scimdirectory.UnknownProjectError
		if errors.As(err, &unknownProject) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such project"})
			return
		}
		writeJSON(w, http.StatusServiceUnavailable,
			map[string]any{"error": "the project roles could not be read"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"roles": roles, "total": len(roles)})
}

// SCIMGroupBindingCreate answers `POST /admin/scim_group_bindings/administration`.
func (h *Handler) SCIMGroupBindingCreate(w http.ResponseWriter, r *http.Request) {
	if !h.scimGroupBindingsReady(w) {
		return
	}
	body, ok := decodeSCIMGroupBinding(w, r)
	if !ok {
		return
	}
	caller, check, ok := h.bindingWriteCheck(w, r, &body)
	if !ok {
		return
	}
	group, err := h.scimGroupBindings.CreateBindingChecked(r.Context(), body.spec(caller.UserID), check)
	if err != nil {
		writeSCIMGroupBindingFailure(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"binding": scimGroupBindingToView(group)})
}

// SCIMGroupBindingSave answers `PUT /admin/scim_group_bindings/administration/{id}`.
//
// A binding whose project or role changes MOVES the access it granted: the
// store revokes under the old pair and re-grants under the new one in one
// transaction. The alternative — leaving the old memberships standing — is
// access that matches no authored rule and that no screen would explain.
func (h *Handler) SCIMGroupBindingSave(w http.ResponseWriter, r *http.Request) {
	if !h.scimGroupBindingsReady(w) {
		return
	}
	id, ok := scimGroupBindingID(w, r)
	if !ok {
		return
	}
	body, ok := decodeSCIMGroupBinding(w, r)
	if !ok {
		return
	}
	caller, check, ok := h.bindingWriteCheck(w, r, &body)
	if !ok {
		return
	}
	group, err := h.scimGroupBindings.UpdateBindingChecked(r.Context(), id, body.spec(caller.UserID), check)
	if err != nil {
		writeSCIMGroupBindingFailure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"binding": scimGroupBindingToView(group)})
}

// SCIMGroupBindingDelete answers `DELETE /admin/scim_group_bindings/administration/{id}`.
//
// It withdraws every membership the group granted and removes the binding. The
// project is untouched: deleting a project is a decision taken on the admin
// Projects page, where what it destroys is on screen.
func (h *Handler) SCIMGroupBindingDelete(w http.ResponseWriter, r *http.Request) {
	if !h.scimGroupBindingsReady(w) {
		return
	}
	id, ok := scimGroupBindingID(w, r)
	if !ok {
		return
	}
	caller, check, ok := h.bindingWriteCheck(w, r, nil)
	if !ok {
		return
	}
	if err := h.scimGroupBindings.DeleteBindingChecked(r.Context(), id, caller.UserID, check); err != nil {
		writeSCIMGroupBindingFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func scimGroupBindingID(w http.ResponseWriter, r *http.Request) (objectids.ScimGroupID, bool) {
	id, parsed := objectids.Param[objectids.ScimGroupID](chi.URLParam(r, "id"))
	if !parsed {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such group binding"})
		return objectids.ScimGroupID{}, false
	}
	return id, true
}

func decodeSCIMGroupBinding(w http.ResponseWriter, r *http.Request) (scimGroupBindingBody, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, scimGroupBindingMaxBytes)
	var body scimGroupBindingBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "the binding could not be read"})
		return scimGroupBindingBody{}, false
	}
	body.DisplayName = strings.TrimSpace(body.DisplayName)
	body.RoleName = strings.TrimSpace(body.RoleName)
	body.Mode = strings.TrimSpace(body.Mode)
	body.modeSent = body.Mode != ""
	if body.Mode == "" {
		body.Mode = scimdirectory.BindingModeProject
	}
	switch {
	case body.Mode != scimdirectory.BindingModeProject && body.Mode != scimdirectory.BindingModeAdministration:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "mode must be project or administration",
		})
		return scimGroupBindingBody{}, false
	case body.administration() && !body.ProjectID.IsZero():
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "an administration binding names no project: leave project_id out",
		})
		return scimGroupBindingBody{}, false
	case body.DisplayName == "":
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "a group name is required: it is what an identity provider's push is matched on",
		})
		return scimGroupBindingBody{}, false
	case !body.administration() && !body.ProjectID.Valid():
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "a project is required: a group push never creates one",
		})
		return scimGroupBindingBody{}, false
	case body.RoleName == "":
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "a role is required: membership on this platform is always a role on a project",
		})
		return scimGroupBindingBody{}, false
	}
	return body, true
}

// scimGroupBindingMaxBytes bounds one write. A binding is three short values;
// the bound is stated rather than assumed.
const scimGroupBindingMaxBytes = 64 << 10

// writeSCIMGroupBindingFailure maps a store outcome onto a response that names
// what an operator has to change. A refusal of a rule (the subset rule, the
// administration binding rule, the last-administrator rule) is written by the
// rule package's writer, so its audit row names the refusal.
func writeSCIMGroupBindingFailure(w http.ResponseWriter, r *http.Request, err error) {
	var (
		unknownProject scimdirectory.UnknownProjectError
		roleMissing    scimdirectory.RoleMissingError
		notBindable    scimdirectory.RoleNotBindableError
		refusal        *adminaccess.Refusal
		unknownMember  scimdirectory.UnknownMemberError
		protected      *scimdirectory.ProtectedError
	)
	switch {
	case errors.Is(err, errBindingModeRequired):
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "the binding gives an administration role: send \"mode\": \"administration\" to keep it, " +
				"or \"mode\": \"project\" to move it to a project role",
		})
	case errors.As(err, &unknownMember):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "a member of the group has no account (" + unknownMember.Value + "); the binding was not changed",
		})
	case errors.As(err, &protected):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "a member of the group cannot receive the new role: " + protected.Reason +
				"; the binding was not changed",
		})
	case errors.As(err, &refusal):
		writeBindingRefusal(w, r, refusal)
	case errors.As(err, &notBindable):
		writeBindingRefusal(w, r, roleNotBindable(notBindable.RoleName, notBindable.Reason))
	case errors.As(err, &unknownProject):
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "no project " + unknownProject.ProjectID.String() + " exists",
		})
	case errors.As(err, &roleMissing):
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "project " + roleMissing.ProjectID.String() + " has no role " +
				strconv.Quote(roleMissing.RoleName) +
				"; a project is provisioned with admin, editor, viewer and system",
		})
	case errors.Is(err, scimdirectory.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "another binding already uses that group name",
		})
	case errors.Is(err, scimdirectory.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such group binding"})
	default:
		writeJSON(w, http.StatusServiceUnavailable,
			map[string]any{"error": "the group binding could not be written"})
	}
}
