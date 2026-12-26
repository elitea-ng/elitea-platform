package drafts

// pipeline_schema.go — the published pipeline schema (ADR-0037 amendment 1,
// decision 5), beside the agent schemas of schema.go.
//
// THE CONTRACT IS THE SOURCE, as for AgentDefinition: PipelineDefinition is a
// component of api/openapi/v2.yaml, read out of the embedded spec once, served
// as JSON Schema on GET /pipeline_schema/prompt_lib/{projectID}, and compiled
// into the check that the model's structured answer passes before the server
// writes any YAML. The checked-in fixture testdata/pipeline_definition.schema.json
// holds the bytes the route serves; pipeline_schema_test.go fails when the two
// differ, so a change of the component is a visible change of the fixture.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	specfiles "github.com/elitea-ng/elitea-platform/services/elitea-main/api/openapi"
)

const pipelineDefinitionComponent = "PipelineDefinition"

// PipelineSchemas is the body of the pipeline schema route.
type PipelineSchemas struct {
	// SchemaVersion is the first 12 hex characters of the SHA-256 of the
	// schema in canonical JSON. It changes exactly when the schema changes.
	SchemaVersion      string          `json:"schema_version"`
	PipelineDefinition json.RawMessage `json:"pipeline_definition"`
}

type compiledPipelineSchema struct {
	body      PipelineSchemas
	encoded   []byte
	validator *jsonschema.Schema
}

var (
	pipelineSchemaOnce sync.Once
	pipelineSchema     *compiledPipelineSchema
	pipelineSchemaErr  error
)

func loadPipelineSchema() (*compiledPipelineSchema, error) {
	pipelineSchemaOnce.Do(func() { pipelineSchema, pipelineSchemaErr = compilePipelineSchema(specfiles.SpecYAML) })
	return pipelineSchema, pipelineSchemaErr
}

func compilePipelineSchema(spec []byte) (*compiledPipelineSchema, error) {
	var document struct {
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(spec, &document); err != nil {
		return nil, fmt.Errorf("drafts: parse the embedded spec: %w", err)
	}
	definition, err := componentJSON(document.Components.Schemas, pipelineDefinitionComponent)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(definition)
	body := PipelineSchemas{SchemaVersion: hex.EncodeToString(digest[:])[:12], PipelineDefinition: definition}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("drafts: encode the pipeline schema: %w", err)
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(definition))
	if err != nil {
		return nil, fmt.Errorf("drafts: decode %s: %w", pipelineDefinitionComponent, err)
	}
	compiler := jsonschema.NewCompiler()
	const url = "elitea:pipeline-definition.json"
	if err := compiler.AddResource(url, instance); err != nil {
		return nil, fmt.Errorf("drafts: add %s: %w", pipelineDefinitionComponent, err)
	}
	validator, err := compiler.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("drafts: compile %s: %w", pipelineDefinitionComponent, err)
	}
	return &compiledPipelineSchema{body: body, encoded: encoded, validator: validator}, nil
}

// validatePipelineDefinition checks the model's structured answer against
// PipelineDefinition and names the failing fields without echoing values.
func validatePipelineDefinition(definition map[string]any) error {
	compiled, err := loadPipelineSchema()
	if err != nil {
		return &SchemaUnavailableError{Cause: err}
	}
	if err := compiled.validator.Validate(definition); err != nil {
		var validation *jsonschema.ValidationError
		if errors.As(err, &validation) {
			return errors.New("the pipeline does not match PipelineDefinition: " + validationFields(validation))
		}
		return err
	}
	return nil
}

// GetPipelineSchema serves GET /pipeline_schema/prompt_lib/{projectID}. It
// reads no tenant state: every authorized project gets the same bytes.
func (h *Handler) GetPipelineSchema(w http.ResponseWriter, r *http.Request) {
	compiled, err := loadPipelineSchema()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the pipeline schema could not be loaded")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	etag := `"` + compiled.body.SchemaVersion + `"`
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(compiled.encoded)
}
