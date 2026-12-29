package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

const dbConfigurationPermission = "configurations.configuration.details"

// DBActionUnsecreter resolves {{secret.NAME}} placeholders of one frozen SQL
// configuration from the project vault (storage.CurrentVaultUnsecreter).
type DBActionUnsecreter interface {
	Unsecret(ctx context.Context, projectID objectids.ProjectID, data map[string]any) (map[string]any, error)
}

// DBActionCredentials resolves DB action rules at start time into frozen
// sealed configuration references (ready for CurrentConfigurationsMaterializer)
// and provides the claim-time SQL credential materialization helper for 5e-3.
type DBActionCredentials struct {
	store      sharedStore
	unsecreter DBActionUnsecreter
}

func NewDBActionCredentials(pool *pgxpool.Pool, unsecreter DBActionUnsecreter) (*DBActionCredentials, error) {
	store, err := newPostgresSharedStore(pool)
	if err != nil {
		return nil, dbaction.ErrUnavailable
	}
	return &DBActionCredentials{store: store, unsecreter: unsecreter}, nil
}

// LoadFrozenRule resolves one enabled project DB action rule and its sealed
// `sql` configuration reference in a single RepeatableRead read-only
// transaction (atomic MVCC snapshot across rule, RBAC, and configuration),
// enforcing:
//   - rule belongs to projectID, passes Validate, and is enabled;
//   - executing actor holds configurations.configuration.details in projectID;
//   - referenced configuration has type='sql' and belongs to projectID;
//   - password is a sealed vault secret reference (never raw plaintext);
//   - private configurations are admitted only when owned by both the executing
//     actor and the rule's last writer.
//
// The returned SQLConfiguration keeps vault secrets sealed and carries
// CurrentFrozenConfigurationMarker so CurrentConfigurationsMaterializer
// unsecrets strictly the password at Worker claim time.
func (c *DBActionCredentials) LoadFrozenRule(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	ruleName string,
) (dbaction.FrozenRule, error) {
	if ctx == nil {
		return dbaction.FrozenRule{}, dbaction.ErrPolicyDenied
	}
	if err := ctx.Err(); err != nil {
		return dbaction.FrozenRule{}, err
	}
	if !projectID.Valid() || !actorID.Valid() || !dbaction.ValidRuleName(ruleName) {
		return dbaction.FrozenRule{}, dbaction.ErrPolicyDenied
	}
	var frozen dbaction.FrozenRule
	err := c.store.WithinTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx sqlExecutor) error {
		rule, err := readDBActionRule(ctx, tx, projectID, ruleName, false)
		if err != nil {
			if isContextErr(ctx, err) {
				return contextErr(ctx, err)
			}
			if errors.Is(err, ErrDBActionRuleNotFound) || errors.Is(err, ErrDBActionRuleStoredInvalid) {
				return dbaction.ErrPolicyDenied
			}
			return dbaction.ErrUnavailable
		}
		if !rule.Enabled {
			return dbaction.ErrPolicyDenied
		}
		sealedConfig, err := sqlConfigurationFreeze(ctx, tx, projectID, actorID, rule.UpdatedBy, rule.ConfigurationID, rule.Dialect)
		if err != nil {
			return err
		}
		frozen = dbaction.FrozenRule{
			Name:             rule.Name,
			RuleID:           rule.ID,
			Revision:         rule.Revision,
			Dialect:          rule.Dialect,
			DatabaseName:     rule.DatabaseName,
			Mode:             rule.Mode,
			MarkerTable:      rule.MarkerTable,
			ConfigurationID:  rule.ConfigurationID,
			SQLConfiguration: sealedConfig,
			PolicyDigest:     rule.PolicyDigest(),
		}
		return nil
	})
	if err != nil {
		if isContextErr(ctx, err) {
			return dbaction.FrozenRule{}, contextErr(ctx, err)
		}
		return dbaction.FrozenRule{}, err
	}
	return frozen, nil
}

// MaterializeSQLCredential unsecrets strictly the sealed `password` reference
// of a frozen `sql` configuration map for a claimed Worker, enforces a strict
// flat key allowlist, validates all target/credential bounds, and returns a
// redacted-by-type MaterializedSQLCredential.
func (c *DBActionCredentials) MaterializeSQLCredential(
	ctx context.Context,
	projectID objectids.ProjectID,
	dialect string,
	frozenConfig map[string]any,
) (dbaction.MaterializedSQLCredential, error) {
	if ctx == nil {
		return dbaction.MaterializedSQLCredential{}, dbaction.ErrPolicyDenied
	}
	if err := ctx.Err(); err != nil {
		return dbaction.MaterializedSQLCredential{}, err
	}
	if c.unsecreter == nil || !projectID.Valid() || frozenConfig == nil {
		return dbaction.MaterializedSQLCredential{}, dbaction.ErrPolicyDenied
	}
	if !validFlatFrozenSQLConfig(frozenConfig) {
		return dbaction.MaterializedSQLCredential{}, dbaction.ErrPolicyDenied
	}
	marked, _ := frozenConfig[configurationapp.CurrentFrozenConfigurationMarker].(bool)
	configType, _ := frozenConfig["configuration_type"].(string)
	configUUID, _ := frozenConfig["configuration_uuid"].(string)
	if !marked || configType != "sql" || !validFrozenUUID(configUUID) {
		return dbaction.MaterializedSQLCredential{}, dbaction.ErrPolicyDenied
	}
	ownerProjectID, ok := frozenProjectID(frozenConfig["configuration_project_id"])
	if !ok || ownerProjectID != projectID {
		return dbaction.MaterializedSQLCredential{}, dbaction.ErrPolicyDenied
	}
	sealedReference, ok := frozenConfig["password"].(string)
	if !ok || !configurationapp.IsCurrentSecretReference(sealedReference) || len(sealedReference) > dbaction.MaxSQLPasswordBytes {
		return dbaction.MaterializedSQLCredential{}, dbaction.ErrPolicyDenied
	}
	// Unsecret strictly the sealed password field; never pass host, username,
	// or nested structures through vault expansion.
	unsecretedPasswordMap, err := c.unsecreter.Unsecret(secrethosts.ForSettings(ctx, "sql", frozenConfig), ownerProjectID, map[string]any{"password": sealedReference})
	if err != nil {
		if isContextErr(ctx, err) {
			return dbaction.MaterializedSQLCredential{}, contextErr(ctx, err)
		}
		if secrethosts.LogRefusal(ctx, "sql action", err) {
			refusal, _ := secrethosts.AsRefusal(err)
			return dbaction.MaterializedSQLCredential{}, fmt.Errorf("%w: %s", dbaction.ErrPolicyDenied, refusal.Error())
		}
		if errors.Is(err, configurationapp.ErrInvalidCurrentExpansion) ||
			errors.Is(err, configurationapp.ErrCurrentExpansionNotFound) ||
			errors.Is(err, configurationapp.ErrCurrentExpansionRecursion) ||
			errors.Is(err, configurationapp.ErrCurrentExpansionForbidden) ||
			strings.Contains(err.Error(), "secret expansion rejected") {
			return dbaction.MaterializedSQLCredential{}, dbaction.ErrPolicyDenied
		}
		return dbaction.MaterializedSQLCredential{}, dbaction.ErrUnavailable
	}
	materialized := make(map[string]any, len(frozenConfig))
	for k, v := range frozenConfig {
		if k == configurationapp.CurrentFrozenConfigurationMarker {
			continue
		}
		materialized[k] = v
	}
	materialized["password"] = unsecretedPasswordMap["password"]
	return dbaction.ParseMaterializedSQLCredential(dialect, materialized)
}

func sqlConfigurationFreeze(
	ctx context.Context,
	tx sqlExecutor,
	projectID objectids.ProjectID, actorID, ruleUpdatedBy objectids.UserID,
	configurationID objectids.ConfigurationID,
	dialect string,
) (map[string]any, error) {
	executor, ok := tx.(pgxExecutor)
	if !ok || !projectID.Valid() || !actorID.Valid() || !configurationID.Valid() {
		return nil, dbaction.ErrPolicyDenied
	}
	result, err := legacyrbac.NewTransactionResolver(executor.queryer).ResolvePermissions(
		ctx,
		auth.User{UserID: actorID.String()},
		auth.PermissionModeDefault,
		projectID.String(),
	)
	if isContextErr(ctx, err) {
		return nil, contextErr(ctx, err)
	}
	if errors.Is(err, auth.ErrPermissionDenied) {
		return nil, dbaction.ErrPolicyDenied
	}
	if err != nil {
		return nil, dbaction.ErrUnavailable
	}
	permitted := false
	for _, granted := range result.Permissions {
		if granted == dbConfigurationPermission {
			permitted = true
			break
		}
	}
	if result.UserID != actorID || !permitted {
		return nil, dbaction.ErrPolicyDenied
	}

	table := tenantschema.QuoteOrInvalid(projectID.String()) + ".configuration"
	var (
		kind   string
		data   string
		shared bool
		author *objectids.UserID
	)
	err = tx.QueryRow(ctx, `SELECT type, data::text, shared, author_id FROM `+table+` WHERE id = $1 AND project_id = $2`,
		configurationID, projectID).Scan(&kind, &data, &shared, &author)
	if isContextErr(ctx, err) {
		return nil, contextErr(ctx, err)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, dbaction.ErrPolicyDenied
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "3F000" || pgErr.Code == "42P01") {
			return nil, dbaction.ErrPolicyDenied
		}
		return nil, dbaction.ErrUnavailable
	}
	privateAllowed := author != nil && *author == actorID && ruleUpdatedBy.Valid() && *author == ruleUpdatedBy
	if kind != "sql" || (!shared && author != nil && !privateAllowed) || len(data) > maxDBConfigurationData {
		return nil, dbaction.ErrPolicyDenied
	}
	parsed, err := decodeSQLConfigurationJSON([]byte(data))
	if err != nil {
		return nil, dbaction.ErrPolicyDenied
	}
	host, port, err := dbaction.ParseSQLTarget(dialect, parsed)
	if err != nil {
		return nil, dbaction.ErrPolicyDenied
	}
	username, _ := parsed["username"].(string)
	password, passwordOK := parsed["password"].(string)
	// Require a sealed vault secret reference so legacy plaintext passwords
	// can never be copied into durable start-time execution snapshots.
	if !passwordOK || !configurationapp.IsCurrentSecretReference(password) || len(password) > dbaction.MaxSQLPasswordBytes || strings.ContainsRune(password, '\x00') {
		return nil, dbaction.ErrPolicyDenied
	}
	return map[string]any{
		configurationapp.CurrentFrozenConfigurationMarker: true,
		"configuration_uuid":                              configurationID.String(),
		"configuration_project_id":                        projectID.String(),
		"configuration_type":                              "sql",
		"host":                                            host,
		"port":                                            int(port),
		"username":                                        username,
		"password":                                        password,
	}, nil
}

func validFlatFrozenSQLConfig(cfg map[string]any) bool {
	if len(cfg) == 0 || len(cfg) > 9 {
		return false
	}
	for k, v := range cfg {
		switch k {
		case configurationapp.CurrentFrozenConfigurationMarker,
			"configuration_uuid", "configuration_project_id", "configuration_type",
			"host", "port", "username", "password", "dialect":
		default:
			return false
		}
		switch v.(type) {
		case nil, bool, string, int, int32, int64, float64, json.Number:
		default:
			return false
		}
	}
	return true
}

func validFrozenUUID(uuid string) bool {
	if uuid == "" || len(uuid) > configurationapp.MaxCurrentToolkitSettingsIdentifier {
		return false
	}
	for _, r := range uuid {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// frozenProjectID reads the owner project of a frozen configuration: the
// canonical GUID text a snapshot stores (or the id itself, in memory). A
// number, upper case and the nil GUID are not a project.
func frozenProjectID(raw any) (objectids.ProjectID, bool) {
	switch v := raw.(type) {
	case objectids.ProjectID:
		return v, v.Valid()
	case string:
		return objectids.Param[objectids.ProjectID](v)
	default:
		return objectids.ProjectID{}, false
	}
}

func isContextErr(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func contextErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
