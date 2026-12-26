package repos

// The revisions an apply of an agent file writes and reads (ADR-0070
// decisions 5 and 9, issue 4565, shared 0445).
//
// An apply writes a draft in place as ONE new revision, marked origin `apply`,
// with the owner of the token as its actor and the plan, the digest of the file
// and the force and allow_live flags in `apply_record`. The next plan reads the
// head of the version's revisions to say whether the version was saved after
// the last apply (changed outside Git), and the apply compares its
// expected_revision with the head.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentrelease"
)

// RevisionReader is what these reads and writes need: a pool or a transaction.
type RevisionReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ApplyRecord is what an apply records on its revision.
type ApplyRecord struct {
	// Digest is the SHA-256 (hex) of the file bytes.
	Digest string `json:"digest"`
	// Plan is the list of changes the apply carried out.
	Plan      json.RawMessage `json:"plan"`
	Force     bool            `json:"force"`
	AllowLive bool            `json:"allow_live"`
	// Variables and Toolkits are digests of the version's variables and
	// toolkit links as the apply left them. The snapshot holds version-row
	// fields only, so these are what lets the next plan see a change of
	// either made in the product.
	Variables string `json:"variables_digest,omitempty"`
	Toolkits  string `json:"toolkits_digest,omitempty"`
}

// RevisionHead is where the revisions of one version stand.
type RevisionHead struct {
	// Revision is the latest revision number, 0 when the version has none.
	Revision int
	// LatestOrigin is the origin of that revision: "edit", "apply" or "".
	LatestOrigin string
	// AppliedRevision and AppliedDigest are the latest revision that an apply
	// wrote and the digest of its file; 0 and "" when none.
	AppliedRevision int
	AppliedDigest   string
	// AppliedVariables and AppliedToolkits are the digests that apply
	// recorded; "" for an apply that recorded none.
	AppliedVariables string
	AppliedToolkits  string
}

// ReadRevisionHead reads the head of a version's revisions.
func ReadRevisionHead(ctx context.Context, q RevisionReader, project objectids.ProjectID, version objectids.ApplicationVersionID) (RevisionHead, error) {
	var head RevisionHead
	err := q.QueryRow(ctx, `
SELECT revision, origin
FROM elitea_lifecycle.version_revisions
WHERE tenant_project_id = $1 AND application_version_id = $2
ORDER BY revision DESC
LIMIT 1`, project, version).Scan(&head.Revision, &head.LatestOrigin)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RevisionHead{}, fmt.Errorf("version revisions: read the head: %w", err)
	}
	var record []byte
	err = q.QueryRow(ctx, `
SELECT revision, apply_record::text
FROM elitea_lifecycle.version_revisions
WHERE tenant_project_id = $1 AND application_version_id = $2 AND origin = 'apply'
ORDER BY revision DESC
LIMIT 1`, project, version).Scan(&head.AppliedRevision, &record)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return head, nil
	case err != nil:
		return RevisionHead{}, fmt.Errorf("version revisions: read the last apply: %w", err)
	}
	var decoded ApplyRecord
	if err := json.Unmarshal(record, &decoded); err != nil {
		return RevisionHead{}, fmt.Errorf("version revisions: decode the last apply: %w", err)
	}
	head.AppliedDigest = decoded.Digest
	head.AppliedVariables, head.AppliedToolkits = decoded.Variables, decoded.Toolkits
	return head, nil
}

// ReadRevisionSnapshot reads the snapshot of one revision. ok is false when
// the version has no such revision.
func ReadRevisionSnapshot(ctx context.Context, q RevisionReader, project objectids.ProjectID, version objectids.ApplicationVersionID, revision int) (map[string]any, bool, error) {
	var raw string
	err := q.QueryRow(ctx, `
SELECT snapshot::text
FROM elitea_lifecycle.version_revisions
WHERE tenant_project_id = $1 AND application_version_id = $2 AND revision = $3`,
		project, version, revision).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("version revisions: read a snapshot: %w", err)
	}
	snapshot, err := agentrelease.DecodeObject([]byte(raw))
	if err != nil {
		return nil, false, fmt.Errorf("version revisions: decode a snapshot: %w", err)
	}
	return snapshot, true, nil
}

// ReadVersionState reads the saved fields of one version as a revision's
// snapshot holds them. lock takes the version row's lock FOR UPDATE, which
// also makes a schedule, a trigger or a webhook that is made at the same time
// wait for the transaction (tenant 0283).
func ReadVersionState(ctx context.Context, q RevisionReader, schema string, application objectids.ApplicationID, version objectids.ApplicationVersionID, lock bool) (map[string]any, error) {
	state, err := readVersionRevisionState(ctx, q, schema, application.String(), version.String(), lock)
	if errors.Is(err, errVersionRevisionStateMissing) {
		return nil, ErrVersionStateMissing
	}
	return state, err
}

// ErrVersionStateMissing is a version that has no row.
var ErrVersionStateMissing = errors.New("version revision: the version does not exist")

// AppendApplyRevision appends the revision of an apply. before is the state
// the apply found (nil for a version the apply made), after the state it
// left. Unlike a save, an apply always writes its revision, even when the
// version row did not change, because the plan and the digest are the record
// of what was applied. It answers the number of the revision written.
func AppendApplyRevision(
	ctx context.Context, q RevisionReader, project objectids.ProjectID, application objectids.ApplicationID,
	version objectids.ApplicationVersionID, before, after map[string]any, actor objectids.UserID, record ApplyRecord,
) (int, error) {
	encodedRecord, err := json.Marshal(record)
	if err != nil {
		return 0, fmt.Errorf("version revisions: encode the apply record: %w", err)
	}
	var (
		last     int
		snapshot string
	)
	err = q.QueryRow(ctx, `
SELECT revision, snapshot::text
FROM elitea_lifecycle.version_revisions
WHERE tenant_project_id = $1 AND application_version_id = $2
ORDER BY revision DESC
LIMIT 1`, project, version).Scan(&last, &snapshot)
	previous := before
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		first, origin, firstRecord := before, "edit", any(nil)
		if before == nil {
			// A version the apply made: its first revision is the apply.
			first, origin, firstRecord = after, "apply", any(string(encodedRecord))
		}
		baseline, encodeErr := json.Marshal(first)
		if encodeErr != nil {
			return 0, fmt.Errorf("version revisions: encode the baseline: %w", encodeErr)
		}
		var id objectids.ObjectID
		if err := q.QueryRow(ctx, `
INSERT INTO elitea_lifecycle.version_revisions
	(tenant_project_id, application_id, application_version_id, revision, kind, origin, apply_record, snapshot, diff)
VALUES ($1, $2, $3, 1, 'baseline', $4, $5::jsonb, $6::jsonb, '[]'::jsonb)
RETURNING id`, project, application, version, origin, firstRecord, string(baseline)).Scan(&id); err != nil {
			return 0, fmt.Errorf("version revisions: insert the baseline: %w", err)
		}
		if before == nil {
			return 1, nil
		}
		last = 1
	case err != nil:
		return 0, fmt.Errorf("version revisions: read the last revision: %w", err)
	default:
		if previous, err = agentrelease.DecodeObject([]byte(snapshot)); err != nil {
			return 0, fmt.Errorf("version revisions: decode the last revision: %w", err)
		}
	}
	changes := agentrelease.Diff(previous, after)
	encodedSnapshot, err := json.Marshal(after)
	if err != nil {
		return 0, fmt.Errorf("version revisions: encode the snapshot: %w", err)
	}
	encodedDiff, err := json.Marshal(changes)
	if err != nil {
		return 0, fmt.Errorf("version revisions: encode the diff: %w", err)
	}
	var actorValue any
	if actor.Valid() {
		actorValue = actor
	}
	var id objectids.ObjectID
	if err := q.QueryRow(ctx, `
INSERT INTO elitea_lifecycle.version_revisions
	(tenant_project_id, application_id, application_version_id, revision, kind, origin, apply_record, actor_id, snapshot, diff)
VALUES ($1, $2, $3, $4, 'save', 'apply', $5::jsonb, $6, $7::jsonb, $8::jsonb)
RETURNING id`, project, application, version, last+1, string(encodedRecord), actorValue, string(encodedSnapshot), string(encodedDiff)).Scan(&id); err != nil {
		return 0, fmt.Errorf("version revisions: insert the revision: %w", err)
	}
	return last + 1, nil
}
