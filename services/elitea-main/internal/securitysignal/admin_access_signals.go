package securitysignal

// The producer of the three standing-access signals of ADR-0059 R1.6 (issue
// #2510): access.admin_role_changed, access.admin_membership_granted and
// platform.llm_route_changed, each derived from one admin.access.changed
// security audit event, in the transaction that appended it.
//
// Source: admin.access.changed ONLY. The operator command also writes
// grant.changed for the same change (#3208); deriving from both would count
// an operator change twice.
//
// Recipient: access.admin_membership_granted names the account that
// received the membership as its target, {type user, id <surrogate>}
// (#2578). The producer passes the user id (Input.TargetUserID); ingest
// replaces it by the surrogate, or leaves the target out for a person
// pending erasure.
//
// Facts: the rating comes from what the event carries (source, mode, the
// sets before and after, locked_roles, the membership facts, the elevation
// id). Role state is never re-read: it may have changed since.
//
// Wiring: InstallAuditSignals installs DeriveAdminAccessSignal (with the
// R2.4 producer, break_glass_signals.go) as the append observer of securityaudit.PostgresAppender, so every writer of
// admin.access.changed (the admin routes, the first-login bootstrap, the
// SCIM bindings, provisional grants, the review confirmation and the
// operator command) is covered. Ingest errors are counted by the ingester
// and dropped: a refused or failed signal never fails or rolls back the
// admin action (the observer runs under a savepoint).

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// adminAccessSignalNamespace makes the signal's event id from the audit
// event id and the type (UUIDv5), so a redelivered audit event gives the
// same signal id and the ingest stores it once. The signal never reuses the
// audit event id: receivers deduplicate on event_id across sources.
var adminAccessSignalNamespace = uuid.MustParse("6f1c9a52-3d0e-5b7a-9c41-2b8e0d7f5a10")

// Facts named by the event, mirrored from internal/adminaccess (this
// package sits below it).
const (
	modeAdministration = "administration"
	directGrantField   = "direct_grant:"
	sourceBootstrap    = "bootstrap"
	sourceOperator     = "operator"
	sourceReview       = "review"
	// PermissionReidentify is the permission whose addition to a role
	// raises access.admin_role_changed (ADR-0058 decision 8, point 5).
	PermissionReidentify = "security.signals.reidentify"
)

// administratorRoles are the administrator roles of the administration
// mode (ADR-0059 decision 8: "an administrator role").
var administratorRoles = []string{"super_admin", "admin"}

// Labels a derived signal carries.
const (
	// LabelAuditEvent names the source audit event, so the console opens it.
	LabelAuditEvent = "audit_event:"
	// LabelElevation names the elevation a break_glass change was made under.
	LabelElevation = "elevation:"
	// LabelReviewedElevation names the elevation a review confirmation
	// confirmed: the reviewer is not elevated, so the change is not rated
	// break_glass.
	LabelReviewedElevation = "reviewed_elevation:"
	// LabelKind is the change kind of the source event.
	LabelKind = "kind:"
	// LabelSource is the grant history source of the source event.
	LabelSource = "source:"
	// LabelRating is the value of the severity attribute rating.
	LabelRating = "rating:"
	// LabelRole names one role the change touched, by name (ADR-0058
	// decision 1, OCSF class table, #2627): the managed entity of
	// access.admin_role_changed (OCSF entity) and the roles a membership
	// added (OCSF privileges of access.admin_membership_granted).
	LabelRole = "role:"
)

// maxRoleLabels bounds the role labels of one signal: with the at most five
// other labels of a standing-access signal it stays inside the 16 labels
// ingest keeps. Roles past the bound are not named; the source audit event
// (label audit_event) names them all.
const maxRoleLabels = 10

// systemActors are the sources of a change made with no person: the
// first-login bootstrap, the operator command and a SCIM directory push. Any
// other change without a user principal has an unknown actor, never one
// named after its source.
var systemActors = []string{sourceBootstrap, sourceOperator, "scim"}

// DeriveAdminAccessSignal answers the signal one admin.access.changed event
// gives, and false for an event that gives none (another type, a kind with
// no signal, a membership written by a member, a membership change that
// adds no role).
func DeriveAdminAccessSignal(e securityaudit.SecurityEvent) (Input, bool) {
	if e.Type != securityaudit.TypeAdminAccessChanged || e.Access == nil {
		return Input{}, false
	}
	c := e.Access
	var (
		signalType string
		rating     string
		projectID  objectids.ProjectID
		recipient  objectids.UserID
	)
	switch c.Kind {
	case securityaudit.AccessRoleAssignment, securityaudit.AccessRolePermissions,
		securityaudit.AccessRoleCreated, securityaudit.AccessRoleDeleted,
		securityaudit.AccessRoleRenamed, securityaudit.AccessProjectPermissionsPushed:
		signalType, rating = TypeAdminRoleChanged, roleRating(e)
	case securityaudit.AccessProjectMembership:
		if c.Membership == nil || c.Membership.ActorIsMember || len(added(c.Before, c.After)) == 0 {
			return Input{}, false
		}
		signalType, rating, projectID = TypeAdminMembershipGranted, membershipRating(c), e.Project()
		recipient = membershipRecipient(e)
	case securityaudit.AccessGlobalProviderRoute:
		signalType, rating = TypeLLMRouteChanged, RatingDefault
		if underElevation(c) {
			rating = RatingBreakGlass
		}
	default:
		return Input{}, false
	}
	return Input{
		EventID:        uuid.NewSHA1(adminAccessSignalNamespace, []byte(e.ID+"\x00"+signalType)).String(),
		Time:           e.Time,
		ProjectID:      projectID,
		Actor:          adminAccessActor(e),
		TargetUserID:   recipient,
		TraceID:        e.CorrelationID,
		Type:           signalType,
		Disposition:    DispositionObserved,
		AttributeValue: rating,
		Labels:         adminAccessLabels(e, rating),
	}, true
}

// membershipRecipient is the account that received the membership (the
// event's subject user), by user id: ingest names it by its surrogate in the
// signal's target (ADR-0059 R1.11, #2578: the rule
// derived.admin_membership_spread counts per account). 0 when the subject is
// not a user.
func membershipRecipient(e securityaudit.SecurityEvent) objectids.UserID {
	if e.ResourceType != "user" {
		return objectids.UserID{}
	}
	id, err := objectids.ParseUserID(e.ResourceID)
	if err != nil || !id.Valid() {
		return objectids.UserID{}
	}
	return id
}

// underElevation: the change was made under an elevation. A review
// confirmation carries the elevation it confirmed, but the reviewer is not
// elevated (coordinator decision for #2510): it is rated by its other facts.
func underElevation(c *securityaudit.AccessChange) bool {
	return c.ElevationID != "" && c.Source != sourceReview
}

func roleRating(e securityaudit.SecurityEvent) string {
	c := e.Access
	switch {
	case underElevation(c):
		return RatingBreakGlass
	case c.Source == sourceBootstrap, c.Source == sourceOperator, len(c.LockedRoles) > 0,
		touchesAdministratorRole(e), addsReidentify(c):
		return RatingRaised
	}
	return RatingDefault
}

func membershipRating(c *securityaudit.AccessChange) string {
	switch {
	case underElevation(c):
		return RatingBreakGlass
	case c.Membership.MemberHoldsAdminRole, c.Membership.Bulk:
		return RatingRaised
	}
	return RatingDefault
}

// touchesAdministratorRole: the change assigned, removed, directly granted,
// edited, created, deleted or renamed super_admin or admin of the
// administration mode.
func touchesAdministratorRole(e securityaudit.SecurityEvent) bool {
	c := e.Access
	var mode string
	var names []string
	switch c.Kind {
	case securityaudit.AccessRoleAssignment:
		mode = c.Mode
		names = append(added(c.Before, c.After), added(c.After, c.Before)...)
		for _, field := range c.Fields {
			if name, ok := strings.CutPrefix(field, directGrantField); ok {
				names = append(names, name)
			}
		}
	case securityaudit.AccessRolePermissions, securityaudit.AccessRoleCreated,
		securityaudit.AccessRoleDeleted, securityaudit.AccessRoleRenamed:
		if e.ResourceType != "role" {
			return false
		}
		subjectMode, name, ok := strings.Cut(e.ResourceID, ":")
		if !ok {
			return false
		}
		mode, names = subjectMode, []string{name}
		if c.Kind == securityaudit.AccessRoleRenamed {
			// Before is the old name, after the new one.
			names = append(names, c.Before...)
		}
	default:
		return false
	}
	if mode != modeAdministration {
		return false
	}
	for _, name := range names {
		if slices.Contains(administratorRoles, name) {
			return true
		}
	}
	return false
}

// addsReidentify: the change adds security.signals.reidentify to a role
// (after minus before of a permission set).
func addsReidentify(c *securityaudit.AccessChange) bool {
	switch c.Kind {
	case securityaudit.AccessRolePermissions, securityaudit.AccessRoleCreated,
		securityaudit.AccessProjectPermissionsPushed:
		return slices.Contains(added(c.Before, c.After), PermissionReidentify)
	}
	return false
}

// added is after minus before.
func added(before, after []string) []string {
	var out []string
	for _, name := range after {
		if !slices.Contains(before, name) {
			out = append(out, name)
		}
	}
	return out
}

// adminAccessActor is who made the change: the person by user id, or the
// system that made it with no person (the first-login bootstrap, the
// operator command, a SCIM push), or unknown.
func adminAccessActor(e securityaudit.SecurityEvent) InputActor {
	if id, ok := strings.CutPrefix(e.PrincipalRef, "user:"); ok {
		if userID, err := objectids.ParseUserID(id); err == nil && userID.Valid() {
			return InputActor{Type: "user", UserID: userID, Role: "subject"}
		}
	}
	if source := e.Access.Source; slices.Contains(systemActors, source) {
		return InputActor{Type: "system", ID: source, Role: "subject"}
	}
	return InputActor{Type: "unknown", Role: "subject"}
}

func adminAccessLabels(e securityaudit.SecurityEvent, rating string) []string {
	c := e.Access
	labels := []string{LabelAuditEvent + e.ID, LabelRating + rating, LabelKind + string(c.Kind)}
	if c.Source != "" {
		labels = append(labels, LabelSource+c.Source)
	}
	if c.ElevationID != "" {
		if rating == RatingBreakGlass {
			labels = append(labels, LabelElevation+c.ElevationID)
		} else if c.Source == sourceReview {
			labels = append(labels, LabelReviewedElevation+c.ElevationID)
		}
	}
	for _, role := range touchedRoles(e) {
		labels = append(labels, LabelRole+role)
	}
	out := labels[:0]
	for _, label := range labels {
		// Name is the label grammar of ingest (grammar.go): a label that
		// fails it would be dropped there, so it is not built at all.
		if v, ok := Name(label); ok {
			out = append(out, v)
		}
	}
	return out
}

// touchedRoles are the roles a role or membership change touched, by name,
// sorted, at most maxRoleLabels: the roles assigned, removed or directly
// granted (role_assignment), the subject role (role_permissions,
// role_created, role_deleted and role_renamed, by its new name; a project
// permissions push by its role), and the roles a membership added
// (project_membership). Empty for every other kind. A name that fails the
// label grammar is left out before the bound is applied.
func touchedRoles(e securityaudit.SecurityEvent) []string {
	c := e.Access
	var names []string
	switch c.Kind {
	case securityaudit.AccessRoleAssignment:
		names = append(added(c.Before, c.After), added(c.After, c.Before)...)
		for _, field := range c.Fields {
			if name, ok := strings.CutPrefix(field, directGrantField); ok {
				names = append(names, name)
			}
		}
	case securityaudit.AccessRolePermissions, securityaudit.AccessRoleCreated,
		securityaudit.AccessRoleDeleted, securityaudit.AccessRoleRenamed:
		if e.ResourceType == "role" {
			if _, name, ok := strings.Cut(e.ResourceID, ":"); ok {
				names = []string{name}
			}
		}
	case securityaudit.AccessProjectPermissionsPushed:
		if _, name, ok := strings.Cut(e.ResourceID, ":"); ok {
			names = []string{name}
		}
	case securityaudit.AccessProjectMembership:
		names = added(c.Before, c.After)
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		// A name whose label would fail the label grammar is not named, and
		// takes no place under the bound.
		if _, ok := Name(LabelRole + name); ok && name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	if len(out) > maxRoleLabels {
		out = out[:maxRoleLabels]
	}
	return out
}

// InstallAuditSignals installs the producers that derive signals from
// security audit appends (R1.6 from admin.access.changed, R2.4 from
// admin.elevation, the refused sealed sign-in decision and the approval
// switch, and platform.control_disabled from a config.changed event marked
// with a detection-weakening change, control_disabled_signals.go) as the
// process's append observer, ingesting through ingester, and
// returns the function that removes it. cmd/elitea-main calls it once at
// start-up, before any command runs. A nil ingester installs nothing.
func InstallAuditSignals(ingester *Ingester) (uninstall func()) {
	if ingester == nil {
		return func() {}
	}
	return securityaudit.InstallFilteredAppendObserver(ingester.observeAppend, observes,
		securityaudit.TypeAdminAccessChanged, securityaudit.TypeAdminElevation, securityaudit.TypeDecision,
		securityaudit.TypeConfigChanged, securityaudit.TypeAgentSession,
		// The rejected approval and the breaker trip (ADR-0058 E3.7a, E3.7b,
		// runtime_safety_signals.go).
		securityaudit.TypeAgentApproval, securityaudit.TypeAgentBreaker)
}

// observes narrows the decision events to the refused sealed sign-in and the
// denied credential decisions, the agent.session events to the denied ones
// (#2366), and the config.changed events to those marked with a
// detection-weakening or a sink-widening change: any other append of these
// types opens no savepoint.
func observes(e securityaudit.SecurityEvent) bool {
	switch e.Type {
	case securityaudit.TypeDecision:
		return e.Action == SealedSignInRefusedAction || isCredentialDenial(e)
	case securityaudit.TypeAgentSession:
		return isCredentialDenial(e)
	case securityaudit.TypeConfigChanged:
		return len(securityaudit.ControlDisabledChanges(e)) > 0 || len(securityaudit.SinkWidenedChanges(e)) > 0
	case securityaudit.TypeAgentApproval, securityaudit.TypeAgentBreaker:
		return observesRuntimeSafety(e)
	}
	return true
}

// DeriveSignal answers the signal one appended security audit event gives,
// from the R1.6, the R2.4 or the credential-denial (#2366) producer, and
// false for an event that gives none.
func DeriveSignal(e securityaudit.SecurityEvent) (Input, bool) {
	if in, ok := DeriveAdminAccessSignal(e); ok {
		return in, true
	}
	if in, ok := DeriveCredentialDeniedSignal(e); ok {
		return in, true
	}
	return DeriveBreakGlassSignal(e)
}

// DeriveSignals answers every signal one appended event gives: the one of
// DeriveSignal, or one platform.control_disabled per detection-weakening
// change kind and one platform.sink_changed per widening change kind of a
// marked config.changed event.
func DeriveSignals(e securityaudit.SecurityEvent) []Input {
	if in, ok := DeriveSignal(e); ok {
		return []Input{in}
	}
	if out := DeriveRuntimeSafetySignals(e); len(out) > 0 {
		return out
	}
	return append(DeriveControlDisabledSignals(e), DeriveSinkChangedSignals(e)...)
}

// observeAppend derives and ingests the signals of one appended event, each
// under its own savepoint, so one refused or failed signal never takes
// another of the same event with it. The ingester has counted any error; it
// is logged (ids only) and dropped. The first error is returned to the
// observer runner, which rolls its savepoint back only when no signal of the
// event was stored.
func (i *Ingester) observeAppend(ctx context.Context, tx pgx.Tx, e securityaudit.SecurityEvent) error {
	var (
		first  error
		stored bool
	)
	for _, in := range DeriveSignals(e) {
		err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			_, err := i.Ingest(ctx, savepoint, in)
			return err
		})
		if err != nil {
			i.countDerivedFailure(err)
			i.logDropped(ctx, in, "audit_event:"+e.ID, err)
			if first == nil {
				first = err
			}
			continue
		}
		stored = true
	}
	if stored {
		return nil
	}
	return first
}

// countDerivedFailure counts a derived signal that a database failure lost
// (reason ingest_error). A refusal is counted by ingest (result rejected)
// and not again here, as for the request-path buffer.
func (i *Ingester) countDerivedFailure(err error) {
	if err != nil && !errors.Is(err, ErrRejected) {
		i.dropped.add(1, DropIngestError)
		i.signals.AddDropped(DropIngestError, 1)
	}
}

// logDropped logs a signal the ingest refused or failed (counted there), by
// its type and source only.
func (i *Ingester) logDropped(ctx context.Context, in Input, source string, err error) {
	level := slog.LevelWarn
	if errors.Is(err, ErrNoDigestKey) {
		// Expected while the deployment key is absent (#2560): counted
		// with the reason key_missing and raised once per episode as
		// platform.signal_dropped (dropped.go).
		level = slog.LevelDebug
	}
	if errors.Is(err, ErrStoreDisabled) {
		// The operator switched the store off (main.securitySignals.enabled):
		// counted with the reason store_disabled, logged once at start-up,
		// never per signal.
		level = slog.LevelDebug
	}
	i.logger.Log(ctx, level, "derived security signal dropped",
		"signal_type", in.Type, "source", source, "error", err)
}
