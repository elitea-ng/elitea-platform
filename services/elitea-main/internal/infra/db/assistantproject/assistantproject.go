// Package assistantproject owns what "the hidden project of the admin
// assistant" means in SQL (ADR-0064 section 4, issue 3829).
//
// The assistant's threads and traces live in one project that nobody is a
// member of. Unlike the support assistant's hidden project it enrols no one:
// a person who may use the assistant reaches it through the assistant's own
// routes, which fix the project, and never through a project route. So the
// ordinary project gate stays as it is and refuses everybody; the one rule it
// needed is the administrator branch, which admitted every project id, and
// projectaccess.Membership now leaves this project out of it.
//
// A query that ENUMERATES projects (a listing, a count, an export, a figure
// per project, a choice of projects to write to) leaves the project out with
// NotHidden. A query that looks a project up by an id the caller already holds
// is not an enumeration: the gate in front of it refuses the caller, and the
// project_queries test lists every file that names the project table and says
// which of the two it is, so a new one cannot arrive unreviewed.
package assistantproject

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Name is the name the project is created with. It is not an identity: the
// project is found through the singleton table, never by this name.
const Name = "Console Assistant"

// SystemUserEmail is the platform identity that owns the project (the same
// identity that owns the support assistant's). Ownership is not membership.
const SystemUserEmail = "system@centry.user"

// Table is the singleton table that names the project.
const Table = "elitea_auth.admin_assistant_project"

// NotHidden returns a boolean SQL expression that is true when the project
// whose id expression is projectID (a column such as "p.id" or a placeholder
// such as "$1::uuid") is not the admin assistant's hidden project. It is the
// fragment every enumeration of projects carries.
func NotHidden(projectID string) string {
	return fmt.Sprintf(`NOT EXISTS (SELECT 1 FROM %s AS hidden_project WHERE hidden_project.project_guid = %s)`,
		Table, projectID)
}

// Hidden is the opposite of NotHidden: true for the hidden project.
func Hidden(projectID string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM %s AS hidden_project WHERE hidden_project.project_guid = %s)`,
		Table, projectID)
}

// Querier is what the reads need.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ID returns the hidden project the assistant may use, and false when none is
// READY: a project whose provisioning did not end is not one the start route
// may run a turn in. Hidden and NotHidden do not ask: a half-made project is
// already hidden and already refused to everyone.
func ID(ctx context.Context, q Querier) (objectids.ProjectID, bool, error) {
	return read(ctx, q, ` WHERE ready_at IS NOT NULL`)
}

// Current returns the hidden project, ready or not, and false when none exists.
func Current(ctx context.Context, q Querier) (objectids.ProjectID, bool, error) {
	return read(ctx, q, ``)
}

// Pending returns the half-made project of an interrupted start, and false when
// there is none.
func Pending(ctx context.Context, q Querier) (objectids.ProjectID, bool, error) {
	return read(ctx, q, ` WHERE ready_at IS NULL`)
}

func read(ctx context.Context, q Querier, where string) (objectids.ProjectID, bool, error) {
	var id objectids.ProjectID
	err := q.QueryRow(ctx, `SELECT project_guid FROM `+Table+where).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ProjectID{}, false, nil
	}
	if err != nil {
		return objectids.ProjectID{}, false, fmt.Errorf("assistantproject: read the hidden project: %w", err)
	}
	return id, true, nil
}

// IsHidden reports whether the project is the hidden one, ready or not.
func IsHidden(ctx context.Context, q Querier, project objectids.ProjectID) (bool, error) {
	var hidden bool
	if err := q.QueryRow(ctx, `SELECT `+Hidden("$1::uuid"), project).Scan(&hidden); err != nil {
		return false, fmt.Errorf("assistantproject: look up the project: %w", err)
	}
	return hidden, nil
}

// MarkReady records that provisioning of the project ended. The marker row was
// written with the project row; this only dates the end.
func MarkReady(ctx context.Context, q Execer, project objectids.ProjectID) error {
	tag, err := q.Exec(ctx, `UPDATE `+Table+` SET ready_at = now() WHERE project_guid = $1 AND ready_at IS NULL`, project)
	if err != nil {
		return fmt.Errorf("assistantproject: mark the hidden project ready: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("assistantproject: the project %s is not the half-made hidden project", project)
	}
	return nil
}

// Execer is what MarkReady needs.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}
