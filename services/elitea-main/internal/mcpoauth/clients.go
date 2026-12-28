// Package mcpoauth stores encrypted MCP OAuth credentials.
// Clients owns registration secrets. Tokens owns delegated access grants.
package mcpoauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrClientUnavailable = errors.New("DCR client unavailable")

// Binding must match exactly on every code exchange and refresh.
// Actor and project come from authenticated Main request context.
type Binding struct {
	ProjectID     objectids.ProjectID
	ActorID       objectids.UserID
	ClientID      string
	TokenEndpoint string
	Resource      string
}

// ClientsKeyLabel is the derivation label of the DCR client key.
const ClientsKeyLabel = "elitea/mcp-oauth-clients/v1"

// Clients is safe for concurrent use. PostgreSQL owns lifetime and replica visibility.
type Clients struct {
	queries *sqlcgen.Queries
	aead    *vaultseal.Sealer
}

// NewClients requires the vault master key ring: it seals under the active
// key id and opens under the key id an envelope names (issue 2957).
// No unencrypted fallback is available when the ring is absent.
func NewClients(pool *pgxpool.Pool, ring *vaultkey.Ring) (*Clients, error) {
	if pool == nil || ring == nil {
		return nil, errors.New("DCR client storage requires a database and the vault master key ring")
	}
	sealer, err := vaultseal.New(ring, ClientsKeyLabel)
	if err != nil {
		return nil, fmt.Errorf("derive DCR storage key: %w", err)
	}
	return &Clients{queries: sqlcgen.New(pool), aead: sealer}, nil
}

// ClientsTable is the DCR client table for the vault key rotation.
func ClientsTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "mcp_oauth_clients", Label: ClientsKeyLabel, Relation: "elitea_auth.mcp_oauth_clients",
		Key: "id", KeyType: vaultseal.KeyText,
		Live:    "idle_expires_at > now() AND (secret_expires_at IS NULL OR secret_expires_at > now())",
		Columns: []string{"encrypted_credentials"},
		Fields:  []string{"id", "project_id", "actor_id", "client_id", "token_endpoint", "resource"},
		AAD: func(_ string, f []any) ([]byte, error) {
			return clientsAAD(f, vaultseal.IntegerID, vaultseal.IntegerID)
		},
	}
}

// ClientsTableAfterSwitch is ClientsTable for a database that holds GUIDs: the
// same table, with the project in the additional data as its GUID text. Key
// rotation after the switch uses this one.
func ClientsTableAfterSwitch() vaultseal.Table {
	table := ClientsTable()
	table.AAD = ClientsAADAfterSwitch
	return table
}

// ClientsAADAfterSwitch is the additional data of a DCR client's credentials
// after the switch to GUIDs: the layout of the table's own, with the project and
// the person as their GUID text.
func ClientsAADAfterSwitch(_ string, f []any) ([]byte, error) {
	return clientsAAD(f, vaultseal.GUIDText, vaultseal.GUIDText)
}

func clientsAAD(f []any, projectOf, actorOf vaultseal.IDField) ([]byte, error) {
	id, err1 := vaultseal.String(f, 0)
	project, err2 := projectOf(f, 1)
	actor, err3 := actorOf(f, 2)
	client, err4 := vaultseal.String(f, 3)
	endpoint, err5 := vaultseal.String(f, 4)
	resource, err6 := vaultseal.String(f, 5)
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return nil, err
	}
	return aadFor(id, project, actor, Binding{ClientID: client, TokenEndpoint: endpoint, Resource: resource}), nil
}

func validBinding(binding Binding) bool {
	if !binding.ProjectID.Valid() || !binding.ActorID.Valid() {
		return false
	}
	for _, value := range []string{binding.ClientID, binding.TokenEndpoint} {
		if value == "" || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
	}
	return len(binding.Resource) <= 4096 && !strings.ContainsAny(binding.Resource, "\x00\r\n")
}

// aad binds ciphertext to the record and every credential ownership field.
// JSON is authenticated data, not a signed wire canonicalization contract.
func aad(reference string, binding Binding) []byte {
	return aadFor(reference, binding.ProjectID, binding.ActorID, binding)
}

// aadFor lays the additional data out with the given values for the project and
// the person: their GUIDs, or their old numbers when the upgrade opens a
// stored value (ADR-0068). The fields are
// those of Binding, in its order; a test pins that the two forms agree.
func aadFor(reference string, project, actor any, binding Binding) []byte {
	data, _ := json.Marshal(struct {
		Reference string
		Binding   struct {
			ProjectID     any
			ActorID       any
			ClientID      string
			TokenEndpoint string
			Resource      string
		}
	}{reference, struct {
		ProjectID     any
		ActorID       any
		ClientID      string
		TokenEndpoint string
		Resource      string
	}{project, actor, binding.ClientID, binding.TokenEndpoint, binding.Resource}})
	return data
}

func (c *Clients) Save(ctx context.Context, binding Binding, secret string, expires time.Time) (string, error) {
	if !validBinding(binding) || secret == "" || len(secret) > 16384 || strings.ContainsAny(secret, "\x00\r\n") {
		return "", ErrClientUnavailable
	}
	if !expires.IsZero() && !expires.After(time.Now()) {
		return "", ErrClientUnavailable
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("create DCR client reference: %w", err)
	}
	reference := base64.RawURLEncoding.EncodeToString(random[:])
	plaintext := []byte(secret)
	encrypted := c.aead.Seal(plaintext, aad(reference, binding))
	clear(plaintext)
	if err := c.queries.PruneMCPOAuthClients(ctx); err != nil {
		return "", fmt.Errorf("prune DCR clients: %w", err)
	}
	err := c.queries.InsertMCPOAuthClient(ctx, sqlcgen.InsertMCPOAuthClientParams{
		ID: reference, ProjectID: binding.ProjectID, ActorID: binding.ActorID,
		ClientID: binding.ClientID, TokenEndpoint: binding.TokenEndpoint, Resource: binding.Resource,
		EncryptedCredentials: encrypted,
		SecretExpiresAt:      pgtype.Timestamptz{Time: expires, Valid: !expires.IsZero()},
	})
	if err != nil {
		return "", fmt.Errorf("store DCR client: %w", err)
	}
	return reference, nil
}

func (c *Clients) Load(ctx context.Context, reference string, binding Binding) (string, error) {
	if !validBinding(binding) || len(reference) != 43 {
		return "", ErrClientUnavailable
	}
	encrypted, err := c.queries.LoadMCPOAuthClient(ctx, sqlcgen.LoadMCPOAuthClientParams{
		ID: reference, ProjectID: binding.ProjectID, ActorID: binding.ActorID,
		ClientID: binding.ClientID, TokenEndpoint: binding.TokenEndpoint, Resource: binding.Resource,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrClientUnavailable
	}
	if err != nil {
		return "", fmt.Errorf("load DCR client: %w", err)
	}
	plaintext, err := c.aead.Open(encrypted, aad(reference, binding))
	if err != nil {
		return "", ErrClientUnavailable
	}
	defer clear(plaintext)
	return string(plaintext), nil
}
