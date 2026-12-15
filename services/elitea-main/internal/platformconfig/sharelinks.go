package platformconfig

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SectionShareLinks is the share-link policy (issue 3749): how long a link
// that publishes a conversation may live. A link is a bearer credential for
// conversation content, so the longest lifetime is the administrator's
// decision, not the person sharing.
//
// The one key, `share_link_max_lifetime`, is `1d`, `7d`, `30d`, `90d`, `1y` or
// `never`. A deployment that never saved it is `30d`, the ceiling before the
// setting existed. `never` is an opt-in: only then may a link have no
// expiry. Lowering the value does not shorten a link already issued; it
// limits the links created from then on.
const SectionShareLinks = "share_links"

// KeyShareLinkMaxLifetime is the key of SectionShareLinks.
const KeyShareLinkMaxLifetime = "share_link_max_lifetime"

// ShareLinkLifetime is one value of the setting, and one expiry a link may be
// created with. The vocabulary is the same for both.
type ShareLinkLifetime string

const (
	ShareLink1Day   ShareLinkLifetime = "1d"
	ShareLink7Days  ShareLinkLifetime = "7d"
	ShareLink30Days ShareLinkLifetime = "30d"
	ShareLink90Days ShareLinkLifetime = "90d"
	ShareLink1Year  ShareLinkLifetime = "1y"
	ShareLinkNever  ShareLinkLifetime = "never"
)

// ShareLinkLifetimes are the values of the setting, shortest first.
var ShareLinkLifetimes = []ShareLinkLifetime{ShareLink1Day, ShareLink7Days, ShareLink30Days, ShareLink90Days, ShareLink1Year, ShareLinkNever}

// DefaultShareLinkMaxLifetime is a deployment that never saved the section.
const DefaultShareLinkMaxLifetime = ShareLink30Days

// Duration is how long the lifetime is; false for `never`, which has no end.
func (l ShareLinkLifetime) Duration() (time.Duration, bool) {
	const day = 24 * time.Hour
	switch l {
	case ShareLink1Day:
		return day, true
	case ShareLink7Days:
		return 7 * day, true
	case ShareLink30Days:
		return 30 * day, true
	case ShareLink90Days:
		return 90 * day, true
	case ShareLink1Year:
		return 365 * day, true
	default:
		return 0, false
	}
}

// ParseShareLinkLifetime reads one value of the vocabulary.
func ParseShareLinkLifetime(raw string) (ShareLinkLifetime, bool) {
	value := ShareLinkLifetime(strings.TrimSpace(raw))
	for _, candidate := range ShareLinkLifetimes {
		if candidate == value {
			return value, true
		}
	}
	return "", false
}

// ShareLinkMaxLifetimeFromValues is the setting as stored. A row that is not
// in the vocabulary reads as the default: a misspelt hand-written row never
// widens the ceiling.
func ShareLinkMaxLifetimeFromValues(values Values) ShareLinkLifetime {
	if raw, present := values[KeyShareLinkMaxLifetime]; present {
		text, _ := raw.(string)
		if lifetime, ok := ParseShareLinkLifetime(text); ok {
			return lifetime
		}
	}
	return DefaultShareLinkMaxLifetime
}

// LoadShareLinkMaxLifetime reads the setting. A database without the table
// never saved it: the default, no error. Any other read error answers the
// default and the error, so a database fault never lifts the ceiling.
func LoadShareLinkMaxLifetime(ctx context.Context, pool *pgxpool.Pool) (ShareLinkLifetime, error) {
	if pool == nil {
		return DefaultShareLinkMaxLifetime, nil
	}
	values, err := Load(ctx, pool, SectionShareLinks)
	if UndefinedTable(err) {
		return DefaultShareLinkMaxLifetime, nil
	}
	if err != nil {
		return DefaultShareLinkMaxLifetime, err
	}
	return ShareLinkMaxLifetimeFromValues(values), nil
}
