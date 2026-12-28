package rules

// The administrator overrides of the rules (ADR-0058 decisions 4, 5 and 8,
// story E5.13a, issue 2415): the rows of elitea_runtime.security_signal_rules
// (shared 0348), the bounds an override is checked against, and the
// detection-weakening change kinds a change of a rule makes.
//
// A rule with no row runs with its code defaults. A row is the whole
// override: a NULL column keeps the default, enabled false switches the rule
// off. A reset deletes the row; nothing deletes a rule.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ErrUnknownRule refuses a change of a rule that is not registered.
var ErrUnknownRule = errors.New("security signal rule is not registered")

// ErrOverrideOutOfBounds refuses an override value outside its bounds.
var ErrOverrideOutOfBounds = errors.New("security signal rule override is outside its bounds")

// ErrNotifyRoute refuses an override that names a notification route that
// does not exist.
var ErrNotifyRoute = errors.New("security signal rule override names no notification route")

// ParamMultiple is the params key of the baseline multiple.
const ParamMultiple = "multiple"

// windowFits reports whether w can be r's window: within MinWindow and
// MaxWindow, whole seconds (the table stores seconds), and, for a rule with
// a baseline, a whole fraction of its period (the baseline averages whole
// windows).
func windowFits(r Rule, w time.Duration) bool {
	if !windowInBounds(w) || w%time.Second != 0 {
		return false
	}
	if b := r.Baseline; b != nil && (w > b.Period || b.Period%w != 0) {
		return false
	}
	return true
}

// CheckOverride refuses an override with a field outside its bounds: a
// threshold outside MinThreshold..MaxThreshold, a window that does not fit
// (windowFits), an unknown confidence, or a multiple outside
// MinMultiple..MaxMultiple or for a rule with no baseline.
func CheckOverride(r Rule, o Override) error {
	if o.Threshold != nil && !thresholdInBounds(*o.Threshold) {
		return fmt.Errorf("%w: the threshold must be from %d to %d", ErrOverrideOutOfBounds, MinThreshold, MaxThreshold)
	}
	if o.Window != nil && !windowFits(r, *o.Window) {
		if r.Baseline != nil {
			return fmt.Errorf("%w: the window must be whole seconds from %s to %s that divide the baseline period %s",
				ErrOverrideOutOfBounds, MinWindow, r.Baseline.Period, r.Baseline.Period)
		}
		return fmt.Errorf("%w: the window must be whole seconds from %d to %d",
			ErrOverrideOutOfBounds, int64(MinWindow/time.Second), int64(MaxWindow/time.Second))
	}
	if o.MinConfidence != nil && !confidenceInBounds(*o.MinConfidence) {
		return fmt.Errorf("%w: the minimum confidence must be low, medium or high", ErrOverrideOutOfBounds)
	}
	if o.Multiple != nil {
		if r.Baseline == nil {
			return fmt.Errorf("%w: this rule has no baseline multiple", ErrOverrideOutOfBounds)
		}
		if math.IsNaN(*o.Multiple) || !multipleInBounds(*o.Multiple) {
			return fmt.Errorf("%w: the multiple must be from %g to %g", ErrOverrideOutOfBounds, MinMultiple, MaxMultiple)
		}
	}
	return nil
}

// StoredOverride is one row of elitea_runtime.security_signal_rules.
type StoredOverride struct {
	RuleID        string
	Enabled       bool
	Threshold     *int
	WindowSeconds *int64
	MinConfidence *securitysignal.Confidence
	// Multiple is params.multiple: the baseline multiple.
	Multiple *float64
	// NotifyRouteID is the notification route a firing goes to; nil is the
	// routes' own matching.
	NotifyRouteID *objectids.ObjectID
	// Responses are the bound responses (E5.14, #2416 and #2676): none
	// until an administrator binds one.
	Responses Responses
	// UpdatedBy is the author's user id; nil once the account is deleted.
	UpdatedBy *objectids.UserID
	UpdatedAt time.Time
}

// Override is the row as the evaluator applies it.
func (s StoredOverride) Override() Override {
	enabled := s.Enabled
	o := Override{Enabled: &enabled, Threshold: s.Threshold, MinConfidence: s.MinConfidence, Multiple: s.Multiple}
	if s.WindowSeconds != nil {
		w := time.Duration(*s.WindowSeconds) * time.Second
		o.Window = &w
	}
	return o
}

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

const selectOverridesSQL = `
SELECT rule_id, enabled, threshold, window_seconds, min_confidence, params, notify_route_id, updated_by, updated_at,
       responses
  FROM elitea_runtime.security_signal_rules`

// LoadOverrides reads every override row. A database without the table
// (shared 0348 not applied yet) reads as no override.
func LoadOverrides(ctx context.Context, q Querier) (map[string]StoredOverride, error) {
	rows, err := q.Query(ctx, selectOverridesSQL+` ORDER BY rule_id`)
	if err != nil {
		if undefinedTable(err) {
			return map[string]StoredOverride{}, nil
		}
		return nil, fmt.Errorf("read the security signal rule overrides: %w", err)
	}
	defer rows.Close()
	out := map[string]StoredOverride{}
	for rows.Next() {
		s, err := scanOverride(rows)
		if err != nil {
			return nil, fmt.Errorf("read the security signal rule overrides: %w", err)
		}
		out[s.RuleID] = s
	}
	if err := rows.Err(); err != nil {
		if undefinedTable(err) {
			return map[string]StoredOverride{}, nil
		}
		return nil, fmt.Errorf("read the security signal rule overrides: %w", err)
	}
	return out, nil
}

func scanOverride(row pgx.Row) (StoredOverride, error) {
	var (
		s          StoredOverride
		threshold  *int32
		window     *int32
		confidence *string
		params     []byte
		responses  []byte
	)
	if err := row.Scan(&s.RuleID, &s.Enabled, &threshold, &window, &confidence, &params, &s.NotifyRouteID,
		&s.UpdatedBy, &s.UpdatedAt, &responses); err != nil {
		return StoredOverride{}, err
	}
	s.Responses = DecodeResponses(responses)
	if threshold != nil {
		n := int(*threshold)
		s.Threshold = &n
	}
	if window != nil {
		n := int64(*window)
		s.WindowSeconds = &n
	}
	if confidence != nil {
		c := securitysignal.Confidence(*confidence)
		s.MinConfidence = &c
	}
	if len(params) > 0 {
		var p map[string]any
		// A params value that does not decode is ignored: the default
		// multiple applies, as for any other value out of bounds.
		if json.Unmarshal(params, &p) == nil {
			if m, ok := p[ParamMultiple].(float64); ok {
				s.Multiple = &m
			}
		}
	}
	return s, nil
}

func undefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}
