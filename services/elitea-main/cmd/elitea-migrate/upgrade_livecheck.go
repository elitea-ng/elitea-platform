package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	// liveScanLimit is the time the scan of stored keys and documents may take.
	liveScanLimit = 5 * time.Minute
	// Each check of the running database has a time of its own, so that a slow one
	// cannot take the time of the others: the cheap checks that decide the most
	// (the settings, the sealed secrets, the vaults) come first, the long reading of
	// all numbers, keys and documents comes last. Together they fit in the 900 s of
	// phase A (upgrade.Bounds.PhaseA).
	liveSettingsLimit = 30 * time.Second
	liveSecretsLimit  = 2 * time.Minute
	liveVaultsLimit   = 2 * time.Minute
	livePublicLimit   = time.Minute
	liveNumbersLimit  = 8 * time.Minute
)

// cannotRun says that an error is no answer of the check but a check that could not
// run to its end: its time ran out, it was cancelled, or the connection was lost.
// Such a check is NOT PROVEN, never a refusal. An error that comes from the data
// (a secret that does not open, a form that is not read) is an answer.
func cannotRun(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && noAnswerCode(pgErr.Code) {
		return true
	}
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		pgconn.Timeout(err) || errors.As(err, &netErr) || strings.Contains(err.Error(), "conn closed")
}

// noAnswerCode says that a PostgreSQL error code is no answer of the data: the query
// was cancelled or hit a statement timeout (57014), the server stopped or restarted
// (57P01, 57P02, 57P03), there were too many connections (53300), the server ran out
// of shared memory or locks (53200), the connection failed (class 08), or a
// transaction could not be serialised (40001).
func noAnswerCode(code string) bool {
	switch code {
	case "57014", "57P01", "57P02", "57P03", "53300", "53200", "40001":
		return true
	}
	return strings.HasPrefix(code, "08")
}

// notProvenReason words an error that is no answer, without the bare "context deadline
// exceeded": it names the time that the check had.
func notProvenReason(err error, limit time.Duration) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "it did not finish in " + limit.String()
	}
	return err.Error()
}

// splitOpenErrors sorts the errors of the check of the sealed secrets: a column of a
// store that this release adds is nothing, a check that could not run is NOT PROVEN,
// and the rest (a secret that does not open) is a refusal.
func splitOpenErrors(err error) (refusals, unproven []error) {
	for _, leaf := range errorLeaves(err) {
		var pgErr *pgconn.PgError
		switch {
		case errors.As(leaf, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "42703"):
			// A column of a sealed store that this release adds: nothing is stored in it yet.
		case cannotRun(leaf):
			unproven = append(unproven, leaf)
		default:
			refusals = append(refusals, leaf)
		}
	}
	return refusals, unproven
}

// announceNotProven shows what the check before the stop did not prove. It is a
// block on the error output and a log record of its own, because a line among
// others would read as "all was checked".
func announceNotProven(ctx context.Context, log *slog.Logger, w io.Writer, lines []string) {
	if len(lines) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("\n==== NOT PROVEN BEFORE THE STOP ====\n")
	b.WriteString("The check of the running database could not read everything. Nothing is refused for it,\n")
	b.WriteString("and the same questions are asked again on the copy, after the platform has stopped:\n")
	for _, line := range lines {
		b.WriteString("  - " + line + "\n")
	}
	b.WriteString("====================================\n")
	_, _ = io.WriteString(w, b.String())
	log.ErrorContext(ctx, "NOT PROVEN BEFORE THE STOP", "count", len(lines), "items", lines)
}

// errorLeaves lists the errors that an errors.Join holds, one by one.
func errorLeaves(err error) []error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var out []error
		for _, e := range joined.Unwrap() {
			out = append(out, errorLeaves(e)...)
		}
		return out
	}
	return []error{err}
}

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
	var unproven []string
	notProven := func(what string, limit time.Duration, err error) {
		unproven = append(unproven, what+": not proven, the check could not run ("+notProvenReason(err, limit)+"); the preflight of the copy asks it again, after the stop")
	}
	// Whatever was not proven is shown as one block at the end of the check, and
	// again in the log, whatever else the check found.
	defer func() { announceNotProven(ctx, env.Log, os.Stderr, unproven) }()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil // Survey names the unusable URL
	}
	cfg.ConnConfig.Database = main.Name
	// Nothing in this check may write.
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		notProven("connect", liveSettingsLimit, err)
		return nil
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		notProven("connect", liveSettingsLimit, err)
		return nil
	}

	var problems []error
	// Each check has its own time. The questions that are cheap and decide the most
	// come first.
	settingsCtx, cancelSettings := context.WithTimeout(ctx, liveSettingsLimit)
	for _, line := range s.selfCheckSettings(settingsCtx, pool) {
		problems = append(problems, errors.New(line))
	}
	cancelSettings()

	list := platformmigrations.IDColumns
	if secrets, release, err := secretsStep(ctx, list, s.env.Lookup); err != nil {
		notProven("sealed secrets", liveSecretsLimit, err)
	} else {
		secretsCtx, cancelSecrets := context.WithTimeout(ctx, liveSecretsLimit)
		if err := secrets.CheckOpen(secretsCtx, pool); err != nil {
			refusals, unread := splitOpenErrors(err)
			problems = append(problems, refusals...)
			if len(unread) > 0 {
				notProven("sealed secrets", liveSecretsLimit, unread[0])
			}
		}
		cancelSecrets()
		release()
	}

	vaultsCtx, cancelVaults := context.WithTimeout(ctx, liveVaultsLimit)
	if report, err := v2secrets.NewHandler(pool).CheckVaultsOpen(vaultsCtx); err != nil {
		notProven("vaults", liveVaultsLimit, err)
	} else if !report.OK() {
		problems = append(problems, errors.New(report.String()))
	} else if report.HalfWritten > 0 {
		env.Log.WarnContext(ctx, "vaults with a key row and no data row (an old condition, not refused)", "count", report.HalfWritten)
	}
	cancelVaults()

	publicCtx, cancelPublic := context.WithTimeout(ctx, livePublicLimit)
	if publicProject, err := publicProjectFor(0, s.env.Lookup); err != nil {
		problems = append(problems, err)
	} else if _, err := guidswitch.CheckPublicProject(publicCtx, pool, publicProject); errors.Is(err, guidswitch.ErrBlocked) {
		problems = append(problems, err)
	} else if err != nil {
		notProven("public project", livePublicLimit, err)
	}
	cancelPublic()

	numbersCtx, cancelNumbers := context.WithTimeout(ctx, liveNumbersLimit)
	defer cancelNumbers()
	canon, err := tenantRows()
	if err != nil {
		notProven("tenant history", liveNumbersLimit, err)
	} else if found, err := guidswitch.CheckLive(numbersCtx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), canon, liveScanLimit); err != nil {
		notProven("numbers, keys, documents and tenant history", liveNumbersLimit, err)
	} else {
		for _, p := range found.Problems {
			problems = append(problems, errors.New(p))
		}
		unproven = append(unproven, found.NotProven...)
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
	if (facts.signIn || get("OIDC_ISSUER_URL") != "") && !keys.ApplicationSecretConfigured(get) && get(keys.FileEnv) == "" {
		out = append(out, "single sign-on is configured and neither "+keys.ApplicationSecretEnv+" nor "+keys.FileEnv+" is set: the new server refuses to start without the session key")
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
		// The ring is the one the process caches (vaultring.Current): it is
		// never destroyed here, the self-check of this process opens vaults with it.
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
