package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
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
// The publisher's own clone of the version (the twin's meta names it:
// source_project_id and source_version_id) holds the skill text the publish
// froze (skill_freeze.go): the same copies, whatever the author edits later. A
// run from the catalogue reads that text from the publisher's schema and adds
// it to the version's `skills`, flagged as published with the agent. The flag is
// set here only; the freeze of the run states such a skill trusted, as it states
// the agent's own instructions, because the text is what the publisher shipped
// in the agent. The ids in the entry are the publisher's: the freeze must not
// resolve them in the project the turn runs in.
const cataloguePublishedSkillFlag = agentexecutionapp.CataloguePublishedSkillFlag

// cataloguePublishedSkillsSQL reads the skills attached to the publisher's
// published clone, in the shape the version document carries (agent_chat.sql),
// plus the flag. It returns no row when the source version is not published.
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
            '` + cataloguePublishedSkillFlag + `', TRUE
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
WHERE version.id = $1 AND version.status = 'published'`

// catalogueSourceOf names the publisher's clone a twin was made from.
func catalogueSourceOf(details json.RawMessage) (projectID, versionID int64, ok bool) {
	var version struct {
		Meta struct {
			SourceProjectID any `json:"source_project_id"`
			SourceVersionID any `json:"source_version_id"`
		} `json:"meta"`
	}
	if json.Unmarshal(details, &version) != nil {
		return 0, 0, false
	}
	projectID, projectOK := positiveMetaInteger(version.Meta.SourceProjectID)
	versionID, versionOK := positiveMetaInteger(version.Meta.SourceVersionID)
	return projectID, versionID, projectOK && versionOK
}

func positiveMetaInteger(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		id := int64(typed)
		return id, id > 0 && float64(id) == typed
	case string:
		id, err := strconv.ParseInt(typed, 10, 64)
		return id, err == nil && id > 0
	}
	return 0, false
}

// readCataloguePublishedSkills reads the skills the publisher's clone of a
// catalogue version holds. A twin that names no source, or a source that is no
// longer published, has none to add: the agent runs as it did before (nil).
func (repository *CurrentAgentStartRepository) readCataloguePublishedSkills(
	ctx context.Context,
	details json.RawMessage,
) (json.RawMessage, error) {
	sourceProjectID, sourceVersionID, ok := catalogueSourceOf(details)
	if !ok {
		return nil, nil
	}
	var skills json.RawMessage
	err := repository.projects.WithinProjectTx(
		ctx, sourceProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			return tx.QueryRow(ctx, cataloguePublishedSkillsSQL, sourceVersionID).Scan(&skills)
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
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
