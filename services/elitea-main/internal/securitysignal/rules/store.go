package rules

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// derivedNamespace makes a derived signal's event id from the rule, the fire
// group and the window start (UUIDv5), so a retry stores it once.
var derivedNamespace = uuid.MustParse("3b8f6c2e-71d4-5a09-8e2f-6d1c4a9b0e57")

// lockGroupSQL serialises the replicas on one (rule, fire group) until the
// transaction ends. The two text values are hashed to the 64-bit advisory
// lock key.
const lockGroupSQL = `SELECT pg_advisory_xact_lock(hashtextextended('elitea.security_signal_rule:' || $1 || ':' || $2, 0))`

func lockGroup(ctx context.Context, tx pgx.Tx, ruleID, fireID string) error {
	if _, err := tx.Exec(ctx, lockGroupSQL, ruleID, fireID); err != nil {
		return fmt.Errorf("lock security signal rule group: %w", err)
	}
	return nil
}

// upsertCounterSQL records one member of a group. first_seen is the start
// of the member's current streak: a member quiet for a whole window ($7
// microseconds) starts a new streak when it comes back, so a fire's
// consumption (members whose streak began before it) lets go of it.
// last_seen, the project and the newest event move forward.
//
// server_origin ($8) is whether the signal had origin server; a member is
// server-origin only while every signal of its current streak was (the
// response engine's recount, E5.14a #2416).
const upsertCounterSQL = `
INSERT INTO elitea_runtime.security_signal_counters AS c
    (rule_id, group_key, member_id, project_id, first_seen, last_seen, event_id, server_origin)
VALUES ($1, $2, $3, $4, $5, $5, $6::text::uuid, $8)
ON CONFLICT (rule_id, group_key, member_id) DO UPDATE SET
    first_seen = CASE WHEN c.last_seen <= EXCLUDED.last_seen - $7::bigint * interval '1 microsecond'
                      THEN EXCLUDED.first_seen ELSE c.first_seen END,
    server_origin = CASE WHEN c.last_seen <= EXCLUDED.last_seen - $7::bigint * interval '1 microsecond'
                         THEN EXCLUDED.server_origin ELSE c.server_origin AND EXCLUDED.server_origin END,
    last_seen  = GREATEST(c.last_seen, EXCLUDED.last_seen),
    project_id = CASE WHEN EXCLUDED.last_seen >= c.last_seen THEN EXCLUDED.project_id ELSE c.project_id END,
    event_id   = CASE WHEN EXCLUDED.last_seen >= c.last_seen THEN EXCLUDED.event_id ELSE c.event_id END`

// countGroupSQL says whether the fire group already fired in this window
// ($6), and otherwise counts the members of the group seen inside the
// window (since, now] whose streak began after the newest fire of the fire
// group: a fire consumes its members by identity, so runs that keep
// signalling after a fire never fire it again. It lists the newest 20
// contributing event ids (the folded limit of coalescing), and how many of
// the members are server-origin.
const countGroupSQL = `
WITH last_fire AS (
    SELECT max(fired_at) AS at,
           bool_or(window_start = $6) AS fired_in_window
      FROM elitea_runtime.security_signal_rule_fires
     WHERE rule_id = $1 AND group_key = $3
), members AS (
    SELECT c.member_id, c.project_id, c.first_seen, c.last_seen, c.event_id, c.server_origin
      FROM elitea_runtime.security_signal_counters c, last_fire f
     WHERE NOT COALESCE(f.fired_in_window, false)
       AND c.rule_id = $1 AND c.group_key = $2
       AND c.last_seen > $4 AND c.last_seen <= $5
       AND (f.at IS NULL OR c.first_seen > f.at)
)
SELECT COALESCE((SELECT fired_in_window FROM last_fire), false),
       count(*)::int,
       count(DISTINCT COALESCE(project_id::text, ''))::int,
       (array_agg(project_id ORDER BY project_id) FILTER (WHERE project_id IS NOT NULL))[1],
       GREATEST(min(first_seen), $4),
       max(last_seen),
       COALESCE((array_agg(event_id::text ORDER BY last_seen DESC, member_id))[1:20], '{}'),
       (count(*) FILTER (WHERE server_origin))::int
  FROM members`

// insertFireSQL claims the (rule, fire group, window start): exactly one
// transaction writes the derived signal of a group's window.
const insertFireSQL = `
INSERT INTO elitea_runtime.security_signal_rule_fires
    (rule_id, group_key, window_start, fired_at, member_count, derived_event_id, contributing_event_ids,
     server_member_count, threshold)
VALUES ($1, $2, $3, $4, $5, $6::text::uuid, $7::text[]::uuid[], $8, $9)
ON CONFLICT (rule_id, group_key, window_start) DO NOTHING
RETURNING 1`

// derivedEventID is the event id of a group's derived signal in a window.
func derivedEventID(ruleID, fireID string, start time.Time) string {
	return uuid.NewSHA1(derivedNamespace, []byte(ruleID+"\x00"+fireID+"\x00"+strconv.FormatInt(start.UnixNano(), 10))).String()
}

// groupCount is the state of a group inside its window.
type groupCount struct {
	members, projects int
	// serverMembers are the members whose signals all had origin server.
	serverMembers       int
	threshold           int
	projectID           objectids.ProjectID
	firstSeen, lastSeen time.Time
	contributing        []string
}

// firing is one claimed fire of a group: what the live path hands its
// writer as a derived signal and a dry run lists.
type firing struct {
	job     job
	count   groupCount
	eventID string
	at      time.Time
	start   time.Time
}

// count records e's member of one group in store and claims the group's
// fire when it reaches its threshold; nil when it does not fire. Once the
// fire group fired in the current window, a further signal only records its
// member. cache keeps the baselines of the store's history.
func (ev *Evaluator) count(ctx context.Context, store counterStore, cache *baselineCache, e securitysignal.Entry, j job, now time.Time) (*firing, error) {
	for _, member := range j.members {
		if err := store.record(ctx, memberRow{ruleID: j.rule.ID, group: j.keyDigest, member: member,
			projectID: e.ProjectID, at: now, eventID: e.EventID, window: j.window, server: serverOrigin(e)}); err != nil {
			return nil, err
		}
	}
	start := securitysignal.WindowStart(now, j.window)
	threshold := j.threshold
	if j.rule.Baseline != nil {
		var err error
		if threshold, err = baselineThreshold(ctx, store, cache, e, j, now, start); err != nil {
			return nil, err
		}
	}
	fired, c, err := store.countGroup(ctx, groupQuery{ruleID: j.rule.ID, keyDigest: j.keyDigest, fireID: j.fireID,
		since: now.Add(-j.window), now: now, start: start})
	if err != nil {
		return nil, err
	}
	if fired || c.members == 0 || c.members < threshold {
		return nil, nil
	}
	c.threshold = threshold
	eventID := derivedEventID(j.rule.ID, j.fireID, start)
	claimed, err := store.claimFire(ctx, fireClaim{ruleID: j.rule.ID, fireID: j.fireID, start: start, at: now,
		eventID: eventID, count: c})
	if err != nil || !claimed {
		// Not claimed: the group already fired in this window (another
		// rule group of the same fire group, in this transaction).
		return nil, err
	}
	return &firing{job: j, count: c, eventID: eventID, at: now, start: start}, nil
}

// serverOrigin is whether a signal had origin server (a stored entry
// always names its origin; an empty one is a server fact).
func serverOrigin(e securitysignal.Entry) bool {
	return e.Signal.Origin == "" || e.Signal.Origin == securitysignal.OriginServer
}

// releaseFireSQL gives up a fire claim whose derived signal could not be
// written, so a later signal of the group fires again.
const releaseFireSQL = `
DELETE FROM elitea_runtime.security_signal_rule_fires
 WHERE rule_id = $1 AND group_key = $2 AND window_start = $3 AND derived_event_id = $4::text::uuid`

// write hands the derived signal of a claimed fire to w. The ingester
// writes it once it holds the partition heads; if it cannot, Release gives
// the claim up and the raw signal is still stored.
func (ev *Evaluator) write(ctx context.Context, tx pgx.Tx, w securitysignal.DerivedWriter, f firing) error {
	j := f.job
	d := derivedOf(j, f.count, f.eventID, f.at)
	release := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, releaseFireSQL, j.rule.ID, j.fireID, f.start, f.eventID)
		return err
	}
	d.Release = release
	if _, _, werr := w.WriteDerived(ctx, tx, d); werr != nil {
		// A writer that writes at once (not the ingester's queue).
		ev.logger.WarnContext(ctx, "security signal rule fired but its derived signal was not written",
			"rule", j.rule.ID, "event_id", f.eventID, "error", werr)
		return release(ctx, tx)
	}
	return nil
}

// derivedOf is the derived signal of one fire: the group's subject, target
// and provenance (never a person it was not grouped by), the project of the
// members or the platform partition when they span projects, the count and
// the contributing event ids.
func derivedOf(j job, c groupCount, eventID string, now time.Time) securitysignal.Derived {
	k := j.group.Key
	d := securitysignal.Derived{
		EventID: eventID, Time: now, Type: j.rule.ID,
		SubjectType: k.subjectType, Subject: k.subject, SubjectAffected: k.affected,
		Count: int64(c.members), FirstSeen: c.firstSeen, LastSeen: c.lastSeen,
		Contributing: c.contributing,
		Labels:       []string{"rule:" + j.rule.ID, "group:" + k.Kinds()},
	}
	if j.group.Half != "" {
		d.Labels = append(d.Labels, "half:"+j.group.Half)
	}
	if j.rule.NotifyOnly {
		// The stored signal says so too: a response binding (E5.14) and a
		// sink read it from the row, not from this process's rule set.
		d.Labels = append(d.Labels, NotifyOnlyLabel)
	}
	if c.projects == 1 && c.projectID.Valid() {
		d.ProjectID = c.projectID
	} else {
		d.SpansProjects = c.projects > 1
	}
	if k.target != nil {
		t := *k.target
		d.Target = &t
	}
	if k.provenance != nil {
		p := *k.provenance
		d.Provenance = &p
	}
	if k.run != "" {
		// A group of one run names it, so the console links the run.
		d.ExecutionID = k.run
	}
	return d
}

// Execer is what Prune writes through: a pool, a connection or a
// transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

const (
	pruneCountersSQL = `DELETE FROM elitea_runtime.security_signal_counters WHERE last_seen < $1`
	pruneFiresSQL    = `DELETE FROM elitea_runtime.security_signal_rule_fires WHERE fired_at < $1`
)

// Prune deletes counter rows and fires older than the longest rule window
// (MaxWindow before now): no window can count them any more, and a fire that
// old consumes no member a window still holds. The window sweeper (E0.5b,
// #2629) calls it. It returns the rows deleted from each table.
func Prune(ctx context.Context, db Execer, now time.Time) (counters, fires int64, err error) {
	cutoff := now.UTC().Add(-MaxWindow)
	tag, err := db.Exec(ctx, pruneCountersSQL, cutoff)
	if err != nil {
		return 0, 0, fmt.Errorf("prune security signal rule counters: %w", err)
	}
	counters = tag.RowsAffected()
	tag, err = db.Exec(ctx, pruneFiresSQL, cutoff)
	if err != nil {
		return counters, 0, fmt.Errorf("prune security signal rule fires: %w", err)
	}
	return counters, tag.RowsAffected(), nil
}
