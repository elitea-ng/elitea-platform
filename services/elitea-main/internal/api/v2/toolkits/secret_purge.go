package toolkits

// Purging the hidden vault secrets a toolkit write no longer references
// (#4102).
//
// A toolkit save seals each secret field, and each typed MCP header value,
// into the project vault under a new 32-hex hidden name; the row keeps a
// `{{secret.NAME}}` reference. An update that replaces or removes a sealed
// value, and a delete, used to leave the earlier secret in the vault with
// nothing pointing at it. Configurations purge their orphans already
// (api/v2/configurations, #1204); a toolkit shares that scan
// (configurationapp.PurgeUnreferencedHiddenSecrets), so one rule decides what
// still counts as a reference.
//
// THE RULE. A name is deleted only when no json or jsonb column of the
// project's tenant schema mentions it any more: other toolkits (and a toolkit
// that shares the name), configurations, agent versions and their saved
// releases, forks and copies, conversation participants, index and run
// snapshots. The candidates are the names the stored row referenced minus the
// names the written row references. When the scan cannot tell, nothing is
// deleted.
//
// THE ORDER. Row first, journal, then the vault, in the row's own
// transaction: the row lock is taken before the vault lock (the order the
// seal uses), a failure of any step rolls the whole write back and keeps
// every secret, and the scan reads the transaction's own uncommitted write.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// purgingToolkitRepository is the part of the repository a delete that purges
// uses. *pgRepo implements it; a repository that does not keeps the delete
// without a purge.
type purgingToolkitRepository interface {
	DeleteToolkitPurging(ctx context.Context, projectID, toolkitID string, journal ToolkitCleanupJournal, purger configurationapp.HiddenSecretPurger) error
}

// hiddenSecretPurger is the vault writer of the seal when it can also purge,
// else nil: a sealer that cannot keeps the earlier behaviour (the row goes and
// the hidden secret stays).
func (h *Handler) hiddenSecretPurger() configurationapp.HiddenSecretPurger {
	purger, _ := h.secretSealer.(configurationapp.HiddenSecretPurger)
	return purger
}

// purgesOnUpdate reports whether an update that replaces the settings runs in
// a transaction that purges the secrets it drops.
func (h *Handler) purgesOnUpdate(body map[string]any) bool {
	if _, replaces := body["settings"]; !replaces {
		return false
	}
	_, transactional := h.repo.(transactionalToolkitRepository)
	return transactional && h.pool != nil && h.hiddenSecretPurger() != nil
}

// hiddenReferencesIn returns the hidden-secret names one stored settings
// document references. A document that does not decode references nothing
// this code can name, so it purges nothing.
func hiddenReferencesIn(encoded []byte) []string {
	if len(encoded) == 0 {
		return nil
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil
	}
	return configurationapp.CurrentHiddenSecretReferences(decoded)
}

// droppedHiddenReferences returns the names in previous that the settings a
// write stores no longer name.
func droppedHiddenReferences(previous []string, written any) []string {
	kept := map[string]struct{}{}
	for _, name := range configurationapp.CurrentHiddenSecretReferences(written) {
		kept[name] = struct{}{}
	}
	var dropped []string
	for _, name := range previous {
		if _, stillNamed := kept[name]; !stillNamed {
			dropped = append(dropped, name)
		}
	}
	return dropped
}

// storedHiddenReferences reads the hidden-secret names the stored toolkit
// references, under the row lock. A toolkit that is not there references
// none: the write itself answers for the missing row.
func storedHiddenReferences(ctx context.Context, tx pgx.Tx, projectID, toolkitID string) ([]string, error) {
	schema, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, err
	}
	var settings []byte
	err = tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(settings::text, '{}') FROM %s.elitea_tools WHERE id = $1 FOR UPDATE`, schema),
		toolkitID).Scan(&settings)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return hiddenReferencesIn(settings), nil
}

// purgeDroppedSecrets removes, in the write's transaction, the dropped names
// nothing references any more.
func (h *Handler) purgeDroppedSecrets(ctx context.Context, tx pgx.Tx, projectID string, project objectids.ProjectID, dropped []string) error {
	if len(dropped) == 0 {
		return nil
	}
	purger := h.hiddenSecretPurger()
	if purger == nil {
		return nil
	}
	schema, err := tenantschema.Quote(projectID)
	if err != nil {
		return err
	}
	if err := configurationapp.PurgeUnreferencedHiddenSecrets(ctx, tx, purger, schema, project, dropped); err != nil {
		return fmt.Errorf("%w: %w", errToolkitSecretStoreUnavailable, err)
	}
	return nil
}
