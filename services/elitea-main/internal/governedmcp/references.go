package governedmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// ReferencePrefix starts an MCP authorization_reference. Like the Entra
// requirement's "car_" reference it is an opaque, URL-safe token bound to
// one user and tenant project; the prefix tells the two apart.
const ReferencePrefix = "mar_"

// ReferenceLabel is the derivation label of the reference key.
const ReferenceLabel = "elitea/governed-mcp-authorization-reference/v1"

// DefaultReferenceTTL is how long an authorization_reference can start a
// consent. A test value, not a customer requirement (gate D5).
const DefaultReferenceTTL = time.Hour

const (
	referenceLabel   = ReferenceLabel
	maxReferenceSize = 2048
)

// ErrReferenceInvalid is a reference that is malformed, expired, sealed
// under another key, or for another user or tenant project.
var ErrReferenceInvalid = errors.New("governed MCP: the authorization reference is not valid")

// References mints and opens the authorization_reference of an
// AUTHORIZATION_REQUIRED denial for an MCP grant (#1123). The reference is
// stateless: the requirement is sealed into it with AES-256-GCM under a key
// derived from the deployment master key, so no table is written and a
// reference is useless outside this deployment.
//
// Compatibility with #1061: the field is the same `authorization_reference`
// the native MCP OAuth start answers, the value is an opaque printable
// token (the worker's bound is 4 KiB), and it resolves server side to the
// consent start (tenant project, agent binding, target binding) for the
// same user: POST /api/v2/credential_consent/mcp:start takes it as
// authorization_reference and opens it with Open (credentialconsent).
//
// A reference is stateless and lives DefaultReferenceTTL, so the vault key
// rotation does not re-seal it: one sealed under an older key id opens while
// that key id is in the ring, and expires long before an operator removes it
// (issue 2957).
type References struct {
	aead *vaultseal.Sealer
	ttl  time.Duration
	now  func() time.Time
}

var _ provideroauth.AuthorizationReferences = (*References)(nil)

// NewReferences derives the sealing key of every key id of the vault master
// key ring: it seals under the active key id.
func NewReferences(ring *vaultkey.Ring, ttl time.Duration) (*References, error) {
	if ring == nil {
		return nil, errors.New("governed MCP: authorization references need the vault master key ring")
	}
	aead, err := vaultseal.New(ring, referenceLabel)
	if err != nil {
		return nil, fmt.Errorf("governed MCP: derive the reference key: %w", err)
	}
	if ttl <= 0 {
		ttl = DefaultReferenceTTL
	}
	return &References{aead: aead, ttl: ttl, now: time.Now}, nil
}

type sealedRequirement struct {
	TenantProjectID   objectids.ProjectID `json:"t"`
	TargetBindingID   string              `json:"tb"`
	AgentBindingID    string              `json:"ab"`
	SubjectUserID     objectids.UserID    `json:"u"`
	ExecutionID       string              `json:"e"`
	Generation        uint64              `json:"g"`
	ConversationUUID  string              `json:"c"`
	ResponseMessageID string              `json:"m"`
	ExpiresAt         int64               `json:"exp"`
}

// Mint answers the reference of an MCP grant requirement. Any other
// provider is provideroauth.ErrProviderNotConfigured.
func (r *References) Mint(_ context.Context, req provideroauth.AuthorizationRequirement) (string, error) {
	if req.Key.Provider != ProviderType {
		return "", provideroauth.ErrProviderNotConfigured
	}
	if !req.Key.TenantProjectID.Valid() || !req.Key.SubjectUserID.Valid() || req.Key.TargetBindingID == "" ||
		req.Key.AgentBindingID == "" || req.ExecutionID == "" {
		return "", provideroauth.ErrInvalid
	}
	plaintext, err := json.Marshal(sealedRequirement{
		TenantProjectID: req.Key.TenantProjectID, TargetBindingID: req.Key.TargetBindingID,
		AgentBindingID: req.Key.AgentBindingID, SubjectUserID: req.Key.SubjectUserID,
		ExecutionID: req.ExecutionID, Generation: req.Generation,
		ConversationUUID: req.ConversationUUID, ResponseMessageID: req.ResponseMessageID,
		ExpiresAt: r.now().Add(r.ttl).UnixMilli(),
	})
	if err != nil {
		return "", provideroauth.ErrInvalid
	}
	sealed := r.aead.Seal(plaintext, []byte(referenceLabel))
	reference := ReferencePrefix + base64.RawURLEncoding.EncodeToString(sealed)
	if len(reference) > maxReferenceSize {
		return "", provideroauth.ErrInvalid
	}
	return reference, nil
}

// Open resolves a reference for the authenticated user in the tenant
// project it names. Another user, another project, an expired reference
// or a foreign key is ErrReferenceInvalid.
func (r *References) Open(reference string, tenantProjectID objectids.ProjectID, userID objectids.UserID) (provideroauth.AuthorizationRequirement, error) {
	encoded, ok := strings.CutPrefix(reference, ReferencePrefix)
	if !ok || len(reference) > maxReferenceSize {
		return provideroauth.AuthorizationRequirement{}, ErrReferenceInvalid
	}
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return provideroauth.AuthorizationRequirement{}, ErrReferenceInvalid
	}
	plaintext, err := r.aead.Open(sealed, []byte(referenceLabel))
	if err != nil {
		return provideroauth.AuthorizationRequirement{}, ErrReferenceInvalid
	}
	var s sealedRequirement
	if json.Unmarshal(plaintext, &s) != nil || s.TenantProjectID != tenantProjectID || s.SubjectUserID != userID ||
		!r.now().Before(time.UnixMilli(s.ExpiresAt)) {
		return provideroauth.AuthorizationRequirement{}, ErrReferenceInvalid
	}
	return provideroauth.AuthorizationRequirement{
		Key: provideroauth.GrantKey{
			TenantProjectID: s.TenantProjectID, Provider: ProviderType, TargetBindingID: s.TargetBindingID,
			SubjectUserID: s.SubjectUserID, AgentBindingID: s.AgentBindingID,
		},
		ExecutionID: s.ExecutionID, Generation: s.Generation,
		ConversationUUID: s.ConversationUUID, ResponseMessageID: s.ResponseMessageID,
		ExpiresAt: time.UnixMilli(s.ExpiresAt).UTC(),
	}, nil
}
