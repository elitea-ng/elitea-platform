package eliteacore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// BackupCredentials reads and writes the saved credentials of a project for a
// backup and a restore (issue 3920, passwords and keys). It writes rows and
// nothing else: no connection check, no index run, no call outside the platform.
// A restored row is a row that no person has checked yet; the status of the
// source is kept so that models and keys that worked keep working.
type BackupCredentials struct {
	h      *Handler
	routes CredentialRoutes
}

// CredentialRoutes are the create and delete routes of the saved credentials, run
// in process for the person (api/v2/configurations).
type CredentialRoutes interface {
	CreateCredential(ctx context.Context, project objectids.ProjectID, person objectids.UserID, row configurations.CredentialWrite, allowedSections []string) (configurations.CredentialCreated, error)
	DeleteCredential(ctx context.Context, project objectids.ProjectID, person objectids.UserID, id objectids.ConfigurationID) error
}

// NewBackupCredentials builds the access on the handler that owns the pool and
// the routes that write the credentials.
func NewBackupCredentials(h *Handler, routes CredentialRoutes) *BackupCredentials {
	return &BackupCredentials{h: h, routes: routes}
}

var _ projectbackup.CredentialStore = (*BackupCredentials)(nil)

// signInTokenKeys are keys that hold the sign-in token of a person. They are
// cut out of a credential, at any depth, and counted.
var signInTokenKeys = map[string]bool{
	"access_token": true, "refresh_token": true, "id_token": true, "oauth_token": true, "oauth_tokens": true, "delegated_token": true,
}

func dropSignInTokens(value any, depth int) (any, int) {
	if depth > 32 {
		return value, 0
	}
	dropped := 0
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, child := range typed {
			if signInTokenKeys[strings.ToLower(key)] {
				dropped++
				continue
			}
			cleaned, n := dropSignInTokens(child, depth+1)
			dropped += n
			out[key] = cleaned
		}
		return out, dropped
	case []any:
		out := make([]any, 0, len(typed))
		for _, child := range typed {
			cleaned, n := dropSignInTokens(child, depth+1)
			dropped += n
			out = append(out, cleaned)
		}
		return out, dropped
	}
	return value, 0
}

func credentialSections() []string { return append([]string(nil), projectbackup.CredentialSections...) }

// ReadCredentials reads the credential rows of the project.
func (b *BackupCredentials) ReadCredentials(ctx context.Context, project objectids.ProjectID) (projectbackup.CredentialRead, error) {
	var out projectbackup.CredentialRead
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return out, err
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT elitea_title, COALESCE(label, ''), type, COALESCE(section, ''), data, meta, status_ok, shared
		FROM %s.configuration WHERE section = ANY($1::text[]) ORDER BY seq`, s), credentialSections())
	if err != nil {
		return out, fmt.Errorf("backup: read the credentials: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item projectbackup.CredentialItem
		var data, meta []byte
		var shared bool
		if err := rows.Scan(&item.Title, &item.Label, &item.Type, &item.Section, &data, &meta, &item.StatusOK, &shared); err != nil {
			return out, fmt.Errorf("backup: scan a credential: %w", err)
		}
		if shared {
			out.Shared++
			continue
		}
		var decoded, decodedMeta any
		if len(data) > 0 && json.Unmarshal(data, &decoded) != nil {
			return out, errors.New("backup: a credential does not decode")
		}
		if len(meta) > 0 && json.Unmarshal(meta, &decodedMeta) != nil {
			return out, errors.New("backup: a credential does not decode")
		}
		cleaned, n := dropSignInTokens(decoded, 0)
		out.TokensDropped += n
		item.Data, _ = cleaned.(map[string]any)
		if item.Data == nil {
			item.Data = map[string]any{}
		}
		cleanedMeta, n := dropSignInTokens(decodedMeta, 0)
		out.TokensDropped += n
		item.Meta, _ = cleanedMeta.(map[string]any)
		out.Rows = append(out.Rows, item)
	}
	return out, rows.Err()
}

// TakenTitles lists the titles in use, with the restore job that wrote each.
func (b *BackupCredentials) TakenTitles(ctx context.Context, project objectids.ProjectID) (map[string]string, error) {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return nil, err
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT elitea_title, COALESCE(meta ->> '%s', '') FROM %s.configuration`, projectbackup.RestoredByJobKey(), s))
	if err != nil {
		return nil, fmt.Errorf("restore: read the credential titles: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var title, job string
		if err := rows.Scan(&title, &job); err != nil {
			return nil, err
		}
		out[strings.ToLower(title)] = job
	}
	return out, rows.Err()
}

// CountCredentials counts the credential rows of the project.
func (b *BackupCredentials) CountCredentials(ctx context.Context, project objectids.ProjectID) (int, error) {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return 0, err
	}
	var n int
	err = b.h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.configuration WHERE section = ANY($1::text[])`, s), credentialSections()).Scan(&n)
	return n, err
}

// CreateCredential writes one credential through the create route of the
// credentials, as the person. The row is marked with the job in its meta.
func (b *BackupCredentials) CreateCredential(ctx context.Context, project objectids.ProjectID, person objectids.UserID, jobID string, row projectbackup.CredentialItem) (projectbackup.CreatedCredential, error) {
	if b.routes == nil {
		return projectbackup.CreatedCredential{}, errors.New("restore: the credential routes are not composed")
	}
	meta := map[string]any{}
	for key, value := range row.Meta {
		meta[key] = value
	}
	meta[projectbackup.RestoredByJobKey()] = jobID
	created, err := b.routes.CreateCredential(ctx, project, person, configurations.CredentialWrite{
		Title: row.Title, Label: row.Label, Type: row.Type, Section: row.Section, Data: row.Data, Meta: meta,
	}, credentialSections())
	var refusal *configurations.CredentialRefusal
	if errors.As(err, &refusal) {
		return projectbackup.CreatedCredential{}, &projectbackup.CredentialRefused{NotAllowed: refusal.Kind != "invalid"}
	}
	if err != nil {
		return projectbackup.CreatedCredential{}, err
	}
	return projectbackup.CreatedCredential{Title: created.Title, StatusOK: created.StatusOK}, nil
}

// RemoveJobCredentials removes the credentials that a job wrote, found by the
// mark in their meta, through the delete route (which also takes out the values
// in the vault that only those rows used). It goes on after a failure and
// returns the first one.
func (b *BackupCredentials) RemoveJobCredentials(ctx context.Context, project objectids.ProjectID, person objectids.UserID, jobID string) (int, error) {
	if b.routes == nil {
		return 0, errors.New("restore: the credential routes are not composed")
	}
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return 0, err
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`SELECT id FROM %s.configuration WHERE meta ->> $1 = $2`, s), projectbackup.RestoredByJobKey(), jobID)
	if err != nil {
		return 0, fmt.Errorf("restore: list the credentials of a job: %w", err)
	}
	var ids []objectids.ConfigurationID
	for rows.Next() {
		var id objectids.ConfigurationID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	removed := 0
	var first error
	for _, id := range ids {
		if err := b.routes.DeleteCredential(ctx, project, person, id); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		removed++
	}
	return removed, first
}
