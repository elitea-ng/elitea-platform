// Package provideroauth holds provider delegated OAuth grants in encrypted
// custody (ADR-0039 decision 3, issue #1121 items 3 and 4): the user
// consented to the provider directly, for example with Atlassian OAuth 2.0
// (3LO) or Aha! OAuth2. That consent is its own authority source; no Entra
// delegation is involved.
//
// Three parts, all in shared migration 0190:
//
//   - Consent: the start/callback flow behind
//     /api/v2/credential_consent/{provider}:start|callback. The state is
//     random, bound server side to the user, tenant project, agent binding,
//     target binding and provider, short lived and single use. PKCE is S256.
//     The redirect URI is the configured one, sent byte for byte in the
//     authorization request and the code exchange.
//   - Grants: one row per (tenant project, provider, target binding, subject
//     user, agent binding) with the sealed refresh token and current access
//     token.
//   - TokenSource: answers a valid access token for a grant, refreshing it
//     once across every Main replica (internal/credentialbroker/refresh)
//     when it is within the skew of its expiry. A rotated refresh token is
//     written in the same fenced transaction as the new access token.
//
// Ciphertext is AES-256-GCM under a key derived by HKDF-SHA256 from the
// vault master key ring's active key with the label KeyLabel, in an envelope
// that names the key id (internal/vaultseal, issue 2957). The AAD binds tenant |
// grant id | provider | target | subject | agent binding, and which token it
// is, so a ciphertext moved to another row or column does not decrypt.
//
// No token, code, verifier or provider response body is logged or put in an
// error.
package provideroauth

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// KeyLabel is the HKDF label of the custody key, recorded on every row.
const KeyLabel = "elitea/provider-oauth-grants/v1"

// ErrCustodyIntegrity means a ciphertext did not open under its row's AAD.
var ErrCustodyIntegrity = errors.New("provideroauth: ciphertext does not match its record")

// tokenPurpose names which token a grant ciphertext holds.
type tokenPurpose string

const (
	purposeAccess  tokenPurpose = "access"
	purposeRefresh tokenPurpose = "refresh"
)

// GrantAAD is the additional data of a grant ciphertext: tenant | grant id |
// provider | target | subject | agent binding, plus the token's purpose.
type GrantAAD struct {
	TenantProjectID objectids.ProjectID
	GrantID         string
	Provider        string
	TargetBindingID string
	SubjectUserID   objectids.UserID
	AgentBindingID  string
	purpose         tokenPurpose
}

func (a GrantAAD) bytes() []byte { return a.bytesFor(a.TenantProjectID, a.SubjectUserID) }

// bytesFor lays the additional data out with the given values for the tenant
// project and the person: their GUIDs, and on the way there their old
// numbers (the upgrade opens a stored value with them, ADR-0068).
func (a GrantAAD) bytesFor(project, subject any) []byte {
	encoded, _ := json.Marshal([]any{
		"provider_grant", KeyLabel, string(a.purpose), project, a.GrantID, a.Provider,
		a.TargetBindingID, subject, a.AgentBindingID,
	})
	return encoded
}

func (a GrantAAD) with(p tokenPurpose) GrantAAD {
	a.purpose = p
	return a
}

// stateAAD is the additional data of a consent state's sealed PKCE verifier.
type stateAAD struct {
	StateDigest     [32]byte
	Provider        string
	TenantProjectID objectids.ProjectID
	UserID          objectids.UserID
	AgentBindingID  string
	TargetBindingID string
	RedirectURI     string
	ExpiresAt       time.Time
}

func (a stateAAD) bytes() []byte { return a.bytesFor(a.TenantProjectID, a.UserID) }

// bytesFor lays the additional data out with the given values for the tenant
// project and the person: their GUIDs, and on the way there their old
// numbers (the upgrade opens a stored value with them, ADR-0068).
func (a stateAAD) bytesFor(project, user any) []byte {
	encoded, _ := json.Marshal([]any{
		"consent_state", KeyLabel, a.StateDigest[:], a.Provider, project, user,
		a.AgentBindingID, a.TargetBindingID, a.RedirectURI, a.ExpiresAt.UTC().UnixMicro(),
	})
	return encoded
}

type aadSource interface{ bytes() []byte }

// sealer is the custody cipher: it seals under the ring's active key id and
// opens under the key id an envelope names (issue 2957).
type sealer struct {
	aead *vaultseal.Sealer
}

func newSealer(ring *vaultkey.Ring) (*sealer, error) {
	if ring == nil {
		return nil, errors.New("provideroauth: the vault master key ring is required")
	}
	aead, err := vaultseal.New(ring, KeyLabel)
	if err != nil {
		return nil, fmt.Errorf("provideroauth: derive the custody key: %w", err)
	}
	return &sealer{aead: aead}, nil
}

func (s *sealer) seal(secret string, aad aadSource) []byte {
	plaintext := []byte(secret)
	defer clear(plaintext)
	return s.aead.Seal(plaintext, aad.bytes())
}

func (s *sealer) open(ciphertext []byte, aad aadSource) (string, error) {
	plaintext, err := s.aead.Open(ciphertext, aad.bytes())
	if err != nil {
		return "", vaultseal.Refusal(ErrCustodyIntegrity, err)
	}
	defer clear(plaintext)
	return string(plaintext), nil
}

// GrantsTable is the grant table for the vault key rotation: each token
// column re-sealed under the active key id with its own purpose in the AAD.
func GrantsTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "provider_oauth_grants", Label: KeyLabel, Relation: "elitea_identity.provider_oauth_grants",
		Key: "id", KeyType: vaultseal.KeyUUID, Live: "state <> 'revoked'",
		Columns: []string{"access_token_ciphertext", "refresh_token_ciphertext"},
		Fields: []string{"id::text", "tenant_project_id", "provider_type", "target_binding_id::text",
			"subject_user_id", "agent_binding_id::text"},
		AAD: func(column string, f []any) ([]byte, error) {
			return grantsAAD(column, f, vaultseal.IntegerID, vaultseal.IntegerID)
		},
	}
}

// GrantsAADAfterSwitch is the additional data of a grant ciphertext after the
// switch to GUIDs: the layout of the table's own, with the tenant project as
// its GUID text. The switch command seals the stored tokens again with it.
func GrantsAADAfterSwitch(column string, f []any) ([]byte, error) {
	return grantsAAD(column, f, vaultseal.GUIDText, vaultseal.GUIDText)
}

func grantsAAD(column string, f []any, projectOf, userOf vaultseal.IDField) ([]byte, error) {
	id, err1 := vaultseal.String(f, 0)
	tenant, err2 := projectOf(f, 1)
	provider, err3 := vaultseal.String(f, 2)
	target, err4 := vaultseal.String(f, 3)
	subject, err5 := userOf(f, 4)
	agent, err6 := vaultseal.String(f, 5)
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return nil, err
	}
	purpose := purposeAccess
	if column == "refresh_token_ciphertext" {
		purpose = purposeRefresh
	}
	key := GrantKey{Provider: provider, TargetBindingID: target, AgentBindingID: agent}
	return key.aad(id).with(purpose).bytesFor(tenant, subject), nil
}

// ConsentStatesTable is the open consent states for the vault key rotation.
func ConsentStatesTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "provider_oauth_consent_states", Label: KeyLabel, Relation: "elitea_identity.provider_oauth_consent_states",
		Key: "state_digest", KeyType: vaultseal.KeyBytea, Live: "consumed_at IS NULL AND expires_at > now()",
		Columns: []string{"verifier_ciphertext"},
		Fields: []string{"state_digest", "provider_type", "tenant_project_id", "user_id", "agent_binding_id::text",
			"target_binding_id::text", "redirect_uri", "expires_at"},
		AAD: func(_ string, f []any) ([]byte, error) {
			return consentStatesAAD(f, vaultseal.IntegerID, vaultseal.IntegerID)
		},
	}
}

// ConsentStatesAADAfterSwitch is the additional data of a consent state's
// sealed verifier after the switch to GUIDs: the layout of the table's own,
// with the tenant project as its GUID text.
func ConsentStatesAADAfterSwitch(_ string, f []any) ([]byte, error) {
	return consentStatesAAD(f, vaultseal.GUIDText, vaultseal.GUIDText)
}

func consentStatesAAD(f []any, projectOf, userOf vaultseal.IDField) ([]byte, error) {
	digest, err1 := vaultseal.Digest(f, 0)
	provider, err2 := vaultseal.String(f, 1)
	tenant, err3 := projectOf(f, 2)
	user, err4 := userOf(f, 3)
	agent, err5 := vaultseal.String(f, 4)
	target, err6 := vaultseal.String(f, 5)
	redirect, err7 := vaultseal.String(f, 6)
	expires, err8 := vaultseal.Time(f, 7)
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7, err8); err != nil {
		return nil, err
	}
	return stateAAD{StateDigest: digest, Provider: provider, AgentBindingID: agent,
		TargetBindingID: target, RedirectURI: redirect, ExpiresAt: expires}.bytesFor(tenant, user), nil
}

// stateDigest is the stored form of a consent state value.
func stateDigest(state string) [32]byte {
	return sha256.Sum256([]byte("elitea/provider-oauth-state/v1\x00" + state))
}
