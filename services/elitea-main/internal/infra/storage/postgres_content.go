package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"io"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitdiscovery"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/workloadidentity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const inputReadGrantAudience = "elitea.runtime.input.read.v1"

// PostgresContentRepository is the bounded first-slice content backend. It is
// suitable for small tenant-confidential configuration payloads. Large files
// use the separately scoped artifact service and are never admitted here.
type PostgresContentRepository struct {
	store contentQueryer
}

type contentQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func NewPostgresContentRepository(pool *pgxpool.Pool) (*PostgresContentRepository, error) {
	if pool == nil {
		return nil, errors.New("content database pool is required")
	}
	return newPostgresContentRepository(pool)
}

func newPostgresContentRepository(store contentQueryer) (*PostgresContentRepository, error) {
	if store == nil {
		return nil, errors.New("content database store is required")
	}
	return &PostgresContentRepository{store: store}, nil
}

func (r *PostgresContentRepository) AuthorizeContent(
	ctx context.Context,
	claim ContentClaim,
) (ContentAuthorization, error) {
	workloadID, err := workloadIdentity(claim.PeerCertificate)
	if err != nil {
		return ContentAuthorization{}, ErrContentUnauthorized
	}

	var authorization ContentAuthorization
	var digest []byte
	err = r.store.QueryRow(ctx, `
SELECT j.resource_project_id::text,
       j.actor_id,
       j.input_bundle_id,
       j.capability_id,
       CASE WHEN c.recovery_mode = 'NODE_RECOVERY' THEN 'node.recovery.inspection' ELSE e.semantic_role END,
       e.media_type,
       e.content_digest,
       e.content_size
FROM elitea_runtime.execution_claims AS c
JOIN elitea_runtime.execution_jobs AS j
  ON j.execution_id = c.execution_id AND j.generation = c.generation
JOIN elitea_runtime.workload_sessions AS ws
  ON ws.workload_session_id = c.workload_session_id
 AND ws.workload_identity = c.workload_identity
 AND ws.producer_id = c.producer_id
JOIN elitea_runtime.input_bundle_entries AS e
  ON e.input_bundle_id = j.input_bundle_id
WHERE c.claim_id = $1
  AND c.execution_id = $2
  AND c.generation = $3
  AND c.workload_identity = $4
  AND c.fence_token = $5
  AND c.released_at IS NULL
  AND c.lease_expires_at > clock_timestamp()
  AND ws.issued_at <= clock_timestamp()
  AND ws.expires_at > clock_timestamp()
  AND ws.revoked_at IS NULL
  AND ((j.desired_state = 'RUNNING' AND c.recovery_mode <> 'NODE_RECOVERY') OR (
      j.desired_state IN ('SUSPENDED', 'RUNNING') AND c.recovery_mode = 'NODE_RECOVERY'
      AND j.capability_id IN ('agent.execute.application.v1', 'agent.execute.adhoc.v1')
      AND e.semantic_role = 'agent.execution_request'
  ))
  AND j.capability_id IN (
      'configuration.validate.v1',
      'index.ingest.v1',
      'agent.execute.application.v1',
      'agent.execute.adhoc.v1',
      'toolkit.execute.read.v1',
      'toolkit.call_tool.v1',
      'toolkit.available_tools.v1'
  )
  AND e.content_reference = $6
  AND e.entry_version = $7
  AND e.required_grant_audience = $8`,
		claim.ClaimID,
		claim.ExecutionID,
		claim.Generation,
		workloadID,
		claim.FenceToken,
		claim.ContentID,
		claim.ImmutableVersion,
		inputReadGrantAudience,
	).Scan(
		&authorization.ResourceProjectID,
		&authorization.ActorID,
		&authorization.InputBundleID,
		&authorization.CapabilityID,
		&authorization.SemanticRole,
		&authorization.ExpectedMediaType,
		&digest,
		&authorization.ExpectedLength,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ContentAuthorization{}, ErrContentUnauthorized
	}
	if err != nil {
		return ContentAuthorization{}, fmt.Errorf("authorize input content: %w", err)
	}
	if authorization.SemanticRole == "node.recovery.inspection" {
		authorization.InspectionOnly = true
		authorization.SemanticRole = "agent.execution_request"
	}
	if len(digest) != sha256.Size {
		return ContentAuthorization{}, errors.New("authorize input content: invalid stored digest")
	}
	copy(authorization.ExpectedDigest[:], digest)
	if authorization.CapabilityID == "toolkit.available_tools.v1" {
		expected := discovery.PreparedIdentity{ExecutionID: claim.ExecutionID, Generation: claim.Generation, ResourceProjectID: authorization.ResourceProjectID, InputBundleID: authorization.InputBundleID}
		var envelope, envelopeDigest []byte
		resourceProject, ok := objectids.Param[objectids.ProjectID](authorization.ResourceProjectID)
		if !ok {
			return ContentAuthorization{}, ErrContentUnauthorized
		}
		err = r.store.QueryRow(ctx, `SELECT j.command_id,j.tenant_id,j.projection_project_id::text,b.manifest_digest,e.entry_id,
          o.prepared_signed_envelope_bytes,o.prepared_signed_envelope_digest
          FROM elitea_runtime.execution_jobs j
          JOIN elitea_runtime.command_outbox o USING(execution_id,generation)
          JOIN elitea_runtime.input_bundles b ON b.input_bundle_id=j.input_bundle_id
          JOIN elitea_runtime.input_bundle_entries e ON e.input_bundle_id=j.input_bundle_id AND e.semantic_role='toolkit.available_tools.settings'
          WHERE j.execution_id=$1 AND j.generation=$2 AND j.input_bundle_id=$3 AND j.resource_project_id=$4
          AND j.capability_id='toolkit.available_tools.v1'`, claim.ExecutionID, claim.Generation, authorization.InputBundleID, resourceProject).
			Scan(&expected.CommandID, &expected.TenantID, &expected.ProjectionProjectID, &expected.InputBundleDigest, &expected.SettingsEntryID, &envelope, &envelopeDigest)
		if err == nil {
			authorization.ToolkitType, err = discovery.PreparedToolkitType(envelope, envelopeDigest, expected)
		}
		if err != nil || authorization.ToolkitType == "" {
			if ctx.Err() != nil {
				return ContentAuthorization{}, ctx.Err()
			}
			return ContentAuthorization{}, ErrContentUnauthorized
		}
	}
	return authorization, nil
}

func (r *PostgresContentRepository) OpenContent(
	ctx context.Context,
	resourceProjectID string,
	inputBundleID string,
	contentID string,
	immutableVersion string,
) (io.ReadCloser, error) {
	var content []byte
	project, ok := objectids.Param[objectids.ProjectID](resourceProjectID)
	if !ok {
		return nil, ErrContentNotFound
	}
	err := r.store.QueryRow(ctx, `
SELECT e.content_bytes
FROM elitea_runtime.input_bundle_entries AS e
JOIN elitea_runtime.input_bundles AS b
  ON b.input_bundle_id = e.input_bundle_id
WHERE b.resource_project_id = $1
  AND b.input_bundle_id = $2
  AND e.content_reference = $3
  AND e.entry_version = $4`,
		project,
		inputBundleID,
		contentID,
		immutableVersion,
	).Scan(&content)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrContentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open input content: %w", err)
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

func workloadIdentity(certificate *x509.Certificate) (string, error) {
	identity, err := workloadidentity.Certificate(certificate)
	if err != nil {
		return "", ErrContentUnauthorized
	}
	return identity, nil
}
