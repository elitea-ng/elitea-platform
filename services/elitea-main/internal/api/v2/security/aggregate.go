package security

// The overview's aggregates (ADR-0058 decision 9, story E5.2b, issue 2668):
//
//	GET /api/v2/console/security_signals/aggregates
//	    every project and the platform partition (or the project_id filter);
//	    central security.signals.view
//	GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}/aggregates
//	    the path project only; security.signals.project.view
//
// Counts over a bounded time range: signals over time by category and
// severity (the bucket width from an allow-list), the top projects, agents
// and sources, and the open high-severity signals. The answer holds counts
// and ids of projects and agents, never a subject: no query here joins the
// surrogate table. The false-positive exclusion is E5.5a's (issue 2407): it
// edits the queries in aggregate_store.go.

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The aggregate route patterns, relative to their groups.
const (
	AdminAggregatePath   = "/security_signals/aggregates"
	ProjectAggregatePath = "/security_signals/prompt_lib/{projectID}/aggregates"
)

// Time range bounds of an aggregate: the ledger is pruned by epoch, and the
// scan is bounded by the range.
const (
	DefaultAggregateRange = 24 * time.Hour
	MaxAggregateRange     = 90 * 24 * time.Hour
	// TopN is how many projects, agents and sources a top list holds.
	TopN = 10
)

// DefaultBucket is the bucket width when none, or an unknown one, is named.
const DefaultBucket = "1h"

// buckets is the allow-list of bucket widths. A value not listed falls back
// to DefaultBucket: the width only shapes the series, so a stale client's
// value is not worth a refusal.
var buckets = map[string]time.Duration{
	"15m": 15 * time.Minute,
	"1h":  time.Hour,
	"6h":  6 * time.Hour,
	"1d":  24 * time.Hour,
}

// AggregateQuery is one aggregate read. ProjectID is the partition the
// handler derives from the surface: the path project, or the central
// project_id filter (nil: every partition, the platform's included).
type AggregateQuery struct {
	// NoMatch: the project filter is not a GUID; it answers like an unknown
	// GUID, with nothing counted, and the store is not asked.
	NoMatch   bool
	ProjectID *objectids.ProjectID
	// IncludePlatform: see Query.IncludePlatform.
	IncludePlatform bool
	Since, Until    time.Time
	Bucket          time.Duration
	TopN            int
}

// Aggregator reads the aggregates. *PostgresStore implements it.
type Aggregator interface {
	Aggregate(ctx context.Context, q AggregateQuery) (AggregateCounts, error)
}

// AggregateCounts is what the store counted.
type AggregateCounts struct {
	Series           []SeriesPoint
	TopProjects      []ProjectCount
	TopAgents        []AgentCount
	TopSources       []SourceCount
	OpenHighSeverity int64
}

// Aggregates is the wire shape (v2.yaml SecuritySignalAggregates).
type Aggregates struct {
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Bucket string    `json:"bucket"`
	// Series holds one point per bucket, category and severity that has a
	// signal; an empty bucket has no point.
	Series      []SeriesPoint  `json:"series"`
	TopProjects []ProjectCount `json:"top_projects"`
	TopAgents   []AgentCount   `json:"top_agents"`
	TopSources  []SourceCount  `json:"top_sources"`
	// OpenHighSeverity counts the high and critical signals of the range
	// that are not reviewed (every one until the triage state of E5.5a).
	OpenHighSeverity int64 `json:"open_high_severity"`
}

// SeriesPoint is the count of one bucket, category and severity.
type SeriesPoint struct {
	BucketStart time.Time `json:"bucket_start"`
	Category    string    `json:"category"`
	Severity    string    `json:"severity"`
	Count       int64     `json:"count"`
}

// ProjectCount is one row of the top projects; a null project_id is the
// platform partition (the contract never sends the nil GUID out).
type ProjectCount struct {
	ProjectID *objectids.ProjectID `json:"project_id"`
	Count     int64                `json:"count"`
}

// AgentCount is one row of the top agents (the agent's application id, as
// the target or as the actor).
type AgentCount struct {
	AgentID objectids.ApplicationID `json:"agent_id"`
	Count   int64                   `json:"count"`
}

// SourceCount is one row of the top sources: the component of the detector
// that raised the signal, or the origin of a signal with no detector
// (server, client, client_attested).
type SourceCount struct {
	Source string `json:"source"`
	Count  int64  `json:"count"`
}

// AdminAggregate counts every partition, or the project_id filter's.
func (h *Handler) AdminAggregate(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	q, bucket, ok := parseAggregateQuery(w, r, time.Now().UTC(), true)
	if !ok {
		return
	}
	h.aggregate(w, r, q, bucket)
}

// ProjectAggregate counts the path project's partition only.
func (h *Handler) ProjectAggregate(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w) {
		return
	}
	projectID, ok := pathProject(w, r)
	if !ok {
		return
	}
	q, bucket, ok := parseAggregateQuery(w, r, time.Now().UTC(), false)
	if !ok {
		return
	}
	q.ProjectID = &projectID
	h.aggregate(w, r, q, bucket)
}

func (h *Handler) aggregate(w http.ResponseWriter, r *http.Request, q AggregateQuery, bucket string) {
	aggregator, ok := h.store.(Aggregator)
	if !ok {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	var counts AggregateCounts
	var err error
	if !q.NoMatch {
		counts, err = aggregator.Aggregate(r.Context(), q)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal aggregate failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not count the security signals")
		return
	}
	writeJSON(w, http.StatusOK, Aggregates{
		Since: q.Since, Until: q.Until, Bucket: bucket,
		Series:           orEmpty(counts.Series),
		TopProjects:      orEmpty(counts.TopProjects),
		TopAgents:        orEmpty(counts.TopAgents),
		TopSources:       orEmpty(counts.TopSources),
		OpenHighSeverity: counts.OpenHighSeverity,
	})
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// parseAggregateQuery reads since, until, bucket and (central only)
// project_id. The range defaults to the DefaultAggregateRange before now
// (or before until) and may not exceed MaxAggregateRange.
func parseAggregateQuery(w http.ResponseWriter, r *http.Request, now time.Time, central bool) (AggregateQuery, string, bool) {
	values := r.URL.Query()
	fail := func(message string) (AggregateQuery, string, bool) {
		apierr.WriteStatus(w, http.StatusBadRequest, message)
		return AggregateQuery{}, "", false
	}
	q := AggregateQuery{TopN: TopN}
	if raw := values.Get("project_id"); raw != "" {
		if !central {
			return fail("project_id is not a filter of a project's signals")
		}
		if id, err := objectids.ParseProjectID(raw); err != nil {
			q.NoMatch = true
		} else {
			q.ProjectID = &id
		}
	}
	if raw := values.Get("include_platform"); raw != "" {
		if !central {
			return fail("include_platform is not a filter of a project's signals")
		}
		include, err := strconv.ParseBool(raw)
		if err != nil {
			return fail("include_platform must be true or false")
		}
		q.IncludePlatform = include
		// An id that is no GUID matches no project, but the platform it is asked with still answers.
		if include {
			q.NoMatch = false
		}
	}
	var since, until *time.Time
	for name, target := range map[string]**time.Time{"since": &since, "until": &until} {
		if raw := values.Get(name); raw != "" {
			at, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return fail(name + " must be an RFC 3339 time")
			}
			at = at.UTC()
			*target = &at
		}
	}
	switch {
	case since == nil && until == nil:
		q.Until = now
		q.Since = now.Add(-DefaultAggregateRange)
	case since == nil:
		q.Until = *until
		q.Since = until.Add(-DefaultAggregateRange)
	case until == nil:
		q.Since = *since
		q.Until = now
		if !q.Until.After(q.Since) {
			return fail("since must be before now")
		}
	default:
		q.Since, q.Until = *since, *until
	}
	if !q.Until.After(q.Since) {
		return fail("until must be after since")
	}
	if q.Until.Sub(q.Since) > MaxAggregateRange {
		return fail("the time range may not exceed 90 days")
	}
	bucket := values.Get("bucket")
	width, ok := buckets[bucket]
	if !ok {
		bucket, width = DefaultBucket, buckets[DefaultBucket]
	}
	q.Bucket = width
	return q, bucket, true
}
