// Package guidswitch converts the database from numeric ids to GUIDs
// (ADR-0068, story 14). It is the engine behind "elitea-migrate switch".
//
// Nothing in a server calls this package. The command refuses to change
// anything unless it is started with the confirmation flag, and a server of
// the current release does not understand a database that was converted.
//
// # What it reads
//
// The list of id columns, services/elitea-main/migrations/id_columns.json, says
// for every integer id column and every JSON id path whether it "moves" or
// "stays", and what to do with a number whose object no longer exists
// (on_deleted). The command does not guess: a column that is not in the list is
// not touched, and the CI gate keeps the list complete. The GUID of every
// object is already in its table (shared 0407, tenant 0266), and the command
// checks that with internal/guids before it starts.
//
// # The order of steps
//
//  1. Preflight (no change). The GUIDs of all objects are complete, the list
//     matches the catalog (every column exists and has the listed type), and
//     every moving column can be handled. See Check. It runs only at the start:
//     a run that goes on after a stop skips the GUID check, because the
//     database is partly converted.
//  2. map. One table, elitea_switch.guid_map, holds (kind, project number,
//     old number, GUID) for every object. It is built once from the object
//     tables and is the only place the conversion reads numbers from, so the
//     object tables may change (their own id becomes the GUID) while other
//     tables are still converted. It is also the number-to-GUID record of
//     decision 10.
//  3. Plug-in steps in Options.Before (for example closing paused runs).
//     After them the step "orphans" (orphans.go) removes the rows of shared tables
//     whose rule is remove-row, with the rows of other shared tables that belong
//     to them, while the foreign keys still tell which ones do.
//  4. drop. Every foreign key and check constraint that touches a moving
//     column, every trigger and index whose definition names one, and every
//     view that depends on one is written to elitea_switch.saved and dropped.
//  5. convert. For each table: numbers without an object are handled by the
//     rule of the list; ids inside JSON and in text are rewritten; the column
//     types change in one ALTER TABLE; the old number of an object's own id
//     column is replaced by the value of its uuid column, and the uuid column
//     goes; defaults and sequences of converted columns go.
//  6. restore. The saved definitions come back, checks and foreign keys first,
//     views last. A definition that cannot come back because it computes with
//     the digits (an operator that does not exist for a GUID) is recorded and
//     can be replaced through Options.Replacements; the run does not finish
//     while one is left (step verify).
//  7. verify. No number is left at any listed JSON path or in any listed text
//     column, every listed column has its new type, nothing is left unrestored.
//  8. rename. Each project schema p_<number> becomes p_<32 hex digits of the
//     GUID> (libs/go/tenantschema.GUIDName).
//  9. functions (functions.go). Every function of a project schema is made again
//     with the new schema name, and the functions that expect digits after "p_"
//     or keep an id in a number type are replaced (story 4493). A scan at the end
//     names any function that still expects digits, and stops the run.
//     The step "tenant-baseline" follows (tenant_baseline.go): it copies the
//     structure of a converted project to the template schema
//     elitea_tenant_baseline and replaces create_tenant_schema(text), so that a
//     project made after the switch gets the converted shape (see "New projects"
//     below).
//  10. Plug-in steps in Options.After. The sealed secrets, digests, NATS counters,
//     audit chain and paused runs (stories 4478 to 4481) run here, while the map
//     still exists.
//  11. export. The number-to-GUID file (decision 10): one CSV line for every
//     object, kind, project number, old number and GUID, with a file of its
//     SHA-256 beside it (the form "sha256sum -c" reads). It is written to a
//     temporary name and moved. A run without a file name is refused, because
//     the numbers exist nowhere else when the run ends.
//  12. cleanup. The helper tables and functions (guid_map, saved, scope_snapshot,
//     guid_of, guids_of, scope_via) are dropped. elitea_switch.run and
//     elitea_switch.progress stay: they are the record that the switch finished,
//     and a second run, and -check, read it and do nothing.
//
// # New projects after the switch
//
// Project provisioning calls create_tenant_schema('p_<GUID>') and then applies the
// tenant migrations that are newer than what the schema holds. Before the switch
// that function builds the tables with number keys, and the switch converts only
// the schemas that exist. The step "tenant-baseline" settles it:
//
//   - elitea_tenant_baseline is an empty copy of the converted tables, made from
//     the catalog by elitea_runtime.clone_tenant_structure. It is a template, not
//     a project (its name does not match ^p_[0-9a-f]{32}$), so no scan of projects,
//     tenant migration or grant per project sees it. Compare, the row counts and
//     the catalog signature leave it out.
//   - create_tenant_schema(text) copies it, writes the one seed row (the read
//     settings of the chats, a time) and records the tenant migrations that the
//     baseline holds in the ledger of the new project (the list is in the body of
//     the function, from the project that was copied). Later tenant migrations are
//     not in it: ApplyTenant applies them to a new project as to any other.
//   - It is the same on a fresh install (migrations, then the conversion in place)
//     and on an upgraded installation (the copy of the database). Both end the
//     run with the step, so there is one definition of a new project.
//   - A stop in the middle of the step rolls its unit back; the next run builds it
//     again. Before the swap the copy is dropped with the template inside it.
//   - What the copy cannot carry (a view, a policy, a rule, a partition, a type,
//     statistics, a grant on a function) is refused with a message, so a later
//     tenant migration that adds one is found by the dry run of the step and by
//     CheckNewProject, which builds a project in a transaction and rolls it back.
//     The check of a finished database reads the template and the function.
//
// # DeepWiki and Inventory keep their content
//
// The wikis, the knowledge graphs, the search indexes, the entity vectors and the
// paid answers of the models are converted, never deleted. A line of the list with
// "provider": "deepwiki" or "inventory" names a table of one of the two services.
// The table is in the main database or in a database of the service. In the main
// database the line is converted with the rest: a service that is not installed
// has no table and its lines are skipped, without a problem. For a database of the
// service, ProviderStep (Options.After) and ConvertProvider read the map of this
// run (project and toolkit), seed a copy of it in that database and run the
// same drop, convert, restore and verify steps there, in one unit per database.
// CheckProvider and VerifyProvider are the questions before and after. A row of a
// project or toolkit that no longer exists follows on_deleted (remove-row).
//
// Text columns that hold an id as text (the poller memory and the confirmations of
// Inventory sources, inventory_graph.sources.toolkit_id) are rewritten like any
// text id, after the integer project columns, because their rows are scoped by a
// sibling project column. The checks and keys of such a column are written out and
// put back with GUID patterns (DefaultReplacements). The migrations of the two
// services (deepwiki 0013, inventory 0014) change an empty database only, do
// nothing on a converted one and stop on rows with numbers.
//
// # The Marketplace (story #4638)
//
// A listing is an agent, a skill or a team, and the kind of the row says which
// (marketplace.go). The map step adds the version of every listing as the kind
// listing_version, with the listing in the place of the project: a version of an
// agent or skill keeps the GUID of its twin in the public project (Options.
// PublicProject, or the project that the data points to), and a version of a team
// gets a GUID of its own, one for each pair of listing and counter. The counter
// stays in the new column listing_versions.version_number. A version whose twin is
// gone also gets a GUID of its own, because an install holds its snapshot, and the
// source of a listing that no longer exists gets one too, so the listing and its
// installs are not removed. The fourteen columns that hold a listing's entity or
// version have a Kind and a Scope rule and none is deferred.
//
// # Sealed secrets and keys of the vault (story 18)
//
// The vault rows (centry.secrets_key and secrets_data, id "project-<n>") and
// the keys of the credential evidence (credential_last_use and
// credential_review_state: "<project>:<name>" and "<binding>/<toolkit>/<reference>")
// are rewritten by the core, with Rules.Text and Rules.TextScoped. The vault
// row id becomes "project-<GUID>"; "admin" and "project-0" keep theirs. The
// wrapped project key and the data do not name the row, so they are not touched.
//
// SecretsStep (step "seal", in Options.After) seals stored secrets again when
// the additional data of their seal names an id that moves. A SealTarget holds
// the store's own vaultseal.Table (the old form, read from the row with the
// numbers that the map holds for the GUIDs) and the function of the new form.
// One unit is one table in one transaction, so a kill leaves a table wholly old
// or wholly new, and each envelope opens with the form that matches. An
// envelope that opens with the new form is left alone. One that opens with
// neither stops the switch and changes no row of its table; the message names
// the table, the column and the key of the row, and nothing of the value. A
// table that names an id that moves and has no target yet is in the awaiting
// list: the step stops while it holds a live secret, because nothing would open
// it afterwards. CheckAwaiting asks the same before the first change, so the
// check and the confirmed run refuse while the database is still all numbers.
// The stores and their forms after the switch are in internal/guidswitchstores;
// each store builds both forms from one function, so they cannot drift. A row
// that is not live is sealed again when it opens and left when it does not. The
// number 0 that became the nil GUID is read back as 0. The key ring is read
// only when a table holds a secret.
//
// The digests of Marketplace versions are computed again where the definition
// changed and the old digest was valid (marketplace_digests.go).
//
// Before the first change the preflight opens every live secret with the form
// it has now (SecretsStep.CheckOpen), so a secret that does not open stops the
// switch while the database is still all numbers. The step reads a table in
// pages of 500 rows by key and holds one page in memory; the pages are still one
// transaction, so a very large table is not loaded whole and a kill still leaves
// it wholly old or wholly new.
//
// # Definition digests, service accounts, run tokens
//
// A binding of an agent identity and a release hold a digest of the stored
// definition of their version, over the project, agent and version numbers
// (agentidentity.LegacyVersionDefinitionDigest). DigestSteps gives two steps.
//
//   - "digests-audit" (Options.Before, numbers still exist): reads every row of
//     elitea_identity.agent_identity_bindings and
//     elitea_lifecycle.application_releases, reads the version with the
//     server's own reader (DigestReaders.Old), and records in
//     elitea_switch.digest_audit whether the stored digest is the digest of the
//     version now. It also lifts the guard trigger of the releases
//     (application_releases_immutable), because the conversion changes ids
//     inside the pins and the frozen definition of a row that the guard refuses
//     to change.
//   - "digests" (Options.After, ids are GUIDs): for a row that was valid, reads
//     the version under its GUIDs (DigestReaders.New) and writes
//     agentidentity.VersionDefinitionDigestGUID. A row that was not valid keeps
//     its old digest, which no version of the new form has, so it stays not
//     matching. A valid row whose version cannot be read stops the step and
//     names the row (ErrDigestLost); nothing of the table is written, and the
//     run goes on after the cause is removed. The step also writes the ids of
//     the frozen definition of each release (the five paths that the list
//     leaves to it as keep-number: a number that names no object stays as it
//     is), and as the last unit puts the guard back and drops the audit.
//
// DigestReaders.New is the reader of the converted database. The command gives
// the server's own reader of a version (cmd/elitea-migrate, digestReaders), the
// one that admission uses, so the digest the step writes is the digest that
// admission computes. A reader that gives none makes CheckDigests refuse, before
// the first change, a database that holds a valid digest; a database with no
// valid digest passes.
//
// ServiceAccountsStep renames system_user_<number>@centry.user to
// system_user_<GUID>@centry.user (GUID as lower-case text with hyphens). Run
// tokens are not stored: they carry the project in a claim and expire, no run is
// active during the switch, so an old token is simply not accepted by the server
// of the new form, which reads a GUID there (the story of the runtime).
//
// The server of the new form reads the project system account by its GUID address
// (the minter of purpose tokens, the local validator, the posture and directory
// readers and the credential kind), so a database converted by this step is
// served correctly on that point. The posture reader still accepts the number
// form for rows of an account that was never renamed.
//
// Operator note: the guard of the releases is lifted by the audit unit and put
// back by the last unit of the digests step. If a run stops in between, the
// immutability of releases stays off until a rerun finishes; finish the run or
// restore the database, do not serve from it as it is.
//
// # Audit evidence (story 20)
//
// See audit.go. CheckAuditOutbox refuses a start while events of the security
// audit are not delivered. AuditEvidenceSteps (Options.After) claims the nine
// columns that keep their number and gives legal_holds the GUIDs beside it.
// AuditClosingSteps (Options.Last, after the file of numbers) appends a closing
// event to the old admin chain and to every old partition of the security audit;
// it names the new chain and holds the SHA-256 of the file.
//
// # One transaction per unit, and how it continues
//
// A step is a list of units: the shared tables (one unit per table) and then
// the projects (one unit per project, all its tables). A unit runs in one
// transaction that also inserts its row into elitea_switch.progress, so a unit
// is either done and recorded or not done at all. A run that was killed, even
// with SIGKILL, is started again with the same command: finished units are
// skipped and the unit that was open is run from its start, because its
// transaction was rolled back. No row is lost and none is converted twice.
// elitea_switch.run keeps the SHA-256 of the list; a different list is refused,
// because half of the work was done by the other one.
//
// Units of one group run in parallel (Options.Parallel, 8 by default). The
// shared tables are a group of their own and finish before the first project.
// One session holds an advisory lock for the whole run, so a second command
// waits and then refuses.
//
// # Locks and time
//
// The command is for the maintenance window: servers are stopped, so it does
// not try to be gentle. Each unit takes ACCESS EXCLUSIVE locks on the tables it
// changes. lock_timeout is 5 s per statement, and a unit that hit a lock
// timeout or a deadlock is repeated (5 times, with a growing pause) before the
// run stops. ALTER COLUMN TYPE rewrites the table and rebuilds its indexes; the
// time is about the size of the table (the ADR measured 45 s per GB of rows).
// The lookup of a GUID in a column type change is one index probe on the map
// for each row (ALTER COLUMN TYPE allows no join). The ids inside JSON and text
// are read set-based: the map of a project and kind is read once for a whole
// column.
//
// # The project of a row, and the kind of an object
//
// A number of an agent is only unique inside its project, so the lookup needs the
// project of the row. A table that has one project column uses it. For the
// other tables the rules of DefaultRules decide, from the writers and the schema:
//
//   - Rules.Scope: an expression over the row (execution_jobs: the resource
//     project, because the toolkits of a run live there and the projection
//     project only says where the run is shown);
//   - Rules.Via: the project comes from another table. The query runs once, in
//     the map step, before any column is converted, so the order of the tables
//     does not matter. The rows of runs name their execution (resource project
//     of execution_jobs), the runs of a release gate name their gate, a run of a
//     pipeline carries its project in text, and the keys of the platform
//     configuration take the project of the same section.
//
// A column that holds several kinds of object gets Rules.Kind, a SQL expression
// over the kind column of the row (social pins: entity; marketplace-free tables
// only). A row whose kind is NULL holds no id of an object (a user in a list of
// participants, a pin on a configuration) and is left as it is in text and JSON,
// and takes on_deleted in a column that must become a GUID. A composed text key
// ("toolkit:7:9", "7/7/12") is rewritten by Rules.Text; a rewriter that finds a
// number without an object returns ErrNoObject and on_deleted decides.
//
// The parts of a chat that have very many rows (messages, items, canvas
// versions, trace steps, context frames) are not in the map of old numbers and
// not in the CSV (KindSpec.InMap is false). A column that refers to them reads
// the GUID from their own table. Participants, chat folders, chat templates,
// shared links and feedback are in the map. The old number of a row stays in seq, so the order
// of the messages is the same before and after, also for the same time.
//
// The number 0 is "no object" (the platform, all versions). It is not counted
// as a number without an object. It becomes NULL, or the empty GUID where the
// column cannot be NULL (a key part). A check that says "the id is positive"
// comes back as "the id is not the empty GUID" (positiveChecks). A definition
// that computes with digits in any other way needs Options.Replacements;
// DefaultReplacements has the known ones.
//
// What no rule here settles is deferred and named: Rules.Later gives the story
// that converts it, and the check says "not ready" until then.
//
// # A number without an object
//
// For a column with on_deleted:
//
//   - remove-row: the row is deleted;
//   - set-empty: a scalar becomes NULL (the column must allow it, else the run
//     stops with the column named), an array becomes empty, a JSON value
//     becomes null. A person who is gone and whom a column must name (NOT NULL,
//     with the check "the id is positive") gets a GUID of the kind deleted_user.
//     A column that can be NULL stays filled when a check ties it to other
//     columns (keepsFilled): a person gets the same GUID of deleted_user, another
//     object a GUID that names nothing, and 0 the empty GUID;
//   - remove-element: the element leaves its array;
//   - none: the run stops and names the column, the number and the number of
//     rows. This is the "number left at a known path" rule;
//   - keep-number: the column is handled by a plug-in step (evidence keeps the
//     old number beside the GUID). The core does not touch it, and Check lists
//     it as deferred. The exception is the sender in the meta of a
//     notification (KeepsNumberInPlace): the core writes the GUID, and the
//     number of a deleted account stays.
//
// The count of every case is stored in the detail of the unit.
//
// # Foreign keys, sequences, indexes, views, triggers and functions
//
//   - Foreign keys: dropped before and added back after (steps 4 and 6), so the
//     rows are checked once, against the converted columns.
//   - Sequences: the default of a converted column is dropped, and the sequence
//     it owned goes. The own id of an object gets DEFAULT gen_random_uuid().
//   - Indexes: an index over plain columns is rebuilt by ALTER COLUMN TYPE. An
//     index with a predicate or an expression on a moving column is saved,
//     dropped and created again.
//   - Views: saved with their grants, dropped (also the views that depend on
//     them) and created again in the same order.
//   - Triggers that name a moving column in UPDATE OF or WHEN are saved and
//     created again. A trigger function that expects digits is replaced by
//     the functions step (functions.go); Check does not see inside function
//     bodies, but the check of a finished database does.
//   - Anything else that depends on a moving column (a policy, a rule) stops
//     the ALTER with the PostgreSQL message, and the unit rolls back.
//
// # Check mode
//
// "elitea-migrate switch -check" changes nothing. It only reads: the catalog
// and the list of projects are read on the ordinary pool, and the counts of
// numbers without an object run in a read-only transaction. The column types
// are read for one project only (the first), so a project schema that differs
// from it is not seen by the check. It prints a Report: columns of the list that are not
// in the database or have another type, columns that cannot be handled and why,
// deferred columns, the count of numbers without an object for each column,
// and the GUID check of internal/guids. The GUID check is left out once a run
// has started, because the database is then partly converted. It exits with 3
// when something blocks the switch. It cannot be combined with -compare-url.
//
// # Comparison with a fresh install
//
// The fresh install schema changes in later stories, so the comparison does not
// hold a copy of the expected schema. Compare reads the catalogs of the
// converted database and of a database that was freshly migrated by the
// release the switch ships with, and treats the list as the allowed
// difference: a column of the list that moves has the type uuid after the
// switch, and in the fresh database either that type or the old integer one
// (until the stories that change the migrations have landed). Project schema
// names are compared as one name. Everything else, columns, nullability,
// defaults, constraint names, index names, functions and triggers, must be
// equal. The saved definitions that could not be restored are differences too.
//
// # Queues, open runs, sessions and rule counters
//
// RuntimeSteps (Options.Before), RuntimeAfterSteps (Options.After) and QueuesDrained (the preflight) cover the
// data that is not in a table of ids. QueuesDrained refuses a start while a
// command in the outbox belongs to a run that the switch does not end (the job is
// missing or not open). A command of an open run is allowed, because the steps
// below end that run and it never delivers the command. The command streams are
// read but are not a reason to stop: the workers are stopped first, what waits
// there belongs to an ended run, and the upgrade purges the streams after the
// swap. The command reads the streams through the runtime NATS settings.
//
// The steps empty the counters of the security rules (their group key is a
// digest of numbers; the window is short), cancel every open, paused or
// draining run by the update of the kill switch, and delete the sessions of the
// agent worker in the agent-state database. The waits of those runs end later,
// in RuntimeAfterSteps (Options.After, first): open approval and question
// cards, external waits, and approvals without a decision end by the close path
// of a stop, which is server code for the converted database and so cannot run
// on the old numbers. A job that was cancelled earlier and has not settled gets
// the same, and its worker settles it after the switch. The steps are
// idempotent, and a unit that was killed runs again from its start.
//
// The command needs the agent-state database while the list holds the columns
// of the sessions (NeedsAgentState). There the sessions are deleted and the
// project columns of all twelve tables become GUIDs (agentstate.go): the
// sandbox receipts keep their rows, with tenant_id as the GUID text and
// project_id as a uuid, so a project with a GUID can use sessions after the
// switch. The migration that gives a fresh install the same columns belongs to
// the stories that change the Rust code which reads them (#4468, #4477).
//
// The runs that the switch ends carry the cancel reason platform_upgrade
// (shared migration 0431): the chat shows why they ended and that they can be
// started again (RuntimeOptions.CancelReason).
//
// # Budget counters
//
// CountersStep (Options.After) copies the counters of the gateway in NATS
// (gateway.budget.counter.<scope>.<scope_id>.<period>) to subjects with the GUID
// of the project, reads each back, and compares the counters with the ledger.
// It adds a difference and never a total, so a repeat after a stop counts
// nothing twice. CheckCounters is the start check: a counter above its ledger
// row means a delta that the scheduler has not written yet, and the switch does
// not start. RewriteBudgetScopeID converts the member scope of the ledger
// ("<project>:<user>"). See counters.go.
//
// Not done here: the storage and vector readers (story 19) and the other data of
// the stories 20 and 21 (see the pull request).
//
// # The step interface
//
// A Step lists Units. A unit is a function that gets a transaction and returns
// a detail for the progress record. Work outside the database (NATS, object
// stores, sealed secrets) must be idempotent: a unit that was killed after its
// effect and before its commit runs again. Options.Before and Options.After
// take such steps; internal state is available from Env.
package guidswitch
