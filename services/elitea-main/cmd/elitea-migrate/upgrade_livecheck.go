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

// selfCheckFacts are the two things in the data that decide which settings the
// new server needs.
type selfCheckFacts struct {
	nativeClients bool // a native client is registered
	signIn        bool // an enabled identity provider is stored
}

// selfCheckSettings reads the facts from the database that serves and asks the
// rules below.
func (s *surveyor) selfCheckSettings(ctx context.Context, pool *pgxpool.Pool) []string {
	has := func(query string) bool {
		var present bool
		if err := pool.QueryRow(ctx, query).Scan(&present); err != nil {
			return false // a table of an older release: the server asks the same and takes the same answer
		}
		return present
	}
	facts := selfCheckFacts{
		nativeClients: has(`SELECT EXISTS (SELECT 1 FROM elitea_auth.native_clients)`),
		signIn:        has(`SELECT EXISTS (SELECT 1 FROM elitea_auth.identity_providers WHERE enabled)`),
	}
	return settingsRefusals(facts, s.get)
}

// settingsRefusals says which setting the new server needs to start on this data
// and the job does not have. The self-check starts the real server with the
// environment of the job (the chart gives the job the environment of the
// Deployment, and a test keeps them equal); this asks the same few questions the
// server asks of its settings, before the platform stops.
func settingsRefusals(facts selfCheckFacts, get func(string) string) []string {
	var out []string
	if (facts.nativeClients || get("NATIVE_CLIENTS_PATH") != "") && get("DEPLOYMENT_URL") == "" {
		out = append(out, "a native client is registered and DEPLOYMENT_URL is not set: the new server refuses to start without the public origin")
	}
	if (facts.signIn || get("OIDC_ISSUER_URL") != "") && get("APPLICATION_SECRET_KEY") == "" && get("ELITEA_KEYS_FILE") == "" {
		out = append(out, "single sign-on is configured and neither APPLICATION_SECRET_KEY nor ELITEA_KEYS_FILE is set: the new server refuses to start without the session key")
	}
	out = append(out, vaultKeySettings(get)...)
	if get("ELITEA_AI_PROJECT_ID") != "" && get("ELITEA_CONFIGURATIONS_ENABLED") != "true" {
		out = append(out, "ELITEA_AI_PROJECT_ID is set and ELITEA_CONFIGURATIONS_ENABLED is not true: the new server refuses settings of a plane that is off")
	}
	return out
}

// vaultKeySettings is the rule of the start-up gate of the new server about the
// key of the vaults (requireVaultMasterKey in cmd/elitea-main), asked of the
// environment of the job: a key or key ring that is malformed, no key at all
// (the server stores every project vault key wrapped and refuses to start
// without one), and the development opt-out next to a real sign-in setting. It
// reads no vault and prints no key.
func vaultKeySettings(get func(string) string) []string {
	lookup := func(name string) (string, bool) {
		value := get(name)
		return value, value != ""
	}
	ring, err := v2secrets.RingFromEnv(lookup)
	if err != nil {
		return []string{"the key of the vaults is not valid, and the new server refuses to start with it: " + err.Error()}
	}
	if ring != nil {
		ring.Destroy()
		return nil
	}
	if get(v2secrets.AllowUnwrappedEnvVar) == "true" {
		for _, configured := range []string{"OIDC_ISSUER_URL", "ELITEA_AUTH_CONFIG_FILE"} {
			if get(configured) != "" {
				return []string{v2secrets.AllowUnwrappedEnvVar + " is a development setting and the new server refuses it next to " + configured}
			}
		}
		return nil
	}
	return []string{v2secrets.MasterKeyEnvVar + " (or a key ring file) is not set: the new server refuses to start without the key of the vaults"}
}
