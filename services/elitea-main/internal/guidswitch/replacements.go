package guidswitch

// DefaultReplacements are the definitions that cannot come back as they were,
// because they compute with the digits of an id. The key is "kind:table:name";
// {schema} is the schema of the table. A check that only says "the id is
// positive" needs none: the restore step rewrites it (positiveChecks).
func DefaultReplacements() map[string]string {
	replacements := map[string]string{
		// One active suspension for each scope, project and key. A suspension of
		// the platform has no project: the empty GUID takes the place of -1.
		"index:execution_suspensions:execution_suspensions_one_active": `CREATE UNIQUE INDEX execution_suspensions_one_active
    ON {schema}.execution_suspensions (scope, COALESCE(project_id, ` + nilGUID + `), COALESCE(scope_key, ''))
    WHERE resumed_at IS NULL`,
		// The bell is read in the internal order of its rows: the page of changes of a
		// person, and the retention of the rows a person has seen.
		"index:notifications:notifications_user_sync_idx":    `CREATE INDEX notifications_user_sync_idx ON {schema}.notifications (user_id, sync_at, seq)`,
		"index:notifications:notifications_seen_created_idx": `CREATE INDEX notifications_seen_created_idx ON {schema}.notifications (created_at, seq) WHERE is_seen`,
		// The system actor (number 0) is the empty GUID after the switch.
		"check:execution_suspensions:execution_suspensions_system_two_person": `ALTER TABLE {schema}.execution_suspensions ADD CONSTRAINT execution_suspensions_system_two_person CHECK (resume_requires <> 'two_person' OR actor_id <> ` + nilGUID + ` OR resumed_by IS NULL
    OR (resume_approved_by IS NOT NULL AND resume_approved_by <> resumed_by))`,
		// The key of an agent suspension is the agent GUID as text.
		"check:execution_suspensions:execution_suspensions_scope_key": `ALTER TABLE {schema}.execution_suspensions ADD CONSTRAINT execution_suspensions_scope_key CHECK (
    (scope = 'platform' AND project_id IS NULL AND scope_key IS NULL)
    OR (scope = 'project' AND project_id IS NOT NULL AND scope_key = project_id::text)
    OR (scope = 'agent' AND project_id IS NOT NULL AND scope_key ~ ` + guidTextPattern + `)
    OR (scope = 'toolkit_type' AND project_id IS NULL AND scope_key ~ '^[a-z0-9]+$'))`,
	}
	// The ids of the poller of Inventory sources are text, and a check tests them for
	// digits. After the switch they are GUIDs; the cursor of the scan is a GUID or
	// "0" (no round).
	for table, columns := range map[string][]string{
		"inventory_refresh_sources": {"project_id", "toolkit_id", "source_id"},
		"inventory_refresh_grants":  {"project_id", "toolkit_id", "source_id"},
	} {
		for _, column := range columns {
			name := table + "_" + column + "_check"
			replacements["check:"+table+":"+name] = `ALTER TABLE {schema}.` + table + ` ADD CONSTRAINT ` + name + ` CHECK (` + column + ` ~ ` + guidTextPattern + `)`
		}
	}
	// The checks of the text columns that hold a user: a number of digits before, a GUID after.
	for table, column := range map[string]string{
		"vector_claim_tokens":      "actor_id",
		"local_turn_executions":    "actor_id",
		"inventory_refresh_grants": "actor_user_id",
	} {
		name := table + "_actor"
		if table == "inventory_refresh_grants" {
			name = table + "_" + column + "_check"
		}
		replacements["check:"+table+":"+name] = `ALTER TABLE {schema}.` + table + ` ADD CONSTRAINT ` + name + ` CHECK (` + column + ` ~ ` + guidTextPattern + `)`
	}
	replacements["check:browser_sessions:browser_sessions_owner_actor_id_check"] =
		`ALTER TABLE {schema}.browser_sessions ADD CONSTRAINT browser_sessions_owner_actor_id_check CHECK (owner_actor_id ~ ` + guidTextPattern + `)`
	replacements["check:inventory_refresh_scan:inventory_refresh_scan_cursor_project_id_check"] =
		`ALTER TABLE {schema}.inventory_refresh_scan ADD CONSTRAINT inventory_refresh_scan_cursor_project_id_check CHECK (cursor_project_id ~ '^(0|` + guidBody + `)$')`
	return replacements
}

// guidBody is the canonical text of a GUID (lower case, with dashes) as a pattern.
const guidBody = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

const guidTextPattern = `'^` + guidBody + `$'`
