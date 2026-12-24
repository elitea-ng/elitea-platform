package rules

// Where the evaluator keeps its counts (ADR-0058 E5.15, issue 2417): the
// grouping and counting logic (jobs, count, the baseline, derivedOf) runs
// over a counterStore. A live ingest counts in the Postgres tables every
// replica shares (pgCounters, over the ingest transaction); a dry run
// replays stored signals through the same code with an in-memory copy of
// those tables (memCounters) that it throws away, so it writes nothing.
//
// memCounters mirrors the statements of store.go and baseline.go row for
// row: a change to one of them changes the other, and
// counters_agree_test.go replays one fixture through both paths.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// memberRow is one member of a group as upsertCounterSQL records it.
type memberRow struct {
	ruleID, group, member string
	projectID             objectids.ProjectID
	at                    time.Time
	eventID               string
	window                time.Duration
	server                bool
}

// groupQuery is countGroupSQL's arguments.
type groupQuery struct {
	ruleID, keyDigest, fireID string
	since, now, start         time.Time
}

// fireClaim is insertFireSQL's arguments.
type fireClaim struct {
	ruleID, fireID string
	start, at      time.Time
	eventID        string
	count          groupCount
}

// counterStore is the state of the rule counters.
type counterStore interface {
	// lock serialises the replicas on one (rule, fire group).
	lock(ctx context.Context, ruleID, fireID string) error
	// record upserts one member of a group.
	record(ctx context.Context, m memberRow) error
	// countGroup answers whether the fire group fired in the window, and
	// otherwise the group's count inside it.
	countGroup(ctx context.Context, q groupQuery) (bool, groupCount, error)
	// claimFire claims the (rule, fire group, window start); false when it
	// was already claimed.
	claimFire(ctx context.Context, f fireClaim) (bool, error)
	// countHistory counts a baseline history group's rows seen in
	// (from, before).
	countHistory(ctx context.Context, ruleID, group string, from, before time.Time) (int64, error)
}

// nullableProject is the project of a counter row: the platform (the zero id)
// is NULL, as the switch stores it.
func nullableProject(id objectids.ProjectID) *objectids.ProjectID {
	if id.IsZero() {
		return nil
	}
	return &id
}

// pgCounters is the counters in Postgres, in the ingest transaction.
type pgCounters struct{ tx pgx.Tx }

func (p pgCounters) lock(ctx context.Context, ruleID, fireID string) error {
	return lockGroup(ctx, p.tx, ruleID, fireID)
}

func (p pgCounters) record(ctx context.Context, m memberRow) error {
	if _, err := p.tx.Exec(ctx, upsertCounterSQL, m.ruleID, m.group, m.member, nullableProject(m.projectID), m.at, m.eventID,
		m.window.Microseconds(), m.server); err != nil {
		return fmt.Errorf("security signal rule counter: %w", err)
	}
	return nil
}

func (p pgCounters) countGroup(ctx context.Context, q groupQuery) (bool, groupCount, error) {
	var (
		c           groupCount
		fired       bool
		first, last *time.Time
		project     *objectids.ProjectID
	)
	if err := p.tx.QueryRow(ctx, countGroupSQL, q.ruleID, q.keyDigest, q.fireID, q.since, q.now, q.start).
		Scan(&fired, &c.members, &c.projects, &project, &first, &last, &c.contributing, &c.serverMembers); err != nil {
		return false, groupCount{}, fmt.Errorf("security signal rule count: %w", err)
	}
	if project != nil {
		c.projectID = *project
	}
	if first != nil {
		c.firstSeen = *first
	}
	if last != nil {
		c.lastSeen = *last
	}
	return fired, c, nil
}

func (p pgCounters) claimFire(ctx context.Context, f fireClaim) (bool, error) {
	var one int
	err := p.tx.QueryRow(ctx, insertFireSQL, f.ruleID, f.fireID, f.start, f.at, f.count.members, f.eventID,
		f.count.contributing, f.count.serverMembers, max(f.count.threshold, 1)).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("security signal rule fire: %w", err)
	}
	return true, nil
}

func (p pgCounters) countHistory(ctx context.Context, ruleID, group string, from, before time.Time) (int64, error) {
	var rows int64
	if err := p.tx.QueryRow(ctx, countHistorySQL, ruleID, group, from, before).Scan(&rows); err != nil {
		return 0, fmt.Errorf("security signal rule baseline: %w", err)
	}
	return rows, nil
}

// memCounter is one row of elitea_runtime.security_signal_counters.
type memCounter struct {
	projectID           objectids.ProjectID
	firstSeen, lastSeen time.Time
	eventID             string
	server              bool
}

// groupKey is one (rule, group): the counters are indexed by it, so a
// count reads its own group's members and fires, never the whole store.
type groupKey struct{ ruleID, group string }

// memCounters is the counters in memory, for a dry run. Not safe for
// concurrent use: one replay owns it.
type memCounters struct {
	// counters is each group's members.
	counters map[groupKey]map[string]*memCounter
	// fires is each claimed fire group's window starts with their fired_at.
	fires map[groupKey]map[time.Time]time.Time
}

func newMemCounters() *memCounters {
	return &memCounters{counters: map[groupKey]map[string]*memCounter{}, fires: map[groupKey]map[time.Time]time.Time{}}
}

func (*memCounters) lock(context.Context, string, string) error { return nil }

// record is upsertCounterSQL.
func (m *memCounters) record(_ context.Context, r memberRow) error {
	g := groupKey{r.ruleID, r.group}
	members := m.counters[g]
	if members == nil {
		members = map[string]*memCounter{}
		m.counters[g] = members
	}
	c, ok := members[r.member]
	if !ok {
		members[r.member] = &memCounter{projectID: r.projectID, firstSeen: r.at, lastSeen: r.at, eventID: r.eventID, server: r.server}
		return nil
	}
	if !c.lastSeen.After(r.at.Add(-r.window)) {
		// A whole quiet window: a new streak.
		c.firstSeen, c.server = r.at, r.server
	} else {
		c.server = c.server && r.server
	}
	if !r.at.Before(c.lastSeen) {
		c.projectID, c.eventID = r.projectID, r.eventID
	}
	if r.at.After(c.lastSeen) {
		c.lastSeen = r.at
	}
	return nil
}

type memMember struct {
	member string
	row    memCounter
}

// countGroup is countGroupSQL.
func (m *memCounters) countGroup(_ context.Context, q groupQuery) (bool, groupCount, error) {
	var lastFire *time.Time
	for start, at := range m.fires[groupKey{q.ruleID, q.fireID}] {
		if start.Equal(q.start) {
			return true, groupCount{}, nil
		}
		if lastFire == nil || at.After(*lastFire) {
			at := at
			lastFire = &at
		}
	}
	var members []memMember
	for member, c := range m.counters[groupKey{q.ruleID, q.keyDigest}] {
		if !c.lastSeen.After(q.since) || c.lastSeen.After(q.now) {
			continue
		}
		if lastFire != nil && !c.firstSeen.After(*lastFire) {
			continue
		}
		members = append(members, memMember{member: member, row: *c})
	}
	var c groupCount
	if len(members) == 0 {
		return false, c, nil
	}
	// The contributing order: the newest first, then by member.
	slices.SortFunc(members, func(a, b memMember) int {
		if n := b.row.lastSeen.Compare(a.row.lastSeen); n != 0 {
			return n
		}
		return cmp.Compare(a.member, b.member)
	})
	projects := map[objectids.ProjectID]bool{}
	c.members = len(members)
	c.projectID = members[0].row.projectID
	c.firstSeen, c.lastSeen = members[0].row.firstSeen, members[0].row.lastSeen
	for _, mm := range members {
		projects[mm.row.projectID] = true
		if mm.row.projectID.Compare(c.projectID) < 0 {
			c.projectID = mm.row.projectID
		}
		if mm.row.firstSeen.Before(c.firstSeen) {
			c.firstSeen = mm.row.firstSeen
		}
		if mm.row.lastSeen.After(c.lastSeen) {
			c.lastSeen = mm.row.lastSeen
		}
		if mm.row.server {
			c.serverMembers++
		}
		if len(c.contributing) < 20 {
			c.contributing = append(c.contributing, mm.row.eventID)
		}
	}
	c.projects = len(projects)
	if c.firstSeen.Before(q.since) {
		c.firstSeen = q.since
	}
	return false, c, nil
}

// claimFire is insertFireSQL.
func (m *memCounters) claimFire(_ context.Context, f fireClaim) (bool, error) {
	g := groupKey{f.ruleID, f.fireID}
	starts := m.fires[g]
	if starts == nil {
		starts = map[time.Time]time.Time{}
		m.fires[g] = starts
	}
	for start := range starts {
		if start.Equal(f.start) {
			return false, nil
		}
	}
	starts[f.start] = f.at
	return true, nil
}

// countHistory is countHistorySQL.
func (m *memCounters) countHistory(_ context.Context, ruleID, group string, from, before time.Time) (int64, error) {
	var n int64
	for _, c := range m.counters[groupKey{ruleID, group}] {
		if c.lastSeen.After(from) && c.lastSeen.Before(before) {
			n++
		}
	}
	return n, nil
}
