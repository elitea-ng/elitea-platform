package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

type definitionMaterializerFunc func(context.Context, objectids.ProjectID, objectids.UserID, objectids.ApplicationID, objectids.ApplicationVersionID, json.RawMessage) (json.RawMessage, error)

func (function definitionMaterializerFunc) MaterializeCurrentApplicationVersion(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, frozen json.RawMessage) (json.RawMessage, error) {
	return function(ctx, projectID, actorID, applicationID, versionID, frozen)
}

func TestRuntimeApplicationDefinitionDigestV1Fixture(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "runtime_application_definition_digest_v1.json"))
	require.NoError(t, err)
	var fixture struct {
		SchemaVersion string                         `json:"schema_version"`
		Domain        string                         `json:"domain_utf8"`
		ProjectID     objectids.ProjectID            `json:"project_id"`
		ApplicationID objectids.ApplicationID        `json:"application_id"`
		VersionID     objectids.ApplicationVersionID `json:"version_id"`
		Frozen        string                         `json:"frozen_pre_redemption_json"`
		FrozenLength  int                            `json:"frozen_pre_redemption_length"`
		Digest        string                         `json:"frozen_definition_sha256"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.Equal(t, "elitea.runtime.application-definition-digest.fixture.v1", fixture.SchemaVersion)
	require.Equal(t, runtimeApplicationDefinitionDigestDomain, fixture.Domain)
	require.Equal(t, len([]byte(fixture.Frozen)), fixture.FrozenLength)
	digest, err := runtimeApplicationDefinitionSHA256(fixture.ProjectID, fixture.ApplicationID, fixture.VersionID, json.RawMessage(fixture.Frozen))
	require.NoError(t, err)
	require.Equal(t, fixture.Digest, digest)
	require.Equal(t, "78f8b12710e9d94cbdbe5283eb6dc23992b1e077314c4791b3a7475864af9f8d", digest)
}

func TestRuntimeApplicationDefinitionDigestBindsExactBytesAndIdentities(t *testing.T) {
	t.Parallel()
	frozen := json.RawMessage(`{"agent_type":"agent","tools":[]}`)
	base, err := runtimeApplicationDefinitionSHA256(objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozen)
	require.NoError(t, err)
	for _, test := range []struct {
		name        string
		project     objectids.ProjectID
		application objectids.ApplicationID
		version     objectids.ApplicationVersionID
		frozen      json.RawMessage
	}{
		{"project", objectids.ProjectIDFromTestNumber(18), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozen},
		{"application", objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(32), objectids.ApplicationVersionIDFromTestNumber(41), frozen},
		{"version", objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(42), frozen},
		{"whitespace", objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), json.RawMessage(`{ "agent_type":"agent","tools":[]}`)},
		{"key_order", objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), json.RawMessage(`{"tools":[],"agent_type":"agent"}`)},
		{"definition", objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), json.RawMessage(`{"agent_type":"pipeline","tools":[]}`)},
	} {
		t.Run(test.name, func(t *testing.T) {
			digest, err := runtimeApplicationDefinitionSHA256(test.project, test.application, test.version, test.frozen)
			require.NoError(t, err)
			require.NotEqual(t, base, digest)
		})
	}
}

func TestRuntimeApplicationDefinitionDigestRejectsInvalidFrozenInput(t *testing.T) {
	t.Parallel()
	for _, frozen := range []json.RawMessage{nil, json.RawMessage(`invalid`), json.RawMessage(`null`), json.RawMessage(`[]`), json.RawMessage(`true`), json.RawMessage(`{}`), json.RawMessage(`{"value":"` + strings.Repeat("a", maxRuntimeApplicationVersionResponseBytes) + `"}`)} {
		digest, err := runtimeApplicationDefinitionSHA256(objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozen)
		require.Error(t, err)
		require.Empty(t, digest)
		require.EqualError(t, err, "frozen application definition is invalid")
	}
	for _, identity := range []struct {
		project     objectids.ProjectID
		application objectids.ApplicationID
		version     objectids.ApplicationVersionID
	}{
		{objectids.ProjectID{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41)},
		{objectids.ProjectIDFromTestNumber(17), objectids.ApplicationID{}, objectids.ApplicationVersionIDFromTestNumber(41)},
		{objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionID{}},
	} {
		digest, err := runtimeApplicationDefinitionSHA256(identity.project, identity.application, identity.version, json.RawMessage(`{"tools":[]}`))
		require.Error(t, err)
		require.Empty(t, digest)
	}
}

func TestRuntimeApplicationDefinitionProducerHashesBeforeCredentialRedemption(t *testing.T) {
	t.Parallel()
	frozen := json.RawMessage(`{"agent_type":"agent","instructions":"Return fixture","tools":[]}`)
	expected, err := runtimeApplicationDefinitionSHA256(objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozen)
	require.NoError(t, err)
	var previousDetails json.RawMessage
	for _, secret := range []string{"synthetic-credential-one", "synthetic-credential-two"} {
		materializer := definitionMaterializerFunc(func(_ context.Context, project objectids.ProjectID, actor objectids.UserID, appID objectids.ApplicationID, verID objectids.ApplicationVersionID, received json.RawMessage) (json.RawMessage, error) {
			require.Equal(t, objectids.ProjectIDFromTestNumber(17), project)
			require.Equal(t, objectids.UserIDFromTestNumber(11), actor)
			require.Equal(t, objectids.ApplicationIDFromTestNumber(31), appID)
			require.Equal(t, objectids.ApplicationVersionIDFromTestNumber(41), verID)
			require.Equal(t, frozen, received)
			// Mutation proves that the producer takes identity before redemption.
			for index := range received {
				received[index] = 'x'
			}
			return json.Marshal(map[string]any{"agent_type": "agent", "credential": secret})
		})
		service := definitionServiceForTest(t, frozen, materializer)
		result, err := service.Resolve(t.Context(), ContentClaim{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41))
		require.NoError(t, err)
		require.Equal(t, expected, result.FrozenDefinitionSHA256)
		require.Contains(t, string(result.VersionDetails), secret)
		if previousDetails != nil {
			require.NotEqual(t, previousDetails, result.VersionDetails)
		}
		previousDetails = result.VersionDetails
	}
}

func TestRuntimeApplicationDefinitionProducerNeverSelectsEditableDigestMetadata(t *testing.T) {
	t.Parallel()
	forged := strings.Repeat("f", 64)
	frozen, err := json.Marshal(map[string]any{"agent_type": "agent", "name": "editable-alias", "meta": map[string]any{"frozen_definition_sha256": forged, "definition_digest": forged}, "tools": []any{}})
	require.NoError(t, err)
	expected, err := runtimeApplicationDefinitionSHA256(objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), frozen)
	require.NoError(t, err)
	service := definitionServiceForTest(t, frozen, definitionMaterializerFunc(func(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, _ objectids.ApplicationID, _ objectids.ApplicationVersionID, received json.RawMessage) (json.RawMessage, error) {
		return received, nil
	}))
	result, err := service.Resolve(t.Context(), ContentClaim{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41))
	require.NoError(t, err)
	require.Equal(t, expected, result.FrozenDefinitionSHA256)
	require.NotEqual(t, forged, result.FrozenDefinitionSHA256)
}

func TestRuntimeApplicationDefinitionProducerRejectsBeforeRedemption(t *testing.T) {
	t.Parallel()
	for _, frozen := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{"broken":`), json.RawMessage(`[]`), json.RawMessage(`{"value":"` + strings.Repeat("a", maxRuntimeApplicationVersionResponseBytes) + `"}`)} {
		calls := 0
		service := definitionServiceForTest(t, frozen, definitionMaterializerFunc(func(context.Context, objectids.ProjectID, objectids.UserID, objectids.ApplicationID, objectids.ApplicationVersionID, json.RawMessage) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{"ok":true}`), nil
		}))
		result, err := service.Resolve(t.Context(), ContentClaim{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41))
		require.ErrorIs(t, err, ErrContentUnavailable)
		require.Equal(t, runtimeContextStageNestedVersionFreeze, runtimeContextUnavailableStage(err))
		require.Zero(t, calls)
		require.Empty(t, result.FrozenDefinitionSHA256)
	}
}

func TestRuntimeApplicationDefinitionProducerRetainsMaterializerCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := definitionServiceForTest(t, json.RawMessage(`{"tools":[]}`), definitionMaterializerFunc(func(context.Context, objectids.ProjectID, objectids.UserID, objectids.ApplicationID, objectids.ApplicationVersionID, json.RawMessage) (json.RawMessage, error) {
		cancel()
		return nil, context.Canceled
	}))
	result, err := service.Resolve(ctx, ContentClaim{}, objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41))
	require.True(t, errors.Is(err, context.Canceled))
	require.Empty(t, result.FrozenDefinitionSHA256)
}

func TestRuntimeApplicationDefinitionLegacyEnvelopeOmitsIdentity(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(RuntimeApplicationVersionContext{SchemaVersion: RuntimeApplicationVersionSchemaVersion, ProjectID: objectids.ProjectIDFromTestNumber(17), ApplicationID: objectids.ApplicationIDFromTestNumber(31), VersionID: objectids.ApplicationVersionIDFromTestNumber(41), VersionDetails: json.RawMessage(`{"tools":[]}`)})
	require.NoError(t, err)
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &envelope))
	require.Len(t, envelope, 5)
	require.NotContains(t, envelope, "frozen_definition_sha256")
}

func TestRuntimeApplicationDefinitionSchemaRejectsMalformedIdentity(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "..", "..", "..", "libs", "jsonschema", "runtime", "v1", "application-version.schema.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var schemaDocument any
	require.NoError(t, json.Unmarshal(raw, &schemaDocument))
	compiler := jsonschema.NewCompiler()
	const schemaID = "https://schemas.elitea.ai/runtime/v1/application-version.schema.json"
	require.NoError(t, compiler.AddResource(schemaID, schemaDocument))
	schema, err := compiler.Compile(schemaID)
	require.NoError(t, err)
	for _, test := range []struct {
		name    string
		present bool
		digest  any
		extra   bool
		valid   bool
	}{
		{"legacy", false, nil, false, true}, {"present", true, strings.Repeat("a", 64), false, true},
		{"zero", true, strings.Repeat("0", 64), false, true}, {"null", true, nil, false, false},
		{"uppercase", true, strings.Repeat("A", 64), false, false}, {"short", true, strings.Repeat("a", 63), false, false},
		{"nonhex", true, strings.Repeat("g", 64), false, false}, {"prefix", true, "sha256:" + strings.Repeat("a", 64), false, false},
		{"number", true, 42, false, false}, {"newline", true, strings.Repeat("a", 64) + "\n", false, false},
		{"extra", false, nil, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			envelope := map[string]any{"schema_version": RuntimeApplicationVersionSchemaVersion, "project_id": objectids.ProjectIDFromTestNumber(17).String(), "application_id": objectids.ApplicationIDFromTestNumber(31).String(), "version_id": objectids.ApplicationVersionIDFromTestNumber(41).String(), "version_details": map[string]any{"tools": []any{}}}
			if test.present {
				envelope["frozen_definition_sha256"] = test.digest
			}
			if test.extra {
				envelope["editable_alias"] = "agent-name"
			}
			err := schema.Validate(envelope)
			if test.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// ADR-0044 decision 3: the optional declared data classes.
func TestRuntimeApplicationDefinitionSchemaBoundsDataClasses(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "..", "..", "..", "libs", "jsonschema", "runtime", "v1", "application-version.schema.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var schemaDocument any
	require.NoError(t, json.Unmarshal(raw, &schemaDocument))
	compiler := jsonschema.NewCompiler()
	const schemaID = "https://schemas.elitea.ai/runtime/v1/application-version.schema.json"
	require.NoError(t, compiler.AddResource(schemaID, schemaDocument))
	schema, err := compiler.Compile(schemaID)
	require.NoError(t, err)
	tooMany := make([]any, 33)
	for i := range tooMany {
		tooMany[i] = "c" + strconv.Itoa(i)
	}
	for _, test := range []struct {
		name    string
		classes any
		valid   bool
	}{
		{"declared", []any{"pii", "finance.restricted"}, true},
		{"empty", []any{}, false},
		{"uppercase", []any{"PII"}, false},
		{"duplicate", []any{"pii", "pii"}, false},
		{"too many", tooMany, false},
		{"null", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			envelope := map[string]any{"schema_version": RuntimeApplicationVersionSchemaVersion, "project_id": objectids.ProjectIDFromTestNumber(17).String(),
				"application_id": objectids.ApplicationIDFromTestNumber(31).String(), "version_id": objectids.ApplicationVersionIDFromTestNumber(41).String(), "version_details": map[string]any{"tools": []any{}},
				"data_classes": test.classes}
			if err := schema.Validate(envelope); test.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func definitionServiceForTest(t *testing.T, frozen json.RawMessage, materializer CurrentApplicationVersionMaterializer) *RuntimeApplicationVersionService {
	t.Helper()
	authorizer := agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{ResourceProjectID: objectids.ProjectIDFromTestNumber(17), ActorID: "00000000-0000-0000-0000-000000000011"}, nil
	})
	source := currentApplicationVersionSourceFunc(func(_ context.Context, project objectids.ProjectID, application objectids.ApplicationID, version objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		require.Equal(t, objectids.ProjectIDFromTestNumber(17), project)
		require.Equal(t, objectids.ApplicationIDFromTestNumber(31), application)
		require.Equal(t, objectids.ApplicationVersionIDFromTestNumber(41), version)
		return CurrentApplicationVersionRecord{ApplicationID: objectids.ApplicationIDFromTestNumber(31), VersionID: objectids.ApplicationVersionIDFromTestNumber(41), VersionDetails: json.RawMessage(`{"stored":true}`)}, nil
	})
	freezer := currentApplicationVersionFreezerFunc(func(_ context.Context, request agentexecutionapp.CurrentApplicationVersionFreezeRequest) (json.RawMessage, error) {
		require.Equal(t, objectids.ProjectIDFromTestNumber(17), request.ProjectID)
		require.Equal(t, objectids.UserIDFromTestNumber(11), request.ActorUserID)
		return append(json.RawMessage(nil), frozen...), nil
	})
	service, err := NewRuntimeApplicationVersionService(authorizer, source, freezer, materializer)
	require.NoError(t, err)
	return service
}
