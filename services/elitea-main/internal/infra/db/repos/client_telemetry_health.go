package repos

// The Client health read of the recent window (ADR-0058 §12, story E9.12,
// issue 2704): aggregates over elitea_runtime.client_telemetry_recent for
// the admin console's Client health card.
//
// AGGREGATE ONLY. No query selects user_id or message into the answer: the
// person who sent a report stays in the window (and the account delete
// clears it there), and the read never turns into a way to read one
// person's errors. The only use of user_id is count(DISTINCT user_id), the
// number of reporting people. Every query reads the same snapshot (one
// repeatable-read, read-only transaction), so the totals agree with each
// other.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ClientHealthTopErrors is the length of the top error list.
const ClientHealthTopErrors = 10

// ClientHealthVersions is the length of the version list: the platform and
// app version come from the report, so the groups are bounded here rather
// than by the window.
const ClientHealthVersions = 20

// ClientHealthHours is the span of the hourly series, in hours.
const ClientHealthHours = 24

// ClientHealthKindCount is the reports of one client kind over the window.
type ClientHealthKindCount struct {
	Kind    string
	Reports int64
	Users   int64
}

// ClientHealthGroupCount is the reports of one (kind, platform, app
// version) over the window.
type ClientHealthGroupCount struct {
	Kind       string
	Platform   string
	AppVersion string
	Reports    int64
}

// ClientHealthHour is one hour of the series that holds a report.
type ClientHealthHour struct {
	Start   time.Time
	Kind    string
	Reports int64
}

// ClientHealthError is one entry of the top error list: an error class on a
// route template, with the support reference of its newest report (empty
// when that report had none).
type ClientHealthError struct {
	Kind                   string
	ErrorClass             string
	Route                  string
	Reports                int64
	LatestAt               time.Time
	LatestSupportReference string
}

// ClientHealth is the aggregate answer. Oldest and Newest are zero when the
// window is empty.
type ClientHealth struct {
	Reports int64
	Users   int64
	Oldest  time.Time
	Newest  time.Time
	Kinds   []ClientHealthKindCount
	Groups  []ClientHealthGroupCount
	Hours   []ClientHealthHour
	Errors  []ClientHealthError
}

// ClientTelemetryHealthDB is the part of a pool the read uses.
type ClientTelemetryHealthDB interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// ClientTelemetryHealth reads the window's aggregates.
type ClientTelemetryHealth struct{ db ClientTelemetryHealthDB }

// NewClientTelemetryHealth builds the reader. A nil db answers
// ErrNoClientTelemetryDB.
func NewClientTelemetryHealth(db ClientTelemetryHealthDB) *ClientTelemetryHealth {
	return &ClientTelemetryHealth{db: db}
}

const clientHealthTotalsSQL = `
SELECT count(*), count(DISTINCT user_id), min(received_at), max(received_at)
  FROM elitea_runtime.client_telemetry_recent`

const clientHealthKindsSQL = `
SELECT client_kind, count(*), count(DISTINCT user_id)
  FROM elitea_runtime.client_telemetry_recent
 GROUP BY client_kind
 ORDER BY client_kind`

// $1 the length of the list.
const clientHealthGroupsSQL = `
SELECT client_kind, platform, app_version, count(*)
  FROM elitea_runtime.client_telemetry_recent
 GROUP BY client_kind, platform, app_version
 ORDER BY count(*) DESC, client_kind, platform, app_version
 LIMIT $1`

// $1 the end of the series (exclusive, the start of the next hour), $2 its
// hours. Hours are aligned on UTC midnight of 2001-01-01, like the signal
// aggregates' buckets.
const clientHealthHoursSQL = `
SELECT date_bin(interval '1 hour', received_at, TIMESTAMPTZ '2001-01-01 00:00:00+00'), client_kind, count(*)
  FROM elitea_runtime.client_telemetry_recent
 WHERE received_at >= $1::timestamptz - ($2::int * interval '1 hour') AND received_at < $1::timestamptz
 GROUP BY 1, 2
 ORDER BY 1, 2`

// $1 the length of the list. The newest report of a group names its
// support reference: DISTINCT ON over the group, newest first.
const clientHealthErrorsSQL = `
WITH groups AS (
    SELECT client_kind, error_class, coalesce(route_template, '') AS route,
           count(*) AS reports, max(received_at) AS latest_at
      FROM elitea_runtime.client_telemetry_recent
     GROUP BY 1, 2, 3
     ORDER BY reports DESC, latest_at DESC, 1, 2, 3
     LIMIT $1
), latest AS (
    SELECT DISTINCT ON (client_kind, error_class, coalesce(route_template, ''))
           client_kind, error_class, coalesce(route_template, '') AS route,
           coalesce(support_reference, '') AS support_reference
      FROM elitea_runtime.client_telemetry_recent
     ORDER BY client_kind, error_class, coalesce(route_template, ''), received_at DESC, id DESC
)
SELECT g.client_kind, g.error_class, g.route, g.reports, g.latest_at, l.support_reference
  FROM groups AS g
  JOIN latest AS l USING (client_kind, error_class, route)
 ORDER BY g.reports DESC, g.latest_at DESC, g.client_kind, g.error_class, g.route`

// Read answers the aggregates; now ends the hourly series (the hour that
// holds now is its last).
func (r *ClientTelemetryHealth) Read(ctx context.Context, now time.Time) (ClientHealth, error) {
	if r == nil || r.db == nil {
		return ClientHealth{}, ErrNoClientTelemetryDB
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ClientHealth{}, fmt.Errorf("client health: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var out ClientHealth
	var oldest, newest *time.Time
	if err := tx.QueryRow(ctx, clientHealthTotalsSQL).Scan(&out.Reports, &out.Users, &oldest, &newest); err != nil {
		return ClientHealth{}, fmt.Errorf("client health: totals: %w", err)
	}
	if oldest != nil {
		out.Oldest = oldest.UTC()
	}
	if newest != nil {
		out.Newest = newest.UTC()
	}
	if out.Kinds, err = collectHealth(ctx, tx, clientHealthKindsSQL, nil, func(row pgx.CollectableRow) (ClientHealthKindCount, error) {
		var c ClientHealthKindCount
		return c, row.Scan(&c.Kind, &c.Reports, &c.Users)
	}); err != nil {
		return ClientHealth{}, fmt.Errorf("client health: kinds: %w", err)
	}
	if out.Groups, err = collectHealth(ctx, tx, clientHealthGroupsSQL, []any{ClientHealthVersions}, func(row pgx.CollectableRow) (ClientHealthGroupCount, error) {
		var c ClientHealthGroupCount
		return c, row.Scan(&c.Kind, &c.Platform, &c.AppVersion, &c.Reports)
	}); err != nil {
		return ClientHealth{}, fmt.Errorf("client health: groups: %w", err)
	}
	end := now.UTC().Truncate(time.Hour).Add(time.Hour)
	if out.Hours, err = collectHealth(ctx, tx, clientHealthHoursSQL, []any{end, ClientHealthHours}, func(row pgx.CollectableRow) (ClientHealthHour, error) {
		var h ClientHealthHour
		err := row.Scan(&h.Start, &h.Kind, &h.Reports)
		h.Start = h.Start.UTC()
		return h, err
	}); err != nil {
		return ClientHealth{}, fmt.Errorf("client health: hours: %w", err)
	}
	if out.Errors, err = collectHealth(ctx, tx, clientHealthErrorsSQL, []any{ClientHealthTopErrors}, func(row pgx.CollectableRow) (ClientHealthError, error) {
		var e ClientHealthError
		err := row.Scan(&e.Kind, &e.ErrorClass, &e.Route, &e.Reports, &e.LatestAt, &e.LatestSupportReference)
		e.LatestAt = e.LatestAt.UTC()
		return e, err
	}); err != nil {
		return ClientHealth{}, fmt.Errorf("client health: errors: %w", err)
	}
	return out, nil
}

func collectHealth[T any](ctx context.Context, tx pgx.Tx, sql string, args []any, scan pgx.RowToFunc[T]) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}
