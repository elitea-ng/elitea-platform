package rules

// The rule dry run (ADR-0058 decision 9 and decision 5, story E5.15, issue
// 2417): what a draft of one rule's settings would have caught in the
// stored history. It replays the stored signals of the rule's types
// through the evaluator's own grouping and counting code (observe, count,
// derivedOf's group key) with an in-memory counter store, and writes
// nothing: no counter, no fire, no signal, no rule row, and no
// platform.control_disabled (nothing is saved).
//
// The scan is bounded: a read-only transaction with a statement timeout,
// and a row limit. A scan the bound cut short says so (Truncated, and by
// what), with the fires of the rows it read.
//
// What a replay cannot know, it says rather than guess. Coalescing
// (ADR-0058 decision 4) stores only the first signal of a window and,
// later, a summary with the count: the folded signals have no row, so the
// replay cannot count them one by one, and the answer's Coalesced (the
// summed count of the summaries it read) says how many signals it could
// not see; a non-zero Coalesced makes the fire count a lower bound. And it
// starts from empty counters at the start of the range (the live
// counters may hold members and fires from before it), a baseline rule's
// baseline is the history inside the range only, and the client-prefix
// halves of the client-keyed rules count nothing (the prefix digest is
// computed at ingest and not stored).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The dry run's range and bounds.
const (
	// DryRunDefaultRange is the range when the request names none.
	DryRunDefaultRange = 7 * 24 * time.Hour
	// DryRunMaxRange is the longest range.
	DryRunMaxRange = 30 * 24 * time.Hour
	// DryRunMatchLimit is how many fires the answer lists.
	DryRunMatchLimit = 10
	// DryRunMaxRows is how many stored signals one dry run reads at most.
	DryRunMaxRows = 50000
	// DryRunStatementTimeout bounds the read's statement time.
	DryRunStatementTimeout = 5 * time.Second
)

// The reasons a scan was cut short.
const (
	TruncatedByRows = "rows"
	TruncatedByTime = "time"
)

// ErrDryRunRange refuses a range that is empty, reversed or longer than
// DryRunMaxRange.
var ErrDryRunRange = errors.New("security signal rule dry run range is invalid")

// ReplayEntry is one stored signal and the time Main recorded it: the
// clock the live evaluator counted it on.
type ReplayEntry struct {
	Entry securitysignal.Entry
	At    time.Time
}

// Fire is one fire of a replay. The group is named by the kinds of its key
// and, where the key has one, its subject or target as the ledger stores
// them (a person by a surrogate, never a user id); Key is a pseudonym of the
// fire group (the first 16 hex digits of its digest), never a clear value.
type Fire struct {
	At          time.Time
	WindowStart time.Time
	GroupKinds  string
	// Subject is "<type>:<id>" of the group's subject (or of the affected
	// person a notify-only rule groups by); empty when the key has none.
	Subject string
	// Target is "<type>:<id>" of the group's target; empty when none.
	Target string
	Key    string
	Half   string
	// Members is how many distinct members reached the threshold.
	Members int
	// Contributing are the newest contributing signal ids, at most 20.
	Contributing []string
}

func fireOf(f firing) Fire {
	k := f.job.group.Key
	out := Fire{
		At: f.at, WindowStart: f.start, GroupKinds: k.Kinds(), Half: f.job.group.Half,
		Key: f.job.fireID[:16], Members: f.count.members, Contributing: append([]string{}, f.count.contributing...),
	}
	if k.subject != "" {
		out.Subject = k.subjectType + ":" + k.subject
	}
	if k.target != nil {
		out.Target = k.target.Type + ":" + k.target.ID
	}
	return out
}

// Replay counts entries, in order, for rule r with settings s on an
// in-memory counter store, through the live evaluator's code path, and
// answers every fire in order. It reads and writes nothing else.
func (ev *Evaluator) Replay(ctx context.Context, r Rule, s Settings, entries []ReplayEntry) ([]Fire, error) {
	store := newMemCounters()
	cache := &baselineCache{}
	trusted := ev.trusted.Load()
	var fires []Fire
	for _, re := range entries {
		e := re.Entry
		if !ev.countable(e) {
			continue
		}
		err := ev.observe(ctx, store, cache, e, ruleJobs(r, s, e, trusted), re.At.UTC(), func(f firing) error {
			fires = append(fires, fireOf(f))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return fires, nil
}

// DryRunInput is one dry run: the draft (the override it would save; a nil
// field is the code default, as in an update) and the range of signal
// times. A zero Until is now; a zero Since is DryRunDefaultRange before
// Until.
type DryRunInput struct {
	Draft        OverrideInput
	Since, Until time.Time
}

// DryRunResult is a dry run's answer.
type DryRunResult struct {
	RuleID       string
	Since, Until time.Time
	// Settings are the draft's settings in effect.
	Settings Settings
	// Fires is how many times the rule would have fired.
	Fires int
	// Matches are the first DryRunMatchLimit fires.
	Matches []Fire
	// Scanned is how many stored signals the replay read.
	Scanned int
	// Truncated: the bound cut the scan short; TruncatedBy says which.
	Truncated   bool
	TruncatedBy string
	MaxRows     int
	// Coalesced is the summed count of the coalescing summaries read: the
	// signals the replay could not count one by one. Non-zero, Fires is a
	// lower bound.
	Coalesced int64
}

// DryRunBounds bound one dry run's read.
type DryRunBounds struct {
	MaxRows          int
	StatementTimeout time.Duration
}

// DefaultDryRunBounds are the production bounds.
func DefaultDryRunBounds() DryRunBounds {
	return DryRunBounds{MaxRows: DryRunMaxRows, StatementTimeout: DryRunStatementTimeout}
}

// SetDryRunBounds changes the bounds (a test makes them small); a zero
// field keeps the default.
func (m *Manager) SetDryRunBounds(b DryRunBounds) {
	d := DefaultDryRunBounds()
	if b.MaxRows <= 0 {
		b.MaxRows = d.MaxRows
	}
	if b.StatementTimeout <= 0 {
		b.StatementTimeout = d.StatementTimeout
	}
	m.dryRun = b
}

func (m *Manager) dryRunBounds() DryRunBounds {
	if m.dryRun.MaxRows == 0 {
		return DefaultDryRunBounds()
	}
	return m.dryRun
}

// dryRunScanSQL reads the stored signals of the rule's types that occurred
// in the range, in the order Main recorded them. It joins nothing: no
// surrogate is resolved to a person. Epoch link rows are not signals.
const dryRunScanSQL = `
SELECT s.event_id::text, s.recorded_at, s.canonical
  FROM elitea_runtime.security_signals AS s
 WHERE s.signal_type = ANY($1::text[])
   AND s.signal_type <> 'chain.epoch_link'
   AND s.occurred_at >= $2 AND s.occurred_at < $3
 ORDER BY s.recorded_at, s.id
 LIMIT $4`

// DryRun replays the stored signals of rule ruleID's types through the
// draft and answers how often it would have fired, with the first matches.
// It refuses an unregistered rule (ErrUnknownRule), a draft outside the
// bounds (ErrOverrideOutOfBounds) and a bad range (ErrDryRunRange). It
// writes nothing and raises nothing.
func (m *Manager) DryRun(ctx context.Context, ruleID string, in DryRunInput) (DryRunResult, error) {
	r, ok := m.evaluator.Rule(ruleID)
	if !ok {
		return DryRunResult{}, fmt.Errorf("%w: %s", ErrUnknownRule, ruleID)
	}
	draft := in.Draft
	draft.NotifyRouteID, draft.Responses = nil, nil
	o, err := draft.override(r)
	if err != nil {
		return DryRunResult{}, err
	}
	since, until, err := dryRunRange(in.Since, in.Until, time.Now().UTC())
	if err != nil {
		return DryRunResult{}, err
	}
	bounds := m.dryRunBounds()
	settings := EffectiveSettings(r, o, nil)
	out := DryRunResult{RuleID: r.ID, Since: since, Until: until, Settings: settings, Matches: []Fire{}, MaxRows: bounds.MaxRows}
	entries, truncatedBy, err := m.scan(ctx, r, since, until, bounds)
	if err != nil {
		return DryRunResult{}, err
	}
	for _, e := range entries {
		if e.Entry.Signal.Count > 0 && len(e.Entry.Signal.Folded) > 0 {
			out.Coalesced += e.Entry.Signal.Count
		}
	}
	out.Scanned, out.Truncated, out.TruncatedBy = len(entries), truncatedBy != "", truncatedBy
	fires, err := m.evaluator.Replay(ctx, r, settings, entries)
	if err != nil {
		return DryRunResult{}, err
	}
	out.Fires = len(fires)
	out.Matches = append(out.Matches, fires[:min(len(fires), DryRunMatchLimit)]...)
	return out, nil
}

// dryRunRange is the range a request names, with the defaults applied.
func dryRunRange(since, until, now time.Time) (time.Time, time.Time, error) {
	if until.IsZero() {
		until = now
	}
	if since.IsZero() {
		since = until.Add(-DryRunDefaultRange)
	}
	since, until = since.UTC(), until.UTC()
	if !since.Before(until) {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: since must be before until", ErrDryRunRange)
	}
	if until.Sub(since) > DryRunMaxRange {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: the range is at most %d days", ErrDryRunRange,
			int(DryRunMaxRange/(24*time.Hour)))
	}
	return since, until, nil
}

// scan reads the rule's stored signals in a read-only transaction with a
// statement timeout. It answers the entries read and, when the bound cut
// the read short, which bound did (the rows read before a timeout are
// kept).
func (m *Manager) scan(ctx context.Context, r Rule, since, until time.Time, b DryRunBounds) ([]ReplayEntry, string, error) {
	tx, err := m.db.Begin(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("security signal rule dry run: begin: %w", err)
	}
	// Read-only: the rollback ends it.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SET TRANSACTION READ ONLY`); err != nil {
		return nil, "", fmt.Errorf("security signal rule dry run: read only: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`,
		fmt.Sprintf("%dms", b.StatementTimeout.Milliseconds())); err != nil {
		return nil, "", fmt.Errorf("security signal rule dry run: statement timeout: %w", err)
	}
	rows, err := tx.Query(ctx, dryRunScanSQL, r.Types, since, until, b.MaxRows+1)
	if err != nil {
		if isQueryCanceled(err) {
			return nil, TruncatedByTime, nil
		}
		return nil, "", fmt.Errorf("security signal rule dry run: read: %w", err)
	}
	defer rows.Close()
	var out []ReplayEntry
	for rows.Next() {
		if len(out) == b.MaxRows {
			return out, TruncatedByRows, nil
		}
		var (
			eventID   string
			at        time.Time
			canonical []byte
		)
		if err := rows.Scan(&eventID, &at, &canonical); err != nil {
			return nil, "", fmt.Errorf("security signal rule dry run: scan: %w", err)
		}
		if e, ok := replayEntryOf(eventID, canonical); ok {
			out = append(out, ReplayEntry{Entry: e, At: at})
		}
	}
	if err := rows.Err(); err != nil {
		if isQueryCanceled(err) {
			return out, TruncatedByTime, nil
		}
		return nil, "", fmt.Errorf("security signal rule dry run: read: %w", err)
	}
	return out, "", nil
}

// replayEntryOf is the entry the evaluator saw, from the stored chained
// form. A row that does not decode is left out.
func replayEntryOf(eventID string, canonical []byte) (securitysignal.Entry, bool) {
	var c securitysignal.Canonical
	if err := json.Unmarshal(canonical, &c); err != nil {
		return securitysignal.Entry{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, c.Time)
	if err != nil {
		return securitysignal.Entry{}, false
	}
	return securitysignal.Entry{
		EventID: eventID, Time: at, ProjectID: c.ProjectID, Actor: c.Actor, Target: c.Target,
		Correlation: c.Correlation, ClientKeyDigest: c.ClientKeyDigest, Signal: c.Signal,
	}, true
}

// isQueryCanceled reports the statement timeout (SQLSTATE 57014).
func isQueryCanceled(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014"
}
