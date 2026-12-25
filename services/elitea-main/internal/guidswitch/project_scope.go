package guidswitch

import "strings"

// docProject reads a project number out of a key of a document of the row, else
// NULL. It is the project that a document names beside an id: a participant of a
// Marketplace agent carries the id of the agent and the public project that
// holds it, and number 10 of the one is not number 10 of the other.
func docProject(document string, keys ...string) string {
	text := document + ` #>> '{` + strings.Join(keys, ",") + `}'`
	// 0 is no project (the administrator publish once wrote it): the id then
	// belongs to the project of the schema.
	return `(CASE WHEN (` + text + `) ~ '^[1-9][0-9]{0,17}$' THEN (` + text + `)::bigint END)`
}

// inProjectOf is the project of an id: the first project that the document
// names, else the project of the schema ($project, see sqlCtx.expand).
func inProjectOf(named ...string) string {
	return `COALESCE(` + strings.Join(named, ", ") + `, $project)`
}

// otherProjectRules settles the ids that name an object of ANOTHER project, which
// the document says beside the id. The paths read that project from the same
// document (the paths of the project are converted last, see isProjectLast), and
// fall back to the project of the schema when the document names none.
func otherProjectRules() Rules {
	const meta = `meta`
	parent := inProjectOf(docProject(meta, "parent_project_id"))
	source := inProjectOf(docProject(meta, "source_project_id"))
	forkOrSource := inProjectOf(docProject(meta, "parent_project_id"), docProject(meta, "source_project_id"))
	participantOf := inProjectOf(docProject("entity_meta", "project_id"))
	participant := inProjectOf(docProject(meta, "single_participant", "entity_meta", "project_id"))
	editorTest := inProjectOf(docProject(meta, "editor_test", "project_id"))
	// The settings of a toolkit of the type application name the project of the
	// agent beside its number. Any other type keeps its own project: its project_id
	// is the id of the other product.
	toolkitApplication := `CASE WHEN type = 'application' THEN ` + inProjectOf(docProject("settings", "project_id")) + ` ELSE $project END`
	// The participant a mapping belongs to names the project of the version in its
	// settings. chat_participant_mapping is converted before chat_participants
	// (tables go by name), and the project of the participant is a number then.
	mappingVersion := `COALESCE((SELECT ` + docProject("p.entity_meta", "project_id") + ` FROM $schema.chat_participants AS p WHERE p.id = participant_id), $project)`

	return Rules{
		Kind: map[string]string{
			// Only a toolkit of the type application holds a project of this platform.
			"project elitea_tools.settings $.project_id": `CASE type WHEN 'application' THEN 'project' END`,
		},
		Scope: map[string]string{
			"project chat_participants.entity_meta $.id":                    participantOf,
			"project chat_participant_mapping.entity_settings $.version_id": mappingVersion,

			"project chat_conversations.meta $.single_participant.entity_meta.id":             participant,
			"project chat_conversations.meta $.single_participant.entity_settings.version_id": participant,
			"project chat_conversations.meta $.editor_test.application_id":                    editorTest,
			"project chat_conversations.meta $.editor_test.application_version_id":            editorTest,

			"project applications.meta $.parent_entity_id": parent,

			"project application_versions.meta $.parent_entity_id":            parent,
			"project application_versions.meta $.parent_published_app_id":     forkOrSource,
			"project application_versions.meta $.parent_published_version_id": forkOrSource,
			"project application_versions.meta $.source_application_id":       source,
			"project application_versions.meta $.source_version_id":           source,

			"project skills.meta $.parent_entity_id":          parent,
			"project skill_versions.meta $.parent_entity_id":  parent,
			"project skill_versions.meta $.parent_version_id": parent,
			"project skill_versions.meta $.source_skill_id":   source,
			"project skill_versions.meta $.source_version_id": source,

			"project elitea_tools.meta $.parent_entity_id":           parent,
			"project elitea_tools.settings $.application_id":         toolkitApplication,
			"project elitea_tools.settings $.application_version_id": toolkitApplication,
			"project elitea_tools.settings $.version_id":             toolkitApplication,
		},
	}
}

// snapshotRules settles the copies of a version that other tables keep: the
// revisions of a version (version_revisions.snapshot) and the catalogue twins
// that a retirement removed. A revision holds one version, so its document names
// the other project as the version does. The twins are a list, and a rule reads
// the row and not the element: the origin of the publication is the project of
// the agent, which is the project of the row, and the origin of a fork gets no
// project, so that the number of one project never becomes an object of another.
func snapshotRules() Rules {
	const meta = `snapshot`
	inProject := func(named ...string) string {
		return `COALESCE(` + strings.Join(named, ", ") + `, tenant_project_id)`
	}
	parent, source := docProject(meta, "meta", "parent_project_id"), docProject(meta, "meta", "source_project_id")
	const (
		revision = "shared elitea_lifecycle.version_revisions.snapshot $.meta."
		twins    = "shared elitea_lifecycle.agent_registry.retire_snapshot $.public_twins."
		nowhere  = `NULL::bigint`
	)
	return Rules{
		Kind: map[string]string{
			revision + "origin_version_id": `'` + KindListingVersion + `'`,
		},
		Scope: map[string]string{
			revision + "origin_version_id":           jsonNumber(`snapshot -> 'meta'`, `origin_listing_id`),
			revision + "parent_entity_id":            inProject(parent),
			revision + "parent_published_app_id":     inProject(parent, source),
			revision + "parent_published_version_id": inProject(parent, source),
			revision + "source_application_id":       inProject(source),
			revision + "source_version_id":           inProject(source),

			twins + "versions[*].meta.parent_entity_id":            nowhere,
			twins + "versions[*].meta.parent_published_app_id":     nowhere,
			twins + "versions[*].meta.parent_published_version_id": nowhere,
			twins + "applications[*].meta.parent_entity_id":        nowhere,
		},
	}
}
