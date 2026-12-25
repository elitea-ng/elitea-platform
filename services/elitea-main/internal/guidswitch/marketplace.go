package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The Marketplace (story #4638).
//
// A listing is an agent, a skill or a team. Which one it is, is said by the
// kind of the row (listings.kind, installs.entity_kind), so the rules of the
// columns read that kind and the rest follows from the map.
//
// The version of a listing is the pair (listing, number). For an agent or a
// skill the number is the id of the published version in the public project, so
// the version keeps the GUID that it already has. For a team the number is a
// counter from 1 and names no object: the version gets a GUID of its own, one
// for each pair, and the counter stays in a new column that people keep seeing
// as the version number. Both kinds go into the map as KindListingVersion, with
// the listing in the place of the project, so every column that holds the
// version of a listing is read the same way: the listing sits in the same row
// (or beside the id, in the JSON of an agent that was hired).

// KindListingVersion is the map kind of the version of a listing. The project
// of the entry is the listing, because the number is only unique inside it.
const KindListingVersion = "listing_version"

const (
	// VersionNumberColumn is the column that keeps the counter of a team version.
	// The switch adds it; a fresh install gets it from the migration that comes
	// with the story of the fresh install, and Compare allows its absence there.
	VersionNumberColumn = "version_number"

	listingVersionsTable = "elitea_marketplace.listing_versions"
	listingsTable        = "elitea_marketplace.listings"

	// publicSnapshot is the snapshot of the public project: the project of the
	// catalogue twin of a listing (listings.entity_id).
	publicSnapshot = "marketplace_public"
)

// entityKind is the kind of object that a Marketplace row names, from the kind
// column of the row.
func entityKind(column string, team bool) string {
	expr := `CASE ` + column + ` WHEN 'agent' THEN 'agent' WHEN 'skill' THEN 'skill'`
	if team {
		expr += ` WHEN 'team' THEN 'agent_team'`
	}
	return expr + ` END`
}

// jsonNumber reads a whole number out of a key of a JSON document, else NULL.
func jsonNumber(document, key string) string {
	return fmt.Sprintf(`(CASE WHEN (%[1]s ->> '%[2]s') ~ '^[0-9]{1,18}$' THEN (%[1]s ->> '%[2]s')::bigint END)`, document, key)
}

// marketplaceRules settles the columns of the Marketplace and the columns that
// hold the version of a listing.
func marketplaceRules() Rules {
	version := `'` + KindListingVersion + `'`
	// A row is a marketplace row when it names a listing. Another row of the same
	// column holds the version of an agent of its own project.
	forListing := func(listing, project string) (kind, scope string) {
		return `CASE WHEN ` + listing + ` IS NOT NULL THEN ` + version + ` ELSE 'agent_version' END`,
			`CASE WHEN ` + listing + ` IS NOT NULL THEN ` + listing + ` ELSE ` + project + ` END`
	}
	proposalKind, proposalScope := forListing(`listing_id`, `project_id`)
	actionListing := jsonNumber(`evidence`, `listing_id`)
	actionKind, actionScope := forListing(actionListing, `project_id`)

	rules := Rules{
		Kind: map[string]string{
			"shared elitea_marketplace.listings.entity_id":        entityKind(`kind`, false),
			"shared elitea_marketplace.listings.source_entity_id": entityKind(`kind`, true),
			"shared elitea_marketplace.installs.entity_id":        entityKind(`entity_kind`, true),

			"shared elitea_marketplace.listing_versions.version_id":                   version,
			"shared elitea_marketplace.installs.version_id":                           version,
			"shared elitea_marketplace.listing_feedback.version_id":                   version,
			"shared elitea_marketplace.listing_signals_daily.version_id":              version,
			"shared elitea_lifecycle.change_requests.marketplace_version_id":          version,
			"shared elitea_lifecycle.agent_workforce_proposals.listing_version_id":    version,
			"project conversation_skills.listing_version_id":                          version,
			"project application_versions.meta $.origin_version_id":                   version,
			"shared elitea_lifecycle.agent_workforce_proposals.applied $..version_id": proposalKind,
			"shared elitea_lifecycle.agent_workforce_proposals.payload $..version_id": proposalKind,
			"shared elitea_lifecycle.agent_workforce_proposals.evidence $.version_id": proposalKind,
			// The evidence of an automatic hire names the listing beside the version.
			"shared elitea_lifecycle.agent_automatic_actions.evidence $.version_id": `CASE WHEN kind = 'auto_hire' THEN ` + actionKind + ` ELSE 'agent_version' END`,
		},
		Scope: map[string]string{
			// The catalogue twin of a listing is in the public project, whose number
			// the map step puts into the snapshot (mapMarketplace).
			"shared elitea_marketplace.listings.entity_id": `elitea_switch.scope_via('` + publicSnapshot + `', 'project')`,

			"shared elitea_marketplace.listing_versions.version_id":                   `listing_id`,
			"shared elitea_marketplace.installs.version_id":                           `listing_id`,
			"shared elitea_marketplace.listing_feedback.version_id":                   `listing_id`,
			"shared elitea_marketplace.listing_signals_daily.version_id":              `listing_id`,
			"shared elitea_lifecycle.change_requests.marketplace_version_id":          `marketplace_listing_id`,
			"shared elitea_lifecycle.agent_workforce_proposals.listing_version_id":    `listing_id`,
			"project conversation_skills.listing_version_id":                          `listing_id`,
			"project application_versions.meta $.origin_version_id":                   jsonNumber(`meta`, `origin_listing_id`),
			"shared elitea_lifecycle.agent_workforce_proposals.applied $..version_id": proposalScope,
			"shared elitea_lifecycle.agent_workforce_proposals.payload $..version_id": proposalScope,
			"shared elitea_lifecycle.agent_workforce_proposals.evidence $.version_id": proposalScope,
			"shared elitea_lifecycle.agent_automatic_actions.evidence $.version_id":   `CASE WHEN kind = 'auto_hire' THEN ` + actionScope + ` ELSE project_id END`,
		},
	}
	// The notice of a listing (an update, a yank) names the version of the listing.
	noticeKind, noticeScope := forListing(jsonNumber(`meta`, `listing_id`), `project_id`)
	rules.Kind["shared centry.notifications.meta $.version_id"] = noticeKind
	rules.Scope["shared centry.notifications.meta $.version_id"] = noticeScope
	// The catalogue twins that a retirement removed are rows of the public project.
	for _, path := range []string{"applications[*].id", "applications[*].meta.default_version_id", "versions[*].id", "versions[*].application_id"} {
		rules.Scope["shared elitea_lifecycle.agent_registry.retire_snapshot $.public_twins."+path] = `elitea_switch.scope_via('` + publicSnapshot + `', 'project')`
	}
	return rules
}

// proposalRules says which kind of proposal an id names. An agent can be hired
// from an agent proposal (a new agent) or from a workforce proposal (an agent of
// the Marketplace), and both have written the same columns.
func proposalRules() Rules {
	const registry = "shared elitea_lifecycle.agent_registry.auto_hire_proposal_id"
	const either = `CASE WHEN %s THEN '` + KindAgentProposal + `' ELSE '` + KindWorkforceProposal + `' END`
	// The action of a hire from the Marketplace says so in its evidence.
	const snapshot = "auto_hire_from_marketplace"
	return Rules{
		Kind: map[string]string{
			"shared elitea_lifecycle.agent_automatic_actions.proposal_id": fmt.Sprintf(either, `kind = 'auto_hire'`),
			registry: fmt.Sprintf(either, `elitea_switch.scope_via('`+snapshot+`', tenant_project_id::text || '/' || application_id::text) IS NULL`),
		},
		Via: map[string]ScopeVia{
			registry: {
				Name:  snapshot,
				Table: "elitea_lifecycle.agent_automatic_actions",
				Snapshot: `SELECT DISTINCT ON (project_id, application_id) project_id::text || '/' || application_id::text, project_id
  FROM elitea_lifecycle.agent_automatic_actions
 WHERE kind = 'auto_hire' AND evidence ->> 'source' = 'marketplace_listing'`,
				Key: `tenant_project_id::text || '/' || application_id::text`,
			},
		},
	}
}

// chatSyncRules settles the tombstones of the chat sync. The message of a
// tombstone is gone, so nothing gives the GUID for its number but the tombstone
// itself, and the rows are removed: the clients read all chats again after the
// switch.
func chatSyncRules() Rules {
	return Rules{Kind: map[string]string{
		"project chat_sync_tombstones.entity_id": `CASE kind WHEN 'message_group' THEN NULL ELSE 'chat' END`,
	}}
}

// mapMarketplace adds the versions of the listings to the map, and the sources
// of listings that no longer exist. It runs after the map of every project
// (the twins are in it) and before any column is converted.
func mapMarketplace(ctx context.Context, tx pgx.Tx, public int64) (map[string]any, error) {
	detail := map[string]any{}
	for _, table := range []string{listingsTable, listingVersionsTable} {
		if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
			return detail, err
		}
	}
	// The counter of a team version stays in a column of its own.
	if _, err := tx.Exec(ctx, `ALTER TABLE `+listingVersionsTable+` ADD COLUMN IF NOT EXISTS `+VersionNumberColumn+` integer`); err != nil {
		return nil, fmt.Errorf("add the version number column: %w", err)
	}
	tag, err := tx.Exec(ctx, `
UPDATE `+listingVersionsTable+` AS v SET `+VersionNumberColumn+` = v.version_id
  FROM `+listingsTable+` AS l
 WHERE l.id = v.listing_id AND l.kind = 'team' AND v.`+VersionNumberColumn+` IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("keep the counters of the team versions: %w", err)
	}
	detail["team counters kept"] = tag.RowsAffected()

	// The project that is given must be the one that holds the twins; without one
	// the data decides (publicfit.go).
	found, err := candidatesFromMap(ctx, tx)
	if err != nil {
		return nil, err
	}
	public, tie, err := choosePublic(public, found)
	if err != nil {
		return nil, err
	}
	detail["public project"] = public
	if tie {
		// Two projects held the same number of twins. The lowest number was taken,
		// and the record of the run says so.
		detail["public project tie"] = true
	}
	if public > 0 {
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_switch.scope_snapshot (name, k, project) VALUES ($1, 'project', $2)
ON CONFLICT (name, k) DO UPDATE SET project = EXCLUDED.project`, publicSnapshot, public); err != nil {
			return nil, err
		}
	}

	// Every version of a listing: the twin keeps its GUID, a version without a
	// twin (a team, or an agent or skill whose twin was deleted by an unpublish)
	// gets one of its own. A snapshot has to outlive its twin while a project holds
	// it, so it is never removed for want of one.
	tag, err = tx.Exec(ctx, `
INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT $1, v.listing_id, v.version_id, COALESCE(twin.guid, gen_random_uuid())
  FROM `+listingVersionsTable+` AS v
  JOIN `+listingsTable+` AS l ON l.id = v.listing_id
  LEFT JOIN elitea_switch.guid_map AS twin ON twin.project_id = $2 AND twin.old_id = v.version_id
   AND twin.kind = CASE l.kind WHEN 'agent' THEN 'agent_version' WHEN 'skill' THEN 'skill_version' END
ON CONFLICT DO NOTHING`, KindListingVersion, public)
	if err != nil {
		return nil, fmt.Errorf("map the versions of the listings: %w", err)
	}
	detail["listing versions"] = tag.RowsAffected()
	// Every version has an entry now. A version without one would be read as
	// "no GUID" by every column that holds it.
	var unmapped int64
	if err := tx.QueryRow(ctx, `
SELECT count(*) FROM `+listingVersionsTable+` AS v
 WHERE NOT EXISTS (SELECT 1 FROM elitea_switch.guid_map AS m WHERE m.kind = $1 AND m.project_id = v.listing_id AND m.old_id = v.version_id)`, KindListingVersion).Scan(&unmapped); err != nil {
		return nil, err
	}
	if unmapped > 0 {
		return nil, fmt.Errorf("%w: %d versions of listings have no entry in the map (an older run left a unique index on the GUID?)", ErrBlocked, unmapped)
	}

	var lost int64
	if err := tx.QueryRow(ctx, `
SELECT count(*) FROM `+listingVersionsTable+` AS v
  JOIN `+listingsTable+` AS l ON l.id = v.listing_id AND l.entity_id IS NOT NULL AND l.kind IN ('agent', 'skill')
 WHERE NOT EXISTS (SELECT 1 FROM elitea_switch.guid_map AS twin WHERE twin.project_id = $1 AND twin.old_id = v.version_id
   AND twin.kind = CASE l.kind WHEN 'agent' THEN 'agent_version' ELSE 'skill_version' END)`, public).Scan(&lost); err != nil {
		return nil, err
	}
	// A listed agent whose version has no twin in the public project: either the
	// twin was deleted, or the public project is not the one that the listing was
	// made in. The version still gets a GUID of its own.
	detail["versions of a listed entity without a twin"] = lost

	// A listing outlives the agent, skill or team it was made from. Its source
	// keeps a GUID of its own, so the listing and its installs are not removed.
	tag, err = tx.Exec(ctx, `
INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT DISTINCT ON (k.kind, l.source_project_id, l.source_entity_id) k.kind, l.source_project_id, l.source_entity_id, gen_random_uuid()
  FROM `+listingsTable+` AS l
 CROSS JOIN LATERAL (SELECT `+entityKind("l.kind", true)+` AS kind) AS k
 WHERE k.kind IS NOT NULL
   AND NOT EXISTS (SELECT 1 FROM elitea_switch.guid_map AS m WHERE m.kind = k.kind AND m.project_id = l.source_project_id AND m.old_id = l.source_entity_id)
ON CONFLICT DO NOTHING`)
	if err != nil {
		return nil, fmt.Errorf("map the sources that are gone: %w", err)
	}
	detail["sources that are gone"] = tag.RowsAffected()
	return detail, nil
}

// mapDeletedChats gives the GUID of a chat that is gone but has a tombstone: the
// tombstone keeps the uuid of the chat, which is the id the chat has after the
// switch. The tombstones tell a client what was deleted, so they keep their rows.
func mapDeletedChats(ctx context.Context, tx pgx.Tx, schema string, project int64) (int64, error) {
	table := pgx.Identifier{schema, "chat_sync_tombstones"}.Sanitize()
	if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
		return 0, err
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT DISTINCT ON (entity_id) $1, $2, entity_id, entity_uuid FROM %s
 WHERE kind <> 'message_group' AND entity_uuid IS NOT NULL
 ORDER BY entity_id, id DESC
ON CONFLICT DO NOTHING`, table), KindChat, project)
	if err != nil {
		return 0, fmt.Errorf("map the deleted chats of %s: %w", schema, err)
	}
	return tag.RowsAffected(), nil
}

// mapDeletedNotifications gives the GUID of a notification that is gone but has a
// tombstone, which keeps the uuid that the notification had. A client that was away
// learns from the tombstone what was deleted.
func mapDeletedNotifications(ctx context.Context, tx pgx.Tx) (int64, error) {
	const table = "centry.notification_tombstones"
	if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT DISTINCT ON (notification_id) $1, 0, notification_id, notification_uuid FROM `+table+`
 WHERE notification_uuid IS NOT NULL
 ORDER BY notification_id, id DESC
ON CONFLICT DO NOTHING`, KindNotification)
	if err != nil {
		return 0, fmt.Errorf("map the deleted notifications: %w", err)
	}
	return tag.RowsAffected(), nil
}
