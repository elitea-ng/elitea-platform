package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
)

// The skills of a published agent that is run from the Marketplace (#3757).
//
// The catalogue twin of a published version carries no skill rows on purpose
// (api/v2/eliteacore/catalog_mirror.go): an attachment is keyed by ids of the
// publisher's schema, and copying the row would point at whatever holds that id
// in the public schema. Reading only the twin therefore started every run from
// the catalogue without any of the skills the agent was published with, and the
// agent answered as if it had none.
//
// The publisher's own clone of the version holds the skill text the publish
// froze (skill_freeze.go). A run from the catalogue finds the clone through the
// origin columns the publish wrote on the twin (shared_owner_id, shared_id on
// the version, and the twin application's own pair, which must agree), reads
// that text from the publisher's schema and adds it to the version's `skills`.
// Each entry carries the publisher's project id under
// agentexecutionapp.CataloguePublishedSkillFlag. The flag is set here only; the
// freeze of the run judges each such skill's trust against the PUBLISHER's
// project, as that project would for its own agent. The ids in an entry are the
// publisher's, so the freeze strips them once the trust is judged
// (instruction_snapshots.go detachPublishedSkills). A skill's package files are not carried: the entry holds no
// files manifest, as an agent's attached skills hold none in its own project.
const cataloguePublishedSkillFlag = agentexecutionapp.CataloguePublishedSkillFlag

// cataloguePublishedSkillsSQL reads the skills attached to the publisher's
// published clone, in the shape the version document carries (agent_chat.sql),
// plus the publisher's project id under the flag ($3). It returns no row when
// the clone is not a published version of the application the twin names ($2).
const cataloguePublishedSkillsSQL = `
SELECT COALESCE((
    SELECT jsonb_agg(
        jsonb_build_object(
            'skill_id', mapping.skill_id,
            'skill_version_id', mapping.skill_version_id,
            'name', skill.name,
            'description', skill.description,
            'version_name', COALESCE(skill_version.name, 'unknown'),
            'icon_meta', CASE
                WHEN skill_version.id IS NULL THEN 'null'::jsonb
                ELSE COALESCE(skill_version.meta -> 'icon_meta', 'null'::jsonb)
            END,
            'instructions', COALESCE(skill_version.instructions, ''),
            '` + cataloguePublishedSkillFlag + `', $3::uuid
        )
        ORDER BY mapping.id
    )
    FROM entity_skill_mapping AS mapping
    JOIN skills AS skill ON skill.id = mapping.skill_id
    LEFT JOIN skill_versions AS skill_version ON skill_version.id = mapping.skill_version_id
    WHERE mapping.entity_version_id = version.id
      AND mapping.entity_type = 'agent'
), '[]'::jsonb)
FROM application_versions AS version
WHERE version.id = $1 AND version.application_id = $2 AND version.status = 'published'`

// cataloguePublisherSQL reads where a catalogue twin came from: the columns
// the publish wrote (catalog_mirror.go), not the twin's `meta`, which a
// moderator can edit. The version's origin and its application's origin must
// name the same project. No origin is all zeros (a version authored in the
// catalogue project itself already carries its own skills).
const cataloguePublisherSQL = `
SELECT COALESCE(version.shared_owner_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(version.shared_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(application.shared_id, '00000000-0000-0000-0000-000000000000'::uuid)
FROM application_versions AS version
JOIN applications AS application ON application.id = version.application_id
WHERE version.id = $1 AND version.application_id = $2 AND application.shared_owner_id = version.shared_owner_id`

// cataloguePublisher is where a catalogue twin was published from.
type cataloguePublisher struct {
	projectID     objectids.ProjectID
	versionID     objectids.ApplicationVersionID
	applicationID objectids.ApplicationID
}

func (publisher cataloguePublisher) known() bool {
	return publisher.projectID.Valid() && publisher.versionID.Valid() && publisher.applicationID.Valid()
}

// cataloguePublisherOf names the publisher's project, clone and application of a twin.
func cataloguePublisherOf(ctx context.Context, tx sqlExecutor, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (cataloguePublisher, error) {
	var publisher cataloguePublisher
	err := tx.QueryRow(ctx, cataloguePublisherSQL, versionID, applicationID).
		Scan(&publisher.projectID, &publisher.versionID, &publisher.applicationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return cataloguePublisher{}, nil
	}
	return publisher, err
}

// readCataloguePublishedSkills reads the skills the publisher's clone of a
// catalogue version holds. A twin with no origin, a clone that is no longer
// published, and a publisher project or schema that is gone have none to add:
// the agent runs as it did before (nil). The last is logged, since it is the
// one that is not the author's choice.
func (repository *CurrentAgentStartRepository) readCataloguePublishedSkills(
	ctx context.Context,
	publisher cataloguePublisher,
) (json.RawMessage, error) {
	if !publisher.known() {
		return nil, nil
	}
	var skills json.RawMessage
	err := repository.projects.WithinProjectTx(
		ctx, publisher.projectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			// A tenant schema without the skill tables (never migrated) holds no skills.
			var present bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass('skills') IS NOT NULL AND to_regclass('skill_versions') IS NOT NULL AND to_regclass('entity_skill_mapping') IS NOT NULL`).Scan(&present); err != nil || !present {
				return err
			}
			return tx.QueryRow(ctx, cataloguePublishedSkillsSQL, publisher.versionID, publisher.applicationID, publisher.projectID).Scan(&skills)
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if errors.Is(err, tenant.ErrProjectUnavailable) {
		slog.WarnContext(ctx, "catalogue run: the publisher's project is unavailable; running without the published skills",
			"publisher_project_id", publisher.projectID)
		return nil, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read the published skills of catalogue version: %w", err)
	}
	return skills, nil
}

func setVersionSkills(details, skills json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(details, &fields); err != nil || fields == nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the resolved version details are not a JSON object")
	}
	fields["skills"] = skills
	merged, err := json.Marshal(fields)
	if err != nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the version details with the published skills are unencodable")
	}
	return merged, nil
}
