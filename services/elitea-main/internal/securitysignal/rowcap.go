package securitysignal

// Ledger row caps for pre-authentication signals (ADR-0058 decision 4,
// story E0.6b, issue #2630).
//
// The ledger accepts a bounded number of rows per dedup key per minute and a
// bounded number per client prefix (the /24 for IPv4, the /48 for IPv6) per
// minute; every further signal only moves the counters. The rule counters
// see it first (ingest runs the rules before the cap, ADR-0058 "Rules first,
// then coalescing"), and the ingest counter counts it with result capped and
// reason row_cap_key or row_cap_prefix, weighted by the signals an
// aggregation entry stands for.
//
//   - Only signals offered to the buffer's pre-authentication budget are
//     capped (Input.preAuth, set by Buffer.Offer). An authenticated signal
//     (access.cross_tenant, access.authz_denied) is never capped, whatever
//     its client key, so a flood from a shared /24 cannot hide one.
//   - A row is what is capped: a signal that folds into an open coalescing
//     window writes no row and is not capped. A signal that would open a
//     window, or that never coalesces, takes one row of the minute from its
//     dedup key and from its prefix; when either is used up the signal is
//     capped and opens no window. A signal with a notice reference is never
//     capped, so its reference always resolves.
//   - A capped signal is stored nowhere, so a redelivery of it is not
//     recognised: it is capped again or, in a later minute, written. The
//     counts are at least the number of distinct signals, never fewer.
//   - The minutes are aligned on the ingest clock (IngesterConfig.Now) in
//     UTC. The state is in memory and fixed in size: per minute, at most
//     Keys dedup keys and Keys prefixes are tracked; every further key or
//     prefix of that minute shares one untracked slot that takes PerPrefix
//     rows. A row taken by a transaction that then rolls back stays taken:
//     the cap errs on fewer rows. The event ids that took a row in the
//     minute are remembered (up to Keys of them), so the same signal
//     decided again (a batch that falls back to one store per input, a
//     retried transaction) takes no second row.
//   - The caps are per replica: Main's replicas each hold their own, so the
//     ledger takes at most the replica count times the caps (no schema
//     change: the state never leaves the process).

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// Row cap defaults and bounds (constructor options only: the chart keys are
// E0.10b's, #2635; no environment variable is read here).
const (
	DefaultRowCapPerKey    = 10
	MaxRowCapPerKey        = 10000
	DefaultRowCapPerPrefix = 100
	MaxRowCapPerPrefix     = 100000
	DefaultRowCapKeys      = 16384
	MinRowCapKeys          = 1024
	MaxRowCapKeys          = 1 << 20
)

// The reasons of a capped signal on the ingest counter.
const (
	RowCapKey    = "row_cap_key"
	RowCapPrefix = "row_cap_prefix"
)

// RowCaps configures the ledger row caps of pre-authentication signals.
type RowCaps struct {
	// PerKey is the rows one dedup key takes per minute; 0 means
	// DefaultRowCapPerKey, a value outside [1, MaxRowCapPerKey] is moved
	// to the bound.
	PerKey int
	// PerPrefix is the rows one /24 or /48 takes per minute; 0 means
	// DefaultRowCapPerPrefix, a value outside [1, MaxRowCapPerPrefix] is
	// moved to the bound.
	PerPrefix int
	// Keys is how many dedup keys, and how many prefixes, one minute
	// tracks; 0 means DefaultRowCapKeys, a value outside
	// [MinRowCapKeys, MaxRowCapKeys] is moved to the bound.
	Keys int
}

// rowCapper holds the row counts of the current minute.
type rowCapper struct {
	perKey, perPrefix, keys int

	mu       sync.Mutex
	minute   int64
	byKey    map[string]int
	byPrefix map[string]int
	// admitted holds the event ids that took a row this minute (at most
	// keys of them).
	admitted map[string]struct{}
	// untrackedKeys and untrackedPrefixes are the rows of the keys and
	// prefixes past the tracked ones.
	untrackedKeys, untrackedPrefixes int
}

func newRowCapper(cfg RowCaps) *rowCapper {
	bound := func(v, def, lo, hi int) int {
		if v == 0 {
			return def
		}
		return min(max(v, lo), hi)
	}
	c := &rowCapper{
		perKey:    bound(cfg.PerKey, DefaultRowCapPerKey, 1, MaxRowCapPerKey),
		perPrefix: bound(cfg.PerPrefix, DefaultRowCapPerPrefix, 1, MaxRowCapPerPrefix),
		keys:      bound(cfg.Keys, DefaultRowCapKeys, MinRowCapKeys, MaxRowCapKeys),
	}
	c.byKey = make(map[string]int, min(c.keys, 4096))
	c.byPrefix = make(map[string]int, min(c.keys, 4096))
	c.admitted = make(map[string]struct{}, min(c.keys, 4096))
	return c
}

// admit takes one row of the minute for a signal (its event id), its dedup
// key and its prefix (empty: no prefix level). It answers "" when the row
// may be written, else the cap's reason; a refused row takes nothing, and
// an event id that already took a row this minute takes no second one.
func (c *rowCapper) admit(now time.Time, eventID, key, prefix string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := WindowStart(now, time.Minute).Unix(); m > c.minute {
		c.minute = m
		clear(c.byKey)
		clear(c.byPrefix)
		clear(c.admitted)
		c.untrackedKeys, c.untrackedPrefixes = 0, 0
	}
	if _, ok := c.admitted[eventID]; ok && eventID != "" {
		return ""
	}
	keyRows, keyTracked := c.byKey[key]
	if !keyTracked && len(c.byKey) >= c.keys {
		if c.untrackedKeys >= c.perPrefix {
			return RowCapKey
		}
	} else if keyRows >= c.perKey {
		return RowCapKey
	}
	prefixTracked := false
	if prefix != "" {
		var prefixRows int
		prefixRows, prefixTracked = c.byPrefix[prefix]
		if !prefixTracked && len(c.byPrefix) >= c.keys {
			if c.untrackedPrefixes >= c.perPrefix {
				return RowCapPrefix
			}
		} else if prefixRows >= c.perPrefix {
			return RowCapPrefix
		}
	}
	if keyTracked || len(c.byKey) < c.keys {
		c.byKey[key]++
	} else {
		c.untrackedKeys++
	}
	if prefix != "" {
		if prefixTracked || len(c.byPrefix) < c.keys {
			c.byPrefix[prefix]++
		} else {
			c.untrackedPrefixes++
		}
	}
	if eventID != "" && len(c.admitted) < c.keys {
		c.admitted[eventID] = struct{}{}
	}
	return ""
}

// openWindowSQL finds the open window of a key: a signal for it folds and
// writes no row.
const openWindowSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_windows
                WHERE window_key = $1 AND window_start = $2 AND closed_at IS NULL)`

// capRow decides whether a pre-authentication signal may write a ledger
// row. standalone: the signal never coalesces (it is a row); otherwise w is
// its window, and a signal whose window is open folds and is not capped.
// It answers the cap's reason, or "" when the row may be written.
func (i *Ingester) capRow(ctx context.Context, tx pgx.Tx, p prepared, e Entry, w windowSpec, standalone bool) (string, error) {
	if i.caps == nil || !p.in.preAuth || p.in.NoticeReference != "" || p.in.Summary != nil ||
		p.in.summaryOf != nil || p.in.derived != nil {
		return "", nil
	}
	if !standalone {
		var open bool
		if err := tx.QueryRow(ctx, openWindowSQL, w.key, w.start).Scan(&open); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil
			}
			return "", fmt.Errorf("%w: read coalescing window for the row cap: %w", ErrAppendFailed, err)
		}
		if open {
			return "", nil
		}
	}
	prefix := ""
	if keys, ok := browserapp.ClientKeyLevelsOf(p.in.ClientKey); ok {
		prefix = keys.Prefix
	}
	return i.caps.admit(i.now(), p.in.EventID, e.Signal.DedupKey, prefix), nil
}
