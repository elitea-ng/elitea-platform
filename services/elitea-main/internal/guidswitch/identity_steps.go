package guidswitch

// The steps of the identity kinds (epic #4672, story #4674).
//
// The core converts the columns of the list that hold a user, a role, a scope, a
// group or a token: the number columns, the text forms ("user:<n>", bare
// numbers), the arrays and the JSON paths (mentions, participants, the rules of
// the gateway). What the core cannot do is done here.
//
//   - SessionsStep (Options.Before) deletes what holds a user and cannot be
//     converted or lives for minutes: the browser sessions and the form
//     sessions (everybody signs in again; native sessions are converted), and
//     the rows of sealed values that bind a user id and live for minutes (consent
//     states of providers, sign-in states and handoffs of Microsoft, sign-in
//     assertions, staged entries of admin plans). Three durable stores of sealed
//     values bind a user id too (MCP OAuth clients, MCP OAuth tokens, grants of
//     providers); they are sealed again (SecretsStep).
//   - PersonalProjectsStep (Options.After) renames project_user_<number> to
//     project_user_<user GUID>. The name is the only link from a person to the
//     personal project, so a project that kept its old name would not be found
//     and the next sign-in would make a second one.

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ShortLivedTables are the tables of sealed values that bind a user id and live
// for minutes (and the sessions). The switch deletes their rows, so a sealed
// value of them needs no form after the switch. The order is the order of the
// deletes: a table that refers to another comes first.
var ShortLivedTables = []string{
	"elitea_identity.signin_assertions",
	"elitea_identity.microsoft_login_handoffs",
	"elitea_identity.microsoft_login_states",
	"elitea_identity.provider_oauth_consent_states",
	"elitea_auth.admin_plan_slots",
	"elitea_auth.form_sessions",
	"elitea_auth.browser_sessions",
}

// IsShortLived says that the switch deletes the rows of the table.
func IsShortLived(relation string) bool {
	for _, t := range ShortLivedTables {
		if t == relation {
			return true
		}
	}
	return false
}

// SessionsStep deletes the rows of ShortLivedTables.
type SessionsStep struct{}

// Name implements Step.
func (SessionsStep) Name() string { return "sessions" }

// Units implements Step: one unit, so a kill leaves all of them or none.
func (SessionsStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "delete", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		detail := map[string]any{}
		for _, table := range ShortLivedTables {
			exists, err := tableExists(ctx, tx, table)
			if err != nil {
				return nil, err
			}
			if !exists {
				continue
			}
			tag, err := tx.Exec(ctx, `DELETE FROM `+table)
			if err != nil {
				return nil, fmt.Errorf("guidswitch: delete the rows of %s: %w", table, err)
			}
			detail[table] = tag.RowsAffected()
		}
		return detail, closeAdminPlans(ctx, tx, detail)
	}}}, nil
}

// closeAdminPlans closes every open plan of the administration tools as expired
// and removes its input. A plan lives for half an hour, its input names objects by
// number, and a keyed fingerprint covers it: the person makes the plan again.
func closeAdminPlans(ctx context.Context, tx pgx.Tx, detail map[string]any) error {
	for _, table := range []string{"elitea_auth.admin_plans", "elitea_auth.admin_plan_payloads"} {
		if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `
UPDATE elitea_auth.admin_plans
   SET state = 'expired', outcome = 'expired', closed_at = clock_timestamp(), lease_id = NULL, lease_until = NULL
 WHERE state IN ('pending_slots', 'ready', 'applying')`)
	if err != nil {
		return fmt.Errorf("guidswitch: close the open plans of the administration tools: %w", err)
	}
	detail["admin plans closed"] = tag.RowsAffected()
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_payloads`); err != nil {
		return fmt.Errorf("guidswitch: remove the input of the plans of the administration tools: %w", err)
	}
	return nil
}

// PersonalProjectPrefix is the start of the name of a personal project. The name
// is this and the GUID of the user, in the lower-case hyphenated form.
const PersonalProjectPrefix = "project_user_"

// PersonalProjectName is the name of the personal project of a user: the one
// builder of it. The upgrade (PersonalProjectsStep) and the server write the name
// with this and read it with ParsePersonalProjectName.
func PersonalProjectName(user objectids.UserID) string {
	return PersonalProjectPrefix + user.String()
}

// ParsePersonalProjectName is the one parser of the name: it returns the user of
// a personal project, and false for a name that is not one (a name that holds a
// number is not one either).
func ParsePersonalProjectName(name string) (objectids.UserID, bool) {
	rest, ok := strings.CutPrefix(name, PersonalProjectPrefix)
	if !ok {
		return objectids.UserID{}, false
	}
	id, err := objectids.ParseUserID(rest)
	if err != nil || !id.Valid() {
		return objectids.UserID{}, false
	}
	return id, true
}

// personalNameIndex makes a second personal project of one user impossible: the
// name is the only link, and the same name is the same person.
const personalNameIndex = `CREATE UNIQUE INDEX IF NOT EXISTS project_personal_name_uq ON ` + sharedProjectTable + ` (name) WHERE name ~ '^project_user_[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'`

// PersonalProjectsStep renames the personal project of every user, from its old
// name to the new one. It runs after the conversion, while the map of numbers to
// GUIDs exists. A name that holds the number of a user that is gone is left as
// it is and counted, so is a name that already holds a GUID (a second run finds
// nothing to do).
//
// Old data can hold two projects with the name of one person: the name was free
// text and had no unique index. The person keeps the one the server answered with
// (personalproject.Ensurer): the oldest they are a member of, else the oldest they
// own, else the oldest. The others keep their old name and are ordinary projects.
type PersonalProjectsStep struct{}

// Name implements Step.
func (PersonalProjectsStep) Name() string { return "personal-projects" }

// Units implements Step.
func (PersonalProjectsStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "rename", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, sharedProjectTable); err != nil || !exists {
			return map[string]any{"renamed": 0, "left": 0}, err
		}
		tag, err := tx.Exec(ctx, `
WITH named AS (
    SELECT project.id, person.guid AS person, number.old_id AS made,
           EXISTS (SELECT 1 FROM public.auth_core__project_user_role AS assignment
                    WHERE assignment.project_id = project.id AND assignment.user_id = person.guid) AS member,
           project.owner_id IS NOT DISTINCT FROM person.guid AS owned
      FROM `+sharedProjectTable+` AS project
      JOIN elitea_switch.guid_map AS person ON person.kind = 'user' AND person.project_id = 0
       AND person.old_id = CASE WHEN project.name ~ '^project_user_[0-9]{1,18}$'
                                THEN substring(project.name FROM '^project_user_([0-9]{1,18})$')::bigint END
      LEFT JOIN elitea_switch.guid_map AS number ON number.kind = 'project' AND number.guid = project.id
), kept AS (
    SELECT DISTINCT ON (person) id, person FROM named
     WHERE NOT EXISTS (SELECT 1 FROM `+sharedProjectTable+` AS taken WHERE taken.name = $1 || named.person::text)
     ORDER BY person, member DESC, owned DESC, made NULLS LAST, id
)
UPDATE `+sharedProjectTable+` AS project SET name = $1 || kept.person::text
  FROM kept WHERE kept.id = project.id`, PersonalProjectPrefix)
		if err != nil {
			return nil, fmt.Errorf("guidswitch: rename the personal projects: %w", err)
		}
		var left int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+sharedProjectTable+` WHERE name ~ '^project_user_[0-9]+$'`).Scan(&left); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, personalNameIndex); err != nil {
			return nil, fmt.Errorf("guidswitch: no two personal projects may have one name: %w", err)
		}
		return map[string]any{"renamed": tag.RowsAffected(), "left (the user is gone, or has another personal project)": left}, nil
	}}}, nil
}
