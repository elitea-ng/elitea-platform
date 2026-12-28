package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/storagefactory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/stored"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
)

func init() {
	factories.Surveyor = func(e *upgradeEnv) (upgrade.Surveyor, error) { return &surveyor{env: e, binary: mainBinary}, nil }
}

// envComponents lists the components that this release runs, as the chart
// renders them. Without it the components are read from their settings: a
// component whose address is set is in use.
const envComponents = "ELITEA_UPGRADE_COMPONENTS"

// The words of the list.
const (
	compRuntime    = "runtime"
	compGateway    = "gateway"
	compAgentState = "agentstate"
	compVector     = "vector"
	compDeepWiki   = "deepwiki"
	compInventory  = "inventory"
)

// largestUnitsKept is how many of the largest units A2 reads: the estimate
// adds the largest eight, which run at once.
const largestUnitsKept = 16

// surveyor is upgrade.Surveyor: step A1c (inputs) and A2 (sizes). It runs while
// the old servers still run and changes nothing.
type surveyor struct {
	env *upgradeEnv
	// binary finds the server that the self-check starts. Tests replace it.
	binary func() (string, error)
}

func (s *surveyor) get(key string) string {
	v, _ := s.env.Lookup(key)
	return strings.TrimSpace(v)
}

// components is the set of components in use. A word that is not known is a
// usage error, because a misspelt word would switch a check off.
func (s *surveyor) components() (map[string]bool, error) {
	set := map[string]bool{}
	if raw := s.get(envComponents); raw != "" {
		for _, word := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' }) {
			switch word {
			case compRuntime, compGateway, compAgentState, compVector, compDeepWiki, compInventory:
				set[word] = true
			default:
				return nil, fmt.Errorf("%w: %s names an unknown component %q", upgrade.ErrUsage, envComponents, word)
			}
		}
		return set, nil
	}
	set[compRuntime] = s.get(switchNATSURLEnv) != ""
	set[compGateway] = s.get(switchGatewayNATSURLEnv) != ""
	set[compAgentState] = s.get(upgrade.EnvAgentStateURL) != ""
	set[compVector] = s.get(vectorTargetEnv) != ""
	return set, nil
}

// storageEnabled is the rule that elitea-main uses for its object store.
func (s *surveyor) storageEnabled() bool { return s.get("ELITEA_ARTIFACTS_ENABLED") != "false" }

// CheckInputs checks that every input is there. Every problem is read at once,
// so that the operator does not fix them one run at a time. A component that is
// listed and has no input is a refusal. A component that is not listed is
// skipped and the log says so.
func (s *surveyor) CheckInputs(ctx context.Context, env upgrade.Env) error {
	comps, err := s.components()
	if err != nil {
		return err
	}
	var problems []error
	add := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	if s.get(envUpgradeAdminURL) == "" && s.get(envUpgradeAdminAlt) == "" {
		add("the admin database URL is not set (%s): the job needs a role that may create databases", envUpgradeAdminURL)
	}
	if _, err := s.binary(); err != nil {
		add("the check of the new server cannot be run: %v", err)
	}
	if names := upgradesettings.Unserved(s.env.Lookup); len(names) > 0 {
		add("%s is set: this build of the server cannot read that project as a GUID yet, so the converted platform would not start. Remove the setting and the platform uses the default public project, or wait for the build that serves it. Nothing was changed",
			strings.Join(names, ", "))
	}
	if comps[compAgentState] && s.get(upgrade.EnvAgentStateURL) == "" {
		add("the agent-state component is enabled and %s is not set", upgrade.EnvAgentStateURL)
	}
	problems = append(problems, s.checkKeys(ctx)...)

	if comps[compRuntime] {
		problems = append(problems, s.checkStreams()...)
	}
	if comps[compGateway] {
		problems = append(problems, s.checkCounters()...)
	}
	if comps[compVector] {
		problems = append(problems, s.checkVector()...)
	}
	if s.storageEnabled() {
		// The settings, and then the bucket itself: one object is written,
		// listed, read and deleted with the identity of this job.
		problems = append(problems, checkBuckets(ctx, s.env.Lookup, func(ctx context.Context, cfg storage.Config) (storage.ObjectStore, error) {
			return storagefactory.New(ctx, cfg, nil)
		})...)
	}
	// What only the data can say, read from the database that serves (read only).
	problems = append(problems, s.checkLive(ctx, env)...)
	for _, name := range []string{compRuntime, compGateway, compAgentState, compVector, compDeepWiki, compInventory} {
		if !comps[name] {
			env.Log.InfoContext(ctx, "component not in use: its checks are skipped", "component", name)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	// A missing input is a stop that a person must settle, before anything changed.
	return upgrade.Refuse(errors.Join(problems...))
}

// checkKeys reads the vault key ring and the keys file the way the server does.
// Without a ring a deployment that holds sealed secrets could not have them
// opened later, so a ring that is set but cannot be read is a stop here. A
// deployment with no ring at all is the development opt-out, and the later check
// of the secrets says what it needs.
func (s *surveyor) checkKeys(ctx context.Context) []error {
	var out []error
	loaded, err := vaultring.FromEnv(ctx, func(name string) (string, bool) {
		if name == vaultring.GatewayDetachedEnvVar {
			return "true", true
		}
		return s.env.Lookup(name)
	})
	if err != nil {
		out = append(out, fmt.Errorf("the vault key ring cannot be read: %w", err))
	}
	if loaded.Ring != nil {
		loaded.Ring.Destroy()
	}
	if file := s.get("ELITEA_KEYS_FILE"); file != "" {
		if _, err := os.Stat(file); err != nil {
			out = append(out, errors.New("ELITEA_KEYS_FILE names a file that cannot be read"))
		}
	}
	return out
}

// checkStreams connects with the identity of the runtime, the one that may read
// and purge the command streams.
func (s *surveyor) checkStreams() []error {
	if s.get(switchNATSURLEnv) == "" {
		return []error{fmt.Errorf("the runtime component is enabled and %s is not set", switchNATSURLEnv)}
	}
	_, closeStreams, err := switchStreams(false)
	closeStreams()
	if err != nil {
		return []error{fmt.Errorf("the command streams cannot be reached with the runtime identity: %w", err)}
	}
	return nil
}

// checkCounters connects with the identity of the gateway, the only one that may
// read and increment the counter stream.
func (s *surveyor) checkCounters() []error {
	if s.get(switchGatewayNATSURLEnv) == "" {
		return []error{fmt.Errorf("the gateway component is enabled and %s is not set", switchGatewayNATSURLEnv)}
	}
	_, closeCounters, err := switchBudgetCounters(false)
	closeCounters()
	if err != nil {
		return []error{fmt.Errorf("the budget counters cannot be reached with the gateway identity: %w", err)}
	}
	return nil
}

// checkVector makes the client of elitea-vector: its address and its files must
// be usable. The points are counted in the survey, which reaches the service.
func (s *surveyor) checkVector() []error {
	if s.get(vectorTargetEnv) == "" {
		return []error{fmt.Errorf("the vector component is enabled and %s is not set", vectorTargetEnv)}
	}
	client, err := openVectorClient(s.env.Lookup, s.env.Log)
	if err != nil {
		return []error{err}
	}
	if client != nil {
		_ = client.Close()
	}
	return nil
}

// Survey reads sizes and counts, read-only (A2). The numbers only serve the
// estimate: a count that cannot be read does not stop the upgrade.
func (s *surveyor) Survey(ctx context.Context, env upgrade.Env) (upgrade.Survey, error) {
	main, ok := env.Run.Main()
	if !ok {
		return upgrade.Survey{}, errors.New("survey: the run has no main database")
	}
	dsn := s.get(upgrade.EnvMainDatabaseURL)
	conn, err := connectDatabase(ctx, dsn, main.Name)
	if err != nil {
		return upgrade.Survey{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	out := upgrade.Survey{DatabaseBytes: map[string]int64{}}
	for _, d := range env.Run.Databases {
		var size int64
		if err := conn.QueryRow(ctx, `SELECT pg_database_size($1::name)`, d.Name).Scan(&size); err != nil {
			return out, fmt.Errorf("survey: the size of the database %q: %w", d.Name, err)
		}
		out.DatabaseBytes[d.Name] = size
	}
	if err := conn.QueryRow(ctx, `
SELECT CASE WHEN to_regclass('elitea_runtime.schema_migrations') IS NULL THEN 0
            ELSE coalesce((SELECT max(version) FROM elitea_runtime.schema_migrations WHERE target_kind = 'shared'), 0) END`).
		Scan(&out.LedgerHead); err != nil {
		return out, fmt.Errorf("survey: the migration head: %w", err)
	}
	var hasProject bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('centry.project') IS NOT NULL`).Scan(&hasProject); err != nil {
		return out, fmt.Errorf("survey: read the database: %w", err)
	}
	if hasProject {
		var n int64
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM centry.project`).Scan(&n); err != nil {
			return out, fmt.Errorf("survey: count the projects: %w", err)
		}
		out.Projects = int(n)
	}
	out.LargestUnits, err = largestUnits(ctx, conn)
	if err != nil {
		return out, err
	}

	if s.storageEnabled() || s.get(vectorTargetEnv) != "" {
		objects, points, cerr := storedCounts(ctx, s.env.Lookup, env.Log, main.Name)
		if cerr != nil {
			// The counts only serve the estimate. The pass itself reads the stores
			// again and says what is wrong.
			env.Log.WarnContext(ctx, "the stored objects and points could not be counted; the estimate leaves them out", "err", cerr)
		}
		out.Objects, out.Points = objects, points
	}
	for key, value := range map[string]int64{stored.SurveyObjects: out.Objects, stored.SurveyPoints: out.Points} {
		if _, err := env.Ledger.SaveOnce(ctx, upgrade.ScopeRun, stored.SurveyKind, key, []byte(strconv.FormatInt(value, 10))); err != nil {
			return out, fmt.Errorf("survey: save the counts: %w", err)
		}
	}
	env.Log.InfoContext(ctx, "survey", "ledger_head", out.LedgerHead, "projects", out.Projects,
		"database_bytes", out.DatabaseBytes, "objects", out.Objects, "points", out.Points)
	return out, nil
}

// connectDatabase opens one connection to the named database with the role of
// the DSN. The error never holds the DSN.
func connectDatabase(ctx context.Context, dsn, database string) (*pgx.Conn, error) {
	if dsn == "" {
		return nil, fmt.Errorf("%w: %s is required", upgrade.ErrUsage, upgrade.EnvMainDatabaseURL)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not a valid PostgreSQL URL", upgrade.ErrUsage, upgrade.EnvMainDatabaseURL)
	}
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to the database %q: %w", database, err)
	}
	return conn, nil
}

// largestUnits are the sizes of the project schemas (a unit is one project: all
// its tables with their indexes), largest first.
func largestUnits(ctx context.Context, conn *pgx.Conn) ([]int64, error) {
	rows, err := conn.Query(ctx, `
SELECT sum(pg_total_relation_size(c.oid))::bigint
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'm', 't') AND n.nspname ~ '^p_[0-9a-f]+$'
 GROUP BY n.nspname`)
	if err != nil {
		return nil, fmt.Errorf("survey: the sizes of the project schemas: %w", err)
	}
	defer rows.Close()
	var sizes []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		sizes = append(sizes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] > sizes[j] })
	if len(sizes) > largestUnitsKept {
		sizes = sizes[:largestUnitsKept]
	}
	return sizes, nil
}
