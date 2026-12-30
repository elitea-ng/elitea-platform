package guidswitch

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Which project is the public project (story #4638, review of the first round).
//
// The versions of agent and skill listings keep the GUID of their twin in the
// public project. If the project that the command is given (the flag or
// ELITEA_AI_PROJECT_ID) is not the one that holds the twins, no twin matches and
// every version would get a GUID of its own, and the link between a listing and
// its agent would be lost without a word. So the project that is given is
// compared with the data, before the platform stops (the check of the running
// database), before the first change (the check, the preflight) and again in the
// map step.

// readQuerier is what the reads need; a pool and a transaction have it.
type readQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// twinCandidate is a project and the number of listed versions that have their
// twin in it.
type twinCandidate struct{ project, count int64 }

// PublicProjectFit tells how the public project fits the listings.
type PublicProjectFit struct {
	// Project is the public project that the run will use, 0 when there is no
	// listing of an agent or skill.
	Project int64 `json:"project"`
	// Listed is the number of versions of listed agents and skills.
	Listed int64 `json:"listed_versions"`
	// WithoutTwin is how many of them have no twin in Project. Each gets a GUID
	// of its own.
	WithoutTwin int64 `json:"versions_without_twin"`
	// Tie says that two projects held the same number of twins and the lowest
	// project number was taken.
	Tie bool `json:"tie,omitempty"`
}

// choosePublic settles the public project from the candidates, which are sorted
// by count (largest first, then the lowest project number). The rule has no
// question in it:
//
//   - A project that is given wins, unless another project holds more twins: then
//     the given one is probably wrong or stale, and that is a refusal.
//   - Nothing given: the project that holds the most twins.
//   - A tie at the top: the lowest project number. tie says so, so the log and the
//     record of the run can name it.
//   - No candidate: no public project (0).
func choosePublic(given int64, found []twinCandidate) (chosen int64, tie bool, err error) {
	if given > 0 {
		var have int64
		for _, c := range found {
			if c.project == given {
				have = c.count
			}
		}
		if len(found) > 0 && found[0].project != given && found[0].count > have {
			return 0, false, fmt.Errorf("%w: the public project %d holds the twins of %d listed versions, but project %d holds %d; check -public-project and ELITEA_AI_PROJECT_ID",
				ErrBlocked, given, have, found[0].project, found[0].count)
		}
		return given, false, nil
	}
	if len(found) == 0 {
		return 0, false, nil
	}
	return found[0].project, len(found) > 1 && found[0].count == found[1].count, nil
}

func sortCandidates(found []twinCandidate) {
	sort.Slice(found, func(i, j int) bool {
		if found[i].count != found[j].count {
			return found[i].count > found[j].count
		}
		return found[i].project < found[j].project
	})
}

// twinCandidates counts, for every project, the listed versions that have their
// twin in it. A twin is a version of the LISTED agent or skill, and that agent or
// skill says that it was published from the source of the listing: the publish
// writes shared_owner_id and shared_id on the twin, and the listing holds the same
// two values. Numbers alone prove nothing. Every project counts its agents and its
// versions from 1, so a busy project has the number of nearly every version, and
// also the PAIR of the agent and the version whenever its agents have one version
// each. It would then hold more "twins" than the public project.
//
// It reads the tables while they still hold numbers: before the switch, and in
// the map step, which runs before any column is converted.
func twinCandidates(ctx context.Context, db readQuerier) ([]twinCandidate, error) {
	projects, err := projectNumbers(ctx, db)
	if err != nil {
		return nil, err
	}
	var found []twinCandidate
	for _, n := range projects {
		schema, err := projectSchema(n)
		if err != nil {
			return nil, err
		}
		var clauses []string
		for _, kind := range []struct{ name, table, versions, entity string }{
			{"agent", "applications", "application_versions", "application_id"},
			{"skill", "skills", "skill_versions", "skill_id"},
		} {
			versions := pgx.Identifier{schema, kind.versions}.Sanitize()
			if exists, err := tableExists(ctx, db, versions); err != nil {
				return nil, err
			} else if exists {
				clauses = append(clauses, fmt.Sprintf(`(l.kind = '%s' AND EXISTS (
  SELECT 1 FROM %s AS a JOIN %s AS e ON e.id = a.%s
   WHERE a.id = v.version_id AND e.id = l.entity_id
     AND e.shared_owner_id = l.source_project_id AND e.shared_id = l.source_entity_id))`,
					kind.name, versions, pgx.Identifier{schema, kind.table}.Sanitize(), kind.entity))
			}
		}
		if len(clauses) == 0 {
			continue
		}
		var count int64
		if err := db.QueryRow(ctx, `
SELECT count(*) FROM `+listingVersionsTable+` AS v
  JOIN `+listingsTable+` AS l ON l.id = v.listing_id AND l.entity_id IS NOT NULL
 WHERE `+strings.Join(clauses, " OR ")).Scan(&count); err != nil {
			return nil, fmt.Errorf("count the twins in project %d: %w", n, err)
		}
		if count > 0 {
			found = append(found, twinCandidate{project: n, count: count})
		}
	}
	sortCandidates(found)
	return found, nil
}

// CheckPublicProject reads the database before the switch (numbers still in
// place) and settles the public project the way the run will. It refuses a
// project that is given and does not fit, and a tie when none is given. It reads
// only.
func CheckPublicProject(ctx context.Context, db readQuerier, given int64) (PublicProjectFit, error) {
	var fit PublicProjectFit
	for _, table := range []string{listingsTable, listingVersionsTable} {
		if exists, err := tableExists(ctx, db, table); err != nil || !exists {
			return fit, err
		}
	}
	if err := db.QueryRow(ctx, `
SELECT count(*) FROM `+listingVersionsTable+` AS v
  JOIN `+listingsTable+` AS l ON l.id = v.listing_id AND l.entity_id IS NOT NULL AND l.kind IN ('agent', 'skill')`).Scan(&fit.Listed); err != nil {
		return fit, err
	}
	found, err := twinCandidates(ctx, db)
	if err != nil {
		return fit, err
	}
	if fit.Project, fit.Tie, err = choosePublic(given, found); err != nil {
		return fit, err
	}
	matched := int64(0)
	for _, c := range found {
		if c.project == fit.Project {
			matched = c.count
		}
	}
	fit.WithoutTwin = fit.Listed - matched
	return fit, nil
}

// marketplaceNotes reads what the map step of the Marketplace recorded and says
// it in words. It reads the record of the run, so it works after the helper
// tables are gone; a read that fails gives no note.
func marketplaceNotes(ctx context.Context, pool interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) []string {
	var public, lost int64
	var tie bool
	err := pool.QueryRow(ctx, `
SELECT COALESCE((detail ->> 'public project')::bigint, 0), COALESCE((detail ->> 'versions of a listed entity without a twin')::bigint, 0),
       COALESCE((detail ->> 'public project tie')::boolean, false)
  FROM `+StateSchema+`.progress WHERE step = 'map' AND unit = 'marketplace'`).Scan(&public, &lost, &tie)
	if err != nil {
		return nil
	}
	var notes []string
	if tie {
		notes = append(notes, fmt.Sprintf("two projects held the same number of twins of the listed versions; the lowest project number was taken as the public project (project %d). Set ELITEA_AI_PROJECT_ID if another project is the public one.", public))
	}
	if lost > 0 {
		notes = append(notes, fmt.Sprintf("%d versions of listed agents or skills have no twin in the public project (project %d). Each got a GUID of its own, so it no longer points to an agent. Check that the public project is the right one.", lost, public))
	}
	return notes
}
