package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/grpc/codes"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/stretchr/testify/require"
)

type currentApplicationVersionSourceFunc func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error)

func (f currentApplicationVersionSourceFunc) ReadCurrentApplicationVersion(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
	return f(ctx, projectID, applicationID, versionID)
}

type currentApplicationVersionFreezerFunc func(
	context.Context,
	agentexecutionapp.CurrentApplicationVersionFreezeRequest,
) (json.RawMessage, error)

func (f currentApplicationVersionFreezerFunc) FreezeCurrentApplicationVersion(
	ctx context.Context,
	request agentexecutionapp.CurrentApplicationVersionFreezeRequest,
) (json.RawMessage, error) {
	return f(ctx, request)
}

// The four stubs below stand in for the freezer's collaborators only. The
// freezer itself is the PRODUCTION CurrentApplicationToolSnapshotService in
// every test that asserts on the frozen document, because the point of those
// assertions is what the real freeze does to a child definition — a stub
// freezer would only assert that this file agrees with itself.
type nestedVersionToolkitSettingsStub struct {
	result map[string]any
}

func (stub nestedVersionToolkitSettingsStub) Resolve(
	_ context.Context,
	_ configurationapp.CurrentToolkitSettingsRequest,
) (map[string]any, error) {
	return stub.result, nil
}

type nestedVersionToolkitNameStub struct {
	result string
}

func (stub nestedVersionToolkitNameStub) ResolveCurrentAgentToolkitName(
	_ context.Context,
	_ agentexecutionapp.CurrentAgentToolkitNameRequest,
) (string, error) {
	return stub.result, nil
}

type nestedVersionModelCatalogStub struct {
	queries []configurationapp.CurrentModelCatalogQuery
}

func (stub *nestedVersionModelCatalogStub) Get(
	_ context.Context,
	query configurationapp.CurrentModelCatalogQuery,
) (configurationapp.CurrentModelCatalogResponse, error) {
	stub.queries = append(stub.queries, query)
	compatible := true
	reasoning := false
	return configurationapp.CurrentModelCatalogResponse{
		Items: []configurationapp.CurrentModelCatalogItem{{
			Name: "model", ProjectID: objectids.ProjectIDFromTestNumber(90106),
			OpenAICompatible: &compatible, SupportsReasoning: &reasoning,
		}},
	}, nil
}

type nestedVersionGuardrailStub struct{}

func (nestedVersionGuardrailStub) ResolveCurrentAgentGuardrails(
	context.Context,
) (guardrails.Policy, error) {
	return guardrails.Policy{}, nil
}

const nestedVersionStoredDetails = `{
  "id": "00000000-0000-0000-0000-000000000002",
  "application_id": "00000000-0000-0000-0000-000000000001",
  "name": "RustProbe",
  "status": "all",
  "agent_type": "openai",
  "instructions": "Answer the parent agent.",
  "welcome_message": "",
  "llm_settings": {"model_name": "model"},
  "meta": {"internal_tools": ["internal_mcp", "ask_user"], "step_limit": 25},
  "conversation_starters": [],
  "pipeline_settings": {},
  "author_id": "00000000-0000-0000-0000-000000000011",
  "tools": [],
  "skills": [],
  "tags": [],
  "variables": []
}`

func TestNestedApplicationVersionServesTheFrozenClaimScopedDefinition(t *testing.T) {
	t.Parallel()

	fence := bytes.Repeat([]byte{4}, sha256.Size)
	certificate := &x509.Certificate{}
	readCalls := 0
	source := currentApplicationVersionSourceFunc(func(_ context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		readCalls++
		// The project comes from the claim, never from the request; the two
		// identity arguments are the only thing the caller selects.
		require.Equal(t, objectids.ProjectIDFromTestNumber(90106), projectID)
		require.Equal(t, objectids.ApplicationIDFromTestNumber(1), applicationID)
		require.Equal(t, objectids.ApplicationVersionIDFromTestNumber(2), versionID)
		return CurrentApplicationVersionRecord{
			ApplicationID:  objectids.ApplicationIDFromTestNumber(1),
			VersionID:      objectids.ApplicationVersionIDFromTestNumber(2),
			VersionDetails: json.RawMessage(nestedVersionStoredDetails),
		}, nil
	})
	server := newNestedApplicationVersionTestServer(t, source, newNestedVersionFreezer(t))

	response := serve(server, nestedApplicationVersionRequest(t, certificate, fence, 1, 2))

	require.Equal(t, codes.OK, response.Code)
	require.Equal(t, 1, readCalls)

	// The client decodes with `deny_unknown_fields`
	// (services/elitea-worker-rust/src/transport/runtime_context.rs:773-781), so
	// the key SET is part of the contract, not only the values.
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Body, &envelope))
	require.Len(t, envelope, 6)
	for _, key := range []string{
		"schema_version", "project_id", "application_id", "version_id", "version_details", "frozen_definition_sha256",
	} {
		require.Contains(t, envelope, key)
	}

	var value RuntimeApplicationVersionContext
	require.NoError(t, json.Unmarshal(response.Body, &value))
	require.Equal(t, RuntimeApplicationVersionSchemaVersion, value.SchemaVersion)
	require.Equal(t, objectids.ProjectIDFromTestNumber(90106), value.ProjectID)
	require.Equal(t, objectids.ApplicationIDFromTestNumber(1), value.ApplicationID)
	require.Equal(t, objectids.ApplicationVersionIDFromTestNumber(2), value.VersionID)
	require.Regexp(t, `^[0-9a-f]{64}$`, value.FrozenDefinitionSHA256)

	var frozen map[string]any
	require.NoError(t, json.Unmarshal(value.VersionDetails, &frozen))
	// The freeze ran: `openai` is normalized to the runtime's `agent`, which is
	// the only value ApplicationAssemblyState::build admits for a nested
	// reference (services/elitea-worker-rust/src/agents/application_tools.rs).
	require.Equal(t, "agent", frozen["agent_type"])
	internalTools := 0
	for _, raw := range frozen["tools"].([]any) {
		tool := raw.(map[string]any)
		if strings.HasPrefix(tool["type"].(string), "mcp_elitea_internal_") {
			internalTools++
			require.Contains(t, tool["settings"].(map[string]any), "url")
		}
	}
	require.Positive(t, internalTools)
	// #3572: a nested child is called by another agent, and Project Context
	// reaches only the agent the person talks to. The project has one (the
	// stub answers it enabled), and the child's freeze leaves it out.
	require.NotContains(t, frozen, "project_context")
	require.NotContains(t, string(value.VersionDetails), "Nested project rules")
	meta, ok := frozen["meta"].(map[string]any)
	require.True(t, ok)
	// `internal_mcp` is dropped because the native runtime's catalogue would
	// refuse the whole profile over it...
	require.Equal(t, []any{"ask_user"}, meta["internal_tools"])
	// ...while `step_limit` is PRESERVED. It is not stripped by anything in the
	// freeze, and the worker validates it in place
	// (validate_application_meta_step_limit, src/agents/assembly.rs).
	require.EqualValues(t, 25, meta["step_limit"])
	// Model resolution is part of the freeze, so the child's settings come back
	// resolved rather than as the author typed them.
	llmSettings, ok := frozen["llm_settings"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "model", llmSettings["model_name"])
	require.Equal(t, objectids.ProjectIDFromTestNumber(90106).String(), llmSettings["model_project_id"])
	require.Equal(t, true, llmSettings["openai_compatible"])
}

func TestNestedApplicationVersionRefusesAClaimItCannotAuthorize(t *testing.T) {
	t.Parallel()

	source := currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		t.Fatal("an unauthorized claim must not reach the tenant schema")
		return CurrentApplicationVersionRecord{}, nil
	})
	freezer := currentApplicationVersionFreezerFunc(func(
		context.Context, agentexecutionapp.CurrentApplicationVersionFreezeRequest,
	) (json.RawMessage, error) {
		t.Fatal("an unauthorized claim must not be frozen")
		return nil, nil
	})

	// No verified peer certificate and no claim headers: the request never
	// identifies an execution, which is indistinguishable from a forged one.
	anonymous, err := NewNestedAgentRuntimeContentServerWithLimits(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			t.Fatal("the nested route must not call content-entry authorization")
			return ContentAuthorization{}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) {
			t.Fatal("the nested route must not open input content")
			return nil, nil
		}),
		contentMaterializerFunc(func(
			context.Context, ContentAuthorization, []byte, int64,
		) ([]byte, error) {
			t.Fatal("the nested route must not materialize input content")
			return nil, nil
		}),
		&EliteaClientTokenService{},
		nestedApplicationVersionService(
			t,
			agentRuntimeContextAuthorizerFunc(func(
				context.Context, ContentClaim,
			) (RuntimeContextAuthorization, error) {
				t.Fatal("a request without a claim must not be authorized")
				return RuntimeContextAuthorization{}, nil
			}),
			source,
			freezer,
		),
		1024,
		1,
	)
	require.NoError(t, err)
	response := serve(anonymous, func(server *ContentServer) contentResult {
		response, err := server.GetApplicationVersion(context.Background(), &runtimev1.GetApplicationVersionRequestV1{
			Scope: contentScope("execution-1", 1), ApplicationId: objectids.ApplicationIDFromTestNumber(1).String(), VersionId: objectids.ApplicationVersionIDFromTestNumber(2).String(),
		})
		return resultOf(response.GetVersionJson(), err)
	})
	require.Equal(t, codes.Unauthenticated, response.Code)

	// A well-formed claim that does not belong to this execution/generation:
	// the authorizer's row simply does not match, and the answer must not say
	// which half was wrong.
	rejected := newNestedApplicationVersionTestServerWithAuthorizer(
		t,
		agentRuntimeContextAuthorizerFunc(func(
			_ context.Context, claim ContentClaim,
		) (RuntimeContextAuthorization, error) {
			require.Equal(t, "execution-1", claim.ExecutionID)
			require.EqualValues(t, 1, claim.Generation)
			return RuntimeContextAuthorization{}, ErrContentUnauthorized
		}),
		source,
		freezer,
	)
	response = serve(rejected, nestedApplicationVersionRequest(
		t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), 1, 2,
	))
	require.Equal(t, codes.PermissionDenied, response.Code)
	require.NotContains(t, string(response.Body), "execution")

	// An authorizer that failed for its own reasons is a dependency failure,
	// which the worker may retry — not a refusal, which it may not.
	unavailable := newNestedApplicationVersionTestServerWithAuthorizer(
		t,
		agentRuntimeContextAuthorizerFunc(func(
			context.Context, ContentClaim,
		) (RuntimeContextAuthorization, error) {
			return RuntimeContextAuthorization{}, errNestedVersionTest
		}),
		source,
		freezer,
	)
	response = serve(unavailable, nestedApplicationVersionRequest(
		t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), 1, 2,
	))
	require.Equal(t, codes.Unavailable, response.Code)
}

func TestNestedApplicationVersionRefusesAnIdentityItCannotServe(t *testing.T) {
	t.Parallel()

	freezer := currentApplicationVersionFreezerFunc(func(
		context.Context, agentexecutionapp.CurrentApplicationVersionFreezeRequest,
	) (json.RawMessage, error) {
		t.Fatal("a version that does not match the request must not be frozen")
		return nil, nil
	})

	// The stored row belongs to a DIFFERENT application than the URL named. The
	// query filters on both columns, so this can only happen if that filter is
	// ever relaxed — which is exactly the regression this asserts against.
	mismatched := newNestedApplicationVersionTestServer(
		t,
		currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
			return CurrentApplicationVersionRecord{
				ApplicationID:  objectids.ApplicationIDFromTestNumber(9),
				VersionID:      objectids.ApplicationVersionIDFromTestNumber(2),
				VersionDetails: json.RawMessage(nestedVersionStoredDetails),
			}, nil
		}),
		freezer,
	)
	response := serve(mismatched, nestedApplicationVersionRequest(
		t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), 1, 2,
	))
	require.Equal(t, codes.NotFound, response.Code)

	// No such application/version pair in this project's schema.
	absent := newNestedApplicationVersionTestServer(
		t,
		currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
			return CurrentApplicationVersionRecord{}, ErrContentNotFound
		}),
		freezer,
	)
	response = serve(absent, nestedApplicationVersionRequest(
		t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), 1, 2,
	))
	require.Equal(t, codes.NotFound, response.Code)

	// A malformed identity never reaches the schema.
	unreachable := newNestedApplicationVersionTestServer(
		t,
		currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
			t.Fatal("a malformed identity must not reach the tenant schema")
			return CurrentApplicationVersionRecord{}, nil
		}),
		freezer,
	)
	// A number, a nil GUID, upper case and an empty text are malformed. None
	// of them reaches the tenant schema.
	nilGUID := objectids.ApplicationID{}.String()
	// the test ids are all digits, so the upper-case form needs an id with letters
	upper := strings.ToUpper("0000000a-0000-4000-8000-00000000000b")
	for _, identity := range [][2]string{
		{nilGUID, objectids.ApplicationVersionIDFromTestNumber(2).String()},
		{objectids.ApplicationIDFromTestNumber(1).String(), nilGUID},
		{"1", objectids.ApplicationVersionIDFromTestNumber(2).String()},
		{objectids.ApplicationIDFromTestNumber(1).String(), "2"},
		{upper, objectids.ApplicationVersionIDFromTestNumber(2).String()},
		{"", ""},
	} {
		response = serve(unreachable, nestedApplicationVersionRawRequest(
			t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), identity[0], identity[1],
		))
		require.Equal(t, codes.InvalidArgument, response.Code, identity)
	}
}

func TestNestedApplicationVersionRefusesRatherThanTruncateAnOversizeDefinition(t *testing.T) {
	t.Parallel()

	oversize := make([]byte, maxRuntimeApplicationVersionResponseBytes)
	for index := range oversize {
		oversize[index] = 'a'
	}
	server := newNestedApplicationVersionTestServer(
		t,
		currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
			return CurrentApplicationVersionRecord{
				ApplicationID:  objectids.ApplicationIDFromTestNumber(1),
				VersionID:      objectids.ApplicationVersionIDFromTestNumber(2),
				VersionDetails: json.RawMessage(nestedVersionStoredDetails),
			}, nil
		}),
		currentApplicationVersionFreezerFunc(func(
			context.Context, agentexecutionapp.CurrentApplicationVersionFreezeRequest,
		) (json.RawMessage, error) {
			encoded, err := json.Marshal(map[string]any{"instructions": string(oversize)})
			require.NoError(t, err)
			return encoded, nil
		}),
	)

	response := serve(server, nestedApplicationVersionRequest(
		t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), 1, 2,
	))
	require.Equal(t, codes.Unavailable, response.Code)
	require.NotContains(t, string(response.Body), "instructions")
	require.Less(t, len(response.Body), maxRuntimeApplicationVersionResponseBytes)
}

func TestNestedApplicationVersionRouteIsAbsentWithoutItsService(t *testing.T) {
	t.Parallel()

	server, err := NewRuntimeContentServerWithLimits(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			t.Fatal("an unregistered route must not authorize content")
			return ContentAuthorization{}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) {
			t.Fatal("an unregistered route must not open content")
			return nil, nil
		}),
		&EliteaClientTokenService{},
		1024,
		1,
	)
	require.NoError(t, err)
	require.Nil(t, server.runtimeVersions)

	response := serve(server, nestedApplicationVersionRequest(
		t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), 1, 2,
	))
	require.Equal(t, codes.Unimplemented, response.Code)
}

func TestNestedApplicationVersionCompositionRequiresEveryDependency(t *testing.T) {
	t.Parallel()

	authorizer := agentRuntimeContextAuthorizerFunc(func(
		context.Context, ContentClaim,
	) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{}, nil
	})
	source := currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		return CurrentApplicationVersionRecord{}, nil
	})
	freezer := currentApplicationVersionFreezerFunc(func(
		context.Context, agentexecutionapp.CurrentApplicationVersionFreezeRequest,
	) (json.RawMessage, error) {
		return nil, nil
	})

	_, err := NewRuntimeApplicationVersionService(nil, source, freezer, nestedVersionMaterializerForTest(t))
	require.EqualError(t, err, "runtime application version dependencies are required")
	_, err = NewRuntimeApplicationVersionService(authorizer, nil, freezer, nestedVersionMaterializerForTest(t))
	require.EqualError(t, err, "runtime application version dependencies are required")
	_, err = NewRuntimeApplicationVersionService(authorizer, source, nil, nestedVersionMaterializerForTest(t))
	require.EqualError(t, err, "runtime application version dependencies are required")
	_, err = NewRuntimeApplicationVersionService(authorizer, source, freezer, nil)
	require.EqualError(t, err, "runtime application version dependencies are required")
	service, err := NewRuntimeApplicationVersionService(authorizer, source, freezer, nestedVersionMaterializerForTest(t))
	require.NoError(t, err)

	contentAuthorizer := contentAuthorizerFunc(func(
		context.Context, ContentClaim,
	) (ContentAuthorization, error) {
		return ContentAuthorization{}, nil
	})
	store := contentStoreFunc(func(
		context.Context, string, string, string, string,
	) (io.ReadCloser, error) {
		return nil, nil
	})
	materializer := contentMaterializerFunc(func(
		context.Context, ContentAuthorization, []byte, int64,
	) ([]byte, error) {
		return nil, nil
	})
	runtimeToken := &EliteaClientTokenService{}

	_, err = NewNestedAgentRuntimeContentServerWithLimits(
		contentAuthorizer, store, nil, runtimeToken, service, 1024, 1,
	)
	require.EqualError(t, err, "content materializer is required")
	_, err = NewNestedAgentRuntimeContentServerWithLimits(
		contentAuthorizer, store, materializer, nil, service, 1024, 1,
	)
	require.EqualError(t, err, "runtime context is required")
	_, err = NewNestedAgentRuntimeContentServerWithLimits(
		contentAuthorizer, store, materializer, runtimeToken, nil, 1024, 1,
	)
	require.EqualError(t, err, "runtime application version context is required")
	server, err := NewNestedAgentRuntimeContentServerWithLimits(
		contentAuthorizer, store, materializer, runtimeToken, service, 1024, 1,
	)
	require.NoError(t, err)
	require.Same(t, service, server.runtimeVersions)
	require.Same(t, runtimeToken, server.runtimeToken)
}

var errNestedVersionTest = &nestedVersionTestError{}

type nestedVersionTestError struct{}

func (*nestedVersionTestError) Error() string { return "nested version dependency failed" }

// newNestedVersionFreezer builds the production freeze with stub collaborators
// so a test can assert on what the freeze actually does today.
func newNestedVersionFreezer(t *testing.T) agentexecutionapp.CurrentApplicationVersionFreezer {
	t.Helper()
	freezer, err := agentexecutionapp.NewCurrentApplicationToolSnapshotService(
		nestedVersionToolkitSettingsStub{result: map[string]any{}},
		nestedVersionToolkitNameStub{result: "toolkit"},
		&nestedVersionModelCatalogStub{},
		nestedVersionGuardrailStub{}, nestedVersionProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	require.NoError(t, err)
	return freezer
}

func newNestedApplicationVersionTestServer(
	t *testing.T,
	source CurrentApplicationVersionSource,
	freezer agentexecutionapp.CurrentApplicationVersionFreezer,
) *ContentServer {
	t.Helper()
	return newNestedApplicationVersionTestServerWithAuthorizer(
		t,
		agentRuntimeContextAuthorizerFunc(func(
			context.Context, ContentClaim,
		) (RuntimeContextAuthorization, error) {
			return RuntimeContextAuthorization{
				ResourceProjectID: objectids.ProjectIDFromTestNumber(90106),
				ActorID:           "00000000-0000-0000-0000-000000000011",
				Initiator:         runtimeContextInitiatorUser,
			}, nil
		}),
		source,
		freezer,
	)
}

func newNestedApplicationVersionTestServerWithAuthorizer(
	t *testing.T,
	authorizer AgentRuntimeContextAuthorizer,
	source CurrentApplicationVersionSource,
	freezer agentexecutionapp.CurrentApplicationVersionFreezer,
) *ContentServer {
	t.Helper()
	server, err := NewNestedAgentRuntimeContentServerWithLimits(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			t.Fatal("the nested route must not call content-entry authorization")
			return ContentAuthorization{}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) {
			t.Fatal("the nested route must not open input content")
			return nil, nil
		}),
		contentMaterializerFunc(func(
			context.Context, ContentAuthorization, []byte, int64,
		) ([]byte, error) {
			t.Fatal("the nested route must not materialize input content")
			return nil, nil
		}),
		&EliteaClientTokenService{},
		nestedApplicationVersionService(t, authorizer, source, freezer),
		1024,
		1,
	)
	require.NoError(t, err)
	return server
}

func nestedApplicationVersionService(
	t *testing.T,
	authorizer AgentRuntimeContextAuthorizer,
	source CurrentApplicationVersionSource,
	freezer agentexecutionapp.CurrentApplicationVersionFreezer,
) *RuntimeApplicationVersionService {
	t.Helper()
	service, err := NewRuntimeApplicationVersionService(authorizer, source, freezer, nestedVersionMaterializerForTest(t))
	require.NoError(t, err)
	return service
}

func nestedApplicationVersionRequest(
	t *testing.T,
	certificate *x509.Certificate,
	fence []byte,
	applicationID uint64,
	versionID uint64,
) contentCall {
	t.Helper()
	return nestedApplicationVersionRawRequest(t, certificate, fence,
		objectids.ApplicationIDFromTestNumber(applicationID).String(), objectids.ApplicationVersionIDFromTestNumber(versionID).String())
}

func nestedApplicationVersionRawRequest(
	t *testing.T,
	certificate *x509.Certificate,
	fence []byte,
	applicationID string,
	versionID string,
) contentCall {
	t.Helper()
	ctx := contentClaimContext(context.Background(), certificate, "claim-1", fence)
	return func(server *ContentServer) contentResult {
		response, err := server.GetApplicationVersion(ctx, &runtimev1.GetApplicationVersionRequestV1{
			Scope:         contentScope("execution-1", 1),
			ApplicationId: applicationID,
			VersionId:     versionID,
		})
		return resultOf(response.GetVersionJson(), err)
	}
}

type nestedVersionProjectContextStub struct{}

func (nestedVersionProjectContextStub) ResolveCurrentAgentProjectContext(context.Context, objectids.ProjectID, objectids.UserID) (agentexecutionapp.CurrentAgentProjectContext, error) {
	return agentexecutionapp.CurrentAgentProjectContext{ID: objectids.ConfigurationIDFromTestNumber(9), Enabled: true, Content: "Nested project rules", ActivationDescription: "When needed"}, nil
}

func nestedVersionMaterializerForTest(t *testing.T) *CurrentConfigurationsMaterializer {
	t.Helper()
	materializer, err := NewCurrentAgentConfigurationsMaterializer(&currentMaterializationUnsecreterStub{}, &currentAgentPrebuiltMCPResolverStub{found: true, result: map[string]any{"url": "https://main.example.test/app/90106/mcp/elitea_core/skills", "headers": map[string]any{"Authorization": "Bearer runtime-only-token"}}})
	require.NoError(t, err)
	return materializer
}

// FU-338 B2: a fan-out member's durable pipeline tool stamps the
// frozen_definition_sha256 of the saved pipeline version Main serves on this
// route, and refuses a call without one. Through the production route, freeze
// and materializer, a saved pipeline version always carries it: 64 lowercase
// hex digits, the same for the same content, and different when only the
// nodes, only llm_settings or only the tools changed.
func TestNestedApplicationVersionServesASavedPipelineWithItsFullContentDigest(t *testing.T) {
	t.Parallel()

	const instructions = "state:\n  input: str\n  messages: list\n  answer: str\nentry_point: answer\nnodes:\n  - id: answer\n    type: llm\n    input: [input]\n    input_mapping:\n      system: {type: fixed, value: 'Answer the topic you are given.'}\n      task: {type: variable, value: input}\n    output: [answer]\n    transition: END\n"
	pipeline := func(edit func(map[string]any)) json.RawMessage {
		details := map[string]any{
			"id": "00000000-0000-0000-0000-000000000006", "application_id": "00000000-0000-0000-0000-000000000005", "name": "helper-flow", "status": "all",
			"agent_type": "pipeline", "instructions": instructions, "welcome_message": "",
			"llm_settings":          map[string]any{"model_name": "model", "temperature": 0.2},
			"meta":                  map[string]any{},
			"conversation_starters": []any{}, "pipeline_settings": map[string]any{},
			"author_id": "00000000-0000-0000-0000-000000000011", "tools": []any{}, "skills": []any{}, "tags": []any{}, "variables": []any{},
		}
		if edit != nil {
			edit(details)
		}
		raw, err := json.Marshal(details)
		require.NoError(t, err)
		return raw
	}
	digestOf := func(details json.RawMessage) string {
		t.Helper()
		source := currentApplicationVersionSourceFunc(func(_ context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
			require.Equal(t, objectids.ProjectIDFromTestNumber(90106), projectID)
			require.Equal(t, objectids.ApplicationIDFromTestNumber(5), applicationID)
			require.Equal(t, objectids.ApplicationVersionIDFromTestNumber(6), versionID)
			return CurrentApplicationVersionRecord{ApplicationID: objectids.ApplicationIDFromTestNumber(5), VersionID: objectids.ApplicationVersionIDFromTestNumber(6), VersionDetails: details}, nil
		})
		server := newNestedApplicationVersionTestServer(t, source, newNestedVersionFreezer(t))
		response := serve(server, nestedApplicationVersionRequest(
			t, &x509.Certificate{}, bytes.Repeat([]byte{4}, sha256.Size), 5, 6,
		))
		require.Equal(t, codes.OK, response.Code, string(response.Body))
		var envelope map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(response.Body, &envelope))
		require.Contains(t, envelope, "frozen_definition_sha256")
		var value RuntimeApplicationVersionContext
		require.NoError(t, json.Unmarshal(response.Body, &value))
		require.Regexp(t, `^[0-9a-f]{64}$`, value.FrozenDefinitionSHA256)
		var frozen map[string]any
		require.NoError(t, json.Unmarshal(value.VersionDetails, &frozen))
		require.Equal(t, "pipeline", frozen["agent_type"])
		return value.FrozenDefinitionSHA256
	}

	base := digestOf(pipeline(nil))
	require.Equal(t, base, digestOf(pipeline(nil)), "the same content, the same digest")
	for name, edit := range map[string]func(map[string]any){
		"nodes": func(details map[string]any) {
			details["instructions"] = strings.Replace(instructions, "the topic you are given", "the edited topic", 1)
		},
		"llm_settings": func(details map[string]any) {
			details["llm_settings"] = map[string]any{"model_name": "model", "temperature": 0.7}
		},
		"tools": func(details map[string]any) {
			details["tools"] = []any{map[string]any{
				"id": "00000000-0000-0000-0000-000000000092", "type": "pipeline", "name": "other-flow", "toolkit_name": "other-flow",
				"agent_type": "pipeline", "settings": map[string]any{"application_id": "00000000-0000-0000-0000-000000000007", "application_version_id": "00000000-0000-0000-0000-000000000008"},
			}}
		},
	} {
		require.NotEqual(t, base, digestOf(pipeline(edit)), name)
	}
}
