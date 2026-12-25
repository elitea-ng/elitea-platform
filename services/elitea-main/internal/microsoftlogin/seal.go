package microsoftlogin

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

// KeyLabel is the HKDF label of the sign-in custody key, recorded on every row
// (ADR-0057 decision 4). The stored login (story S1h) seals under the same label.
const KeyLabel = "elitea/microsoft-logins/v1"

// ErrCustodyIntegrity means a ciphertext did not open under its row's AAD.
var ErrCustodyIntegrity = errors.New("microsoftlogin: ciphertext does not match its record")

// binding is everything a sealed value is bound to. A ciphertext copied to another
// row, another user, another client or another scope does not open.
type binding struct {
	userID       objectids.UserID
	projectID    objectids.ProjectID
	credentialID string
	credType     string
	appRef       string
	clientKind   string
	challenge    string
	fingerprint  string
	authority    string
	scope        string
}

// fieldsFor lays the binding out with the given values for the person and the
// project: their numbers now, their GUIDs after the switch to GUIDs (ADR-0068).
func (b binding) fieldsFor(user, project any) []any {
	return []any{user, project, b.credentialID, b.credType, b.appRef, b.clientKind, b.challenge,
		b.fingerprint, b.authority, b.scope}
}

// stateAAD binds a state's sealed PKCE verifier.
type stateAAD struct {
	digest      [32]byte
	redirectURI string
	expiresAt   time.Time
	binding
}

func (a stateAAD) bytes() []byte { return a.bytesFor(a.userID, a.projectID) }

func (a stateAAD) bytesFor(user, project any) []byte {
	fields := append([]any{"microsoft_login_state", KeyLabel, "verifier", a.digest[:], a.redirectURI,
		a.expiresAt.UTC().UnixMicro()}, a.fieldsFor(user, project)...)
	encoded, _ := json.Marshal(fields)
	return encoded
}

// handoffAAD binds a handoff's sealed access token to its row and to the person
// Microsoft reported.
type handoffAAD struct {
	handoffDigest [32]byte
	stateDigest   [32]byte
	tid, oid      string
	expiresAt     time.Time
	binding
}

func (a handoffAAD) bytes() []byte { return a.bytesFor(a.userID, a.projectID) }

func (a handoffAAD) bytesFor(user, project any) []byte {
	fields := append([]any{"microsoft_login_handoff", KeyLabel, "access", a.handoffDigest[:], a.stateDigest[:],
		a.tid, a.oid, a.expiresAt.UTC().UnixMicro()}, a.fieldsFor(user, project)...)
	encoded, _ := json.Marshal(fields)
	return encoded
}

type aadSource interface{ bytes() []byte }

// sealer is the custody cipher: AES-256-GCM, random nonce, under a key derived by
// HKDF-SHA256 from the vault master key ring's active key, in an envelope that
// names the key id (internal/vaultseal, issue 2957).
type sealer struct{ aead *vaultseal.Sealer }

func newSealer(ring *vaultkey.Ring) (*sealer, error) {
	if ring == nil {
		return nil, errors.New("microsoftlogin: the vault master key ring is required")
	}
	aead, err := vaultseal.New(ring, KeyLabel)
	if err != nil {
		return nil, fmt.Errorf("microsoftlogin: derive the custody key: %w", err)
	}
	return &sealer{aead: aead}, nil
}

func (s *sealer) seal(plain string, aad aadSource) []byte {
	plaintext := []byte(plain)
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

// The sign-in states (ten minutes) and handoffs (sixty seconds) are short
// lived, but the vault key rotation re-seals the live ones all the same, so a
// key id can be removed as soon as the census shows nothing under it.

// bindingFields reads the binding from field from on. The person and the project
// are returned apart, as the readers give them (a number or a GUID), and the
// binding holds none of them.
func bindingFields(f []any, from int, userOf, projectOf vaultseal.IDField) (binding, any, any, error) {
	user, err1 := userOf(f, from)
	project, err2 := projectOf(f, from+1)
	credential, err3 := vaultseal.String(f, from+2)
	credType, err4 := vaultseal.String(f, from+3)
	appRef, err5 := vaultseal.String(f, from+4)
	kind, err6 := vaultseal.String(f, from+5)
	challenge, err7 := vaultseal.String(f, from+6)
	fingerprint, err8 := vaultseal.String(f, from+7)
	authority, err9 := vaultseal.String(f, from+8)
	scope, err10 := vaultseal.String(f, from+9)
	return binding{credentialID: credential, credType: credType, appRef: appRef,
			clientKind: kind, challenge: challenge, fingerprint: fingerprint, authority: authority, scope: scope},
		project, user, errors.Join(err1, err2, err3, err4, err5, err6, err7, err8, err9, err10)
}

var bindingColumns = []string{"user_id", "tenant_project_id", "credential_id::text", "credential_type", "app_ref",
	"client_kind", "client_challenge", "client_id_fingerprint", "authority", "scope"}

// StatesTable is the open sign-in states for the vault key rotation.
func StatesTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "microsoft_login_states", Label: KeyLabel, Relation: "elitea_identity.microsoft_login_states",
		Key: "state_digest", KeyType: vaultseal.KeyBytea, Live: "consumed_at IS NULL AND expires_at > now()",
		Columns: []string{"verifier_ciphertext"},
		Fields:  append([]string{"state_digest", "redirect_uri", "expires_at"}, bindingColumns...),
		AAD: func(_ string, f []any) ([]byte, error) {
			return statesAAD(f, vaultseal.IntegerID, vaultseal.IntegerID)
		},
	}
}

// StatesAADAfterSwitch is the additional data of a sign-in state's verifier
// after the switch to GUIDs: the layout of the table's own, with the tenant
// project as its GUID text.
func StatesAADAfterSwitch(_ string, f []any) ([]byte, error) {
	return statesAAD(f, vaultseal.GUIDText, vaultseal.GUIDText)
}

func statesAAD(f []any, projectOf, userOf vaultseal.IDField) ([]byte, error) {
	digest, err1 := vaultseal.Digest(f, 0)
	redirect, err2 := vaultseal.String(f, 1)
	expires, err3 := vaultseal.Time(f, 2)
	b, project, user, err4 := bindingFields(f, 3, userOf, projectOf)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, err
	}
	return stateAAD{digest: digest, redirectURI: redirect, expiresAt: expires, binding: b}.bytesFor(user, project), nil
}

// HandoffsTable is the parked sign-in results for the vault key rotation.
func HandoffsTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "microsoft_login_handoffs", Label: KeyLabel, Relation: "elitea_identity.microsoft_login_handoffs",
		Key: "handoff_digest", KeyType: vaultseal.KeyBytea, Live: "expires_at > now()",
		Columns: []string{"access_token_ciphertext"},
		Fields:  append([]string{"handoff_digest", "state_digest", "entra_tid", "entra_oid", "expires_at"}, bindingColumns...),
		AAD: func(_ string, f []any) ([]byte, error) {
			return handoffsAAD(f, vaultseal.IntegerID, vaultseal.IntegerID)
		},
	}
}

// HandoffsAADAfterSwitch is the additional data of a parked sign-in result
// after the switch to GUIDs: the layout of the table's own, with the tenant
// project as its GUID text.
func HandoffsAADAfterSwitch(_ string, f []any) ([]byte, error) {
	return handoffsAAD(f, vaultseal.GUIDText, vaultseal.GUIDText)
}

func handoffsAAD(f []any, projectOf, userOf vaultseal.IDField) ([]byte, error) {
	handoff, err1 := vaultseal.Digest(f, 0)
	state, err2 := vaultseal.Digest(f, 1)
	tid, err3 := vaultseal.String(f, 2)
	oid, err4 := vaultseal.String(f, 3)
	expires, err5 := vaultseal.Time(f, 4)
	b, project, user, err6 := bindingFields(f, 5, userOf, projectOf)
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return nil, err
	}
	return handoffAAD{handoffDigest: handoff, stateDigest: state, tid: tid, oid: oid, expiresAt: expires,
		binding: b}.bytesFor(user, project), nil
}

// digestOf is the stored form of a state value or a handoff code: only the digest
// is ever written, so a read of the table yields nothing redeemable.
func digestOf(purpose, value string) [32]byte {
	return sha256.Sum256([]byte("elitea/microsoft-login/" + purpose + "/v1\x00" + value))
}
