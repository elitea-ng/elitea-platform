package repos

// The state of a toolkit's settings (ADR-0080): what a person's answer for a chat
// is given for, and what a started toolkit was started with.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
)

// CredentialScope finds the project that holds a person's own credentials, and
// the project whose shared credentials every project can use.
type CredentialScope interface {
	PersonalProjectID(ctx context.Context, userID objectids.UserID) (objectids.ProjectID, error)
	PublicProjectID(ctx context.Context) (objectids.ProjectID, error)
}

// personalCredentialProject is the person's own project, or none.
func personalCredentialProject(ctx context.Context, scope CredentialScope, person objectids.UserID) (objectids.ProjectID, error) {
	personal, err := scope.PersonalProjectID(ctx, person)
	if errors.Is(err, ErrCurrentPersonalProjectNotFound) {
		return objectids.ProjectID{}, nil
	}
	return personal, err
}

// toolkitStateReader reads the credentials that the settings of a toolkit name.
// personal and public are asked for only when a credential needs them.
type toolkitStateReader struct {
	sql              sqlExecutor
	project          objectids.ProjectID
	personal, public func() (objectids.ProjectID, error)
}

type namedCredential struct {
	discoveryclearance.Credential
	label string
}

// fingerprint is the state of the toolkit, and the name of the person's own
// credential that it uses, or none.
func (r toolkitStateReader) fingerprint(
	ctx context.Context, toolkit storedToolkit, blockedTools []string,
) (fingerprint, signIn string, err error) {
	state := discoveryclearance.ToolkitState{
		ToolkitID: toolkit.id.String(), Type: toolkit.kind, Settings: toolkit.settings, BlockedTools: blockedTools,
	}
	for _, reference := range discoveryclearance.References(toolkit.settings) {
		credential, err := r.credential(ctx, reference)
		if err != nil {
			return "", "", err
		}
		if credential.Own && signIn == "" {
			signIn = credential.label
		}
		state.Credentials = append(state.Credentials, credential.Credential)
	}
	fingerprint, err = discoveryclearance.Fingerprint(state)
	return fingerprint, signIn, err
}

// credential resolves a name of the settings as a run does
// (application/configurations): the person's own project, or the project of the
// chat, and then a shared one of the public project.
func (r toolkitStateReader) credential(ctx context.Context, reference discoveryclearance.Reference) (namedCredential, error) {
	home := r.project
	if reference.Own {
		personal, err := r.personal()
		if err != nil {
			return namedCredential{}, err
		}
		home = personal
	}
	found := namedCredential{Credential: discoveryclearance.Credential{Title: reference.Title}}
	if home.Valid() {
		ok, err := r.read(ctx, home, reference.Title, false, &found)
		if err != nil || ok {
			found.Own = ok && reference.Own
			return found, err
		}
	}
	public, err := r.public()
	if err != nil {
		return found, err
	}
	if public != home {
		_, err = r.read(ctx, public, reference.Title, true, &found)
	}
	return found, err
}

func (r toolkitStateReader) read(
	ctx context.Context, projectID objectids.ProjectID, title string, sharedOnly bool, into *namedCredential,
) (bool, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return false, err
	}
	err = r.sql.QueryRow(ctx, fmt.Sprintf(`
SELECT id::text, COALESCE(updated_at::text, ''), COALESCE(NULLIF(label, ''), elitea_title)
FROM %s.configuration
WHERE elitea_title = $1 AND (NOT $2 OR shared)
ORDER BY id LIMIT 1`, schema), title, sharedOnly).Scan(&into.ID, &into.UpdatedAt, &into.label)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the credential of a found toolkit: %w", err)
	}
	return true, nil
}
