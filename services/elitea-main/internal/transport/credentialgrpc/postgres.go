package credentialgrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Querier is the part of a pgx pool the reader uses.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// PostgresRows reads the rows from Main's database. It is read-only.
type PostgresRows struct{ db Querier }

// NewPostgresRows builds the reader. A nil querier is an error.
func NewPostgresRows(db Querier) (*PostgresRows, error) {
	if isNil(db) {
		return nil, errors.New("provider credential rows need a database")
	}
	return &PostgresRows{db: db}, nil
}

// credentialRowSQL reads one ai_credentials row by the gateway's own id
// expression. %s is the quoted schema.
const credentialRowSQL = `SELECT COALESCE(uuid::text, id::text), COALESCE(elitea_title, ''), shared, data
	FROM %s.configuration
	WHERE section = 'ai_credentials' AND status_ok = true AND COALESCE(uuid::text, id::text) = $1`

// CredentialRow implements RowReader.
func (p *PostgresRows) CredentialRow(ctx context.Context, owner int64, configurationID string) (CredentialRow, error) {
	schema, err := tenantschema.QuoteInt(owner)
	if err != nil {
		return CredentialRow{}, ErrRowNotFound
	}
	var row CredentialRow
	err = p.db.QueryRow(ctx, fmt.Sprintf(credentialRowSQL, schema), configurationID).
		Scan(&row.ConfigurationID, &row.Title, &row.Shared, &row.Data)
	if errors.Is(err, pgx.ErrNoRows) || missingSchema(err) {
		return CredentialRow{}, ErrRowNotFound
	}
	if err != nil {
		return CredentialRow{}, fmt.Errorf("read credential row: %w", err)
	}
	return row, nil
}

// publishedModelsSQL reads the data of every published model row of one
// schema, over the sections the gateway can dispatch (the gateway's
// addressableModelSections). %s is the quoted schema.
const publishedModelsSQL = `SELECT data
	FROM %s.configuration
	WHERE status_ok = true AND shared = true AND (section, type) IN (
		('llm', 'llm_model'), ('embedding', 'embedding_model'),
		('image_generation', 'image_generation_model'), ('asr', 'asr_model'), ('tts', 'tts_model'))`

// PublishedModelLinks implements RowReader: a published model of the public
// project, granted to caller, whose data.ai_credentials link is not private
// and names row (by configuration_uuid with the public project as
// configuration_project_id, or by title).
func (p *PostgresRows) PublishedModelLinks(ctx context.Context, public, caller int64, row CredentialRow) (bool, error) {
	schema, err := tenantschema.QuoteInt(public)
	if err != nil || caller <= 0 || caller > math.MaxInt32 {
		return false, nil
	}
	rows, err := p.db.Query(ctx, fmt.Sprintf(publishedModelsSQL, schema))
	if missingSchema(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read published models: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return false, fmt.Errorf("scan published model: %w", err)
		}
		if modelLinks(data, public, int32(caller), row) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("iterate published models: %w", err)
	}
	return false, nil
}

// modelLink is a model row's data.ai_credentials, in the shapes the gateway
// reads (modelCredentialRef).
type modelLink struct {
	EliteaTitle            string      `json:"elitea_title"`
	AlitaTitle             string      `json:"alita_title"`
	Private                bool        `json:"private"`
	ConfigurationType      string      `json:"configuration_type"`
	ConfigurationUUID      string      `json:"configuration_uuid"`
	ConfigurationProjectID json.Number `json:"configuration_project_id"`
}

func modelLinks(data []byte, public int64, caller int32, row CredentialRow) bool {
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return false
	}
	if !configurations.ReadModelGrant(decoded).Allows(caller) {
		return false
	}
	var model struct {
		Link *modelLink `json:"ai_credentials"`
	}
	if err := json.Unmarshal(data, &model); err != nil || model.Link == nil || model.Link.Private {
		return false
	}
	link := model.Link
	if link.ConfigurationType != "" && link.ConfigurationUUID != "" {
		// The expanded shape names the row by uuid and owner.
		return link.ConfigurationUUID == row.ConfigurationID &&
			link.ConfigurationProjectID.String() == strconv.FormatInt(public, 10)
	}
	title := link.EliteaTitle
	if title == "" {
		title = link.AlitaTitle
	}
	return title != "" && title == row.Title
}

// guardrailRowSQL reads one enabled guardrail row.
const guardrailRowSQL = `SELECT data FROM gateway.governance_config
	WHERE id = $1::uuid AND type = 'guardrail' AND enabled = true`

// GuardrailRow implements RowReader.
func (p *PostgresRows) GuardrailRow(ctx context.Context, guardrailID string) ([]byte, error) {
	var data []byte
	err := p.db.QueryRow(ctx, guardrailRowSQL, guardrailID).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) || missingSchema(err) {
		return nil, ErrRowNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read guardrail row: %w", err)
	}
	return data, nil
}

// missingSchema is a project schema or table that does not exist: the row is
// not there, which is not an outage.
func missingSchema(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}
