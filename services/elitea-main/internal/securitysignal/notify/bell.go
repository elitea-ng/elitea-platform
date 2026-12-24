package notify

// The bell channel (ADR-0058 decision 9, story E5.6b, issue 2671): one
// centry.notifications row of the event type security_signal per
// (route, signal, recipient), and the one "more signals" notice of an hour
// over the rate cap.
//
// The row carries no content: the signal id, type, severity, confidence,
// category, the owning project (none for the platform partition, and then
// the row's project_id is NULL, shared 0316), the route's channel names and
// a relative deep link that carries the scope the recipient may read:
//
//	/security/signals/<signal_id>?scope=central                  a holder of security.signals.view
//	/security/signals/<signal_id>?scope=project&project=<id>     anyone else (a named project user)
//
// A recipient without the central permission is never sent to a central
// page. Such a recipient gets a signal only of a project they may view (the
// recipient scope, scope.go), never a platform-partition one; ScopeNone is
// left for the hourly "more signals" notice of a recipient without the
// central view.
//
// A person is named only through securitysignal.Resolve with
// PurposeNotification (E0.7d1): an erased or erasure-pending subject
// resolves to nobody, and the row says "a person". Only a holder of the
// central view sees the name (meta.subject); a project-scope recipient
// sees "a person", as the project reads name nobody. The name is never in
// meta.message. The row keeps the subject's surrogate (meta.subject_ref,
// never a user id), so the account delete's erasure
// (securitysignal.UnnameInNotifications) replaces the stored name with
// "a person" in the same transaction that erases the person.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The meta kinds of a security_signal notification.
const (
	// MetaKindSignal is the notification of one signal.
	MetaKindSignal = "signal"
	// MetaKindMoreSignals is the one notice of an hour over the rate cap.
	MetaKindMoreSignals = "more_signals"
)

// The link scopes.
const (
	ScopeCentral = "central"
	ScopeProject = "project"
	// ScopeNone is a notice for a recipient without the central permission
	// that names no project (the hourly "more signals" notice): there is no
	// page they may open. The recipient scope (scope.go) sends no such
	// recipient a platform-partition signal.
	ScopeNone = "none"
)

// APerson is the text of a subject that resolves to nobody for a
// notification (erased, or erasure-pending).
const APerson = "a person"

// SignalsLinkBase is the relative path of the signals console the deep link
// names; the clients map it to their own pages (the web admin console, the
// project view, the mobile signal screen).
const SignalsLinkBase = "/security/signals"

// linkScope is the scope a recipient's link carries.
type linkScope struct {
	kind    string
	project int64
}

// scopeFor is the link scope of a signal for a recipient. Its default (no
// project, not central) is not reached for a signal since the recipient
// scope (scope.go); it stays the safe answer: no link.
func scopeFor(centralViewer bool, projectID objectids.ProjectID) linkScope {
	switch {
	case centralViewer:
		return linkScope{kind: ScopeCentral}
	case projectID > 0:
		return linkScope{kind: ScopeProject, project: projectID.Int64()}
	default:
		return linkScope{kind: ScopeNone}
	}
}

// link is the relative deep link of a signal (signalID set) or of the list.
func (s linkScope) link(signalID string) *string {
	if s.kind == ScopeNone {
		return nil
	}
	path := SignalsLinkBase
	if signalID != "" {
		path += "/" + url.PathEscape(signalID)
	}
	// The scope first, as the clients read it: scope=central, or
	// scope=project&project=<id>. Both values are fixed words and digits.
	out := path + "?scope=" + s.kind
	if s.kind == ScopeProject {
		out += "&project=" + strconv.FormatInt(s.project, 10)
	}
	return &out
}

// SignalMeta is the meta of a security_signal notification of one signal.
type SignalMeta struct {
	Kind       string  `json:"kind"`
	SignalID   string  `json:"signal_id"`
	SignalType string  `json:"signal_type"`
	Severity   string  `json:"severity"`
	Confidence *string `json:"confidence"`
	Category   string  `json:"category"`
	// ProjectID is the owning project; null for the platform partition.
	ProjectID *objectids.ProjectID `json:"project_id"`
	Channels  []string             `json:"channels"`
	Scope     string               `json:"scope"`
	Link      *string              `json:"link"`
	// Subject names the person of the signal for a central viewer, else
	// "a person"; absent when the signal is about no person.
	Subject string `json:"subject,omitempty"`
	// SubjectRef is the subject's surrogate (the ledger's pseudonym, never
	// a user id), for the erasure that unnames the row; absent with no
	// person.
	SubjectRef string `json:"subject_ref,omitempty"`
	// Message is a plain sentence that names nobody.
	Message string `json:"message"`
}

// MoreSignalsMeta is the meta of the one notice of an hour over the cap.
type MoreSignalsMeta struct {
	Kind      string    `json:"kind"`
	HourStart time.Time `json:"hour_start"`
	Scope     string    `json:"scope"`
	Link      *string   `json:"link"`
	Message   string    `json:"message"`
}

// insertBell writes one bell row. uuid and is_seen are bound, not left to
// column defaults: the platform schema declares both NOT NULL with no server
// default (moderation/requests.go says why). project is nil for the
// platform partition.
func insertBell(ctx context.Context, tx pgx.Tx, user int64, project *objectids.ProjectID, meta any) error {
	body, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("encode the notification meta: %w", err)
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES ($1::text::uuid, FALSE, $2, $3, $4::jsonb, $5, now(), now())`,
		uuid.NewString(), project, user, body, string(notifications.EventTypeSecuritySignal)); err != nil {
		return fmt.Errorf("write the bell notification: %w", err)
	}
	return nil
}

func projectOrNull(projectID objectids.ProjectID) *objectids.ProjectID {
	if projectID <= 0 {
		return nil
	}
	return &projectID
}

func writeSignalNotification(ctx context.Context, tx pgx.Tx, user int64, route Route, row committed, scope linkScope, subject subjectOf) error {
	meta := signalMetaFor(route, row, scope, subject)
	return insertBell(ctx, tx, user, meta.ProjectID, meta)
}

// signalMetaFor is the one description of a signal for one recipient: the
// bell row's meta, and the source of the route's e-mail (email.go), so the
// two channels cannot drift apart.
func signalMetaFor(route Route, row committed, scope linkScope, subject subjectOf) SignalMeta {
	sig := row.canonical.Signal
	meta := SignalMeta{
		Kind: MetaKindSignal, SignalID: row.eventID, SignalType: sig.Type, Severity: string(sig.Severity),
		Category: sig.Category, ProjectID: projectOrNull(row.projectID), Channels: channelStrings(route.Channels),
		Scope: scope.kind, Link: scope.link(row.eventID), Subject: subject.shownTo(scope.kind == ScopeCentral),
		SubjectRef: subject.ref,
	}
	if sig.Confidence != "" {
		c := string(sig.Confidence)
		meta.Confidence = &c
	}
	meta.Message = signalMessage(meta)
	return meta
}

// writeMoreNotice writes the hour's one notice. It is about the route and
// the recipient, not about the signal that crossed the cap (a route can
// span projects), so it is a platform row (no project) in the recipient's
// own scope: the central signal list for a holder of the central view, no
// link for anyone else.
func writeMoreNotice(ctx context.Context, tx pgx.Tx, user int64, centralViewer bool, hour time.Time) error {
	scope := linkScope{kind: ScopeNone}
	if centralViewer {
		scope = linkScope{kind: ScopeCentral}
	}
	meta := MoreSignalsMeta{
		Kind: MetaKindMoreSignals, HourStart: hour, Scope: scope.kind, Link: scope.link(""),
		Message: "More security signals arrived this hour than this route sends. They are all in the signal list.",
	}
	return insertBell(ctx, tx, user, nil, meta)
}

// signalMessage is the row's one plain sentence (a client that does not
// know the type shows meta.message): the severity, the type, where, and
// whether a person is involved. No content and no name.
func signalMessage(m SignalMeta) string {
	var b strings.Builder
	b.WriteString(capitalize(m.Severity))
	b.WriteString(" security signal ")
	b.WriteString(m.SignalType)
	if m.ProjectID != nil {
		b.WriteString(" in project ")
		b.WriteString(strconv.FormatInt((*m.ProjectID).Int64(), 10))
	} else {
		b.WriteString(" on the platform")
	}
	if m.SubjectRef != "" {
		b.WriteString(", involving a person")
	}
	b.WriteString(".")
	return b.String()
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

const userNameSQL = `
SELECT coalesce(nullif(btrim(u.name), ''), 'a user') FROM public.auth_core__user AS u WHERE u.id = $1`

// subjectOf is the person a signal is about, as a notification may show
// them: ref is the surrogate ("" when the actor is not a person: the
// system, an agent), name the display name when the surrogate resolves for
// a notification, else "a person" (erased, erasure-pending).
type subjectOf struct {
	ref  string
	name string
}

// shownTo is what one recipient's row shows: the name for a central
// viewer, "a person" for anyone else, nothing with no person.
func (s subjectOf) shownTo(centralViewer bool) string {
	switch {
	case s.ref == "":
		return ""
	case centralViewer:
		return s.name
	default:
		return APerson
	}
}

func resolveSubject(ctx context.Context, tx pgx.Tx, actor securitysignal.Actor) (subjectOf, error) {
	if (actor.Type != "user" && actor.Type != "principal") || actor.ID == "" {
		return subjectOf{}, nil
	}
	out := subjectOf{ref: actor.ID, name: APerson}
	userID, err := securitysignal.Resolve(ctx, tx, actor.ID, securitysignal.PurposeNotification)
	if errors.Is(err, securitysignal.ErrSubjectNotFound) {
		return out, nil
	}
	if err != nil {
		return subjectOf{}, fmt.Errorf("resolve the subject: %w", err)
	}
	var name string
	err = tx.QueryRow(ctx, userNameSQL, userID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return subjectOf{}, fmt.Errorf("read the subject's name: %w", err)
	}
	out.name = name
	return out, nil
}
