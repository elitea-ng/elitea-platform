// Package skilllimit holds the one cap on the skills an agent version carries
// and the one check every live attach path runs before it adds a skill.
//
// "Live" means a path that adds a skill to a version which may already carry
// skills: the + Skill attach route (internal/infra/db/repos/skills.go, also
// reached by the MCP skill tool), the "Use this skill in an agent" attach of a
// public skill (internal/api/v2/skillpublish/attach.go) and the import
// (internal/api/v2/eliteacore/import_skills.go). Copy paths (publish, embed,
// fork, version backup, Marketplace hire) duplicate the rows of a version that
// already obeys the cap into a version that holds none, so they are bounded by
// their source and do not call it.
//
// Before #3710 each live path counted on its own and the public-skill attach did
// not count at all, so an agent at 50/50 took a 51st skill from Skills → Public.
package skilllimit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MaxPerEntityVersion caps the skills one agent version may carry: the legacy
// MAX_SKILLS_PER_AGENT, raised from 5 to 50 (#2023). The web panel renders it
// as "n/50 skills added" and disables + Skill at the cap.
const MaxPerEntityVersion = 50

// ErrLimitReached is returned by CheckRoom when the version already carries
// MaxPerEntityVersion skills.
var ErrLimitReached = errors.New("skill limit reached")

// Querier is the read surface CheckRoom needs: a pool, a transaction or a
// tenant executor.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// CheckRoom answers how many skills the agent version carries and refuses with
// ErrLimitReached when one more would pass the cap.
//
// It first takes a row lock on the agent version, so two attaches to the same
// version inside transactions are serialised and cannot both see 49. Called
// outside a transaction the lock lasts one statement and the check is the same
// count, without that guarantee. A version that does not exist is not an error
// here: every caller checks existence itself and answers it in its own words.
//
// schema is the quoted tenant schema identifier the caller already uses.
func CheckRoom(ctx context.Context, q Querier, schema string, entityVersionID any, entityType string) (int, error) {
	var locked int
	err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT 1 FROM %s.application_versions WHERE id = $1 FOR UPDATE`, schema),
		entityVersionID).Scan(&locked)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("skilllimit: lock agent version: %w", err)
	}

	var attached int
	if err := q.QueryRow(ctx, fmt.Sprintf(`
		SELECT COUNT(*) FROM %s.entity_skill_mapping
		WHERE entity_version_id = $1 AND entity_type = $2`, schema),
		entityVersionID, entityType).Scan(&attached); err != nil {
		return 0, fmt.Errorf("skilllimit: count attached skills: %w", err)
	}
	if attached >= MaxPerEntityVersion {
		return attached, ErrLimitReached
	}
	return attached, nil
}

// Message is the user-facing refusal for a full agent version. The web attach
// dialog shows it as it comes.
func Message() string {
	return fmt.Sprintf("Skill limit reached: an agent version can have at most %d skills.", MaxPerEntityVersion)
}
