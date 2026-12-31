package eliteacore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"

	"github.com/jackc/pgx/v5"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

// ImportSecretSealer writes hidden secrets into a project vault in the
// caller's transaction (repos.CurrentSecretVaultRepository), the writer the
// toolkit save uses.
type ImportSecretSealer interface {
	SealProjectHiddenSecrets(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, mutations []configurationapp.HiddenSecretMutation) error
}

// WithImportSecretSealer wires the vault writer an import or a fork seals an
// MCP toolkit's typed header values with (#4088). Left unwired, a toolkit
// with a typed header value is refused, never stored in plain text.
func WithImportSecretSealer(sealer ImportSecretSealer) Option {
	return func(handler *Handler) { handler.importSecretSealer = sealer }
}

// errImportSecretStoreUnavailable is an MCP toolkit with a typed header value
// and no vault to seal it into.
var errImportSecretStoreUnavailable = errors.New("the toolkit secret store is unavailable")

// isImportedMCPToolkitType is runtimecomposition.IsMCPToolkitType.
func isImportedMCPToolkitType(toolkitType string) bool {
	return toolkitType == "mcp" || mcpregistry.IsPrebuiltToolkitType(toolkitType)
}

// sealImportedMCPHeaders seals the typed header values of an imported or
// forked MCP toolkit, the rule a toolkit save applies (toolkits
// withMCPHeadersSealed): each value moves into the destination project's
// vault, and the settings keep a `{{secret.NAME}}` reference. A reference
// and an empty value are kept. The caller's map is never written to.
func sealImportedMCPHeaders(ctx context.Context, toolkitType string, settings map[string]any) (map[string]any, []configurationapp.HiddenSecretMutation, error) {
	if !isImportedMCPToolkitType(toolkitType) {
		return settings, nil, nil
	}
	headers, ok := mcpregistry.HeaderSealingSchema(settings)
	if !ok {
		return settings, nil, nil
	}
	return configurationapp.SealCurrentConfigurationSecrets(ctx, settings,
		map[string]any{mcpregistry.HeadersSetting: headers}, toolkitType, newImportSecretID)
}

func newImportSecretID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// insertImportedToolkit writes one imported or forked toolkit row through q,
// with its MCP header values sealed into the project vault in the same
// transaction (#4088). With no value to seal it is the plain insert. q is the
// pool (one transaction per row is begun here) or the caller's transaction.
func (h *Handler) insertImportedToolkit(
	ctx context.Context, q relationQuerier, schema, projectID, name, toolkitType string,
	settings map[string]any, ownerID objectids.ProjectID, authorID objectids.UserID, description string, discoveryOff bool,
) (objectids.ToolkitID, error) {
	// The toolkit target scope: the one place every import, fork and agent
	// file writes a toolkit row, so none of them can skip it.
	if err := h.toolkitTargetScopeRefusal(ctx, toolkitType, settings); err != nil {
		return objectids.ToolkitID{}, err
	}
	if toolkitType == "inventory" {
		// An imported or forked toolkit starts with automatic refresh off:
		// nobody confirmed it here (inventory_refresh_grants.go).
		settings = refreshapp.WithoutAutoRefresh(settings)
	}
	sealed, mutations, err := sealImportedMCPHeaders(ctx, toolkitType, settings)
	if err != nil {
		return objectids.ToolkitID{}, fmt.Errorf("invalid toolkit settings")
	}
	settingsJSON, err := importedJSONEncode("settings", sealed)
	if err != nil {
		return objectids.ToolkitID{}, err
	}
	insert := func(row relationQuerier) (objectids.ToolkitID, error) {
		var id objectids.ToolkitID
		err := row.QueryRow(ctx, importToolkitInsertSQL(schema),
			name, toolkitType, settingsJSON, ownerID, authorID, description, discoveryOff).Scan(&id)
		return id, err
	}
	if len(mutations) == 0 {
		return insert(q)
	}
	project, known := objectids.Param[objectids.ProjectID](strings.TrimSpace(projectID))
	if !known || h.importSecretSealer == nil {
		return objectids.ToolkitID{}, errImportSecretStoreUnavailable
	}
	if tx, inTx := q.(pgx.Tx); inTx {
		id, err := insert(tx)
		if err != nil {
			return objectids.ToolkitID{}, err
		}
		if err := h.importSecretSealer.SealProjectHiddenSecrets(ctx, tx, project, mutations); err != nil {
			return objectids.ToolkitID{}, errImportSecretStoreUnavailable
		}
		return id, nil
	}
	if h.pool == nil {
		return objectids.ToolkitID{}, errImportSecretStoreUnavailable
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return objectids.ToolkitID{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	id, err := insert(tx)
	if err != nil {
		return objectids.ToolkitID{}, err
	}
	if err := h.importSecretSealer.SealProjectHiddenSecrets(ctx, tx, project, mutations); err != nil {
		return objectids.ToolkitID{}, errImportSecretStoreUnavailable
	}
	return id, tx.Commit(ctx)
}
