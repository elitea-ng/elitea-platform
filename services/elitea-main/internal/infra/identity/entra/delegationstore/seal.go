// Package delegationstore holds Entra user assertions in encrypted custody
// (ADR-0039 decisions 3 and 4, issue #1117).
//
// Two stages, both in elitea_identity (shared migration 0185):
//
//  1. A governed Entra sign-in retains the middle-tier access token as a
//     sign-in assertion, bound to the browser session that was created for
//     it (RetainSignIn). No agent binding exists yet.
//  2. When a governed run needs interactive delegation, Delegate copies that
//     assertion into a delegation row of one tenant project and one agent
//     binding (the 0181 table), re-sealed under the delegation's own AAD.
//
// Load returns the assertion of an active delegation as an obo.Assertion,
// the only form an exchanger accepts. Revoke and RevokeSession set state
// 'revoked', clear the ciphertext and bump revocation_epoch in one
// transaction, with a security audit event in the same transaction.
//
// Ciphertext is AES-256-GCM under a key derived by HKDF-SHA256 from the
// vault master key ring's active key with the label KeyLabel, in an envelope
// that names the key id (internal/vaultseal, issue 2957). The AAD binds every
// identity column, so a ciphertext moved to another row, or a row whose
// tenant, user, binding, audience or expiry was edited, does not decrypt.
//
// No token is logged or put in an error, and a browser session id is stored
// only as its SHA-256 digest.
package delegationstore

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
const KeyLabel = "elitea/entra-delegations/v1"

// ErrCustodyIntegrity means a ciphertext did not open under its row's AAD.
var ErrCustodyIntegrity = errors.New("delegationstore: assertion ciphertext does not match its record")

// DelegationAAD is the additional data of a delegation ciphertext:
// tenant_project_id | delegation_id | tid | oid | agent_binding_id |
// audience | expires_at.
type DelegationAAD struct {
	TenantProjectID objectids.ProjectID
	DelegationID    string
	TenantID        string
	ObjectID        string
	AgentBindingID  string
	Audience        string
	ExpiresAt       time.Time
}

func (a DelegationAAD) bytes() []byte { return a.bytesFor(a.TenantProjectID) }

// bytesFor lays the additional data out with the given value for the tenant
// project: its GUID, or its old number when the upgrade opens a stored value (ADR-0068).
func (a DelegationAAD) bytesFor(project any) []byte {
	encoded, _ := json.Marshal([]any{
		"delegation", KeyLabel, project, a.DelegationID, a.TenantID, a.ObjectID,
		a.AgentBindingID, a.Audience, a.ExpiresAt.UTC().UnixMicro(),
	})
	return encoded
}

// SignInAAD is the additional data of a sign-in assertion ciphertext.
type SignInAAD struct {
	AssertionID   string
	SessionDigest [32]byte
	UserID        objectids.UserID
	TenantID      string
	ObjectID      string
	Audience      string
	ExpiresAt     time.Time
}

func (a SignInAAD) bytes() []byte { return a.bytesFor(a.UserID) }

// bytesFor lays the additional data out with the given value for the person: the
// GUID, or the old number when the upgrade opens a stored value (ADR-0068).
func (a SignInAAD) bytesFor(user any) []byte {
	encoded, _ := json.Marshal([]any{
		"signin", KeyLabel, a.AssertionID, a.SessionDigest[:], user, a.TenantID, a.ObjectID,
		a.Audience, a.ExpiresAt.UTC().UnixMicro(),
	})
	return encoded
}

type aadSource interface{ bytes() []byte }

// sealer is the custody cipher.
type sealer struct {
	aead *vaultseal.Sealer
}

func newSealer(ring *vaultkey.Ring) (*sealer, error) {
	if ring == nil {
		return nil, errors.New("delegationstore: the vault master key ring is required")
	}
	aead, err := vaultseal.New(ring, KeyLabel)
	if err != nil {
		return nil, fmt.Errorf("delegationstore: derive the custody key: %w", err)
	}
	return &sealer{aead: aead}, nil
}

func (s *sealer) seal(token string, aad aadSource) []byte {
	plaintext := []byte(token)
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

// DelegationsTable is the active delegations' assertions for the vault key
// rotation.
func DelegationsTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "entra_delegations", Label: KeyLabel, Relation: "elitea_identity.delegations",
		Key: "id", KeyType: vaultseal.KeyUUID, Live: "state <> 'revoked'",
		Columns: []string{"assertion_ciphertext"},
		Fields: []string{"tenant_project_id", "id::text", "tenant_id", "subject_object_id", "agent_binding_id::text",
			"assertion_audience", "assertion_expires_at"},
		AAD: func(_ string, f []any) ([]byte, error) {
			return delegationsAAD(f, vaultseal.IntegerID)
		},
	}
}

// DelegationsAADAfterSwitch is the additional data of a delegation's assertion
// after the switch to GUIDs: the layout of the table's own, with the tenant
// project as its GUID text.
func DelegationsAADAfterSwitch(_ string, f []any) ([]byte, error) {
	return delegationsAAD(f, vaultseal.GUIDText)
}

func delegationsAAD(f []any, projectOf vaultseal.IDField) ([]byte, error) {
	tenant, err1 := projectOf(f, 0)
	id, err2 := vaultseal.String(f, 1)
	tid, err3 := vaultseal.String(f, 2)
	oid, err4 := vaultseal.String(f, 3)
	agent, err5 := vaultseal.String(f, 4)
	audience, err6 := vaultseal.String(f, 5)
	expires, err7 := vaultseal.Time(f, 6)
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
		return nil, err
	}
	return DelegationAAD{DelegationID: id, TenantID: tid, ObjectID: oid, AgentBindingID: agent,
		Audience: audience, ExpiresAt: expires}.bytesFor(tenant), nil
}

// SignInsTable is the active sign-in assertions for the vault key rotation.
func SignInsTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "entra_signin_assertions", Label: KeyLabel, Relation: "elitea_identity.signin_assertions",
		Key: "id", KeyType: vaultseal.KeyUUID, Live: "state = 'active'",
		Columns: []string{"assertion_ciphertext"},
		Fields: []string{"id::text", "browser_session_digest", "user_id", "tenant_id", "subject_object_id",
			"audience", "assertion_expires_at"},
		AAD: func(_ string, f []any) ([]byte, error) {
			return signInsAAD(f, vaultseal.IntegerID)
		},
	}
}

// SignInsAADAfterSwitch is the additional data of a sign-in assertion after the
// switch to GUIDs: the layout of the table's own, with the person as GUID text.
func SignInsAADAfterSwitch(_ string, f []any) ([]byte, error) {
	return signInsAAD(f, vaultseal.GUIDText)
}

func signInsAAD(f []any, userOf vaultseal.IDField) ([]byte, error) {
	id, err1 := vaultseal.String(f, 0)
	digest, err2 := vaultseal.Digest(f, 1)
	user, err3 := userOf(f, 2)
	tid, err4 := vaultseal.String(f, 3)
	oid, err5 := vaultseal.String(f, 4)
	audience, err6 := vaultseal.String(f, 5)
	expires, err7 := vaultseal.Time(f, 6)
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
		return nil, err
	}
	return SignInAAD{AssertionID: id, SessionDigest: digest, TenantID: tid, ObjectID: oid,
		Audience: audience, ExpiresAt: expires}.bytesFor(user), nil
}

// SessionDigest is the stored form of a browser session id.
func SessionDigest(sessionID string) [32]byte {
	return sha256.Sum256([]byte("elitea/browser-session/v1\x00" + sessionID))
}
