package guidswitch

// DefaultReplacements are the definitions that cannot come back as they were,
// because they compute with the digits of an id. The key is "kind:table:name";
// {schema} is the schema of the table. A check that only says "the id is
// positive" needs none: the restore step rewrites it (positiveChecks).
func DefaultReplacements() map[string]string {
	return map[string]string{
		// One active suspension for each scope, project and key. A suspension of
		// the platform has no project: the empty GUID takes the place of -1.
		"index:execution_suspensions:execution_suspensions_one_active": `CREATE UNIQUE INDEX execution_suspensions_one_active
    ON {schema}.execution_suspensions (scope, COALESCE(project_id, ` + nilGUID + `), COALESCE(scope_key, ''))
    WHERE resumed_at IS NULL`,
	}
}
