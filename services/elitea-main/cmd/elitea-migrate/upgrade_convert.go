package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func init() {
	// The Converter works on the copy (or in place, for a fresh install and a
	// converted database). The factory does no I/O; every method opens the
	// pools it needs and closes them before it returns.
	factories.Converter = func(e *upgradeEnv) (upgrade.Converter, error) {
		return &converter{lookup: e.Lookup, log: e.Log}, nil
	}
	factories.Exporter = func(e *upgradeEnv) (upgrade.MappingExporter, error) {
		return &mappingExporter{lookup: e.Lookup}, nil
	}
}

// The values the converter keeps in the ledger.
const (
	ledgerGUIDKind      = "guid"
	ledgerRowCountsKind = "rowcounts"
	ledgerRowCountsKey  = "before"
	// comparisonSuffix names the throw-away database that holds a fresh install.
	comparisonSuffix = "_guid_cmp"
)

// converter is the Converter of the upgrade (B6.1 to B6.4, B6.6 to B6.8).
type converter struct {
	lookup func(string) (string, bool)
	log    *slog.Logger
	// parallel is the number of units that run at once. Zero is eight.
	parallel int
	// lockWait is how long a unit waits for a lock. Zero is a minute.
	lockWait time.Duration
}

var _ upgrade.Converter = (*converter)(nil)

func (c *converter) logger(env upgrade.Env) *slog.Logger {
	switch {
	case env.Log != nil:
		return env.Log
	case c.log != nil:
		return c.log
	}
	return slog.Default()
}

// mainDatabase is the main database of the run.
func (c *converter) mainDatabase(env upgrade.Env) (upgrade.Database, error) {
	for _, d := range env.Run.Databases {
		if d.Role == upgrade.RoleMain {
			return d, nil
		}
	}
	return upgrade.Database{}, fmt.Errorf("%w: the run lists no main database", upgrade.ErrUsage)
}

// agentStateName is the name of the agent-state database that a step works on,
// or "" when the deployment has none. A URL that names the main database gives
// the main database's name: the tables are in the same one.
func (c *converter) agentStateName(env upgrade.Env, place upgrade.Place) (string, error) {
	for _, d := range env.Run.Databases {
		if d.Role == upgrade.RoleAgentState {
			return d.Physical(place), nil
		}
	}
	if url, _ := c.lookup(upgrade.EnvAgentStateURL); url == "" {
		return "", nil
	}
	main, err := c.mainDatabase(env)
	if err != nil {
		return "", err
	}
	return main.Physical(place), nil
}

// agentSessions opens the agent-state database that holds the sessions of the
// agent worker, which the conversion deletes. A deployment with no agent-state
// database has no such sessions: it gets no pool, and the log says so. A refusal
// here would stop every deployment that has no standalone worker, and only after
// the copy and the migrations. The close function is always safe to call.
func (c *converter) agentSessions(ctx context.Context, env upgrade.Env, place upgrade.Place, log *slog.Logger) (*pgxpool.Pool, func(), error) {
	name, err := c.agentStateName(env, place)
	if err != nil {
		return nil, func() {}, err
	}
	if name == "" {
		log.WarnContext(ctx, "no agent-state database is set: there are no agent worker sessions to delete. If the worker keeps its sessions in a database of its own, set "+upgrade.EnvAgentStateURL+" and run the upgrade again; its sessions would keep the old project numbers",
			"setting", upgrade.EnvAgentStateURL)
		return nil, func() {}, nil
	}
	agent, err := c.openPool(ctx, upgrade.EnvAgentStateURL, name, "")
	if err != nil {
		return nil, func() {}, err
	}
	return agent, agent.Close, nil
}

// openPool opens a pool as the role of the URL in setting, on the named
// database. An error never holds the URL.
func (c *converter) openPool(ctx context.Context, setting, database string, appRole string) (*pgxpool.Pool, error) {
	dsn, _ := c.lookup(setting)
	if dsn == "" {
		return nil, fmt.Errorf("%w: %s is required", upgrade.ErrUsage, setting)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not a valid PostgreSQL URL", upgrade.ErrUsage, setting)
	}
	cfg.ConnConfig.Database = database
	if appRole != "" {
		migrate.WithAppRoleSetting(cfg, appRole)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open the database %q: %w", database, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to the database %q: %w", database, err)
	}
	return pool, nil
}

// roles reads the three roles that must have no right on the mapping table.
func (c *converter) roles() (app, gateway, scheduler string, err error) {
	if app, err = migrate.AppRoleFromEnv(c.lookup); err != nil {
		return
	}
	if gateway, err = migrate.GatewayRoleFromEnv(c.lookup); err != nil {
		return
	}
	scheduler, err = migrate.SchedulerRoleFromEnv(c.lookup)
	return
}

// Migrate runs every migration of this release on the database of the place.
// In the window it first counts the rows of the fresh copy, so Verify can say
// that no row went without a rule.
func (c *converter) Migrate(ctx context.Context, env upgrade.Env, place upgrade.Place) error {
	main, err := c.mainDatabase(env)
	if err != nil {
		return err
	}
	appRole, _, _, err := c.roles()
	if err != nil {
		return upgrade.Refuse(err)
	}
	log := c.logger(env)
	pool, err := c.openPool(ctx, upgrade.EnvMainDatabaseURL, main.Physical(place), appRole)
	if err != nil {
		return err
	}
	defer pool.Close()
	// The legacy-era schema only on a database that has no history, as the
	// command does; the shared history cannot run without it.
	if bootstrapped, err := migrate.Bootstrap(ctx, pool, bootstrapschema.Initial); err != nil {
		return err
	} else if bootstrapped {
		log.InfoContext(ctx, "applied the legacy-era schema to an empty database")
	}
	if err := applyMainMigrations(ctx, pool, mainMigrationOptions{
		Lookup: c.lookup, AppRole: appRole, AllTenants: true, Log: log,
	}); err != nil {
		return fmt.Errorf("migrate the main database: %w", err)
	}
	name, err := c.agentStateName(env, place)
	if err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	agent, err := c.openPool(ctx, upgrade.EnvAgentStateURL, name, "")
	if err != nil {
		return err
	}
	defer agent.Close()
	if err := applyAgentStateMigrations(ctx, agent, c.lookup); err != nil {
		return fmt.Errorf("migrate the agent-state database: %w", err)
	}
	return nil
}

// providerDatabases are the databases of DeepWiki and Inventory when a service
// keeps its tables apart. A service that shares the main database has no entry:
// its tables are converted with the main database. The settings are the URLs
// that name the database.
var providerDatabases = map[string]struct{ role, setting string }{
	upgrade.RoleDeepWiki:  {guidswitch.ProviderDeepWiki, upgrade.EnvDeepWikiDatabaseURL},
	upgrade.RoleInventory: {guidswitch.ProviderInventory, upgrade.EnvInventoryDatabaseURL},
}

// providerPools opens the databases that the services keep apart, by the name of
// the service. The close function is always safe to call. A deployment whose
// services share the main database gets none.
func (c *converter) providerPools(ctx context.Context, env upgrade.Env, place upgrade.Place) (map[string]*pgxpool.Pool, func(), error) {
	pools := map[string]*pgxpool.Pool{}
	closeAll := func() {
		for _, pool := range pools {
			pool.Close()
		}
	}
	for _, d := range env.Run.Databases {
		provider, ok := providerDatabases[d.Role]
		if !ok {
			continue
		}
		pool, err := c.openPool(ctx, provider.setting, d.Physical(place), "")
		if err != nil {
			closeAll()
			return nil, func() {}, err
		}
		pools[provider.role] = pool
	}
	return pools, closeAll, nil
}

// ledgerStable keeps a value in the ledger under the scope that outlives a run.
type ledgerStable struct{ ledger upgrade.Ledger }

func (s ledgerStable) SaveOnce(ctx context.Context, key, value string) (string, error) {
	saved, err := s.ledger.SaveOnce(ctx, upgrade.ScopeStable, ledgerGUIDKind, key, []byte(value))
	return string(saved), err
}

var _ upgrade.EarlyChecker = (*converter)(nil)

// CheckBeforeWindow is what the conversion refuses from the environment alone, so
// that it is read before the window opens (issue 4693): the setting of the public
// project (Prepare and Convert resolve it again) and the database roles that must
// have no right on the mapping table (Migrate and Convert read them again).
// Everything that needs the migrated copy or a row stays in Prepare.
func (c *converter) CheckBeforeWindow(context.Context, upgrade.Env) error {
	var problems []error
	if _, err := publicProjectFor(0, c.lookup); err != nil {
		problems = append(problems, err)
	}
	if _, _, _, err := c.roles(); err != nil {
		problems = append(problems, err)
	}
	if len(problems) == 0 {
		return nil
	}
	return upgrade.Refuse(errors.Join(problems...))
}

// Prepare puts back the GUIDs of earlier attempts, then asks every question that
// can stop the run, before anything is converted (B6.2 and B6.3). The runs that
// are open are ended by the first steps of Convert, in the same transaction
// order as the switch command.
func (c *converter) Prepare(ctx context.Context, env upgrade.Env, place upgrade.Place) error {
	main, err := c.mainDatabase(env)
	if err != nil {
		return err
	}
	log := c.logger(env)
	pool, err := c.openPool(ctx, upgrade.EnvMainDatabaseURL, main.Physical(place), "")
	if err != nil {
		return err
	}
	defer pool.Close()
	adopted, err := guidswitch.AdoptStableGUIDs(ctx, pool, ledgerStable{env.Ledger})
	if err != nil {
		return fmt.Errorf("put back the GUIDs of the earlier attempt: %w", err)
	}
	log.InfoContext(ctx, "GUIDs of projects and teams", "same_as_saved", adopted.Kept, "put_back", adopted.Restored)
	if err := c.preflight(ctx, pool, env); err != nil {
		return err
	}
	// The row counts that Verify compares with. They are taken here, after the
	// migrations of this release and before the first change of the conversion.
	counts, err := guidswitch.CountRows(ctx, pool)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	if _, err := env.Ledger.SaveOnce(ctx, upgrade.ScopeRun, ledgerRowCountsKind, ledgerRowCountsKey, raw); err != nil {
		return fmt.Errorf("save the row counts: %w", err)
	}
	log.InfoContext(ctx, "row counts before the conversion", "summary", guidswitch.DescribeRowCounts(counts))
	return nil
}

// preflight asks the questions of the switch command. A question that needs a
// person is a refusal; one that only needs time is a plain error.
func (c *converter) preflight(ctx context.Context, pool *pgxpool.Pool, env upgrade.Env) error {
	list := platformmigrations.IDColumns
	rules := guidswitch.DefaultRules()
	report, err := guidswitch.Check(ctx, pool, list, rules)
	if err != nil {
		return fmt.Errorf("check the database: %w", err)
	}
	var refusals []error
	for _, p := range report.Problems {
		refusals = append(refusals, fmt.Errorf("%s: %s", p.Column, p.Problem))
	}
	canon, err := tenantRows()
	if err != nil {
		return err
	}
	ledgerProblems, err := guidswitch.CheckTenantLedgers(ctx, pool, canon)
	if err != nil {
		return fmt.Errorf("check the tenant migrations: %w", err)
	}
	for _, p := range ledgerProblems {
		refusals = append(refusals, errors.New(p))
	}
	checked, err := guids.Check(ctx, pool)
	if err != nil {
		return fmt.Errorf("check the GUIDs: %w", err)
	}
	if !checked.Complete() {
		refusals = append(refusals, errors.New("the GUIDs of the objects are not complete (run elitea-migrate -guid-status)"))
	}
	publicProject, err := publicProjectFor(0, c.lookup)
	if err != nil {
		return upgrade.Refuse(err)
	}
	fit, fitErr := guidswitch.CheckPublicProject(ctx, pool, publicProject)
	if fitErr != nil {
		refusals = append(refusals, fitErr)
	} else if fit.Tie {
		c.logger(env).WarnContext(ctx, "two projects hold the same number of twins of the listed versions; the lowest project number is taken as the public project", "project", fit.Project)
	}
	_, awaiting, err := sealingPlan(list)
	if err != nil {
		return err
	}
	readers, err := digestReaders(pool)
	if err != nil {
		return err
	}
	secrets, release, err := secretsStep(ctx, list, c.lookup)
	if err != nil {
		return err
	}
	defer release()
	refusals = append(refusals,
		guidswitch.CheckAwaiting(ctx, pool, awaiting),
		guidswitch.CheckDigests(ctx, pool, readers),
		secrets.CheckOpen(ctx, pool),
	)
	streams, closeStreams, err := switchStreams(true)
	defer closeStreams()
	if err != nil {
		return err
	}
	if err := guidswitch.QueuesDrained(ctx, pool, streams); err != nil {
		refusals = append(refusals, err)
	}
	providers, closeProviders, err := c.providerPools(ctx, env, upgrade.OnCopy)
	if err != nil {
		return err
	}
	defer closeProviders()
	for name, db := range providers {
		problems, err := guidswitch.CheckProvider(ctx, db, name, list, rules)
		if err != nil {
			return fmt.Errorf("check the database of %s: %w", name, err)
		}
		for _, p := range problems {
			refusals = append(refusals, fmt.Errorf("%s: %s", p.Column, p.Problem))
		}
	}
	if joined := errors.Join(refusals...); joined != nil {
		return upgrade.Refuse(joined)
	}
	return nil
}

// Convert runs the conversion steps of the switch engine and keeps the mapping in
// the table of the converted database (B6.4, B6.6, B6.7).
func (c *converter) Convert(ctx context.Context, env upgrade.Env, place upgrade.Place) error {
	main, err := c.mainDatabase(env)
	if err != nil {
		return err
	}
	log := c.logger(env)
	pool, err := c.openPool(ctx, upgrade.EnvMainDatabaseURL, main.Physical(place), "")
	if err != nil {
		return err
	}
	defer pool.Close()
	list := platformmigrations.IDColumns
	rules := guidswitch.DefaultRules()
	publicProject, err := publicProjectFor(0, c.lookup)
	if err != nil {
		return upgrade.Refuse(err)
	}
	app, gateway, scheduler, err := c.roles()
	if err != nil {
		return upgrade.Refuse(err)
	}
	runtime := guidswitch.RuntimeOptions{CancelReason: repos.UpgradeCancelReason}
	agent, closeAgent, err := c.agentSessions(ctx, env, place, log)
	if err != nil {
		return err
	}
	defer closeAgent()
	runtime.AgentState = agent
	readers, err := digestReaders(pool)
	if err != nil {
		return err
	}
	secrets, release, err := secretsStep(ctx, list, c.lookup)
	if err != nil {
		return err
	}
	defer release()
	// The counters are copied when the gateway keeps any (its NATS URL is set).
	counters, closeCounters, err := switchBudgetCounters(true)
	defer closeCounters()
	if err != nil {
		return err
	}
	tolerance := int64(guidswitch.DefaultBudgetTolerance)
	parallel, lockWait := c.parallel, c.lockWait
	if parallel <= 0 {
		parallel = 8
	}
	if lockWait <= 0 {
		lockWait = time.Minute
	}
	runID := env.Run.ID
	if runID == "" {
		runID = "install"
	}
	tenantRow, err := tenantRows()
	if err != nil {
		return err
	}
	options := guidswitch.Options{
		TenantRow:          tenantRow,
		Confirm:            true,
		Parallel:           parallel,
		LockWait:           lockWait,
		Log:                log,
		Rules:              rules,
		Replacements:       guidswitch.DefaultReplacements(),
		PublicProject:      publicProject,
		MappingTable:       true,
		MappingTableRevoke: []string{app, gateway, scheduler},
		RunID:              runID,
	}
	options.Before, options.After, options.Last = switchSteps(runtime, readers, secrets, counters, tolerance)
	// DeepWiki and Inventory keep every wiki and graph. When a service has a database
	// of its own it is converted here, with the map of this run; when it shares the
	// main database the list converts its tables.
	providers, closeProviders, err := c.providerPools(ctx, env, place)
	if err != nil {
		return err
	}
	defer closeProviders()
	if len(providers) > 0 {
		options.After = append(options.After, guidswitch.ProviderStep{Pools: providers, List: list})
	}
	summary, err := guidswitch.RunWithSummary(ctx, pool, list, options)
	if err != nil {
		if errors.Is(err, guidswitch.ErrBlocked) || errors.Is(err, guidswitch.ErrNumberLeft) {
			return upgrade.Refuse(err)
		}
		return fmt.Errorf("convert: %w", err)
	}
	for _, note := range summary.Notes {
		log.WarnContext(ctx, note)
	}
	if summary.HelpersKept {
		var left []string
		for _, f := range summary.Columns {
			left = append(left, f.Column)
		}
		return fmt.Errorf("columns are still numbers after the conversion, and the helper tables stay: %s", strings.Join(left, ", "))
	}
	steps, err := guidswitch.Durations(ctx, pool)
	if err == nil {
		for _, s := range steps {
			log.InfoContext(ctx, "conversion step", "step", s.Step, "units", s.Units, "unit_ms_total", s.TotalMS, "unit_ms_longest", s.MaxMS, "longest_unit", s.MaxUnit)
		}
	}
	return nil
}

// Verify checks the converted copy (B6.8): every schema, the rows, the catalog
// against a fresh install, the release guard, the rights on the mapping table
// and that a new project gets the converted tables.
func (c *converter) Verify(ctx context.Context, env upgrade.Env) error {
	main, err := c.mainDatabase(env)
	if err != nil {
		return err
	}
	log := c.logger(env)
	pool, err := c.openPool(ctx, upgrade.EnvMainDatabaseURL, main.Physical(upgrade.OnCopy), "")
	if err != nil {
		return err
	}
	defer pool.Close()
	list := platformmigrations.IDColumns
	report, err := guidswitch.Check(ctx, pool, list, guidswitch.DefaultRules())
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	if !report.Finished {
		return errors.New("verify: the conversion did not finish")
	}
	if len(report.Problems) > 0 {
		var lines []string
		for _, p := range report.Problems {
			lines = append(lines, p.Column+": "+p.Problem)
		}
		return fmt.Errorf("verify: the converted database has %d problems: %s", len(report.Problems), strings.Join(firstLines(lines, 10), "; "))
	}
	if off, err := guidswitch.ReleaseGuardOff(ctx, pool); err != nil {
		return err
	} else if off {
		return errors.New("verify: the guard trigger of the releases is off")
	}
	if err := c.checkMappingRights(ctx, pool); err != nil {
		return err
	}
	if err := c.checkRowCounts(ctx, pool, env, list); err != nil {
		return err
	}
	// A project made after the swap must get the converted tables: build one in a
	// transaction and roll it back.
	if err := guidswitch.CheckNewProject(ctx, pool); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	agentName, err := c.agentStateName(env, upgrade.OnCopy)
	if err != nil {
		return err
	}
	if err := c.compareWithFresh(ctx, pool, main, agentName == main.CopyName(), list, log); err != nil {
		return err
	}
	return c.verifyProviders(ctx, env, list)
}

// verifyProviders reads the databases that DeepWiki and Inventory keep apart, on
// the copy: every id column of their tables is a GUID and every definition is back.
func (c *converter) verifyProviders(ctx context.Context, env upgrade.Env, list []byte) error {
	providers, closeProviders, err := c.providerPools(ctx, env, upgrade.OnCopy)
	if err != nil {
		return err
	}
	defer closeProviders()
	var lines []string
	for name, db := range providers {
		problems, err := guidswitch.VerifyProvider(ctx, db, name, list, guidswitch.DefaultRules())
		if err != nil {
			return fmt.Errorf("verify the database of %s: %w", name, err)
		}
		for _, p := range problems {
			lines = append(lines, name+": "+p)
		}
	}
	if len(lines) > 0 {
		sort.Strings(lines)
		return fmt.Errorf("verify: the database of a service has %d problems: %s", len(lines), strings.Join(firstLines(lines, 10), "; "))
	}
	return nil
}

func firstLines(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	return append(lines[:n:n], fmt.Sprintf("and %d more", len(lines)-n))
}

// checkMappingRights fails when the gateway or scheduler role, or PUBLIC, can use
// the mapping table, or when the app role can do more than read it. It also takes
// the rights away first, and gives the app role its read right, so a grant that
// the migrations of the copy gave is not a failure of the run.
func (c *converter) checkMappingRights(ctx context.Context, pool *pgxpool.Pool) error {
	app, gateway, scheduler, err := c.roles()
	if err != nil {
		return upgrade.Refuse(err)
	}
	roles := []string{app, gateway, scheduler}
	if err := guidswitch.RevokeMappingTable(ctx, pool, roles); err != nil {
		return err
	}
	if err := guidswitch.GrantMappingTableRead(ctx, pool, app); err != nil {
		return err
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, guidswitch.MappingQualified).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errors.New("verify: the mapping table is missing")
	}
	const everything = "SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER"
	const everythingButRead = "INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER"
	for _, check := range []struct{ role, rights string }{
		{app, everythingButRead}, {gateway, everything}, {scheduler, everything}, {"public", everything},
	} {
		if check.role == "" {
			continue
		}
		var has bool
		err := pool.QueryRow(ctx, `SELECT CASE WHEN $1 = 'public' OR EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)
       THEN has_table_privilege($1, $2, $3) ELSE false END`, check.role, guidswitch.MappingQualified, check.rights).Scan(&has)
		if err != nil {
			return err
		}
		if has {
			return fmt.Errorf("verify: a role that is not the owner can use the mapping table (%s)", map[bool]string{true: "public", false: "a configured role"}[check.role == "public"])
		}
	}
	return nil
}

func (c *converter) checkRowCounts(ctx context.Context, pool *pgxpool.Pool, env upgrade.Env, list []byte) error {
	saved, err := env.Ledger.Saved(ctx, upgrade.ScopeRun, ledgerRowCountsKind)
	if err != nil {
		return err
	}
	raw := saved[ledgerRowCountsKey]
	if len(raw) == 0 {
		return errors.New("verify: the row counts before the conversion were not saved")
	}
	var before guidswitch.RowCounts
	if err := json.Unmarshal(raw, &before); err != nil {
		return fmt.Errorf("verify: read the saved row counts: %w", err)
	}
	after, err := guidswitch.CountRows(ctx, pool)
	if err != nil {
		return err
	}
	may, err := guidswitch.RowsThatMayShrink(ctx, pool, list)
	if err != nil {
		return err
	}
	log := c.logger(env)
	for _, line := range guidswitch.RowCountDifferences(before, after) {
		log.InfoContext(ctx, "row count changed", "table", line)
	}
	if problems := guidswitch.CompareRowCounts(before, after, may); len(problems) > 0 {
		return fmt.Errorf("verify: rows are missing: %s", strings.Join(firstLines(problems, 10), "; "))
	}
	log.InfoContext(ctx, "row counts after the conversion", "summary", guidswitch.DescribeRowCounts(after))
	return nil
}

// compareWithFresh migrates a throw-away database from nothing and compares the
// catalog of the converted copy with it. The throw-away database is dropped when
// the check ends, whatever it says. It is made with the admin role.
func (c *converter) compareWithFresh(ctx context.Context, converted *pgxpool.Pool, main upgrade.Database, agentInMain bool, list []byte, log *slog.Logger) error {
	adminSetting := envUpgradeAdminURL
	if dsn, _ := c.lookup(adminSetting); dsn == "" {
		adminSetting = envUpgradeAdminAlt
		if dsn, _ := c.lookup(adminSetting); dsn == "" {
			return upgrade.Refusef("the comparison with a fresh install needs the admin DSN (%s)", envUpgradeAdminURL)
		}
	}
	name := main.Name + comparisonSuffix
	admin, err := c.openPool(ctx, adminSetting, "postgres", "")
	if err != nil {
		return err
	}
	defer admin.Close()
	drop := func() {
		_, _ = admin.Exec(context.WithoutCancel(ctx), `DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize()+` WITH (FORCE)`)
	}
	drop()
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{name}.Sanitize()); err != nil {
		return fmt.Errorf("make the database for the comparison: %w", err)
	}
	defer drop()
	fresh, err := c.openPool(ctx, adminSetting, name, "")
	if err != nil {
		return err
	}
	defer fresh.Close()
	if _, err := migrate.Bootstrap(ctx, fresh, bootstrapschema.Initial); err != nil {
		return err
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := applyMainMigrations(ctx, fresh, mainMigrationOptions{Lookup: func(string) (string, bool) { return "", false }, AllTenants: true, Log: quiet, NoGrants: true}); err != nil {
		return fmt.Errorf("migrate the database for the comparison: %w", err)
	}
	if agentInMain {
		// The agent worker keeps its tables in this database, so a fresh install has them.
		if err := migrate.New(fresh, platformmigrations.Files).ApplyAgentState(ctx); err != nil {
			return fmt.Errorf("migrate the agent-state tables for the comparison: %w", err)
		}
	}
	have, err := guidswitch.ReadSignature(ctx, converted)
	if err != nil {
		return err
	}
	want, err := guidswitch.ReadSignature(ctx, fresh)
	if err != nil {
		return err
	}
	diffs, err := guidswitch.Compare(have, want, list)
	if err != nil {
		return err
	}
	diffs, extras := guidswitch.SplitHarmless(diffs, have, want)
	if len(extras) > 0 {
		log.InfoContext(ctx, "the database holds objects that a fresh install does not have; they stay as they are", "count", len(extras), "objects", firstLines(extras, 10))
	}
	if len(diffs) > 0 {
		return fmt.Errorf("verify: the converted database differs from a fresh install in %d places: %s", len(diffs), strings.Join(firstLines(diffs, 10), "; "))
	}
	log.InfoContext(ctx, "the converted catalog equals a fresh install", "additional", len(extras))
	return nil
}

// mappingExporter is "upgrade mapping-export".
type mappingExporter struct{ lookup func(string) (string, bool) }

func (e *mappingExporter) Export(ctx context.Context, w io.Writer) error {
	dsn, _ := e.lookup(upgrade.EnvMainDatabaseURL)
	if dsn == "" {
		return fmt.Errorf("%w: %s is required", upgrade.ErrUsage, upgrade.EnvMainDatabaseURL)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("%w: %s is not a valid PostgreSQL URL", upgrade.ErrUsage, upgrade.EnvMainDatabaseURL)
	}
	defer pool.Close()
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, guidswitch.MappingQualified).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errors.New("the database has no mapping table: it was not converted by the upgrade")
	}
	_, err = guidswitch.ExportMappingTable(ctx, pool, w)
	return err
}
