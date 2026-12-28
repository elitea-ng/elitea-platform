package rules

// The rules API's service (ADR-0058 E5.13a, issue 2415): the listing with
// the defaults, the values in effect and the last fire; the update and the
// reset of one rule's override. There is no delete: a reset removes the
// override row and the rule runs with its code defaults.
//
// Every change commits with one config.changed security audit event in its
// transaction. A detection-weakening change marks that event
// (securityaudit.MarkControlDisabled) with its change kinds
// (WeakeningChanges), and the audit observer (securitysignal
// .InstallAuditSignals) raises one platform.control_disabled per kind in the
// same transaction: a rolled-back change leaves neither, and the signal's
// event id derives from the audit event's, so it is stored once.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Actions of the config.changed events of a rule change.
const (
	ActionRuleUpdated = "config.security_signal_rules.updated"
	ActionRuleReset   = "config.security_signal_rules.reset"
)

// ruleResource is the resource type of those events.
const ruleResource = "security_signal_rule"

// DB is what the manager reads and writes through: a pool.
type DB interface {
	Querier
	Begin(ctx context.Context) (pgx.Tx, error)
}

// OverrideInput is one update of a rule's override: the whole override, a
// nil field keeps the code default.
type OverrideInput struct {
	Enabled       bool
	Threshold     *int
	WindowSeconds *int64
	MinConfidence *securitysignal.Confidence
	Multiple      *float64
	NotifyRouteID *objectids.ObjectID
	// Responses are the bound responses (E5.14): nil binds none.
	Responses Responses
}

// override is the input as the evaluator applies it; a window too long to
// be a duration is out of bounds.
func (in OverrideInput) override(r Rule) (Override, error) {
	enabled := in.Enabled
	o := Override{Enabled: &enabled, Threshold: in.Threshold, MinConfidence: in.MinConfidence, Multiple: in.Multiple}
	if in.WindowSeconds != nil {
		if *in.WindowSeconds <= 0 || *in.WindowSeconds > int64(MaxWindow/time.Second) {
			return Override{}, fmt.Errorf("%w: the window must be whole seconds from %d to %d",
				ErrOverrideOutOfBounds, int64(MinWindow/time.Second), int64(MaxWindow/time.Second))
		}
		w := time.Duration(*in.WindowSeconds) * time.Second
		o.Window = &w
	}
	if in.NotifyRouteID != nil && !in.NotifyRouteID.Valid() {
		return Override{}, fmt.Errorf("%w: %s", ErrNotifyRoute, *in.NotifyRouteID)
	}
	if err := CheckResponses(r, in.Responses); err != nil {
		return Override{}, err
	}
	return o, CheckOverride(r, o)
}

// RuleState is one rule as the rules API shows it.
type RuleState struct {
	Listing
	// Override is the stored row; nil when the rule runs with its code
	// defaults.
	Override *StoredOverride
	// LastFiredAt is the newest fire still in the fires table (at most
	// MaxWindow old); nil when none.
	LastFiredAt *time.Time
}

// Manager lists and changes the rules' overrides.
type Manager struct {
	db        DB
	evaluator *Evaluator
	cache     *OverrideCache
	logger    *slog.Logger
	// dryRun bounds a dry run's read (SetDryRunBounds); zero is the
	// default.
	dryRun DryRunBounds
	// dryRunSlots holds one token per dry run in flight
	// (DryRunConcurrency); a dry run that finds none answers ErrDryRunBusy.
	dryRunSlots chan struct{}
}

// NewManager builds the manager over the evaluator's rules and the cache it
// reads. cache may be nil (no evaluator reads overrides, as in a test).
func NewManager(db DB, evaluator *Evaluator, cache *OverrideCache, logger *slog.Logger) (*Manager, error) {
	if db == nil || evaluator == nil {
		return nil, errors.New("security signal rules: a database and the evaluator are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{db: db, evaluator: evaluator, cache: cache, logger: logger,
		dryRunSlots: make(chan struct{}, DryRunConcurrency)}, nil
}

const lastFiresSQL = `
SELECT rule_id, max(fired_at) FROM elitea_runtime.security_signal_rule_fires GROUP BY rule_id`

// List answers every registered rule, sorted by id, with its defaults, the
// values in effect (the stored row as the evaluator applies it), the row
// and the last fire. It reads the table, not the cache, so a save on
// another replica shows at once.
func (m *Manager) List(ctx context.Context) ([]RuleState, error) {
	stored, err := LoadOverrides(ctx, m.db)
	if err != nil {
		return nil, err
	}
	fired := map[string]time.Time{}
	rows, err := m.db.Query(ctx, lastFiresSQL)
	if err != nil {
		return nil, fmt.Errorf("read the security signal rule fires: %w", err)
	}
	for rows.Next() {
		var (
			id string
			at time.Time
		)
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the security signal rule fires: %w", err)
		}
		fired[id] = at
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the security signal rule fires: %w", err)
	}
	out := make([]RuleState, 0, len(m.evaluator.rules))
	for _, r := range m.evaluator.rules {
		out = append(out, m.state(r, stored, fired))
	}
	return out, nil
}

func (m *Manager) state(r Rule, stored map[string]StoredOverride, fired map[string]time.Time) RuleState {
	st := RuleState{Listing: Listing{
		ID: r.ID, Title: r.Title, Types: append([]string(nil), r.Types...),
		Default: defaults(r), Effective: defaults(r), NotifyOnly: r.NotifyOnly,
		GroupBy: r.GroupBy, Severity: m.evaluator.severity[r.ID],
	}}
	if row, ok := stored[r.ID]; ok {
		row := row
		st.Override = &row
		st.Effective = EffectiveSettings(r, row.Override(), nil)
	}
	if at, ok := fired[r.ID]; ok {
		at := at.UTC()
		st.LastFiredAt = &at
	}
	return st
}

// lockRuleSQL serialises the changes of one rule, so the settings before a
// change are the ones it replaces.
const lockRuleSQL = `SELECT pg_advisory_xact_lock(hashtextextended('elitea.security_signal_rules:' || $1, 0))`

const upsertOverrideSQL = `
INSERT INTO elitea_runtime.security_signal_rules
    (rule_id, enabled, threshold, window_seconds, min_confidence, params, notify_route_id, updated_by, updated_at,
     responses)
VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, now(), $9::jsonb)
ON CONFLICT (rule_id) DO UPDATE SET
    enabled = EXCLUDED.enabled, threshold = EXCLUDED.threshold, window_seconds = EXCLUDED.window_seconds,
    min_confidence = EXCLUDED.min_confidence, params = EXCLUDED.params,
    notify_route_id = EXCLUDED.notify_route_id, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at,
    responses = EXCLUDED.responses`

const deleteOverrideSQL = `DELETE FROM elitea_runtime.security_signal_rules WHERE rule_id = $1`

// routeExistsSQL checks the named route in the change's transaction and
// holds it against a concurrent delete until commit, so the check stands
// on a database where 0348 found no routes table to reference.
const routeExistsSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_notification_routes
                WHERE id = $1 FOR KEY SHARE)`

// Update replaces the override of one rule and answers the rule as it now
// is. It refuses an unregistered rule (ErrUnknownRule), a value outside the
// bounds (ErrOverrideOutOfBounds) and a route that does not exist
// (ErrNotifyRoute).
func (m *Manager) Update(ctx context.Context, ruleID string, in OverrideInput, authorID objectids.UserID) (RuleState, error) {
	r, ok := m.evaluator.Rule(ruleID)
	if !ok {
		return RuleState{}, fmt.Errorf("%w: %s", ErrUnknownRule, ruleID)
	}
	o, err := in.override(r)
	if err != nil {
		return RuleState{}, err
	}
	if !authorID.Valid() {
		return RuleState{}, errors.New("security signal rules: an author is required")
	}
	params := map[string]any{}
	if in.Multiple != nil {
		params[ParamMultiple] = *in.Multiple
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return RuleState{}, err
	}
	responsesJSON, err := encodeResponses(in.Responses)
	if err != nil {
		return RuleState{}, err
	}
	var minConfidence *string
	if in.MinConfidence != nil {
		c := string(*in.MinConfidence)
		minConfidence = &c
	}
	err = m.change(ctx, r, authorID, ActionRuleUpdated, o, in.Responses, func(tx pgx.Tx) error {
		if in.NotifyRouteID != nil {
			var exists bool
			if err := tx.QueryRow(ctx, routeExistsSQL, *in.NotifyRouteID).Scan(&exists); err != nil {
				return fmt.Errorf("security signal rules: read the route: %w", err)
			}
			if !exists {
				return fmt.Errorf("%w: %s", ErrNotifyRoute, *in.NotifyRouteID)
			}
		}
		_, err := tx.Exec(ctx, upsertOverrideSQL, r.ID, in.Enabled, in.Threshold, in.WindowSeconds, minConfidence,
			string(paramsJSON), in.NotifyRouteID, authorID, responsesJSON)
		if isForeignKeyViolation(err) {
			return fmt.Errorf("%w: %s", ErrNotifyRoute, *in.NotifyRouteID)
		}
		return err
	})
	if err != nil {
		return RuleState{}, err
	}
	return m.one(ctx, r)
}

// Reset removes the override of one rule: it runs with its code defaults
// again. A rule with no override is reset with no change (and an audit
// event that says so).
func (m *Manager) Reset(ctx context.Context, ruleID string, authorID objectids.UserID) (RuleState, error) {
	r, ok := m.evaluator.Rule(ruleID)
	if !ok {
		return RuleState{}, fmt.Errorf("%w: %s", ErrUnknownRule, ruleID)
	}
	if !authorID.Valid() {
		return RuleState{}, errors.New("security signal rules: an author is required")
	}
	err := m.change(ctx, r, authorID, ActionRuleReset, Override{}, nil, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, deleteOverrideSQL, r.ID)
		return err
	})
	if err != nil {
		return RuleState{}, err
	}
	return m.one(ctx, r)
}

// change runs one write of rule r in a transaction with its audit event:
// after is the override the write leaves (the zero Override is the code
// defaults) and afterResponses the bindings it leaves (nil binds none).
func (m *Manager) change(ctx context.Context, r Rule, authorID objectids.UserID, action string, after Override,
	afterResponses Responses, write func(pgx.Tx) error) error {
	tx, err := m.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("security signal rules: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, lockRuleSQL, r.ID); err != nil {
		return fmt.Errorf("security signal rules: lock: %w", err)
	}
	before := defaults(r)
	prior, found, err := readOverrideTx(ctx, tx, r.ID)
	if err != nil {
		return err
	}
	var beforeResponses Responses
	if found {
		before = EffectiveSettings(r, prior.Override(), nil)
		beforeResponses = prior.Responses
	}
	if err := write(tx); err != nil {
		if errors.Is(err, ErrNotifyRoute) {
			return err
		}
		return fmt.Errorf("security signal rules: write: %w", err)
	}
	afterSettings := EffectiveSettings(r, after, nil)
	if err := appendRuleEvent(ctx, tx, r.ID, action, authorID, RuleChange{
		Before: before, After: afterSettings, BeforeResponses: beforeResponses, AfterResponses: afterResponses,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("security signal rules: commit: %w", err)
	}
	if m.cache != nil {
		// The change is committed: a client that hung up does not cancel
		// this replica's reload of it.
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), overrideRefreshTimeout)
		defer cancel()
		if err := m.cache.Reload(reloadCtx); err != nil {
			// The save is committed; this replica applies it at the next
			// read, the others within the TTL.
			m.logger.WarnContext(ctx, "security signal rules: reload after a save failed", "rule", r.ID, "err", err)
		}
	}
	return nil
}

func readOverrideTx(ctx context.Context, tx pgx.Tx, ruleID string) (StoredOverride, bool, error) {
	s, err := scanOverride(tx.QueryRow(ctx, selectOverridesSQL+` WHERE rule_id = $1 FOR UPDATE`, ruleID))
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredOverride{}, false, nil
	}
	if err != nil {
		return StoredOverride{}, false, fmt.Errorf("security signal rules: read the override: %w", err)
	}
	return s, true, nil
}

// one answers the state of rule r after a change.
func (m *Manager) one(ctx context.Context, r Rule) (RuleState, error) {
	all, err := m.List(ctx)
	if err != nil {
		return RuleState{}, err
	}
	for _, st := range all {
		if st.ID == r.ID {
			return st, nil
		}
	}
	return RuleState{}, fmt.Errorf("%w: %s", ErrUnknownRule, r.ID)
}

var (
	ruleAuditOnce     sync.Once
	ruleAuditAppender *securityaudit.PostgresAppender
	ruleAuditErr      error
)

func ruleAppender() (*securityaudit.PostgresAppender, error) {
	ruleAuditOnce.Do(func() {
		ruleAuditAppender, ruleAuditErr = securityaudit.NewPostgresAppender("elitea-main")
	})
	return ruleAuditAppender, ruleAuditErr
}

// RuleChange is one change of a rule: its settings in effect and its
// response bindings, before and after.
type RuleChange struct {
	Before, After                   Settings
	BeforeResponses, AfterResponses Responses
}

// RuleChangeReasons answers the reason codes of a rule change's
// config.changed event: the rule, then each setting whose value in effect
// changed ("enabled:false", "threshold:12", "window_seconds:600",
// "min_confidence:high", "multiple:4"), then the bindings when they changed
// ("responses:throttle_user.require_approval", the kinds bound after,
// also when only a kind's bounds moved; "responses:none" once none is
// bound), or "no_change". Numbers and registry values only.
func RuleChangeReasons(ruleID string, change RuleChange) []string {
	before, after := change.Before, change.After
	reasons := []string{}
	if securityaudit.IsReasonCode("rule:" + ruleID) {
		reasons = append(reasons, "rule:"+ruleID)
	}
	changed := 0
	add := func(reason string) {
		changed++
		if securityaudit.IsReasonCode(reason) {
			reasons = append(reasons, reason)
		}
	}
	if before.Enabled != after.Enabled {
		add("enabled:" + strconv.FormatBool(after.Enabled))
	}
	if before.Threshold != after.Threshold {
		add("threshold:" + strconv.Itoa(after.Threshold))
	}
	if before.Window != after.Window {
		add("window_seconds:" + strconv.FormatInt(int64(after.Window/time.Second), 10))
	}
	if before.MinConfidence != after.MinConfidence {
		add("min_confidence:" + string(after.MinConfidence))
	}
	if before.Multiple != after.Multiple {
		add("multiple:" + strconv.FormatFloat(after.Multiple, 'f', -1, 64))
	}
	if !equalResponses(change.BeforeResponses, change.AfterResponses) {
		kinds := change.AfterResponses.Kinds()
		if len(kinds) == 0 {
			add("responses:none")
		} else {
			add("responses:" + strings.Join(kinds, "."))
		}
	}
	if changed == 0 {
		reasons = append(reasons, "no_change")
	}
	return reasons
}

// appendRuleEvent appends the config.changed event of one rule change,
// marked with its detection-weakening change kinds.
func appendRuleEvent(ctx context.Context, tx pgx.Tx, ruleID, action string, authorID objectids.UserID, change RuleChange) error {
	appender, err := ruleAppender()
	if err != nil {
		return fmt.Errorf("security signal rules: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       action,
		Effect:       securityaudit.EffectAllow,
		Reasons:      RuleChangeReasons(ruleID, change),
		PrincipalRef: userref.Ref(authorID),
		ResourceType: ruleResource,
		ResourceID:   ruleID,
	}
	securityaudit.MarkControlDisabled(&event, WeakeningChanges(change.Before, change.After)...)
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("security signal rules: append the audit event: %w", err)
	}
	return nil
}

// WeakeningChanges answers the change kinds of platform.control_disabled
// (ADR-0058 decision 8) that moving a rule's settings in effect from before
// to after makes, in a fixed order: rule_disabled when it was on and is off;
// rule_threshold_raised when it needs more (a higher threshold or baseline
// multiple) or the same in less time (a shorter window); and
// rule_confidence_raised when its minimum confidence is higher. Lowering,
// enabling or widening answers none.
func WeakeningChanges(before, after Settings) []string {
	var out []string
	if before.Enabled && !after.Enabled {
		out = append(out, securitysignal.ChangeRuleDisabled)
	}
	if after.Threshold > before.Threshold || after.Window < before.Window || after.Multiple > before.Multiple {
		out = append(out, securitysignal.ChangeRuleThresholdRaised)
	}
	if floorRank(after.MinConfidence) > floorRank(before.MinConfidence) {
		out = append(out, securitysignal.ChangeRuleConfidenceRaised)
	}
	return out
}

// equalResponses compares two bindings by kind and bounds in effect, so a
// nil and an empty binding, or an unset and a default bound, are equal.
func equalResponses(a, b Responses) bool {
	if !slices.Equal(a.Kinds(), b.Kinds()) {
		return false
	}
	for _, kind := range a.Kinds() {
		if a[kind].Duration() != b[kind].Duration() || (kind == ResponseThrottleUser && a[kind].RPM() != b[kind].RPM()) {
			return false
		}
	}
	return true
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
