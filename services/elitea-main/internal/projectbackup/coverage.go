package projectbackup

// The coverage list (issue 3920). EVERY table that holds data of a project is
// listed here once, with what a backup does with it:
//
//   - backed up: the table is in TenantTables (the columns are reviewed there)
//     or in BackedUpOther (a table that a category reads without a column list);
//   - left out on purpose: LeftOut gives the reason, which the person reads in the
//     details of a backup and in the preview, with the count of this project;
//   - derived or technical: Technical gives the reason; nothing of a person's
//     work is lost, so it is not shown.
//
// A table that is in none of the three fails the test of the catalogue, so a
// table that a later migration adds is decided by a person before it can be
// silently missing from a backup.

// BackedUpOther are tables that a category writes or reads and that have no
// column list in TenantTables. The value is the category.
var BackedUpOther = map[string]string{
	"agent_heartbeat_settings": "definitions",
	"restored_run_history":     "run_history",
}

// LeftOutTable is a table that a backup does not carry on purpose.
type LeftOutTable struct {
	// Reason is shown to the person, in simple English. The same text is in the docs.
	Reason string
	// Where is the SQL condition (after WHERE) that counts what the project loses.
	// It is empty when every row of the table counts.
	Where string
}

// LeftOut is the list of tables that a backup leaves out on purpose.
var LeftOut = map[string]LeftOutTable{}

// Technical are tables that hold nothing of a person's work: indexes, caches,
// counters, queues, internal order numbers and the journal of the platform.
var Technical = map[string]string{}

// SharedLeftOut and SharedTechnical do the same for the tables of the shared
// schemas that carry a project id. The key is "schema.table".
var SharedLeftOut = map[string]LeftOutTable{}
var SharedTechnical = map[string]string{}
