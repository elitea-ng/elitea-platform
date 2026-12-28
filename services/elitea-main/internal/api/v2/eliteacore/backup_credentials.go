package eliteacore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// BackupCredentials reads and writes the saved credentials of a project for a
// backup and a restore (issue 3920, passwords and keys). It writes rows and
// nothing else: no connection check, no index run, no call outside the platform.
// A restored row is a row that no person has checked yet; the status of the
// source is kept so that models and keys that worked keep working.
type BackupCredentials struct{ h *Handler }

// NewBackupCredentials builds the access on the handler that owns the pool.
func NewBackupCredentials(h *Handler) *BackupCredentials { return &BackupCredentials{h: h} }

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
		out[title] = job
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

// WriteCredentials writes the rows that are not there yet, in one transaction.
func (b *BackupCredentials) WriteCredentials(ctx context.Context, project objectids.ProjectID, person objectids.UserID, jobID string, rows []projectbackup.CredentialItem) (int, error) {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return 0, err
	}
	tx, err := b.h.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written := 0
	for _, row := range rows {
		meta := map[string]any{}
		for key, value := range row.Meta {
			meta[key] = value
		}
		meta[projectbackup.RestoredByJobKey()] = jobID
		data, err := json.Marshal(row.Data)
		if err != nil {
			return 0, err
		}
		metaJSON, err := json.Marshal(meta)
		if err != nil {
			return 0, err
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %[1]s.configuration (id, project_id, label, elitea_title, type, section, data, meta, shared, status_ok, source, author_id, created_at)
			SELECT gen_random_uuid(), $1::uuid, NULLIF($2::text, ''), $3::text, $4::text, $5::text, $6::jsonb, $7::jsonb, false, $8::boolean, 'user', $9::uuid, now() AT TIME ZONE 'UTC'
			WHERE NOT EXISTS (SELECT 1 FROM %[1]s.configuration WHERE elitea_title = $3::text)`, s),
			project, row.Label, row.Title, row.Type, row.Section, string(data), string(metaJSON), row.StatusOK, person)
		if err != nil {
			return 0, fmt.Errorf("restore: write a credential: %w", err)
		}
		written += int(tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return written, nil
}
