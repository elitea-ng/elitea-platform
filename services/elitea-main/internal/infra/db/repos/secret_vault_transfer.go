package repos

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/jackc/pgx/v5"
)

// The three methods below are what a project backup does with a project's
// vault (issue 3920 and 4105). A value leaves them only in the slice the caller
// asked for; nothing here logs, and an error never carries a name or a value.

// openProjectVault reads the vault row of a project and opens it. A project
// with no vault answers (nil, nil).
func (r *CurrentSecretVaultRepository) openProjectVault(ctx context.Context, project objectids.ProjectID) (*centrysecrets.Vault, error) {
	if r == nil || r.store == nil || !project.Valid() {
		return nil, ErrCurrentVaultUnavailable
	}
	var (
		key, data []byte
		keyID     *string
	)
	err := r.store.QueryRow(ctx, `
SELECT k.data, k.key_id, d.data
FROM centry.secrets_key AS k
JOIN centry.secrets_data AS d ON d.id = k.id
WHERE k.id = $1`, idforms.ProjectVaultRowID(project.String())).Scan(&key, &keyID, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrCurrentVaultUnavailable
	}
	defer clearCurrentVaultBytes(key)
	defer clearCurrentVaultBytes(data)
	vault, err := centrysecrets.OpenWithRing(r.ring, keyID, key, data)
	if err != nil {
		if errors.Is(err, vaultkey.ErrUnknownKeyID) {
			return nil, errors.Join(ErrCurrentVaultUnavailable, err)
		}
		return nil, ErrCurrentVaultUnavailable
	}
	return vault, nil
}

// ExportProjectSecrets returns every string-valued secret of the project with
// its list of allowed hosts, and the names of the ones that are hidden.
func (r *CurrentSecretVaultRepository) ExportProjectSecrets(ctx context.Context, project objectids.ProjectID) ([]centrysecrets.TransferSecret, error) {
	vault, err := r.openProjectVault(ctx, project)
	if err != nil || vault == nil {
		return nil, err
	}
	return vault.ExportForTransfer()
}

// ProjectSecretNames returns the names the vault of the project holds, in both
// collections. A project with no vault holds none.
func (r *CurrentSecretVaultRepository) ProjectSecretNames(ctx context.Context, project objectids.ProjectID) (map[string]bool, error) {
	vault, err := r.openProjectVault(ctx, project)
	if err != nil || vault == nil {
		return map[string]bool{}, err
	}
	return vault.Names(), nil
}

// ImportProjectSecrets writes secrets into the vault of the project, value and
// list of allowed hosts together, and overwrites none: under the row lock the
// names are read again, and a name that is taken is left alone and not counted.
// It returns how many were written. All of them are written in one rewrite or
// none is.
func (r *CurrentSecretVaultRepository) ImportProjectSecrets(ctx context.Context, project objectids.ProjectID, secrets []centrysecrets.TransferSecret) (int, error) {
	if r == nil || r.store == nil || !project.Valid() {
		return 0, ErrCurrentVaultUnavailable
	}
	if len(secrets) == 0 {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	written := 0
	err := r.store.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
		vault, err := lockCurrentSecretVault(ctx, tx, idforms.ProjectVaultRowID(project.String()))
		if err != nil {
			return err
		}
		defer vault.destroy()
		opened, err := centrysecrets.OpenWithRing(r.ring, vault.keyID, vault.encryptedProjectKey, vault.encryptedVault)
		if err != nil {
			return ErrCurrentVaultUnavailable
		}
		taken := opened.Names()
		fresh := make([]centrysecrets.TransferSecret, 0, len(secrets))
		for _, secret := range secrets {
			if !taken[secret.Name] {
				fresh = append(fresh, secret)
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		// One rewrite for all of them, so there is no cap of 256 and no state
		// in which only a part was written.
		rewritten, err := centrysecrets.RewriteWithRing(r.ring, vault.keyID, vault.encryptedProjectKey, vault.encryptedVault, centrysecrets.TransferMutations(fresh))
		if err != nil {
			return ErrCurrentVaultUnavailable
		}
		defer clearCurrentVaultBytes(rewritten)
		tag, err := tx.Exec(ctx, `UPDATE centry.secrets_data SET data = $2 WHERE id = $1`, vault.id, rewritten)
		if err != nil || tag.RowsAffected() != 1 {
			return ErrCurrentVaultUnavailable
		}
		written = len(fresh)
		return nil
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, ctxErr
		}
		return 0, err
	}
	return written, nil
}
