package guidswitch

// The budget counters in NATS (ADR-0068, story 19).
//
// The gateway keeps the spend of a budget scope in one counter of the stream
// GATEWAY_BUDGET: the subject is
//
//	gateway.budget.counter.<scope>.<scope_id>.<period_start>
//
// where scope is "project" (scope_id is the project number) or "user" (scope_id
// is "<project number>:<user number>"), and period_start is Unix seconds. The
// total is an int64 in nano-USD. The ledger gateway.llm_budget_accumulators
// holds the same spend in USD, written behind the counters by the scheduler.
// After the switch the scope_id of a project is the GUID of the project, and the
// scope_id of a member is "<project GUID>:<user GUID>" (73 characters; shared
// migration 0436 widens the column), in the ledger (its text column is rewritten
// by the core, with RewriteBudgetScopeID) and in the subject, so every project
// and every member would start with a fresh budget unless the counters follow.
//
// What the step does, with the servers stopped:
//
//   - It copies each counter of an existing project to the subject with the
//     GUID. The copy is a delta: the step reads the new subject and adds the
//     difference, so a repeat after a stop adds nothing, and it never counts
//     twice. A new subject that holds another value than the old one (not zero,
//     not equal) stops the step, because someone wrote to it and the step does
//     not know what is right.
//   - It reads every new counter back and stops when one differs from its old
//     value ("each counter has the same value before and after").
//   - It compares the counters with the ledger and counts the rows that agree,
//     the counters that are above the ledger and the ones below it.
//   - The old subjects stay. They are the way back before the system reopens,
//     and the story that cleans up after the switch deletes them after 14 days.
//
// The counters of a project or a user that does not exist any more are not
// copied; the ledger rows of such a project or user are removed by the core, as
// the list says.
//
// CheckCounters is the start check. A counter above its ledger row means that
// the write-behind has not delivered a delta yet. The delta carries numbers
// and would reach the scheduler after the switch, so the switch does not start
// until the scheduler has written it (the same rule as a command that waits
// in a stream). The ledger rounds each delta to 8 decimals, so the comparison
// has a tolerance.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// BudgetCounterRoot is the first part of every counter subject.
const BudgetCounterRoot = "gateway.budget.counter"

// DefaultBudgetTolerance is the difference, in nano-USD, that the comparison with
// the ledger accepts: 0.01 USD. The ledger stores each delta rounded to 8
// decimals, so it is never exactly the counter after many requests.
const DefaultBudgetTolerance int64 = 10_000_000

const nanoPerUSD = 1_000_000_000

// ErrCounterDiverged stops the copy of a counter whose new subject already holds
// another value than the old one.
var ErrCounterDiverged = errors.New("guidswitch: a budget counter with the new name holds another value than the old one")

// ErrCountersAhead stops a start while a counter is above its ledger row.
var ErrCountersAhead = errors.New("guidswitch: budget counters are above the ledger")

// BudgetCounter is one counter of the stream.
type BudgetCounter struct {
	Subject string
	// Total is the running total in nano-USD.
	Total int64
}

// BudgetCounters is the counter stream of the gateway. The command gives one that
// reads NATS with the identity of the gateway; a test gives a fake.
type BudgetCounters interface {
	// List returns every counter of the stream, with its total.
	List(ctx context.Context) ([]BudgetCounter, error)
	// Total returns the total of one subject. found is false for a subject that was
	// never incremented.
	Total(ctx context.Context, subject string) (total int64, found bool, err error)
	// Add adds delta to the counter of subject. eventID is sent as the message id,
	// so the stream drops a repeat of the same event inside its duplicate window.
	Add(ctx context.Context, subject, eventID string, delta int64) error
}

// counterSubject is the parts of a counter subject.
type counterSubject struct {
	scope, scopeID string
	period         int64
	// current is true when scopeID already names a GUID.
	current bool
}

var (
	digitsOnly = regexp.MustCompile(`^[0-9]{1,18}$`)
	userScope  = regexp.MustCompile(`^([0-9]{1,18}):([0-9]{1,18})$`)
	guidScope  = regexp.MustCompile(`^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}):([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
)

func isGUID(text string) bool {
	parsed, err := uuid.Parse(text)
	return err == nil && parsed.String() == strings.ToLower(text)
}

// parseCounterSubject reads a counter subject. It refuses a scope that the
// gateway does not write, and an id that is neither a number nor a GUID, so
// the step never guesses.
func parseCounterSubject(subject string) (counterSubject, error) {
	rest, ok := strings.CutPrefix(subject, BudgetCounterRoot+".")
	if !ok {
		return counterSubject{}, fmt.Errorf("guidswitch: %q is not a budget counter subject", subject)
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 {
		return counterSubject{}, fmt.Errorf("guidswitch: the budget counter subject %q has %d parts after the root, not 3", subject, len(parts))
	}
	period, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return counterSubject{}, fmt.Errorf("guidswitch: the period of the budget counter subject %q is not a number", subject)
	}
	out := counterSubject{scope: parts[0], scopeID: parts[1], period: period}
	switch parts[0] {
	case "project":
		switch {
		case digitsOnly.MatchString(parts[1]):
		case isGUID(parts[1]):
			out.current = true
		default:
			return counterSubject{}, fmt.Errorf("guidswitch: the project id of the budget counter subject %q is neither a number nor a GUID", subject)
		}
	case "user":
		switch {
		case userScope.MatchString(parts[1]):
		case guidScope.MatchString(parts[1]):
			out.current = true
		default:
			return counterSubject{}, fmt.Errorf("guidswitch: the member id of the budget counter subject %q is neither <number>:<number> nor <GUID>:<GUID>", subject)
		}
	default:
		return counterSubject{}, fmt.Errorf("guidswitch: the budget counter subject %q has the scope %q, which this command does not know", subject, parts[0])
	}
	return out, nil
}

func (c counterSubject) subject() string {
	return fmt.Sprintf("%s.%s.%s.%d", BudgetCounterRoot, c.scope, c.scopeID, c.period)
}

// guidScopeID is the scope id of a counter in the form after the switch. A
// member scope needs the GUID of the project and of the user; a counter of a
// project or a user that no longer exists has none and is not copied.
func guidScopeID(scope, scopeID string, projects, users map[int64]string) (string, bool) {
	project, user, hasUser := strings.Cut(scopeID, ":")
	number, err := strconv.ParseInt(project, 10, 64)
	if err != nil {
		return "", false
	}
	guid, ok := projects[number]
	if !ok {
		return "", false
	}
	if scope == "user" && hasUser {
		userNumber, err := strconv.ParseInt(user, 10, 64)
		if err != nil {
			return "", false
		}
		userGUID, ok := users[userNumber]
		if !ok {
			return "", false
		}
		return guid + ":" + userGUID, true
	}
	return guid, true
}

// RewriteBudgetScopeID is the Rules.Text rewriter of
// gateway.llm_budget_accumulators.scope_id. A project row holds the number (the
// core rewrites it as the id of a project), and a member row holds
// "<project number>:<user number>", which becomes "<project GUID>:<user GUID>". A
// number that names no object returns ErrNoObject, and on_deleted of the line
// (remove-row) decides.
func RewriteBudgetScopeID(old string, resolve Resolver) (string, error) {
	project, user, found := strings.Cut(old, ":")
	if !found || !digitsOnly.MatchString(project) || !digitsOnly.MatchString(user) {
		return old, nil
	}
	number, err := strconv.ParseInt(project, 10, 64)
	if err != nil {
		return old, nil
	}
	guid, found, err := resolve(KindProject, number, number)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: project %d", ErrNoObject, number)
	}
	userNumber, err := strconv.ParseInt(user, 10, 64)
	if err != nil {
		return old, nil
	}
	userGUID, found, err := resolve(KindUser, 0, userNumber)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: user %d", ErrNoObject, userNumber)
	}
	return guid + ":" + userGUID, nil
}

/* ── the counters of the new form ──────────────────────────────────────── */

// CounterPurger removes the counter of one subject from the stream. The counters
// of the command give one; a test gives a fake.
type CounterPurger interface {
	// Purge removes the subject. A subject that does not exist is not an error.
	Purge(ctx context.Context, subject string) error
}

// ErrCountersNotPurgeable says that the counter stream cannot remove subjects.
var ErrCountersNotPurgeable = errors.New("guidswitch: the budget counter stream cannot remove subjects")

// PurgeNewFormCounters removes every counter whose id segment is a GUID: the
// counters that CountersStep makes. Only the switch makes them, so a pattern is
// enough and no list is stored that a lost record could leave short. The counters
// of the old form stay. It is the first act of every attempt and a step of the
// return, so an attempt that did not finish leaves nothing that the next attempt
// or the old servers could read as a total. It returns how many it removed. A
// subject that is not a counter subject of this command is left alone. With no
// counter stream (counters is nil) there is nothing to do.
func PurgeNewFormCounters(ctx context.Context, counters BudgetCounters) (int, error) {
	if counters == nil {
		return 0, nil
	}
	purger, ok := counters.(CounterPurger)
	if !ok {
		return 0, ErrCountersNotPurgeable
	}
	all, err := counters.List(ctx)
	if err != nil {
		return 0, fmt.Errorf("guidswitch: read the budget counters: %w", err)
	}
	removed := 0
	for _, c := range all {
		parsed, err := parseCounterSubject(c.Subject)
		if err != nil || !parsed.current {
			continue
		}
		if err := purger.Purge(ctx, c.Subject); err != nil {
			return removed, fmt.Errorf("guidswitch: remove a budget counter of the new form: %w", err)
		}
		removed++
	}
	return removed, nil
}

/* ── comparison with the ledger ────────────────────────────────────────── */

// ledgerRow is a row of gateway.llm_budget_accumulators, with the cost in nano-USD.
type ledgerRow struct {
	scope, scopeID string
	period, nano   int64
}

const ledgerSQL = `
SELECT scope, scope_id, extract(epoch FROM period_start)::bigint, round(accumulated_cost * 1000000000)::bigint
  FROM gateway.llm_budget_accumulators`

func readLedger(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}) ([]ledgerRow, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('gateway.llm_budget_accumulators') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := q.Query(ctx, ledgerSQL)
	if err != nil {
		return nil, fmt.Errorf("read the budget ledger: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ledgerRow, error) {
		var l ledgerRow
		err := r.Scan(&l.scope, &l.scopeID, &l.period, &l.nano)
		return l, err
	})
}

// CounterComparison says how the counters stand against the ledger.
type CounterComparison struct {
	// Agree counts the counters within the tolerance of their ledger row.
	Agree int
	// Ahead lists the subjects whose counter is above the ledger by more than
	// the tolerance (spend that the write-behind has not written yet, or a
	// counter without a ledger row).
	Ahead []string
	// Behind counts the counters below the ledger by more than the tolerance
	// (also the ledger rows that have no counter). The copy keeps the counter as
	// it is; this only reports that the two disagreed before.
	Behind int
}

// compareCounters compares the counters with the ledger rows, by subject.
func compareCounters(counters []BudgetCounter, ledger []ledgerRow, tolerance int64) CounterComparison {
	have := map[string]int64{}
	for _, c := range counters {
		have[c.Subject] = c.Total
	}
	want := map[string]int64{}
	for _, l := range ledger {
		want[counterSubject{scope: l.scope, scopeID: l.scopeID, period: l.period}.subject()] += l.nano
	}
	var out CounterComparison
	for subject, total := range have {
		diff := total - want[subject]
		switch {
		case diff > tolerance:
			out.Ahead = append(out.Ahead, subject)
		case diff < -tolerance:
			out.Behind++
		default:
			out.Agree++
		}
	}
	for subject, nano := range want {
		if _, ok := have[subject]; !ok && nano > tolerance {
			out.Behind++
		}
	}
	slices.Sort(out.Ahead)
	return out
}

// CheckCounters is the start check of the counters: no counter is above its
// ledger row by more than tolerance (0 means DefaultBudgetTolerance). It reads
// only, and it looks at the counters of the old form; a counter that already has
// its new name is left out, because a run that goes on has copied it.
func CheckCounters(ctx context.Context, pool Querier, counters BudgetCounters, tolerance int64) error {
	if counters == nil {
		return nil
	}
	if tolerance <= 0 {
		tolerance = DefaultBudgetTolerance
	}
	all, err := counters.List(ctx)
	if err != nil {
		return fmt.Errorf("guidswitch: read the budget counters: %w", err)
	}
	var old []BudgetCounter
	for _, c := range all {
		parsed, err := parseCounterSubject(c.Subject)
		if err != nil {
			return err
		}
		if !parsed.current {
			old = append(old, c)
		}
	}
	ledger, err := readLedger(ctx, pool)
	if err != nil {
		return err
	}
	cmp := compareCounters(old, ledger, tolerance)
	if len(cmp.Ahead) == 0 {
		return nil
	}
	shown := cmp.Ahead
	if len(shown) > 5 {
		shown = shown[:5]
	}
	return fmt.Errorf("%w: %d counters are above the ledger by more than %.4f USD (the write-behind has not written their spend yet; a counter that has no ledger row, for example in a period that just began, counts as above it too); wait for the scheduler, or raise the tolerance if the difference is known and accepted; first: %s",
		ErrCountersAhead, len(cmp.Ahead), float64(tolerance)/nanoPerUSD, strings.Join(shown, ", "))
}

/* ── the step ──────────────────────────────────────────────────────────── */

// CountersStep copies the budget counters to their new subjects (Options.After).
// Tolerance is the difference to the ledger that the comparison accepts; 0 means
// DefaultBudgetTolerance.
type CountersStep struct {
	Counters  BudgetCounters
	Tolerance int64
}

// Name is the name of the step in the progress record.
func (CountersStep) Name() string { return "budget-counters" }

// Units: one unit. NATS is outside the transaction that records the unit, so a
// kill after the copy and before the commit repeats the unit, which finds every
// counter copied and adds nothing.
func (s CountersStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	if s.Counters == nil {
		return nil, nil
	}
	return []Unit{{Key: "copy", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return s.copy(ctx, tx)
	}}}, nil
}

func (s CountersStep) copy(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	tolerance := s.Tolerance
	if tolerance <= 0 {
		tolerance = DefaultBudgetTolerance
	}
	ids, err := projectGUIDs(ctx, tx)
	if err != nil {
		return nil, err
	}
	users, err := userGUIDs(ctx, tx)
	if err != nil {
		return nil, err
	}
	all, err := s.Counters.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the budget counters: %w", err)
	}
	slices.SortFunc(all, func(a, b BudgetCounter) int { return strings.Compare(a.Subject, b.Subject) })
	var copied, already, dropped, zero int64
	var current []BudgetCounter
	for _, c := range all {
		parsed, err := parseCounterSubject(c.Subject)
		if err != nil {
			return nil, err
		}
		if parsed.current {
			continue
		}
		scopeID, ok := guidScopeID(parsed.scope, parsed.scopeID, ids, users)
		if !ok {
			dropped++
			continue
		}
		next := counterSubject{scope: parsed.scope, scopeID: scopeID, period: parsed.period}.subject()
		have, found, err := s.Counters.Total(ctx, next)
		if err != nil {
			return nil, fmt.Errorf("read a new budget counter: %w", err)
		}
		switch {
		case found && have == c.Total:
			already++
		case found && have != 0:
			return nil, fmt.Errorf("%w: %s holds %d and %s holds %d", ErrCounterDiverged, next, have, c.Subject, c.Total)
		case c.Total == 0:
			zero++
		default:
			// The event id names the old subject and its total, so a repeat of this
			// exact copy inside the duplicate window is dropped by the stream too.
			if err := s.Counters.Add(ctx, next, "guid-switch:"+c.Subject+":"+strconv.FormatInt(c.Total, 10), c.Total); err != nil {
				return nil, fmt.Errorf("copy a budget counter: %w", err)
			}
			copied++
		}
		if c.Total != 0 {
			got, found, err := s.Counters.Total(ctx, next)
			if err != nil {
				return nil, fmt.Errorf("read a new budget counter back: %w", err)
			}
			if !found || got != c.Total {
				return nil, fmt.Errorf("%w: after the copy %s holds %d and %s holds %d", ErrCounterDiverged, next, got, c.Subject, c.Total)
			}
		}
		current = append(current, BudgetCounter{Subject: next, Total: c.Total})
	}
	ledger, err := readLedger(ctx, tx)
	if err != nil {
		return nil, err
	}
	cmp := compareCounters(current, ledger, tolerance)
	return map[string]any{
		"copied": copied, "already copied": already, "zero": zero, "of deleted projects or users, not copied": dropped,
		"agree with the ledger": cmp.Agree, "above the ledger": len(cmp.Ahead), "below the ledger": cmp.Behind,
	}, nil
}
