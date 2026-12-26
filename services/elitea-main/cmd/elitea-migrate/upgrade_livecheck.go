package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// tenantRows is the canonical form of a row of the tenant ledger: the current
// text of a migration or a text that it was released with (migrate.releasedTexts).
func tenantRows() (guidswitch.CanonicalRow, error) {
	manifest, err := migrate.LoadManifest(platformmigrations.Files, migrate.ScopeTenant)
	if err != nil {
		return nil, fmt.Errorf("read the tenant migrations of this binary: %w", err)
	}
	return guidswitch.CanonicalRow(migrate.CanonicalRow(manifest)), nil
}

// checkLive is the part of A1 that reads the database that still serves, read
// only, and says what the converted copy would refuse a few minutes later, after
// the platform stopped: the shapes of the stored keys and documents, the
// tenant history, every stored secret and every vault, and the settings that the
// new server needs to start. A refusal here changes nothing.
//
// A check that cannot run (the database cannot be read, a table is missing) is
// not a refusal: the log says it was not proven, and the preflight of the copy
// asks the same questions later.
func (s *surveyor) checkLive(ctx context.Context, env upgrade.Env) []error {
	main, ok := env.Run.Main()
	dsn := s.get(upgrade.EnvMainDatabaseURL)
	if !ok || dsn == "" {
		return nil
	}
	notProven := func(what string, err error) {
		env.Log.WarnContext(ctx, "a check of the database before the stop could not run; the preflight of the copy asks it again", "check", what, "err", err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil // Survey names the unusable URL
	}
	cfg.ConnConfig.Database = main.Name
	// Nothing in this check may write.
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		notProven("connect", err)
		return nil
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		notProven("connect", err)
		return nil
	}

	var problems []error
	canon, err := tenantRows()
	if err != nil {
		notProven("tenant history", err)
	} else if found, err := guidswitch.CheckLive(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), canon); err != nil {
		notProven("keys, documents and tenant history", err)
	} else {
		for _, p := range found {
			problems = append(problems, errors.New(p))
		}
	}

	list := platformmigrations.IDColumns
	if secrets, release, err := secretsStep(ctx, list, s.env.Lookup); err != nil {
		notProven("sealed secrets", err)
	} else {
		defer release()
		if err := secrets.CheckOpen(ctx, pool); err != nil {
			for _, line := range strings.Split(err.Error(), "\n") {
				problems = append(problems, errors.New(line))
			}
		}
	}
	if report, err := v2secrets.NewHandler(pool).CheckVaultsOpen(ctx); err != nil {
		notProven("vaults", err)
	} else if !report.OK() {
		problems = append(problems, errors.New(report.String()))
	}
	for _, line := range s.selfCheckSettings(ctx, pool) {
		problems = append(problems, errors.New(line))
	}
	return problems
}

// selfCheckSettings says which setting the new server needs to start on this
// data and the job does not have. The self-check starts the real server with the
// environment of the job (the chart gives the job the environment of the
// Deployment, and a test keeps them equal); this asks the same few questions
// the server asks of its settings, before the platform stops.
func (s *surveyor) selfCheckSettings(ctx context.Context, pool *pgxpool.Pool) []string {
	var out []string
	has := func(query string) bool {
		var present bool
		if err := pool.QueryRow(ctx, query).Scan(&present); err != nil {
			return false // a table of an older release: the server asks the same and takes the same answer
		}
		return present
	}
	if (has(`SELECT EXISTS (SELECT 1 FROM elitea_auth.native_clients)`) || s.get("NATIVE_CLIENTS_PATH") != "") && s.get("DEPLOYMENT_URL") == "" {
		out = append(out, "a native client is registered and DEPLOYMENT_URL is not set: the new server refuses to start without the public origin")
	}
	sso := s.get("OIDC_ISSUER_URL") != "" || has(`SELECT EXISTS (SELECT 1 FROM elitea_auth.identity_providers WHERE enabled)`)
	if sso && s.get("APPLICATION_SECRET_KEY") == "" && s.get("ELITEA_KEYS_FILE") == "" {
		out = append(out, "single sign-on is configured and neither APPLICATION_SECRET_KEY nor ELITEA_KEYS_FILE is set: the new server refuses to start without the session key")
	}
	if s.get("ELITEA_AI_PROJECT_ID") != "" && s.get("ELITEA_CONFIGURATIONS_ENABLED") != "true" {
		out = append(out, "ELITEA_AI_PROJECT_ID is set and ELITEA_CONFIGURATIONS_ENABLED is not true: the new server refuses settings of a plane that is off")
	}
	return out
}
