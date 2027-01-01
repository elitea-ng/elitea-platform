package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// ChatDiscoverySwitchRepository reads and writes a project's Auto-discovery
// switch (ADR-0080): the `enabled` field of the project's `chat_discovery`
// configuration row in its tenant `configuration` table. A project with no
// row is on. Every write goes through the configuration mutation repository,
// so it carries the row lock, the revision, the actor and the lifecycle
// outbox event that a write through the configurations API carries.
type ChatDiscoverySwitchRepository struct {
	pool        *pgxpool.Pool
	mutations   *CurrentConfigurationMutationRepository
	suspensions SuspensionChecker
	toolkits    *chatdiscoveryapp.ToolkitRules
}

var (
	_ chatdiscoveryapp.ProjectStore   = (*ChatDiscoverySwitchRepository)(nil)
	_ chatdiscoveryapp.FindableSource = (*ChatDiscoverySwitchRepository)(nil)
)

// NewChatDiscoverySwitchRepository builds the repository.
func NewChatDiscoverySwitchRepository(pool *pgxpool.Pool) (*ChatDiscoverySwitchRepository, error) {
	if pool == nil {
		return nil, errors.New("chat discovery switch database is required")
	}
	// No master key: the chat_discovery type holds no secret, and the
	// secret-free mutation refuses any.
	mutations, err := NewCurrentConfigurationMutationRepository(pool, nil)
	if err != nil {
		return nil, err
	}
	return &ChatDiscoverySwitchRepository{pool: pool, mutations: mutations}, nil
}

// ProjectEnabled reads the switch. No row, or a row with no `enabled`, is on.
// A row whose data does not decode is an error, never a silent "on": a project
// that switched discovery off must not get it back through a malformed row.
func (r *ChatDiscoverySwitchRepository) ProjectEnabled(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return false, chatdiscoveryapp.ErrProjectNotFound
	}
	var raw []byte
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT data FROM %s.configuration WHERE type = $1 ORDER BY seq LIMIT 1`, schema),
		configurationapp.ChatDiscoveryConfigurationType).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if undefinedTable(err) {
		return false, chatdiscoveryapp.ErrProjectNotFound
	}
	if err != nil {
		return false, fmt.Errorf("chat discovery: read project switch: %w", err)
	}
	var setting struct {
		Enabled *bool `json:"enabled"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &setting); err != nil {
			return false, fmt.Errorf("chat discovery: decode project switch: %w", err)
		}
	}
	return setting.Enabled == nil || *setting.Enabled, nil
}

// WithSuspensionGate makes the probe leave out the agents that the kill switch
// stopped, as the list and the search do. A nil gate knows no stop.
func (r *ChatDiscoverySwitchRepository) WithSuspensionGate(gate SuspensionChecker) *ChatDiscoverySwitchRepository {
	if r != nil && gate != nil {
		r.suspensions = gate
	}
	return r
}

// WithToolkitRules makes the probe count toolkits in the mode that finds them.
func (r *ChatDiscoverySwitchRepository) WithToolkitRules(rules *chatdiscoveryapp.ToolkitRules) *ChatDiscoverySwitchRepository {
	if r != nil {
		r.toolkits = rules
	}
	return r
}

// ProjectHasFindable is true when Auto-discovery can find an agent, a pipeline
// or, in the mode that finds them, a toolkit in the project, by the rule of the
// list, the search and the launch (findableApplications, findableToolkits). It
// is a fact of the project and holds no right: it asks for no person, so it
// knows no folder restriction. It then errs to "there is something" for a person
// whose folders hide every item, and that person's list is empty. It never errs
// the other way.
//
// Skills do not count. A chat without Auto-discovery has them too: a plain model
// chat gets the project's skills through list_skills and load_skill.
func (r *ChatDiscoverySwitchRepository) ProjectHasFindable(ctx context.Context, projectID objectids.ProjectID, mode chatdiscovery.Mode) (bool, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return false, chatdiscoveryapp.ErrProjectNotFound
	}
	allStopped, stopped, err := stoppedApplications(ctx, r.suspensions, projectID)
	if err != nil {
		return false, err
	}
	query, args := findableApplications{schema: schema, projectID: projectID, allStopped: allStopped, stopped: stopped}.sql()
	var findable bool
	err = r.pool.QueryRow(ctx, "SELECT EXISTS ("+query+")", args...).Scan(&findable)
	if undefinedTable(err) {
		return false, chatdiscoveryapp.ErrProjectNotFound
	}
	if err != nil {
		return false, fmt.Errorf("chat discovery: look for something to find: %w", err)
	}
	if findable {
		return true, nil
	}
	toolkits, err := findToolkits(ctx, r.toolkits, schema, projectID, foldervisibility.Access{}, mode).list(ctx, pgxExecutor{queryer: r.pool})
	if err != nil {
		return false, fmt.Errorf("chat discovery: look for a toolkit to find: %w", err)
	}
	return len(toolkits) > 0, nil
}

// errChatDiscoverySwitchUnchanged ends a mutation that has nothing to write
// (on, on a project with no row); the transaction rolls back empty.
var errChatDiscoverySwitchUnchanged = errors.New("chat discovery: nothing to write")

// chatDiscoveryTitleAttempts bounds the retries of a first write whose
// generated title met an existing one.
const chatDiscoveryTitleAttempts = 3

// SetProjectEnabled writes the `enabled` field of the project's row. Without
// a row, off creates one and on changes nothing. The row is the one
// ProjectEnabled reads (the lowest seq of the type, never found by title).
//
// Every write is one configuration mutation under a transaction-scoped
// advisory lock that keeps two first writes from creating two rows. A new row
// gets a generated title, `chat_discovery_<12 hex>`, because elitea_title is
// UNIQUE across the table.
func (r *ChatDiscoverySwitchRepository) SetProjectEnabled(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, enabled bool) error {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return chatdiscoveryapp.ErrProjectNotFound
	}
	if !actorID.Valid() {
		return errors.New("chat discovery: the write needs the acting user")
	}
	for attempt := 1; ; attempt++ {
		err = r.mutations.WithinSecretFreeConfigurationMutation(ctx, projectID,
			func(store configurationapp.CurrentConfigurationMutationStore) error {
				return writeChatDiscoveryEnabled(ctx, store, schema, projectID, actorID, enabled)
			})
		switch {
		case err == nil, errors.Is(err, errChatDiscoverySwitchUnchanged):
			return nil
		case errors.Is(err, configurationapp.ErrCurrentConfigurationConflict) && attempt < chatDiscoveryTitleAttempts:
			continue
		case errors.Is(err, chatdiscoveryapp.ErrProjectNotFound):
			return err
		}
		// The mutation folds a missing project into "unavailable"; tell it
		// apart here.
		var exists bool
		if lookupErr := r.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".configuration").Scan(&exists); lookupErr == nil && !exists {
			return chatdiscoveryapp.ErrProjectNotFound
		}
		return fmt.Errorf("chat discovery: write project switch: %w", err)
	}
}

func writeChatDiscoveryEnabled(
	ctx context.Context,
	store configurationapp.CurrentConfigurationMutationStore,
	schema string,
	projectID objectids.ProjectID, actorID objectids.UserID,
	enabled bool,
) error {
	mutation, ok := store.(*currentConfigurationMutationStore)
	if !ok || mutation.tx == nil {
		return ErrCurrentConfigurationMutationUnavailable
	}
	if _, err := mutation.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "chat_discovery_setting:"+schema); err != nil {
		return fmt.Errorf("chat discovery: lock project switch: %w", err)
	}
	// The tenant search_path is installed: `configuration` is the project's.
	var id objectids.ConfigurationID
	err := mutation.tx.QueryRow(ctx, `SELECT id FROM configuration WHERE type = $1 ORDER BY seq LIMIT 1`,
		configurationapp.ChatDiscoveryConfigurationType).Scan(&id)
	if undefinedTable(err) {
		return chatdiscoveryapp.ErrProjectNotFound
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("chat discovery: find project switch: %w", err)
	}
	lifecycleID, uuidErr := uuid.NewRandom()
	if uuidErr != nil {
		return uuidErr
	}
	intent := configurationapp.CurrentConfigurationLifecycleIntent{ID: lifecycleID.String(), ActorID: actorID}

	if errors.Is(err, pgx.ErrNoRows) {
		if enabled {
			return errChatDiscoverySwitchUnchanged
		}
		rowUUID, uuidErr := uuid.NewRandom()
		if uuidErr != nil {
			return uuidErr
		}
		label := "Auto-discovery"
		author := actorID
		created, err := store.InsertConfiguration(ctx, configurationapp.CurrentConfigurationCreate{
			ID: objectids.ConfigurationID(rowUUID), ProjectID: projectID, Label: &label,
			EliteaTitle: configurationapp.ChatDiscoveryConfigurationType + "_" +
				strings.ReplaceAll(rowUUID.String(), "-", "")[:12],
			Type: configurationapp.ChatDiscoveryConfigurationType, Section: configurationapp.ChatDiscoverySection,
			Data: map[string]any{"enabled": enabled}, Meta: map[string]any{},
			Source: configurationapp.CurrentConfigurationSourceUser, AuthorID: &author,
		})
		if err != nil {
			return err
		}
		intent.Operation = configurationapp.CurrentConfigurationCreated
		intent.After = cloudExecutorLifecycleSnapshot(created)
	} else {
		existing, err := store.GetForMutation(ctx, id)
		if err != nil {
			return err
		}
		data := cloneCurrentObjectForPersistence(existing.Data)
		if data == nil {
			data = map[string]any{}
		}
		data["enabled"] = enabled
		updated, err := store.ReplaceConfiguration(ctx, configurationapp.CurrentConfigurationReplace{
			ProjectID: projectID, ConfigurationID: id, Label: existing.Label, EliteaTitle: existing.EliteaTitle,
			Data: data, Meta: existing.Meta, Shared: existing.Shared, StatusOK: existing.StatusOK,
			StatusLogs: existing.StatusLogs,
		})
		if err != nil {
			return err
		}
		intent.Operation = configurationapp.CurrentConfigurationUpdated
		intent.Before = cloudExecutorLifecycleSnapshot(existing)
		intent.After = cloudExecutorLifecycleSnapshot(updated)
	}
	if err := store.PutHiddenSecrets(ctx, nil); err != nil {
		return err
	}
	return store.AppendLifecycleIntent(ctx, intent)
}

// discoveryOffSQL is true for a meta column that holds the Auto-discovery
// switch off: the key is there and is neither null nor false, the same rule as
// discoveryoff.Off. A null meta (no version) is on.
func discoveryOffSQL(meta string) string {
	return "COALESCE((" + meta + " -> 'discovery_off') IS NOT NULL AND (" + meta +
		" -> 'discovery_off') NOT IN ('false'::jsonb, 'null'::jsonb), false)"
}
