// Package notify holds the notification routes of the security signal
// ledger (ADR-0058 decision 9, story E5.6a, issue 2408): the route model, the
// store over elitea_runtime.security_signal_notification_routes (shared
// 0338), the matcher that says which routes a committed signal matches, and
// the recipient resolver that says who a route reaches.
//
// It sends nothing. Delivery (the poller, the bell write, the rate cap) is
// E5.6b (issue 2671); the e-mail channel E5.6c (issue 2672); the daily
// digest E5.7 (issue 2409, digest.go); web push E5.8 (issue 2410, through
// the bell row); the routes API and editor, and the invariant that a floor
// type cannot be unrouted, E5.6d (issue 2673). The state is Postgres: no Redis, no internal HTTP call, no
// new NATS subject.
//
// A route names a person only in its named-user recipients. Deleting a user
// removes the id from every route, with the user's deliveries and counters,
// in the account delete's transaction (RecipientEraser).
package notify

import (
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Channel is a delivery channel of a route.
type Channel string

// The channels of decision 9. mobile_push is reserved for ADR-0046 delivery
// (E5.9): the table's CHECK knows it, but Validate refuses it until that
// delivery exists, so a route never matches a channel that delivers nothing.
const (
	ChannelBell        Channel = "bell"
	ChannelEmail       Channel = "email"
	ChannelEmailDigest Channel = "email_digest"
	ChannelWebPush     Channel = "web_push"
	ChannelMobilePush  Channel = "mobile_push"
)

// Channels are every channel, in the order of the migration's CHECK.
var Channels = []Channel{ChannelBell, ChannelEmail, ChannelEmailDigest, ChannelWebPush, ChannelMobilePush}

// ReservedChannels are channels a route may not name yet: they have a
// value but no delivery. Validate refuses them.
var ReservedChannels = []Channel{ChannelMobilePush}

// RecipientKind says which kind of recipients a route has.
type RecipientKind string

// The three recipient kinds.
const (
	// RecipientPermission is the holders of a central permission.
	RecipientPermission RecipientKind = "permission"
	// RecipientRoles is the holders of named administration-mode roles.
	RecipientRoles RecipientKind = "roles"
	// RecipientUsers is named users.
	RecipientUsers RecipientKind = "users"
)

// DeliveryState is the state of one delivery row.
type DeliveryState string

// The delivery states.
const (
	DeliverySent          DeliveryState = "sent"
	DeliverySuppressed    DeliveryState = "suppressed"
	DeliveryPendingDigest DeliveryState = "pending_digest"
	DeliveryDigested      DeliveryState = "digested"
)

// Class separates floor-type signals from the rest in the rate counters, so
// floor types are counted against their own cap (decision 9).
type Class string

// The counter classes.
const (
	ClassFloor    Class = "floor"
	ClassStandard Class = "standard"
)

// DefaultRecipientPermission is the permission whose holders the default
// route reaches (decision 8 rule 8): the Security auditors and, by rule 2,
// the platform administrators super_admin and admin.
const DefaultRecipientPermission = adminaccess.SecuritySignalsView

// DefaultRateCapPerHour is a route's cap when it names none.
const DefaultRateCapPerHour = 20

// MaxRateCapPerHour is the largest cap a route may have (the migration's
// CHECK).
const MaxRateCapPerHour = 1000

// DigestHour is the route's digest hour: DefaultDigestHourUTC when unset.
func (r Route) DigestHour() int {
	if r.DigestHourUTC == nil {
		return DefaultDigestHourUTC
	}
	return *r.DigestHourUTC
}

// DefaultDigestHourUTC is the hour of a route's daily digest when the
// database chose it (shared 0372's column default): 08:00 UTC.
const DefaultDigestHourUTC = 8

// Recipients is who a route reaches: exactly one of the three kinds.
type Recipients struct {
	Kind RecipientKind
	// Permission is set for RecipientPermission.
	Permission string
	// Roles are administration-mode role names, for RecipientRoles.
	Roles []string
	// UserIDs are user ids, for RecipientUsers. The only user ids a route
	// holds.
	UserIDs []int64
}

// Route is one notification route.
type Route struct {
	ID            int64
	Name          string
	Enabled       bool
	MinSeverity   securitysignal.Severity
	MinConfidence securitysignal.Confidence
	// Categories narrows the route to these categories; empty is all.
	Categories []string
	// ProjectIDs narrows the route to these projects (0 is the platform
	// partition); empty is all.
	ProjectIDs []objectids.ProjectID
	// IncludeFloorTypes makes every floor-type signal eligible whatever its
	// severity and confidence.
	IncludeFloorTypes bool
	// IncludeDerived makes every derived.* signal eligible whatever its
	// severity and confidence.
	IncludeDerived bool
	Recipients     Recipients
	Channels       []Channel
	RateCapPerHour int
	// DigestHourUTC is the whole UTC hour (0 to 23) at which the route's
	// email_digest channel sends its daily digest. nil on a write keeps the
	// stored hour (DefaultDigestHourUTC for a new route); a read always
	// sets it. A pointer so that an unset hour is never midnight.
	DigestHourUTC *int
	IsDefault     bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ErrInvalidRoute refuses a route that does not fit the table. Its text
// names the field, never a value.
var ErrInvalidRoute = errors.New("security signal notification route is invalid")

// Validate checks a route before it is written.
func (r Route) Validate() error {
	bad := func(field string) error { return fmt.Errorf("%w: %s", ErrInvalidRoute, field) }
	if name := strings.TrimSpace(r.Name); name == "" || len(name) > 128 {
		return bad("name")
	}
	if !r.MinSeverity.Valid() {
		return bad("min_severity")
	}
	if !r.MinConfidence.Valid() {
		return bad("min_confidence")
	}
	if len(r.Categories) > 32 {
		return bad("categories")
	}
	for _, c := range r.Categories {
		if c == "" || strings.Contains(c, ".") || len(c) > 64 {
			return bad("categories")
		}
	}
	if len(r.ProjectIDs) > 256 {
		return bad("project_ids")
	}
	for _, p := range r.ProjectIDs {
		if p < 0 {
			return bad("project_ids")
		}
	}
	if len(r.Channels) == 0 || len(r.Channels) > len(Channels) {
		return bad("channels")
	}
	for i, c := range r.Channels {
		if !slices.Contains(Channels, c) || slices.Contains(ReservedChannels, c) || slices.Contains(r.Channels[:i], c) {
			return bad("channels")
		}
	}
	if r.RateCapPerHour < 1 || r.RateCapPerHour > MaxRateCapPerHour {
		return bad("rate_cap_per_hour")
	}
	if r.DigestHourUTC != nil && (*r.DigestHourUTC < 0 || *r.DigestHourUTC > 23) {
		return bad("digest_hour_utc")
	}
	return r.Recipients.validate(bad)
}

func (rc Recipients) validate(bad func(string) error) error {
	switch rc.Kind {
	case RecipientPermission:
		if rc.Permission == "" || len(rc.Permission) > 128 || len(rc.Roles) > 0 || len(rc.UserIDs) > 0 {
			return bad("recipients")
		}
	case RecipientRoles:
		if rc.Permission != "" || len(rc.UserIDs) > 0 || len(rc.Roles) > 32 {
			return bad("recipients")
		}
		for _, role := range rc.Roles {
			if role == "" || len(role) > 64 {
				return bad("recipients")
			}
		}
	case RecipientUsers:
		if rc.Permission != "" || len(rc.Roles) > 0 || len(rc.UserIDs) > 256 {
			return bad("recipients")
		}
		for _, id := range rc.UserIDs {
			if id <= 0 {
				return bad("recipients")
			}
		}
	default:
		return bad("recipients")
	}
	return nil
}
