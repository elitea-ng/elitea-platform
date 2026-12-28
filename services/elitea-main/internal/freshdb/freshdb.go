// Package freshdb is the fresh install of the upgrade program, in place, on an
// empty database: the legacy-era schema and every migration, then the conversion
// to GUIDs. elitea-migrate upgrade does it in mode fresh, the development
// bootstrap of the server (ELITEA_DEV_BOOTSTRAP_LEGACY_SCHEMA) does it, and the
// template of the PostgreSQL tests (internal/infra/db/dbtest/templateconv) does it,
// so a database made for development or for a test has the catalog that a fresh
// installation has.
package freshdb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitchstores"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// Build runs the migrations and the conversion on an empty database. beforeConvert
// (may be nil) runs after the migrations and before anything reads the project
// ids: the tests give the default project the GUID they expect there.
func Build(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, beforeConvert func(context.Context, *pgxpool.Pool) error) error {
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
	if err := guids.Finish(ctx, pool, log); err != nil {
		return err
	}
	// The agent worker keeps its tables in the same database here, as a fresh
	// install does when AGENTSTATE_DATABASE_URL names the main database.
	if err := runner.ApplyAgentState(ctx); err != nil {
		return fmt.Errorf("apply the agent-state history: %w", err)
	}
	if beforeConvert != nil {
		if err := beforeConvert(ctx, pool); err != nil {
			return err
		}
	}
	return Convert(ctx, pool, log)
}

// Convert is converter.Convert of cmd/elitea-migrate for a database that has no
// vault key, no NATS stream and no gateway counter (a fresh install has none).
func Convert(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) error {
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
	after := append(guidswitch.RuntimeAfterSteps(), secrets, digestAfter, guidswitch.ServiceAccountsStep{}, guidswitch.ProjectTitlesStep{},
		guidswitch.CountersStep{Tolerance: int64(guidswitch.DefaultBudgetTolerance)})
	after = append(after, guidswitch.AuditEvidenceSteps()...)
	// The rules are the ones of the upgrade, with no addition: the check refuses
	// a list that has no rule, so a rule that is missing is a failure here, as it
	// is in the real upgrade.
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

// Bootstrap is the development bootstrap of the server: it makes the converted catalog on an empty database
// (the fresh mode of elitea-migrate upgrade) and leaves a converted one alone.
// A database of an older release is refused: only the upgrade converts that.
func Bootstrap(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	mode, err := DetectModeOn(ctx, pool)
	if err != nil {
		return err
	}
	switch mode {
	case upgrade.ModeFresh:
		logger.Info("development bootstrap: building the converted catalog on an empty database")
		return Build(ctx, pool, logger, nil)
	case upgrade.ModeConverted:
		return nil
	}
	return fmt.Errorf("the database is of kind %q. The development bootstrap builds an empty database only; run elitea-migrate upgrade on another one", mode)
}
