package rules

// The baseline of a rule with Rule.Baseline (ADR-0058 decision 5,
// derived.authn_spray, story E2.8, issue #2367): the deployment's own mean
// count of distinct members per aligned window over the baseline period,
// the windows that saw no member included.
//
// The history is kept in the counters table itself, in a second group per
// counted group: one row per (member, aligned window), so the distinct
// members of every past window can be counted after the sliding count has
// moved on. Prune deletes history older than MaxWindow, the longest period
// a baseline may read (7 days), so the history needs no table and no
// retention of its own. A deployment with less history than the period
// (a fresh install, or the first week after the upgrade) has a lower mean
// and the floor applies.
//
// The threshold in effect is the larger of the floor (the rule's threshold)
// and the smallest count above Multiple times the baseline. The baseline of
// a group is read once per window and replica and cached: it only moves
// when a window closes.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// countHistorySQL counts the (member, window) rows of a history group seen
// in the baseline period before the current window.
const countHistorySQL = `
SELECT count(*)::bigint FROM elitea_runtime.security_signal_counters
 WHERE rule_id = $1 AND group_key = $2 AND last_seen > $3 AND last_seen < $4`

// baselineCache keeps one baseline per (rule, group) for the window it was
// read in.
type baselineCache struct {
	mu     sync.Mutex
	values map[string]cachedBaseline
}

type cachedBaseline struct {
	start time.Time
	value float64
}

func (c *baselineCache) get(key string, start time.Time) (float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.values[key]
	if !ok || !v.start.Equal(start) {
		return 0, false
	}
	return v.value, true
}

func (c *baselineCache) put(key string, start time.Time, value float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil {
		c.values = map[string]cachedBaseline{}
	}
	c.values[key] = cachedBaseline{start: start, value: value}
}

// historyDigest is the counter group of a group's history.
func historyDigest(keyDigest string) string {
	sum := sha256.Sum256([]byte("elitea.security_signal.rule_baseline.v1\x00" + keyDigest))
	return hex.EncodeToString(sum[:])
}

// baselineThreshold records e's members in the history of its window and
// answers the threshold in effect for the group.
func (ev *Evaluator) baselineThreshold(ctx context.Context, tx pgx.Tx, e securitysignal.Entry, j job, now, start time.Time) (int, error) {
	history := historyDigest(j.keyDigest)
	window := strconv.FormatInt(start.Unix(), 10)
	for _, member := range j.members {
		if _, err := tx.Exec(ctx, upsertCounterSQL, j.rule.ID, history, memberID(member+"@"+window), e.ProjectID, now,
			e.EventID, j.window.Microseconds(), serverOrigin(e)); err != nil {
			return 0, fmt.Errorf("security signal rule baseline history: %w", err)
		}
	}
	key := j.rule.ID + "\x00" + j.keyDigest
	base, ok := ev.baselines.get(key, start)
	if !ok {
		period := j.rule.Baseline.Period
		var rows int64
		if err := tx.QueryRow(ctx, countHistorySQL, j.rule.ID, history, now.Add(-period), start).Scan(&rows); err != nil {
			return 0, fmt.Errorf("security signal rule baseline: %w", err)
		}
		base = float64(rows) / (float64(period) / float64(j.window))
		ev.baselines.put(key, start, base)
	}
	return ThresholdOverBaseline(j.threshold, j.settings.Multiple, base), nil
}

// ThresholdOverBaseline is the threshold of a baseline rule: the smallest
// count above multiple times the baseline, and never less than floor.
func ThresholdOverBaseline(floor int, multiple, baseline float64) int {
	above := int(min(math.Floor(multiple*baseline), MaxThreshold)) + 1
	return max(floor, above)
}
