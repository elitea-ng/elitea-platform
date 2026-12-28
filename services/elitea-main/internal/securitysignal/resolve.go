package securitysignal

// The resolver of a surrogate to its person (ADR-0058 decision 7, story
// E0.7d1, issue 2334). Who may ask, and the reason prompt, are the
// callers' (the console route of E7.3, issue 2431; the identified export of
// E0.8a, issue 2335; notifications of E5.6): Resolve only answers whether
// the mapping may be used for the stated purpose.
//
//   - An erased surrogate (no mapping row) resolves to nobody, for every
//     purpose.
//   - A live mapping resolves for every purpose.
//   - An erasure-pending mapping (a deleted person kept for a `user` legal
//     hold) serves the hold and nothing else: it resolves only for
//     ConsoleForHold naming an ACTIVE `user` hold on that person, and never
//     for Export, Notification or Console.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type purposeKind int

const (
	purposeNone purposeKind = iota
	purposeExport
	purposeNotification
	purposeConsole
	purposeConsoleForHold
)

// Purpose is why a surrogate is resolved. Use the package values or
// ConsoleForHold; the zero Purpose resolves nothing.
type Purpose struct {
	kind   purposeKind
	holdID objectids.ObjectID
}

var (
	// PurposeExport is an identified sink or export.
	PurposeExport = Purpose{kind: purposeExport}
	// PurposeNotification names the person in a notification.
	PurposeNotification = Purpose{kind: purposeNotification}
	// PurposeConsole is a re-identification in the console with a reason
	// that names no hold.
	PurposeConsole = Purpose{kind: purposeConsole}
)

// ConsoleForHold is a re-identification in the console whose stated reason
// names the legal hold holdID.
func ConsoleForHold(holdID objectids.ObjectID) Purpose {
	return Purpose{kind: purposeConsoleForHold, holdID: holdID}
}

// String names the purpose (logs, never with a surrogate or a user id).
func (p Purpose) String() string {
	switch p.kind {
	case purposeExport:
		return "export"
	case purposeNotification:
		return "notification"
	case purposeConsole:
		return "console"
	case purposeConsoleForHold:
		return "console_for_hold"
	default:
		return "none"
	}
}

const selectSubjectForResolveSQL = `
SELECT user_id, erasure_pending FROM elitea_runtime.security_signal_subjects
 WHERE surrogate = $1::text::uuid`

// activeUserHoldSQL is true when hold $1 is an active `user` hold on user
// $2.
const activeUserHoldSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds
                WHERE id = $1 AND scope = 'user' AND user_guid = $2 AND released_at IS NULL)`

// Resolve returns the user id behind surrogate for purpose, or
// ErrSubjectNotFound when the surrogate resolves to nobody for it (never
// issued, erased, or erasure-pending and not asked for its hold).
func Resolve(ctx context.Context, db queryRower, surrogate string, purpose Purpose) (objectids.UserID, error) {
	if purpose.kind == purposeNone || !surrogateForm(surrogate) {
		return objectids.UserID{}, ErrSubjectNotFound
	}
	var (
		userID  objectids.UserID
		pending bool
	)
	err := db.QueryRow(ctx, selectSubjectForResolveSQL, surrogate).Scan(&userID, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.UserID{}, ErrSubjectNotFound
	}
	if err != nil {
		return objectids.UserID{}, fmt.Errorf("%w: resolve: %w", ErrSubjectFailed, err)
	}
	if !pending {
		return userID, nil
	}
	if purpose.kind != purposeConsoleForHold || !purpose.holdID.Valid() {
		return objectids.UserID{}, ErrSubjectNotFound
	}
	var held bool
	if err := db.QueryRow(ctx, activeUserHoldSQL, purpose.holdID, userID).Scan(&held); err != nil {
		return objectids.UserID{}, fmt.Errorf("%w: read the hold: %w", ErrSubjectFailed, err)
	}
	if !held {
		return objectids.UserID{}, ErrSubjectNotFound
	}
	return userID, nil
}

// HoldNamesUser reports whether holdID is an active `user` hold on userID:
// the test ConsoleForHold applies to an erasure-pending mapping. The console
// route of E7.3 also applies it to a live person whose stated reason names
// a hold, so the hold recorded with the resolution is one that names them.
func HoldNamesUser(ctx context.Context, db queryRower, holdID objectids.ObjectID, userID objectids.UserID) (bool, error) {
	if !holdID.Valid() || !userID.Valid() {
		return false, nil
	}
	var held bool
	if err := db.QueryRow(ctx, activeUserHoldSQL, holdID, userID).Scan(&held); err != nil {
		return false, fmt.Errorf("%w: read the hold: %w", ErrSubjectFailed, err)
	}
	return held, nil
}
