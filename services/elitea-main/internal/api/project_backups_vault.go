package api

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// projectVault is the part of the current secret vault repository that a
// project backup uses.
type projectVault interface {
	ExportProjectSecrets(ctx context.Context, project objectids.ProjectID) ([]centrysecrets.TransferSecret, error)
	ProjectSecretNames(ctx context.Context, project objectids.ProjectID) (map[string]bool, error)
	ImportProjectSecrets(ctx context.Context, project objectids.ProjectID, secrets []centrysecrets.TransferSecret) (int, error)
}

// backupVault is projectbackup.SecretsVault over the real vault. It carries the
// list of allowed hosts of each secret with its value (issue 4105). The names of
// hidden secrets are returned and their values are not read out.
type backupVault struct{ vault projectVault }

func (b backupVault) ReadSecrets(ctx context.Context, project objectids.ProjectID, yield func(projectbackup.SecretItem) error) ([]string, error) {
	all, err := b.vault.ExportProjectSecrets(ctx, project)
	if err != nil {
		return nil, err
	}
	var hidden []string
	for _, secret := range all {
		if secret.Hidden {
			hidden = append(hidden, secret.Name)
			continue
		}
		item := projectbackup.SecretItem{Name: secret.Name, Value: secret.Value}
		// A secret with no list is carried as MISSING (null), never as an
		// empty list that would read as a choice.
		if len(secret.AllowedHosts) > 0 {
			list := append([]string(nil), secret.AllowedHosts...)
			item.AllowedHosts = &list
		}
		if err := yield(item); err != nil {
			return nil, err
		}
	}
	return hidden, nil
}

func (b backupVault) ExistingNames(ctx context.Context, project objectids.ProjectID) (map[string]bool, error) {
	return b.vault.ProjectSecretNames(ctx, project)
}

func (b backupVault) WriteSecrets(ctx context.Context, project objectids.ProjectID, items []projectbackup.SecretItem) (int, error) {
	secrets := make([]centrysecrets.TransferSecret, 0, len(items))
	for _, item := range items {
		secret := centrysecrets.TransferSecret{Name: item.Name, Value: item.Value}
		if item.AllowedHosts != nil {
			secret.AllowedHosts = append([]string(nil), (*item.AllowedHosts)...)
		}
		secrets = append(secrets, secret)
	}
	return b.vault.ImportProjectSecrets(ctx, project, secrets)
}
