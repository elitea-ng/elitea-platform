package eliteacore

// Project-membership WRITES (#130).
//
// Until this file existed, router.go mounted GET/POST/PUT/DELETE of
// /api/v2/admin/users/{mode}/{projectID} all onto `Handler.Users`, which does
// no method branching whatsoever: every verb ran the listing SELECT and
// answered 200 with the member list. Invite, Edit role and Remove therefore
// all reported success in the UI and changed nothing — strictly worse than a
// 404, because the client's `onSuccess` path fired, a success toast rendered
// and the user only discovered the truth on the next reload.
//
// The wire contract implemented here is the legacy one the old SPA (and the new
// client, which was ported from it) actually speaks — legacy/plugins/admin/
// api/v2/users.py:
//
//	POST   {"emails": ["a@b.c"], "roles": ["editor"]}
//	       → per-email result objects, 400 when any of them failed
//	PUT    {"userId": "3", "roles": ["admin"]}   (batch: "3,4")
//	       → {"msg": "roles updated"}; the role set is REPLACED, not merged
//	DELETE ?id[]=3,4                             (one key, comma-joined)
//	       → {"msg": "users successfully removed"}
//
// The PUT key is `userId`/`ids`/`id` rather than the `{user_id, role_id}` ints
// that internal/api/oapiserver/admin.go decodes. That file is NOT on this
// route — the chi router never reaches it — and the original #130 diagnosis
// blaming its field binding was corrected in the issue's comments.
//
// `administration` mode used to answer 501 here, on the reasoning that it
// "addresses the GLOBAL (project-less) scope in the legacy runtime". That is
// true of the admin panel's OTHER routes and false of this one:
// `/admin/users/{mode}/{projectID}` carries the project id in its own path, and
// the legacy users.py declares BOTH url_params (`<int:project_id>` and
// `<string:mode>/<int:project_id>`) with `mode_handlers` mapping `default` and
// `administration` to the same body. So there is no global scope to confuse it
// with, and the 501 was simply a hole: the admin Projects page's member dialog
// is exactly this call, and it reached a Not Implemented (unit A14, #200).
//
// It is accepted here; what differs between the modes is the GATE, not the
// query. router.go registers the administration-mode verbs separately, on
// projects.members.manage or `configuration.users.users.*` resolved CENTRALLY
// (ADR-0059 R0.6a) — default mode resolves the
// same permission from the caller's membership of the target project, which a
// global administrator does not have. Both still require a concrete, positive
// project id below, so neither can write project 0's membership.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	appmailer "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

const (
	userWriteModeDefault        = "default"
	userWriteModeAdministration = "administration"
)

// inviteResult mirrors one element of the array the legacy POST returns
// (add_user_to_project_or_create's return value, projects/rpc/poc.go:139).
// The client only branches on the HTTP status, but the per-email detail is
// what makes a partial failure ("two invited, one already a member")
// diagnosable at all.
type inviteResult struct {
	Msg    string `json:"msg"`
	Status string `json:"status"`
	Email  string `json:"email"`
	ID     string `json:"id,omitempty"`
	// InvitationDelivered says whether an invitation e-mail went out for this
	// address (ADR-0024 WP7); false when no mailer is configured, when the
	// relay refused, or when the row was an error.
	InvitationDelivered bool `json:"invitation_delivered"`
	// Outcome is the MACHINE-READABLE half of `msg`, and it is additive on
	// purpose. The legacy runtime carried the four cases of a bulk invite — added,
	// already a member, malformed address, write failed — only in free English
	// prose ("user a@b.c already exists in project 3"), so the reference SPA could
	// not tell them apart and showed one toast for the whole batch. A client that
	// wants to say "2 invited, 1 already a member, 1 invalid" per address must
	// otherwise match on that prose, which changes with the wording.
	//
	// `status` keeps its two legacy values, so an old client reads this response
	// exactly as before. New clients branch on this field.
	Outcome string `json:"outcome"`
	// Provisional says the membership was given under the caller's
	// elevation (ADR-0059 R2.12b): in effect while it is active, written to
	// the project only once its review confirms it.
	Provisional bool `json:"provisional"`
}

// The four values of inviteResult.Outcome. Each one is a state an operator acts
// on differently: invited needs nothing, already_member is not an error to fix,
// invalid_email is a typing mistake in the address list, and failed is the
// server's problem.
const (
	inviteOutcomeInvited       = "invited"
	inviteOutcomeAlreadyMember = "already_member"
	inviteOutcomeInvalidEmail  = "invalid_email"
	inviteOutcomeFailed        = "failed"
)

// MODE IS STATED, NEVER SNIFFED (F1).
//
// router.go registers the administration verbs on a STATIC `administration`
// path segment, so chi's trie prefers them over the `{mode}` registrations
// whose gate is project-scoped. A static segment binds NO URL parameter, so
// `chi.URLParam(r, "mode")` comes back EMPTY on exactly the requests that are
// administration requests. The empty string fell through the switch below to
// `default:` and every "Manage project member" submit answered
// `404 {"error":"unknown mode"}` — the GET beside it worked, because
// Handler.Users never reads the parameter.
//
// The fix follows the convention the rest of this service already uses for the
// same trap (internal/api/v2/moderation/requests.go,
// internal/api/v2/admin/config_values.go): a handler mounted on a static mode
// segment takes the mode as a Go value and does not look for a parameter that
// cannot be there. The `{mode}` handlers keep reading the parameter.
//
// requestWriteMode is therefore used ONLY by the `{mode}` entry points.
func requestWriteMode(r *http.Request) string {
	return consoleaddr.ModeOfURL(chi.URLParam(r, "mode"))
}

// userWriteContext performs the three checks every write verb shares and
// writes the failure response itself. The bool is false when the caller must
// return immediately.
//
// `mode` is supplied by the entry point rather than read here; see the comment
// above requestWriteMode for why reading it here was the defect.
func (h *Handler) userWriteContext(w http.ResponseWriter, r *http.Request, mode string) (objectids.ProjectID, bool) {
	switch mode {
	// Both modes address the SAME project membership — see this file's header.
	// The route-level gate is what distinguishes them, and it is applied before
	// this function runs.
	case userWriteModeDefault, userWriteModeAdministration:
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown mode"})
		return objectids.ProjectID{}, false
	}

	if h.pool == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "database unavailable"})
		return objectids.ProjectID{}, false
	}

	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		// An id that is not a project GUID names no project: the answer of one
		// nobody has.
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "project not found"})
		return objectids.ProjectID{}, false
	}
	return projectID, true
}

// resolveProjectRoleIDs maps the role NAMES the client sends onto
// auth_core__project_role ids for this project. Names the project does not
// define are returned separately so the caller can reject the whole request —
// the legacy validate_role_assignment does the same, and silently dropping them
// would produce the exact class of bug this file exists to remove (a 200 that
// did less than it said).
func (h *Handler) resolveProjectRoleIDs(
	r *http.Request, projectID objectids.ProjectID, names []string,
) (ids []objectids.RoleID, unknown []string, err error) {
	rows, err := h.pool.Query(r.Context(),
		`SELECT id, name FROM auth_core__project_role WHERE project_id = $1`, projectID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	byName := make(map[string]objectids.RoleID)
	for rows.Next() {
		var id objectids.RoleID
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, nil, err
		}
		byName[name] = id
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	seen := make(map[objectids.RoleID]struct{}, len(names))
	for _, name := range names {
		trimmed := strings.TrimSpace(name)
		id, ok := byName[trimmed]
		if !ok {
			unknown = append(unknown, trimmed)
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids, unknown, nil
}

func normalizeEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// validEmail is a backstop for InviteUserDialog's own validator, not a
// replacement for it: net/mail accepts display-name forms ("A <a@b.c>") that
// are not what this endpoint means by an address, so the parse result must
// round-trip to the input.
func validEmail(address string) bool {
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address {
		return false
	}
	at := strings.LastIndex(address, "@")
	return at > 0 && strings.Contains(address[at+1:], ".")
}

// InviteAddress is the address the invite routes would use for raw, and whether
// they accept it. A plan tool asks it while planning, so that a plan is made
// only for addresses the route will take: the rule stays here, in one place.
func InviteAddress(raw string) (string, bool) {
	address := normalizeEmail(raw)
	return address, validEmail(address)
}

// UsersCreate implements POST /api/v2/admin/users/{mode}/{projectID} —
// "invite users by email with these roles".
//
// Per legacy parity an address with no auth_core__user row is CREATED here
// rather than rejected: that is what makes an invite an invite. The row is
// created by email only — no auth_core__user_provider link — because the OIDC
// provisioning path already resolves an existing row by email and links the
// provider on first login (internal/db/queries/auth_provisioning.sql's
// GetAuthUserByEmailForProvisioning → LinkAuthProviderIfMissing). Writing a
// provider_ref here would guess at an identity the IdP has not asserted yet.
func (h *Handler) UsersCreate(w http.ResponseWriter, r *http.Request) {
	h.usersCreate(w, r, requestWriteMode(r))
}

// AdministrationUsersCreate implements
// POST /api/v2/admin/users/administration/{projectID} — the admin Projects
// page's "Manage project member" dialog. It states its mode because the route
// carries `administration` as a static segment; see requestWriteMode.
func (h *Handler) AdministrationUsersCreate(w http.ResponseWriter, r *http.Request) {
	h.usersCreate(w, r, userWriteModeAdministration)
}

// The no-escalation rule is in users_write_policy.go.
func (h *Handler) usersCreate(w http.ResponseWriter, r *http.Request, mode string) {
	projectID, ok := h.userWriteContext(w, r, mode)
	if !ok {
		return
	}

	var body struct {
		Emails []string `json:"emails"`
		Roles  []string `json:"roles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if len(body.Emails) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "emails is required"})
		return
	}
	if len(body.Roles) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "roles is required"})
		return
	}

	roleIDs, unknown, err := h.resolveProjectRoleIDs(r, projectID, body.Roles)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to read project roles"})
		return
	}
	if len(unknown) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": fmt.Sprintf("unknown role(s) for this project: %s", strings.Join(unknown, ", ")),
		})
		return
	}
	// Each address commits in its own transaction (inviteOne), so the check
	// and the loop run under a hold of the role-writes lock that spans them.
	hold, release, err := adminaccess.HoldRoleWrites(r.Context(), h.pool)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to read project roles"})
		return
	}
	defer release()
	// One refusal for the whole batch: every address gets the same roles, so
	// a role the caller may not give is refused for all of them alike.
	change := membershipChange{
		projectID: projectID, asMember: mode != userWriteModeAdministration, assigned: roleIDs,
		invited: body.Emails,
	}
	caller, refusal := h.checkMembershipChange(r, hold, change)
	if refusal != nil {
		adminaccess.Write(w, r, refusal)
		return
	}
	// Under an elevation, through the central route, the membership is
	// provisional (ADR-0059 R2.12b).
	var provisional *adminaccess.Caller
	if provisionalMembership(caller, change) {
		provisional = &caller
	}

	results := make([]inviteResult, 0, len(body.Emails))
	hasErrors := false
	// The people this request made members, told once the loop is done.
	var added []objectids.UserID

	for _, raw := range body.Emails {
		email := normalizeEmail(raw)
		if !validEmail(email) {
			hasErrors = true
			results = append(results, inviteResult{
				Msg:     fmt.Sprintf("Invalid email: %s", strings.TrimSpace(raw)),
				Status:  "error",
				Email:   strings.TrimSpace(raw),
				Outcome: inviteOutcomeInvalidEmail,
			})
			continue
		}

		userID, alreadyMember, err := h.inviteOne(r, projectID, email, roleIDs, mode, len(body.Emails) > 1, provisional)
		switch {
		case err != nil:
			hasErrors = true
			results = append(results, inviteResult{
				Msg:     fmt.Sprintf("failed to add %s to project %s", email, projectID),
				Status:  "error",
				Email:   email,
				Outcome: inviteOutcomeFailed,
			})
		case alreadyMember:
			hasErrors = true
			results = append(results, inviteResult{
				Msg:     fmt.Sprintf("user %s already exists in project %s", email, projectID),
				Status:  "error",
				Email:   email,
				Outcome: inviteOutcomeAlreadyMember,
			})
		default:
			if provisional == nil {
				added = append(added, userID)
			}
			delivered := h.deliverProjectInvitation(r, projectID, email)
			results = append(results, inviteResult{
				Msg:                 fmt.Sprintf("user %s added to project %s", email, projectID),
				Status:              "ok",
				Email:               email,
				ID:                  userID.String(),
				InvitationDelivered: delivered,
				Provisional:         provisional != nil,
				Outcome:             inviteOutcomeInvited,
			})
		}
	}

	h.notifyInvited(r.Context(), projectID, added)

	status := http.StatusOK
	if hasErrors {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, results)
}

// deliverProjectInvitation mails the invitation when a mailer is wired
// (ADR-0024 WP7). The membership is already written; a relay failure is
// logged and reported as not delivered, never as a failed invite.
func (h *Handler) deliverProjectInvitation(r *http.Request, projectID objectids.ProjectID, email string) bool {
	if h.mailer == nil || !h.mailer.Configured(r.Context()) {
		return false
	}
	projectName := ""
	_ = h.pool.QueryRow(r.Context(), `SELECT name FROM centry.project WHERE id = $1`, projectID).Scan(&projectName)
	invitedBy := ""
	if principal, ok := auth.UserFromContext(r.Context()); ok {
		invitedBy = principal.Email
	}
	if err := h.mailer.SendInvitation(r.Context(), appmailer.Invitation{
		Email: email, InvitedBy: invitedBy, ProjectName: projectName,
	}); err != nil {
		slog.Warn("project invitation e-mail not sent", "email", email, "project_id", projectID, "reason", err.Error())
		return false
	}
	return true
}

// inviteOne runs one address in its own transaction so a rejected address
// never rolls back the ones that succeeded — the partial-success shape the
// per-email result array reports.
//
// Through the administration route the membership it writes is a
// project_membership security audit event in the same transaction
// (users_write_events.go); bulk is whether the request names more than one
// address.
//
// provisional is the elevated caller of a central write (ADR-0059 R2.12b),
// nil otherwise: the account is created as for any invite, and the roles are
// provisional grants of the caller's elevation, not rows of
// auth_core__project_user_role.
func (h *Handler) inviteOne(
	r *http.Request, projectID objectids.ProjectID, email string, roleIDs []objectids.RoleID, mode string, bulk bool,
	provisional *adminaccess.Caller,
) (userID objectids.UserID, alreadyMember bool, err error) {
	ctx := r.Context()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return objectids.UserID{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	err = tx.QueryRow(ctx,
		`SELECT id FROM auth_core__user WHERE lower(email) = $1`, email).Scan(&userID)
	switch {
	case err == nil:
		var existing int
		if err := tx.QueryRow(ctx,
			`SELECT COUNT(*) FROM auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`,
			projectID, userID).Scan(&existing); err != nil {
			return objectids.UserID{}, false, err
		}
		if existing > 0 {
			return userID, true, nil
		}
	case errors.Is(err, pgx.ErrNoRows):
		if err := tx.QueryRow(ctx,
			`INSERT INTO auth_core__user (id, email, name) VALUES ($1, $2, '') RETURNING id`,
			objectids.New[objectids.UserID](), email).Scan(&userID); err != nil {
			return objectids.UserID{}, false, err
		}
	default:
		return objectids.UserID{}, false, err
	}

	// Not a member until now: the person held no role in the project.
	membership, err := beginCentralMembership(ctx, tx, mode, projectID, []objectids.UserID{userID}, bulk)
	if err != nil {
		return objectids.UserID{}, false, err
	}
	if provisional != nil {
		if err := adminaccess.GiveProvisionalMembership(ctx, tx, *provisional, projectID, userID,
			roleIDs, time.Now()); err != nil {
			return objectids.UserID{}, false, err
		}
		membership.gave(*provisional, userID, roleIDs)
	} else {
		for _, roleID := range roleIDs {
			if _, err := tx.Exec(ctx,
				`INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
				 VALUES ($1, $2, $3) ON CONFLICT (project_id, user_id, role_id) DO NOTHING`,
				projectID, userID, roleID); err != nil {
				return objectids.UserID{}, false, err
			}
		}
	}
	if err := h.appendChanges(ctx, tx, r, membership, []objectids.UserID{userID}); err != nil {
		return objectids.UserID{}, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return objectids.UserID{}, false, err
	}
	return userID, false, nil
}

// usersUpdateRequest accepts every id spelling that reaches this route.
// `userId` is what the current client sends (entities/user/model/useEditUser.ts:30
// for one user, and a COMMA-JOINED string of ids for a batch edit at :61);
// `id`/`ids` are the legacy runtime's own spellings (admin/api/v2/users.py's
// put) and are accepted so the old SPA and the API-testing suite keep working.
type usersUpdateRequest struct {
	UserID json.RawMessage `json:"userId"`
	Legacy json.RawMessage `json:"user_id"`
	ID     json.RawMessage `json:"id"`
	IDs    []string        `json:"ids"`
	Roles  []string        `json:"roles"`
}

// userIDs flattens every accepted spelling into user GUIDs. A raw value may be
// a GUID string or the comma-joined string the batch edit sends ("<id>,<id>").
// A number is no id and is refused.
func (req usersUpdateRequest) userIDs() ([]objectids.UserID, error) {
	ids := make([]objectids.UserID, 0, 2)
	seen := make(map[objectids.UserID]struct{})
	add := func(value objectids.UserID) {
		if _, dup := seen[value]; dup {
			return
		}
		seen[value] = struct{}{}
		ids = append(ids, value)
	}

	for _, raw := range []json.RawMessage{req.UserID, req.Legacy, req.ID} {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		text := strings.Trim(string(raw), `"`)
		for _, part := range strings.Split(text, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			value, parsed := objectids.Param[objectids.UserID](part)
			if !parsed {
				return nil, fmt.Errorf("user id %q is not a user GUID", part)
			}
			add(value)
		}
	}
	for _, text := range req.IDs {
		value, parsed := objectids.Param[objectids.UserID](text)
		if !parsed {
			return nil, fmt.Errorf("user id %q is not a user GUID", text)
		}
		add(value)
	}
	return ids, nil
}

// UsersUpdate implements PUT /api/v2/admin/users/{mode}/{projectID} — "these
// users now hold exactly these roles in this project". Replacement, not merge:
// the legacy update_project_user_roles deletes the user's rows for the project
// before inserting the new set, and the Edit-roles dialog is a checkbox list
// whose unchecked boxes have to mean something.
//
// THE DELETE BELOW IS NOT A REMOVAL, and no token binding is revoked for it
// (spec-llm-project-scope §7 invariant 3). The rows go and come straight back
// inside one transaction, so the user never stops being a member. Revoking
// bindings here would unbind every access key of every edited user on an
// ordinary role change — a silent loss of the project a key bills, caused by
// an operation that says "roles updated". UsersDelete is the removal path, and
// it is the only place that revokes. TestUsersUpdateRoleChangeKeepsTokenProjectBindings
// pins this.
func (h *Handler) UsersUpdate(w http.ResponseWriter, r *http.Request) {
	h.usersUpdate(w, r, requestWriteMode(r))
}

// AdministrationUsersUpdate implements
// PUT /api/v2/admin/users/administration/{projectID} — the role change the
// same member dialog submits. It states its mode; see requestWriteMode.
func (h *Handler) AdministrationUsersUpdate(w http.ResponseWriter, r *http.Request) {
	h.usersUpdate(w, r, userWriteModeAdministration)
}

func (h *Handler) usersUpdate(w http.ResponseWriter, r *http.Request, mode string) {
	projectID, ok := h.userWriteContext(w, r, mode)
	if !ok {
		return
	}

	var body usersUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	userIDs, err := body.userIDs()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if len(userIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "user id is required"})
		return
	}
	// An empty role set would silently remove the users from the project — a
	// destructive outcome behind an "edit roles" call. DELETE is the verb for
	// that, and the dialog's Save is disabled at zero roles anyway
	// (EditUserRolesDialog.tsx: `disabled={!selectedRoleIds.length || …}`).
	if len(body.Roles) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "roles is required"})
		return
	}

	roleIDs, unknown, err := h.resolveProjectRoleIDs(r, projectID, body.Roles)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to read project roles"})
		return
	}
	if len(unknown) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": fmt.Sprintf("unknown role(s) for this project: %s", strings.Join(unknown, ", ")),
		})
		return
	}
	ctx := r.Context()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The no-escalation check runs under the role-writes lock, in this
	// transaction, before its first write.
	if err := adminaccess.LockRoleWrites(ctx, tx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
		return
	}
	// A role no client can assign is neither given nor taken by this write:
	// the request decides the assignable roles, the member's own unassignable
	// roles stay (#4408).
	reserved, err := unassignableProjectRoleIDs(ctx, tx, projectID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
		return
	}
	roleIDs = slices.DeleteFunc(roleIDs, func(id objectids.RoleID) bool { return slices.Contains(reserved, id) })
	// A request that names only unassignable roles changes nothing a client may
	// change; like an empty list it is refused, never answered with a no-op.
	if len(roleIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "roles is required"})
		return
	}
	finals, err := keepUnassignableRoles(ctx, tx, projectID, userIDs, roleIDs, reserved)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
		return
	}
	change := membershipChange{
		projectID: projectID, asMember: mode != userWriteModeAdministration, assigned: roleIDs, targets: userIDs,
	}
	caller, refusal := h.checkMembershipChange(r, tx, change)
	if refusal != nil {
		adminaccess.Write(w, r, refusal)
		return
	}
	membership, err := beginCentralMembership(ctx, tx, mode, projectID, userIDs, len(userIDs) > 1)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
		return
	}

	// Under an elevation, through the central route, the roles given are
	// provisional (ADR-0059 R2.12b): a role the member does not hold yet is a
	// provisional grant of the caller's elevation, and a role taken away is a
	// standing removal, flagged for the review.
	elevated := provisionalMembership(caller, change)
	provisional := false
	for _, userID := range userIDs {
		var err error
		if elevated {
			var given []objectids.RoleID
			given, err = replaceMemberRolesProvisionally(ctx, tx, caller, projectID, userID, finals[userID])
			membership.gave(caller, userID, given)
			provisional = provisional || len(given) > 0
		} else {
			err = replaceMemberRoles(ctx, tx, projectID, userID, finals[userID])
		}
		if err != nil {
			slog.ErrorContext(ctx, "a membership change could not be written", "project_id", projectID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
			return
		}
	}

	if err := h.appendChanges(ctx, tx, r, membership, userIDs); err != nil {
		slog.ErrorContext(ctx, "a central membership change failed on its security audit event",
			"project_id", projectID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to update user roles"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"msg": "roles updated", "provisional": provisional})
}

// deleteUserIDs reads the `id[]` query key. The client sends ONE occurrence
// with the ids comma-joined (`?id[]=3,4`, shared/api/generated/admin/admin.ts's
// getUserDeleteUrl stringifies the array), while the legacy runtime's own
// `id[]` may repeat; both are accepted.
func deleteUserIDs(r *http.Request) ([]objectids.UserID, error) {
	query := r.URL.Query()
	raw := append([]string{}, query["id[]"]...)
	raw = append(raw, query["id"]...)

	ids := make([]objectids.UserID, 0, len(raw))
	seen := make(map[objectids.UserID]struct{})
	for _, value := range raw {
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			parsed, ok := objectids.Param[objectids.UserID](part)
			if !ok {
				return nil, fmt.Errorf("user id %q is not a user GUID", part)
			}
			if _, dup := seen[parsed]; dup {
				continue
			}
			seen[parsed] = struct{}{}
			ids = append(ids, parsed)
		}
	}
	return ids, nil
}

// revokeTokenProjectBindingsSQL enforces spec-llm-project-scope §7 invariant 3:
// "a binding MUST NOT outlive membership". The join through
// public.auth_core__token.user_id is what makes the sweep precise. It removes
// exactly the bindings that name THIS project AND belong to a token of one of
// THESE users — never another member's key for the same project, and never the
// same person's key for a project they still belong to.
//
// The spec offers two implementations and prefers this one: revoking on the
// membership write costs nothing on the request path, where the alternative
// (re-checking membership for every bound token at resolution time) adds work
// to every /llm call.
//
// This is inline SQL, not a generated sqlc query, for the same reason every
// other statement in this file is: package eliteacore holds no sqlcgen.Queries
// and no handler here constructs one. A single generated call would pull the
// sqlcgen dependency, a *sqlcgen.Queries built with WithTx, and a second
// spelling of "how this package reads the database" into one function. The
// binding write path DOES use sqlc (CreateTokenProjectBinding in
// internal/db/queries/auth_pat.sql), because internal/api/v2/auth is a
// sqlc-based package.
const revokeTokenProjectBindingsSQL = `
DELETE FROM elitea_identity.token_project_binding AS binding
USING public.auth_core__token AS token
WHERE binding.token_id = token.id
  AND binding.project_id = $1
  AND token.user_id = ANY($2)`

// UsersDelete implements DELETE /api/v2/admin/users/{mode}/{projectID} —
// remove the users from THIS project. Parity with the legacy
// remove_users_from_project: it clears the project role rows only. The
// auth_core__user row survives, because the person may be a member of other
// projects and "remove from project" is not "delete the account".
//
// It also revokes the access-token bindings that name this project for these
// users. The two writes share ONE transaction on purpose. Split apart, a
// failure between them leaves a token that still bills a project its owner has
// left — which is the exact state invariant 3 forbids, and it would persist
// until someone noticed. The handler used to run the assignment delete as a
// bare pool.Exec; a second bare Exec beside it would have been that split.
//
// The `{mode}` route resolves its gate in the project, so its caller is a
// member. The administration twin is AdministrationUsersDelete.
func (h *Handler) UsersDelete(w http.ResponseWriter, r *http.Request) {
	h.usersDelete(w, r, requestWriteMode(r))
}

// AdministrationUsersDelete implements
// DELETE /api/v2/admin/users/administration/{projectID} — the Remove of the
// admin Projects page's member dialog (ADR-0059 R0.6a). Its gate is central
// (projects.members.manage, or configuration.users.users.delete), because the
// update refuses an empty role set and the `{mode}` DELETE needs a membership
// of the project. It removes ALL project roles of the members, through the same
// core as the `{mode}` route: the token bindings, the personal-memory journal
// and the last-owner behaviour are the same. It states its mode; see
// requestWriteMode.
func (h *Handler) AdministrationUsersDelete(w http.ResponseWriter, r *http.Request) {
	h.usersDelete(w, r, userWriteModeAdministration)
}

func (h *Handler) usersDelete(w http.ResponseWriter, r *http.Request, mode string) {
	projectID, ok := h.userWriteContext(w, r, mode)
	if !ok {
		return
	}

	userIDs, err := deleteUserIDs(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if len(userIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id[] is required"})
		return
	}
	ctx := r.Context()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The no-escalation check runs under the role-writes lock, in this
	// transaction, before its first write. On the `{mode}` route the gate is
	// the member's; on the administration route it is central, and a removal
	// gives no role, so it widens nobody (leaving a project passes).
	if err := adminaccess.LockRoleWrites(ctx, tx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
		return
	}
	if _, refusal := h.checkMembershipChange(r, tx, membershipChange{
		projectID: projectID, asMember: mode != userWriteModeAdministration, targets: userIDs,
	}); refusal != nil {
		adminaccess.Write(w, r, refusal)
		return
	}
	membership, err := beginCentralMembership(ctx, tx, mode, projectID, userIDs, len(userIDs) > 1)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
		return
	}

	if _, err := tx.Exec(ctx, revokeTokenProjectBindingsSQL, projectID, userIDs); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
		return
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM auth_core__project_user_role WHERE project_id = $1 AND user_id = ANY($2::uuid[])`,
		projectID, objectids.PGs(userIDs)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
		return
	}
	// A user who leaves a project leaves their personal memories there behind:
	// the vector store keeps them under the user's id, and they would come back
	// if the person were ever re-added. The cleanup is journaled in THIS
	// transaction (committed or rolled back with the removal) and the
	// reconciler retries it until the vector store has done it.
	if h.memoryUsers != nil {
		if _, err := h.memoryUsers.EnqueueMemoryUsers(ctx, tx, projectID, userIDs...); err != nil {
			slog.ErrorContext(ctx, "could not journal the removed users' personal-memory cleanup", "project_id", projectID, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
			return
		}
	}
	if err := h.appendChanges(ctx, tx, r, membership, userIDs); err != nil {
		slog.ErrorContext(ctx, "a central membership removal failed on its security audit event",
			"project_id", projectID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove users"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"msg": "users successfully removed"})
}
