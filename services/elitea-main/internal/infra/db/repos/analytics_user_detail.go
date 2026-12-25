package repos

// The Users tab's detail screen: one person's activity in one project over the
// window (ADR-0058 E10.6, issue 2478). It replaces a stub that answered empty
// lists, which the screen drew as "no activity" for a person with hundreds of
// model calls.
//
// # What each figure reads, and the index it uses
//
//   - daily model calls: gateway.llm_request_logs, the Users tab's own row set
//     (completed inference calls, unattended runs left out), filtered to the
//     person. Served by idx_llm_request_logs_project_time (project_id,
//     occurred_at DESC): an index range scan of the project's window, with the
//     person as a filter. The window is the one dateWindow resolved and
//     clamped, so the scan is bounded. No index on user_id is added: an index
//     build on that table is a tested hazard (execution_trigger_origin's
//     integration test).
//   - tools and daily tool calls: elitea_runtime.tool_call_records by
//     actor_user_id, served by tool_call_records_project_started_idx
//     (project_id, started_at DESC) the same way. An agent turn's inner tool
//     call has no actor (0119 leaves it NULL), so this is the tools the person
//     ran themselves; the docs say so.
//   - agents: the Agents tab's statement, limited to the person's calls.
//   - entity_name: the identity table, read the guarded way userIdentities
//     reads it.
//
// # A dimension that is not recorded says so
//
// Tools and agents carry the availability rule of their own tabs: a window the
// producer did not cover is reported unavailable, never as an empty list, and
// the handler then omits the list key.

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// actorOnLog is the person predicate for a statement that reads the request
// log as `l` and binds the person as $5; empty when actor is zero.
func actorOnLog(actor objectids.UserID) string {
	if actor.IsZero() {
		return ""
	}
	return `
      AND l.user_id = $5`
}

// actorOnTool is actorOnLog for tool_call_records read as `r`.
func actorOnTool(actor objectids.UserID) string {
	if actor.IsZero() {
		return ""
	}
	return `
  AND r.actor_user_id = $5`
}

// actorArgs appends the person as the fifth argument when there is one, so
// the argument list matches the predicate actorOnLog/actorOnTool wrote.
func actorArgs(actor objectids.UserID, id objectids.ProjectID, from, to time.Time, limit int) []any {
	args := []any{id, from, to, limit}
	if !actor.IsZero() {
		args = append(args, actor)
	}
	return args
}

// GetUserDetail answers the Users tab's detail for one person. userID must be
// positive; the handler refuses anything else before calling.
func (r *AnalyticsRepo) GetUserDetail(ctx context.Context, params analytics.QueryParams, userID objectids.UserID) (analytics.UserDetail, error) {
	id, err := projectID(params)
	if err != nil {
		return analytics.UserDetail{}, err
	}
	if !userID.Valid() {
		return analytics.UserDetail{}, analytics.BadIDError("user", userID.String())
	}

	ctx, cancel := context.WithTimeout(ctx, analyticsReadTimeout)
	defer cancel()

	// One snapshot: the daily series and the lists are views of tables both
	// producers commit into continuously.
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return analytics.UserDetail{}, fmt.Errorf("analytics: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	origins, err := readOriginSources(ctx, tx)
	if err != nil {
		return analytics.UserDetail{}, err
	}
	llm, err := userDailyCalls(ctx, tx, id, params, userID, humanCallFilter(origins))
	if err != nil {
		return analytics.UserDetail{}, err
	}

	detail := analytics.UserDetail{}
	toolDays, err := userTools(ctx, tx, id, params, userID, &detail)
	if err != nil {
		return analytics.UserDetail{}, err
	}
	if detail.Agents, err = userAgents(ctx, tx, id, params, userID, humanCallFilter(origins)); err != nil {
		return analytics.UserDetail{}, err
	}
	detail.Daily = mergeUserDays(llm, toolDays, detail.Tools.Available)

	// The name is published only for a person this project knows: one with
	// activity here in the window, or a member. Any other id would turn the
	// route into a lookup of every account's name or email.
	known := len(llm) > 0 || len(toolDays) > 0 || len(detail.Agents.Agents) > 0
	if !known {
		if known, err = projectMember(ctx, tx, id, userID); err != nil {
			return analytics.UserDetail{}, err
		}
	}
	if known {
		if detail.EntityName, err = userEntityName(ctx, tx, userID); err != nil {
			return analytics.UserDetail{}, err
		}
	}
	return detail, nil
}

// projectMember reports whether userID holds a role in the project
// (public.auth_core__project_user_role, the table projectAdoption reads).
// Probed first like userIdentities: the table belongs to another corpus.
func projectMember(ctx context.Context, q analyticsQuerier, id objectids.ProjectID, userID objectids.UserID) (bool, error) {
	present, err := checkRelations(ctx, q, "public.auth_core__project_user_role")
	if err != nil || !present {
		return false, err
	}
	var member bool
	if err := q.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM public.auth_core__project_user_role
    WHERE project_id = $1 AND user_id = $2
)`, id, userID).Scan(&member); err != nil {
		return false, fmt.Errorf("analytics: project member probe: %w", err)
	}
	return member, nil
}

// userDailyCalls counts the person's completed model calls per UTC day.
func userDailyCalls(ctx context.Context, q analyticsQuerier, id objectids.ProjectID, params analytics.QueryParams, userID objectids.UserID, human string) (map[string]int64, error) {
	query := `
SELECT to_char(date_trunc('day', occurred_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD'),
       count(*)::bigint
FROM gateway.llm_request_logs AS l` + completedCallWindow + `
  AND user_id = $4` + human + `
GROUP BY 1`
	rows, err := q.Query(ctx, query, id, params.From, params.To, userID)
	if err != nil {
		if missingRelation(err) {
			return nil, analytics.NoSourceError("user activity",
				"gateway.llm_request_logs is absent — shared migration 0099 has not run on this database")
		}
		return nil, fmt.Errorf("analytics: user daily calls: %w", err)
	}
	return scanDayCounts(rows, "user daily calls")
}

// scanDayCounts reads (day, count) rows into a map.
func scanDayCounts(rows pgx.Rows, what string) (map[string]int64, error) {
	defer rows.Close()
	days := map[string]int64{}
	for rows.Next() {
		var (
			day   string
			count int64
		)
		if err := rows.Scan(&day, &count); err != nil {
			return nil, fmt.Errorf("analytics: %s scan: %w", what, err)
		}
		days[day] = count
	}
	return days, rows.Err()
}

// userEntityName is the person's name, else their email, else "" when the
// identity table is absent (a decoration, never a reason to fail the read).
func userEntityName(ctx context.Context, q analyticsQuerier, userID objectids.UserID) (string, error) {
	identities, err := userIdentities(ctx, q, []objectids.UserID{userID})
	if err != nil {
		return "", err
	}
	identity := identities[userID.String()]
	if identity.name != "" {
		return identity.name, nil
	}
	return identity.email, nil
}

// userTools fills detail.Tools with the person's tool calls and answers the
// per-day counts. The availability rule is GetToolAnalytics': an absent table
// or a window that closed before 0119 ran is "not recorded".
func userTools(ctx context.Context, q analyticsQuerier, id objectids.ProjectID, params analytics.QueryParams, userID objectids.UserID, detail *analytics.UserDetail) (map[string]int64, error) {
	present, err := checkRelations(ctx, q, "elitea_runtime.tool_call_records")
	if err != nil || !present {
		return nil, err
	}
	recording, err := toolRecordingSince(ctx, q)
	if err != nil {
		return nil, err
	}
	if recording.IsZero() || !params.To.After(recording) {
		return nil, nil
	}
	tools, truncated, err := toolUsage(ctx, q, id, params, userID)
	if err != nil {
		return nil, err
	}
	if tools == nil {
		tools = []analytics.ToolAnalytics{}
	}
	detail.Tools = analytics.ToolBreakdown{Available: true, Tools: tools, Truncated: truncated}

	rows, err := q.Query(ctx, `
SELECT to_char(date_trunc('day', r.started_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD'),
       count(*)::bigint
FROM elitea_runtime.tool_call_records AS r
WHERE r.project_id = $1
  AND r.started_at >= $2
  AND r.started_at < $3
  AND r.actor_user_id = $4
GROUP BY 1`, id, params.From, params.To, userID)
	if err != nil {
		return nil, fmt.Errorf("analytics: user daily tools: %w", err)
	}
	return scanDayCounts(rows, "user daily tools")
}

// userAgents is the agents the person's model calls were made for. The
// dimension is available on the Agents tab's rule: the request log carries the
// execution id (0100) and the project's window has attributable traffic. Once
// it does, an empty list for this person is a measurement.
//
// The rows are the person's model-call attempts (failed ones included, as on
// the Agents tab, so the error rate means something), with the calls of
// unattended runs left out (human), as in daily_usage.
func userAgents(ctx context.Context, q analyticsQuerier, id objectids.ProjectID, params analytics.QueryParams, userID objectids.UserID, human string) (analytics.AgentBreakdown, error) {
	var hasColumn bool
	if err := q.QueryRow(ctx, agentExecutionColumn).Scan(&hasColumn); err != nil {
		return analytics.AgentBreakdown{}, fmt.Errorf("analytics: agent column probe: %w", err)
	}
	if !hasColumn {
		return analytics.AgentBreakdown{}, nil
	}
	// Probed rather than caught: a failed statement would abort the snapshot,
	// and an absent runtime table means "not recorded", not a failed detail.
	jobs, err := checkRelations(ctx, q, "elitea_runtime.execution_jobs")
	if err != nil || !jobs {
		return analytics.AgentBreakdown{}, err
	}
	attributed, _, err := agentAttribution(ctx, q, id, params)
	if err != nil {
		return analytics.AgentBreakdown{}, err
	}
	if attributed == 0 {
		return analytics.AgentBreakdown{}, nil
	}
	// Without the chat projection no execution maps to an agent, so the
	// dimension is not recorded here; agentUsage would answer an empty list,
	// which the Agents tab may show but this detail must not.
	schema := tenantschema.QuoteOrInvalid(id.String())
	projection, err := checkRelations(ctx, q, schema+".chat_message_group", schema+".chat_participants")
	if err != nil || !projection {
		return analytics.AgentBreakdown{}, err
	}
	agents, truncated, err := agentUsage(ctx, q, id, params, userID, human)
	if err != nil {
		return analytics.AgentBreakdown{}, err
	}
	if agents == nil {
		agents = []analytics.AgentAnalytics{}
	}
	return analytics.AgentBreakdown{Available: true, Agents: agents, Truncated: truncated}, nil
}

// mergeUserDays joins the two per-day counts into one series in day order. A
// day with only tool calls still appears. Tool is set on every point when the
// tool dimension is recorded (zero on a day with none) and on none otherwise.
func mergeUserDays(llm, tools map[string]int64, toolsRecorded bool) []analytics.UserDailyPoint {
	days := make([]string, 0, len(llm)+len(tools))
	for day := range llm {
		days = append(days, day)
	}
	for day := range tools {
		if _, seen := llm[day]; !seen {
			days = append(days, day)
		}
	}
	sort.Strings(days)

	points := make([]analytics.UserDailyPoint, 0, len(days))
	for _, day := range days {
		point := analytics.UserDailyPoint{Date: day, LLM: llm[day]}
		if toolsRecorded {
			count := tools[day]
			point.Tool = &count
		}
		points = append(points, point)
	}
	return points
}
