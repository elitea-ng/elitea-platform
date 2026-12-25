package main

// `elitea-main plaintext-credentials` (#2964): find the stored rows that hold a
// credential in plain text, and move the ones the platform can move into the
// project vault.
//
// Usage:
//
//	elitea-main plaintext-credentials report [--project GUID] [--json]
//	elitea-main plaintext-credentials seal   [--project GUID] [--json] [--apply]
//
// It reads DATABASE_URL, and for `seal --apply` SECRETS_MASTER_KEY (or the
// vault key ring), from the environment, as the service does.
//
// WHAT IT READS. Every tenant project's configuration rows
// (p_N.configuration.data) and toolkit rows (p_N.elitea_tools.settings). A
// finding is one field path of one row, with one reason:
//
//   - secret_field_not_sealed: a field the type schema marks secret holds a
//     value that is not a {{secret.NAME}} reference. `seal` moves it.
//   - undeclared_credential: a field the schema does not declare holds a
//     credential-shaped value (internal/credentialshape). Nothing moves it:
//     the platform cannot tell what the field is for. Move the value to a
//     secret field and delete the field by hand.
//   - unknown_type: the row's type is not in this release's catalogue, so
//     its secret fields are unknown; only undeclared_credential is judged.
//
// The output names the project, the table, the row id, the type, the field
// path and the reason. It NEVER prints a value.
//
// WHAT `seal` WRITES. Without --apply it writes nothing and prints what it
// would seal (action `would_seal`). With --apply it seals the
// secret_field_not_sealed fields of each row in ONE transaction per row: the
// row is read again FOR UPDATE, its secret fields are replaced with
// {{secret.NAME}} references, and the values go into the project vault (the
// same SealCurrentConfigurationSecrets + SealProjectHiddenSecrets path the
// write routes use). The row and its vault entries commit together or not at
// all. A field that already holds a reference is skipped, so a second run,
// or a run after an interruption, seals nothing twice: it is idempotent and
// resumable. Toolkit secret fields are sealed only for the built-in types,
// whose secret fields the claim-time resolver reads back from the vault.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
)

const (
	plaintextCredentialsCommand = "plaintext-credentials"
	plaintextReportSubcommand   = "report"
	plaintextSealSubcommand     = "seal"
	plaintextRunTimeout         = 30 * time.Minute

	plaintextTableConfiguration = "configuration"
	plaintextTableToolkit       = "elitea_tools"

	reasonSecretNotSealed      = "secret_field_not_sealed"
	reasonUndeclaredCredential = "undeclared_credential"
	reasonUnknownType          = "unknown_type"
	// reasonDeclaredNotSecret is a field the type declares but does not mark
	// secret, holding a credential-shaped value under a credential-shaped
	// key. It is not sealed: the run reads it as a value, not from the vault.
	reasonDeclaredNotSecret = "declared_credential_not_secret"
	reasonRowUnreadable     = "row_unreadable"

	actionReported  = "reported"
	actionWouldSeal = "would_seal"
	actionSealed    = "sealed"
	actionManual    = "manual"
)

// plaintextFinding is one field of one row. It carries no value.
type plaintextFinding struct {
	ProjectID objectids.ProjectID `json:"project_id"`
	Table     string              `json:"table"`
	RowID     plaintextRowID      `json:"row_id"`
	Type      string              `json:"type"`
	Field     string              `json:"field"`
	Reason    string              `json:"reason"`
	Action    string              `json:"action"`
}

// plaintextSchemas answers which fields of a type are declared and which of
// them are secret. found=false is a type this release does not describe.
type plaintextSchemas interface {
	configurationProperties(configType string) (map[string]any, bool)
	toolkitProperties(toolkitType string) (map[string]any, bool)
}

// pinnedPlaintextSchemas reads the schemas this binary pins: the
// configuration catalogue and the built-in toolkit snapshot.
type pinnedPlaintextSchemas struct {
	configurations *configurationapp.CurrentAvailableCatalog
	toolkits       *runtimecomposition.CurrentToolkitSchemaSnapshot
}

func loadPinnedPlaintextSchemas() (pinnedPlaintextSchemas, error) {
	configurations, err := configurationapp.LoadPinnedCurrentAvailableCatalog()
	if err != nil {
		return pinnedPlaintextSchemas{}, fmt.Errorf("load the configuration catalogue: %w", err)
	}
	toolkits, err := runtimecomposition.LoadPinnedCurrentToolkitSchemaSnapshot()
	if err != nil {
		return pinnedPlaintextSchemas{}, fmt.Errorf("load the toolkit schema snapshot: %w", err)
	}
	return pinnedPlaintextSchemas{configurations: configurations, toolkits: toolkits}, nil
}

func (s pinnedPlaintextSchemas) configurationProperties(configType string) (map[string]any, bool) {
	if configType == "" {
		return nil, false
	}
	dataSchema, ok := s.configurations.DataSchemaByType(configType)
	if !ok {
		return nil, false
	}
	properties, ok := dataSchema["properties"].(map[string]any)
	return properties, ok && len(properties) > 0
}

func (s pinnedPlaintextSchemas) toolkitProperties(toolkitType string) (map[string]any, bool) {
	properties, found, err := s.toolkits.BuiltInToolkitProperties(toolkitType)
	if err == nil && !found && runtimecomposition.IsMCPToolkitType(toolkitType) {
		// A pre-built MCP server is described by its catalogue row, which this
		// binary does not pin; its own client_secret is still a secret the
		// claim-time resolver reads from the vault (#4043).
		properties, found = runtimecomposition.MCPSecretSettingsProperties(), true
	}
	if err != nil || !found {
		return nil, false
	}
	if runtimecomposition.IsMCPToolkitType(toolkitType) {
		// The headers of every MCP type are the save's to seal
		// (sealingProperties), not an undeclared field (#4088).
		properties = maps.Clone(properties)
		if _, declared := properties[mcpregistry.HeadersSetting]; !declared {
			properties[mcpregistry.HeadersSetting] = map[string]any{"type": "object"}
		}
	}
	return properties, true
}

// sealingProperties is the schema SealCurrentConfigurationSecrets reads for
// one row: a configuration's own data schema (password-format fields), or a
// toolkit's `secret: true` fields as password fields and every other declared
// field as opaque. An MCP toolkit's typed header values are password fields
// too (#4088): the rule a save applies (toolkits.withMCPHeadersSealed), so a
// row this pass moves is the row a save would have stored.
func sealingProperties(table, rowType string, properties, data map[string]any) map[string]any {
	if table == plaintextTableConfiguration {
		return properties
	}
	sealing := make(map[string]any, len(properties))
	for name, raw := range properties {
		property, _ := raw.(map[string]any)
		if secret, _ := property["secret"].(bool); secret {
			sealing[name] = map[string]any{"format": "password"}
			continue
		}
		sealing[name] = map[string]any{}
	}
	if runtimecomposition.IsMCPToolkitType(rowType) {
		if headers, ok := mcpregistry.HeaderSealingSchema(data); ok {
			sealing[mcpregistry.HeadersSetting] = headers
		}
	}
	return sealing
}

// classifyPlaintextRow lists the findings of one decoded row. It is pure:
// the report and the seal both use it, and the tests drive it directly.
func classifyPlaintextRow(project objectids.ProjectID, table string, rowID plaintextRowID, rowType string, data map[string]any, schemas plaintextSchemas) []plaintextFinding {
	finding := func(field, reason, action string) plaintextFinding {
		return plaintextFinding{ProjectID: project, Table: table, RowID: rowID, Type: rowType,
			Field: field, Reason: reason, Action: action}
	}
	var properties map[string]any
	var known bool
	if table == plaintextTableConfiguration {
		properties, known = schemas.configurationProperties(rowType)
	} else {
		properties, known = schemas.toolkitProperties(rowType)
	}
	var findings []plaintextFinding
	if known {
		// The secret fields that still hold plaintext: exactly the mutations
		// the seal would make, found by the sealer itself so the two never
		// disagree.
		_, mutations, err := configurationapp.SealCurrentConfigurationSecrets(
			context.Background(), data, sealingProperties(table, rowType, properties, data), rowType, dryPlaintextSecretIDs())
		if err != nil {
			findings = append(findings, finding("", reasonRowUnreadable, actionManual))
		}
		for _, mutation := range mutations {
			findings = append(findings, finding(mutation.Field, reasonSecretNotSealed, actionReported))
		}
	}
	// The exact field paths a seal moves: a secret field itself, or one MCP
	// header (`headers.Authorization`). A declared field is scanned for the
	// rest: a credential in it that the seal does not move (a sibling leaf,
	// a header that mixes a typed token with a reference) is still reported.
	sealable := map[string]bool{}
	for _, f := range findings {
		sealable[f.Field] = true
	}
	for _, key := range slices.Sorted(maps.Keys(data)) {
		if _, declared := properties[key]; declared && known {
			if !sealable[key] {
				for _, path := range credentialshape.Finds("", map[string]any{key: data[key]}) {
					if !sealable[path] {
						findings = append(findings, finding(path, reasonDeclaredNotSecret, actionManual))
					}
				}
			}
			continue
		}
		for _, path := range credentialshape.Finds("", map[string]any{key: data[key]}) {
			reason := reasonUndeclaredCredential
			if !known {
				reason = reasonUnknownType
			}
			findings = append(findings, finding(path, reason, actionManual))
		}
	}
	return findings
}

// dryPlaintextSecretIDs yields the identifiers the report's dry
// classification uses: distinct per call (the sealer refuses a duplicate),
// never stored. A real seal generates fresh names (newPlaintextSecretID).
func dryPlaintextSecretIDs() configurationapp.CurrentSecretIDGenerator {
	next := 0
	return func() (string, error) {
		next++
		return fmt.Sprintf("%032x", next), nil
	}
}

// plaintextSealer writes one row's sealed form and its vault entries in the
// caller's transaction.
type plaintextSealer interface {
	SealProjectHiddenSecrets(context.Context, pgx.Tx, objectids.ProjectID, []configurationapp.HiddenSecretMutation) error
}

type plaintextRun struct {
	pool    *pgxpool.Pool
	schemas plaintextSchemas
	project objectids.ProjectID
	seal    bool
	apply   bool
	// section, when set, limits the configuration table to the rows of that
	// section (the start-up seal and the posture check read ai_credentials
	// only). The toolkit table is then not read at all.
	section string
	// mcpToolkits, when set, limits the pass to the toolkit rows of the MCP
	// family (the start-up move of their client secrets, #4043). The
	// configuration table is then not read at all.
	mcpToolkits bool
	sealer      plaintextSealer
	newID       configurationapp.CurrentSecretIDGenerator
}

func runPlaintextCredentials(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	usage := "usage: elitea-main plaintext-credentials report|seal [--project GUID] [--json] [--apply]"
	if len(args) == 0 || (args[0] != plaintextReportSubcommand && args[0] != plaintextSealSubcommand) {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	sub := args[0]
	flags := flag.NewFlagSet(plaintextCredentialsCommand+" "+sub, flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := flags.String("project", "", "the GUID of one tenant project (default: every project)")
	asJSON := flags.Bool("json", false, "print one JSON object per finding per line")
	apply := flags.Bool("apply", false, "seal: write the sealed rows and the vault entries (default: dry run)")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return 2
	}
	var projectID objectids.ProjectID
	if text := strings.TrimSpace(*project); text != "" {
		var ok bool
		if projectID, ok = objectids.Param[objectids.ProjectID](text); !ok {
			_, _ = fmt.Fprintln(stderr, "--project must be the GUID of a project")
			return 2
		}
	}
	if *apply && sub != plaintextSealSubcommand {
		_, _ = fmt.Fprintln(stderr, "--apply applies to seal only")
		return 2
	}
	dsn, _ := lookup("DATABASE_URL")
	if strings.TrimSpace(dsn) == "" {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is required")
		return 2
	}
	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, plaintextRunTimeout)
	defer cancel()
	pool, err := connectMigratePool(ctx, dsn)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "connect to the platform database (DATABASE_URL) failed")
		return 1
	}
	defer pool.Close()
	run := &plaintextRun{pool: pool, schemas: schemas, project: projectID,
		seal: sub == plaintextSealSubcommand, apply: *apply, newID: newPlaintextSecretID}
	if run.apply {
		sealer, err := plaintextSealerFromEnv(lookup, pool)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		run.sealer = sealer
	}
	findings, err := run.run(ctx)
	printPlaintextFindings(stdout, findings, *asJSON)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "plaintext-credentials stopped:", err)
		return 1
	}
	return 0
}

// plaintextSealerFromEnv builds the project vault writer the service uses,
// with the same master key rule.
func plaintextSealerFromEnv(lookup func(string) (string, bool), pool *pgxpool.Pool, opts ...repos.CurrentSecretVaultOption) (plaintextSealer, error) {
	ring, err := vaultRingFromEnv(lookup)
	if err != nil {
		return nil, err
	}
	if ring == nil {
		getenv := func(name string) string { value, _ := lookup(name); return value }
		if _, err := requireVaultMasterKey(getenv); err != nil {
			return nil, fmt.Errorf("opening the project vault: %w", err)
		}
	}
	return repos.NewCurrentSecretVaultRepository(pool, ring, opts...)
}

// newPlaintextSecretID returns one hidden-secret name: 32 lowercase
// hexadecimal characters, the shape the write routes generate.
func newPlaintextSecretID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (r *plaintextRun) projects(ctx context.Context) ([]objectids.ProjectID, error) {
	if r.project.Valid() {
		return []objectids.ProjectID{r.project}, nil
	}
	// The order is only a stable walk through the projects, nobody reads it.
	rows, err := r.pool.Query(ctx, `SELECT id FROM centry.project ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[objectids.ProjectID])
}

func (r *plaintextRun) run(ctx context.Context) ([]plaintextFinding, error) {
	projects, err := r.projects(ctx)
	if err != nil {
		return nil, err
	}
	// A project or row that fails is recorded and skipped, never the end of
	// the pass: one poisoned row must not keep every later project from
	// being sealed or counted. The errors come back joined, after the rest.
	var all []plaintextFinding
	var failures []error
	for _, project := range projects {
		for _, table := range []string{plaintextTableConfiguration, plaintextTableToolkit} {
			if r.section != "" && table != plaintextTableConfiguration {
				continue
			}
			if r.mcpToolkits && table != plaintextTableToolkit {
				continue
			}
			findings, err := r.table(ctx, project, table)
			all = append(all, findings...)
			if err != nil {
				failures = append(failures, fmt.Errorf("project %s %s: %w", project, table, err))
			}
			if ctx.Err() != nil {
				return all, errors.Join(failures...)
			}
		}
	}
	return all, errors.Join(failures...)
}

type plaintextRow struct {
	id      plaintextRowID
	rowType string
	data    map[string]any
	ok      bool
}

func (r *plaintextRun) tableExists(ctx context.Context, project objectids.ProjectID, table string) (bool, error) {
	name, err := tenantschema.Name(project.String())
	if err != nil {
		return false, nil
	}
	var found bool
	err = r.pool.QueryRow(ctx, `SELECT to_regclass(quote_ident($1) || '.' || $2) IS NOT NULL`, name, table).Scan(&found)
	return found, err
}

// plaintextRowID is the id of a row as text: a number for a configuration
// (the id of that table stays a number), a GUID for a toolkit. In JSON a
// configuration id stays a number and a toolkit id is a string.
type plaintextRowID string

func (id plaintextRowID) MarshalJSON() ([]byte, error) {
	if _, err := strconv.ParseInt(string(id), 10, 64); err == nil {
		return []byte(id), nil
	}
	return json.Marshal(string(id))
}

// plaintextIDType is the PostgreSQL type of the id column of a table.
func plaintextIDType(table string) string {
	if table == plaintextTableToolkit {
		return "uuid"
	}
	return "bigint"
}

// column is the JSON column of each table.
func plaintextColumn(table string) string {
	if table == plaintextTableConfiguration {
		return "data"
	}
	return "settings"
}

func decodePlaintextObject(raw string) (map[string]any, bool) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if decoder.Decode(&object) != nil || object == nil {
		return nil, false
	}
	return object, true
}

func (r *plaintextRun) table(ctx context.Context, project objectids.ProjectID, table string) ([]plaintextFinding, error) {
	if ok, err := r.tableExists(ctx, project, table); err != nil || !ok {
		return nil, err
	}
	schema, err := tenantschema.Quote(project.String())
	if err != nil {
		return nil, err
	}
	where, args := "", []any{}
	if r.section != "" {
		where, args = " WHERE section = $1", []any{r.section}
	}
	if r.mcpToolkits {
		// runtimecomposition.IsMCPToolkitType, in SQL: `mcp` or an `mcp_` prefix.
		where = ` WHERE type = 'mcp' OR type LIKE 'mcp\_%'`
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(
		`SELECT id::text, COALESCE(type, ''), COALESCE(%s::text, 'null') FROM %s.%s%s ORDER BY id`,
		plaintextColumn(table), schema, table, where), args...)
	if err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	var read []plaintextRow
	for rows.Next() {
		var (
			row plaintextRow
			raw string
		)
		if err := rows.Scan(&row.id, &row.rowType, &raw); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read rows: %w", err)
		}
		row.data, row.ok = decodePlaintextObject(raw)
		read = append(read, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	var findings []plaintextFinding
	var failures []error
	for _, row := range read {
		if !row.ok {
			continue
		}
		rowFindings := classifyPlaintextRow(project, table, row.id, row.rowType, row.data, r.schemas)
		if r.seal && hasReason(rowFindings, reasonSecretNotSealed) {
			if !r.apply {
				markSealable(rowFindings, actionWouldSeal)
			} else {
				sealed, err := r.sealRow(ctx, project, schema, table, row.id)
				if err != nil {
					failures = append(failures, fmt.Errorf("row %s: %w", row.id, err))
					if ctx.Err() != nil {
						return append(findings, rowFindings...), errors.Join(failures...)
					}
				} else if sealed {
					markSealable(rowFindings, actionSealed)
				}
			}
		}
		findings = append(findings, rowFindings...)
	}
	return findings, errors.Join(failures...)
}

func hasReason(findings []plaintextFinding, reason string) bool {
	return slices.ContainsFunc(findings, func(f plaintextFinding) bool { return f.Reason == reason })
}

func markSealable(findings []plaintextFinding, action string) {
	for index := range findings {
		if findings[index].Reason == reasonSecretNotSealed {
			findings[index].Action = action
		}
	}
}

// errPlaintextSealerMissing is a seal --apply without a vault writer.
var errPlaintextSealerMissing = errors.New("no project vault writer is configured")

// sealRow seals one row in its own transaction. It reads the row again FOR
// UPDATE, so a concurrent edit is never overwritten, and it seals what it
// reads then: a field sealed since the scan is a reference and is skipped.
// false means the row needed nothing any more.
func (r *plaintextRun) sealRow(ctx context.Context, project objectids.ProjectID, schema, table string, rowID plaintextRowID) (bool, error) {
	if r.sealer == nil {
		return false, errPlaintextSealerMissing
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	column := plaintextColumn(table)
	var (
		rowType string
		raw     string
	)
	err = tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(type, ''), COALESCE(%s::text, 'null') FROM %s.%s WHERE id = $1::%s FOR UPDATE`,
		column, schema, table, plaintextIDType(table)), string(rowID)).Scan(&rowType, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	data, ok := decodePlaintextObject(raw)
	if !ok {
		return false, nil
	}
	sealed, mutations, err := sealPlaintextRow(table, rowType, data, r.schemas, r.newID)
	if err != nil || len(mutations) == 0 {
		return false, err
	}
	encoded, err := json.Marshal(sealed)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.%s SET %s = $1::jsonb WHERE id = $2::%s`, schema, table, column, plaintextIDType(table)),
		string(encoded), string(rowID)); err != nil {
		return false, err
	}
	if err := r.sealer.SealProjectHiddenSecrets(ctx, tx, project, mutations); err != nil {
		return false, fmt.Errorf("write the project vault: %w", err)
	}
	return true, tx.Commit(ctx)
}

// sealPlaintextRow is the pure half of sealRow: the row's sealed form and its
// vault entries. A row of a type this release does not describe seals
// nothing.
func sealPlaintextRow(table, rowType string, data map[string]any, schemas plaintextSchemas, newID configurationapp.CurrentSecretIDGenerator) (map[string]any, []configurationapp.HiddenSecretMutation, error) {
	var properties map[string]any
	var known bool
	if table == plaintextTableConfiguration {
		properties, known = schemas.configurationProperties(rowType)
	} else {
		properties, known = schemas.toolkitProperties(rowType)
	}
	if !known {
		return data, nil, nil
	}
	return configurationapp.SealCurrentConfigurationSecrets(
		context.Background(), data, sealingProperties(table, rowType, properties, data), rowType, newID)
}

func printPlaintextFindings(w io.Writer, findings []plaintextFinding, asJSON bool) {
	if asJSON {
		encoder := json.NewEncoder(w)
		for _, finding := range findings {
			_ = encoder.Encode(finding)
		}
		return
	}
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "PROJECT\tTABLE\tROW\tTYPE\tFIELD\tREASON\tACTION")
	for _, f := range findings {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			f.ProjectID, f.Table, f.RowID, dash(f.Type), dash(f.Field), f.Reason, f.Action)
	}
	_ = table.Flush()
	_, _ = fmt.Fprintf(w, "%d finding(s)\n", len(findings))
}
