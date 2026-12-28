package admin

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// readSecretHostsPriorTx reads the default_secrets section as stored before a
// save, under a transaction lock, so the audit event measures the change
// against the values the save replaces. nil for every other section.
func readSecretHostsPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != platformconfig.SectionDefaultSecrets {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:default_secrets'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// recordSecretHostsTx appends the config.changed event of a save that changes
// the require_secret_hosts setting; turning it off raises
// platform.control_disabled (change secret_hosts_requirement_off).
func recordSecretHostsTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != platformconfig.SectionDefaultSecrets {
		return nil
	}
	return signalconfig.RecordSecretHostsRequirementChangeTx(ctx, tx, prior, values, markdownImagesPrincipal(ctx, author))
}
