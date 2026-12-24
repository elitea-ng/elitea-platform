// Command templateconv builds the catalog of a converted (GUID) database for
// the PostgreSQL tests. It is the fresh install of the upgrade program, in
// place, on the empty database named by DATABASE_URL:
//
//  1. the legacy-era schema and every migration (shared, tenant of each
//     project, the agent-state history, the step after the histories), as
//     "elitea-migrate" applies them (cmd/elitea-migrate, applyMainMigrations);
//  2. the one project that the legacy-era schema creates gets the GUID that the
//     tests expect (objectids.ProjectIDFromTestNumber(1)), before anything
//     reads it;
//  3. the conversion in place with the engine and the steps of the upgrade
//     (cmd/elitea-migrate, converter.Convert and switchSteps).
//
// It is a command of its own, not a package, because the conversion needs
// internal/guidswitch, which needs internal/infra/db/repos: a test helper that
// imported it could not be used by the tests of repos or of any package that
// guidswitch imports. The dbtest package builds this command and runs it once
// for each fingerprint of the conversion, then keeps the result as a template
// database. Nothing here runs in production.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitchstores"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "templateconv:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer pool.Close()
	quiet := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	if _, err := migrate.Bootstrap(ctx, pool, bootstrapschema.Initial); err != nil {
		return err
	}
	runner := migrate.New(pool, platformmigrations.Files)
	if err := runner.ApplyShared(ctx); err != nil {
		return err
	}
	keys, err := migrate.TenantProjects(ctx, pool)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := runner.ApplyTenantProject(ctx, key); err != nil {
			return err
		}
	}
	if err := guids.Finish(ctx, pool, quiet); err != nil {
		return err
	}
	// The agent worker keeps its tables in the same database here, as a fresh
	// install does when AGENTSTATE_DATABASE_URL names the main database.
	if err := runner.ApplyAgentState(ctx); err != nil {
		return fmt.Errorf("apply the agent-state history: %w", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE centry.project SET uuid = $1 WHERE id = 1`, objectids.ProjectIDFromTestNumber(1)); err != nil {
		return fmt.Errorf("give the default project its test GUID: %w", err)
	}
	return convert(ctx, pool, quiet)
}

// convert is converter.Convert of cmd/elitea-migrate for a database that has no
// vault key, no NATS stream and no gateway counter (a fresh install has none).
func convert(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) error {
	list := platformmigrations.IDColumns
	entries, err := guidswitch.LoadList(list)
	if err != nil {
		return err
	}
	targets := guidswitchstores.Targets(entries)
	awaiting := guidswitch.AwaitingTables(entries, vaultrotation.Tables(), targets,
		"the form of its additional data after the switch is not written yet")
	secrets := guidswitch.SecretsStep{
		Targets:  targets,
		Awaiting: awaiting,
		Sealers: func(string) (*vaultseal.Sealer, error) {
			return nil, errors.New("a stored secret was found in a database that should be empty")
		},
	}
	digestBefore, digestAfter := guidswitch.DigestSteps(guidswitch.DigestReaders{Old: guidswitch.LegacyVersionReader(pool)})
	runtime := guidswitch.RuntimeOptions{CancelReason: repos.UpgradeCancelReason, AgentState: pool}
	before := append(guidswitch.RuntimeSteps(runtime), digestBefore)
<<<<<<< 3160b84c05829da20d407a7a5b83532aff7e60af
	after := append(guidswitch.RuntimeAfterSteps(), secrets, digestAfter, guidswitch.ServiceAccountsStep{}, guidswitch.ProjectTitlesStep{},
		guidswitch.CountersStep{Tolerance: int64(guidswitch.DefaultBudgetTolerance)})
	after = append(after, guidswitch.AuditEvidenceSteps()...)
||||||| a7e1cbcd3d
	after := append([]guidswitch.Step{secrets, digestAfter, guidswitch.ServiceAccountsStep{}, guidswitch.ProjectTitlesStep{},
		guidswitch.CountersStep{Tolerance: int64(guidswitch.DefaultBudgetTolerance)}}, guidswitch.AuditEvidenceSteps()...)
=======
	after := append([]guidswitch.Step{secrets, digestAfter, guidswitch.ServiceAccountsStep{}, guidswitch.ProjectTitlesStep{},
		guidswitch.CountersStep{Tolerance: int64(guidswitch.DefaultBudgetTolerance)}}, guidswitch.AuditEvidenceSteps()...)
	// The rules are the ones of the upgrade, with no addition: the check refuses
	// a list that has no rule, so a rule that is missing is a failure here, as it
	// is in the real upgrade.
>>>>>>> feat/guid-server
	rules := guidswitch.DefaultRules()
	summary, err := guidswitch.RunWithSummary(ctx, pool, list, guidswitch.Options{
		Confirm:      true,
		Parallel:     4,
		Log:          log,
		Rules:        rules,
		Replacements: guidswitch.DefaultReplacements(),
		MappingTable: true,
		RunID:        "dbtest",
		Before:       before,
		After:        after,
		Last:         guidswitch.AuditClosingSteps(),
	})
	if errors.Is(err, guidswitch.ErrBlocked) {
		// Say what blocks: the engine only counts the problems.
		if report, checkErr := guidswitch.Check(ctx, pool, list, guidswitch.DefaultRules()); checkErr == nil {
			for _, problem := range report.Problems {
				err = errors.Join(err, fmt.Errorf("%s: %s", problem.Column, problem.Problem))
			}
		}
	}
	if err != nil {
		return fmt.Errorf("convert: %w", err)
	}
	if summary.HelpersKept {
		var left []string
		for _, c := range summary.Columns {
			left = append(left, c.Column)
		}
		return fmt.Errorf("columns are still numbers after the conversion: %s", strings.Join(left, ", "))
	}
	return nil
}
