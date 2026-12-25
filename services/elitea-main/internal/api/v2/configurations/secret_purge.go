package configurations

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/jackc/pgx/v5"
)

// SecretPurger removes hidden secrets from the project vault inside the
// transaction the caller owns (#1204).
//
// It is optional on the sealer. The vault repository the router composes
// implements both, and a sealer that does not purge keeps the earlier
// behaviour: the row goes and the hidden secret stays.
type SecretPurger interface {
	PurgeProjectHiddenSecrets(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, names []string) error
}

// purgeOrphanedHiddenSecrets deletes, from the project vault, every hidden
// secret in `candidates` that nothing in the tenant schema still references
// (configurationapp.UnreferencedHiddenSecrets says what counts).
//
// WHY. A seal mints a random 32-hex name per value, so a hidden secret
// normally belongs to exactly one row. Deleting that row used to leave the
// secret in the vault, readable through the secrets API by name. Rows can
// still SHARE a name — a client may write back an existing `{{secret.NAME}}`
// reference — so a name is reference-counted against the rows left after the
// write instead of being deleted blindly.
//
// It runs in the caller's transaction AFTER the row write, so the row lock is
// taken before the vault lock: the order the seal path uses. The scan reads
// the caller's own uncommitted write, so the deleted (or rewritten) row no
// longer counts.
func (h *Handler) purgeOrphanedHiddenSecrets(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	projectID objectids.ProjectID,
	candidates []string,
) error {
	if len(candidates) == 0 {
		return nil
	}
	purger, ok := h.secretSealer.(SecretPurger)
	if !ok {
		slog.WarnContext(ctx, "configuration hidden secrets were not purged: no vault writer is composed",
			"project_id", projectID, "secrets", len(candidates))
		return nil
	}
	orphaned, err := configurationapp.UnreferencedHiddenSecrets(ctx, tx, schema, candidates)
	if err != nil {
		return err
	}
	if len(orphaned) == 0 {
		return nil
	}
	if err := purger.PurgeProjectHiddenSecrets(ctx, tx, projectID, orphaned); err != nil {
		return fmt.Errorf("%w: %w", errConfigurationSecretStoreUnavailable, err)
	}
	return nil
}

// hiddenSecretReferencesIn returns the hidden-secret names one stored `data`
// column references. A column that does not decode references nothing this
// handler can name, so it purges nothing.
func hiddenSecretReferencesIn(encoded []byte) []string {
	if len(encoded) == 0 {
		return nil
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil
	}
	return configurationapp.CurrentHiddenSecretReferences(decoded)
}

// storedHiddenSecretReferences returns the hidden-secret names the stored row
// references, read under the row lock. A body that writes no `data` replaces
// no reference, so it reads nothing.
func (h *Handler) storedHiddenSecretReferences(
	ctx context.Context,
	tx pgx.Tx,
	body map[string]any,
	schema string,
	configID objectids.ConfigurationID,
) ([]string, error) {
	if _, present := body["data"]; !present {
		return nil, nil
	}
	query := fmt.Sprintf(
		`SELECT COALESCE(data, '{}'::jsonb) FROM %s.configuration WHERE id = $1 FOR UPDATE`,
		schema)
	var data []byte
	if err := tx.QueryRow(ctx, query, configID).Scan(&data); err != nil {
		return nil, err
	}
	return hiddenSecretReferencesIn(data), nil
}
