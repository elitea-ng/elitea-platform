package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/stretchr/testify/require"
)

type runtimeContextAuthorizerFunc func(context.Context, ContentClaim) (RuntimeContextAuthorization, error)

func (f runtimeContextAuthorizerFunc) AuthorizeRuntimeContext(ctx context.Context, claim ContentClaim) (RuntimeContextAuthorization, error) {
	return f(ctx, claim)
}

type projectTokenValidatorFunc func(context.Context, string) (auth.User, error)

func (f projectTokenValidatorFunc) ValidateToken(ctx context.Context, token string) (auth.User, error) {
	return f(ctx, token)
}

type actorTokenIssuerFunc func(context.Context, objectids.UserID) (string, error)

func (f actorTokenIssuerFunc) MintActorToken(ctx context.Context, userID objectids.UserID) (string, error) {
	return f(ctx, userID)
}

type projectSystemTokenIssuerFunc func(context.Context, objectids.ProjectID) (ProjectSystemToken, error)

func (f projectSystemTokenIssuerFunc) MintProjectSystemToken(
	ctx context.Context,
	projectID objectids.ProjectID,
) (ProjectSystemToken, error) {
	return f(ctx, projectID)
}

type projectSecretsHeaderReaderFunc func(context.Context, objectids.ProjectID) (string, error)

func (f projectSecretsHeaderReaderFunc) ResolveProjectSecretsHeaderValue(ctx context.Context, projectID objectids.ProjectID) (string, error) {
	return f(ctx, projectID)
}

// stubProjectSecretsHeader answers every project with one value (#408).
func stubProjectSecretsHeader(value string) projectSecretsHeaderReaderFunc {
	return func(context.Context, objectids.ProjectID) (string, error) { return value, nil }
}

func TestIndexRuntimeContextReturnsOnlyClaimActorToken(t *testing.T) {
	t.Parallel()

	const token = "header.payload.signature"
	fence := bytes.Repeat([]byte{4}, sha256.Size)
	certificate := &x509.Certificate{}
	issueCalls := 0
	service, err := NewEliteaClientTokenService(
		runtimeContextAuthorizerFunc(func(_ context.Context, claim ContentClaim) (RuntimeContextAuthorization, error) {
			require.Equal(t, "execution-1", claim.ExecutionID)
			require.EqualValues(t, 7, claim.Generation)
			require.Equal(t, "claim-1", claim.ClaimID)
			require.Equal(t, fence, claim.FenceToken)
			require.Same(t, certificate, claim.PeerCertificate)
			require.Empty(t, claim.ContentID)
			require.Empty(t, claim.ImmutableVersion)
			return RuntimeContextAuthorization{
				ResourceProjectID: objectids.ProjectIDFromTestNumber(42),
				ActorID:           "00000000-0000-0000-0000-000000000900",
				Initiator:         runtimeContextInitiatorUser,
			}, nil
		}),
		actorTokenIssuerFunc(func(_ context.Context, actorID objectids.UserID) (string, error) {
			issueCalls++
			require.Equal(t, objectids.UserIDFromTestNumber(900), actorID)
			return token, nil
		}),
		projectTokenValidatorFunc(func(_ context.Context, got string) (auth.User, error) {
			require.Equal(t, token, got)
			return auth.User{
				ID: "00000000-0000-0000-0000-000000000900", UserID: "00000000-0000-0000-0000-000000000900", TokenID: "00000000-0000-0000-0000-000000000901",
				Email: "actor@example.test", AuthType: "token",
			}, nil
		}),
		stubProjectSecretsHeader("project-header-value"),
	)
	require.NoError(t, err)
	server := newIndexRuntimeContextTestServer(t, service)

	ctx := contentClaimContext(context.Background(), certificate, "claim-1", fence)
	response := serve(server, runtimeContextCall(ctx, "execution-1", 7))

	require.Equal(t, codes.OK, response.Code)

	var value EliteaClientTokenContext
	require.NoError(t, json.Unmarshal(response.Body, &value))
	require.Equal(t, EliteaClientTokenSchemaVersion, value.SchemaVersion)
	require.Equal(t, objectids.ProjectIDFromTestNumber(42), value.ProjectID)
	require.Equal(t, token, value.Token)
	require.Equal(t, 1, issueCalls)
}

func TestIndexRuntimeContextUsesProjectSystemPATForScheduledExecution(t *testing.T) {
	t.Parallel()

	const token = "project.system.signature"
	actorIssueCalls := 0
	projectIssueCalls := 0
	service, err := NewEliteaClientTokenServiceWithSchedules(
		runtimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
			return RuntimeContextAuthorization{
				ResourceProjectID: objectids.ProjectIDFromTestNumber(42),
				ActorID:           "00000000-0000-0000-0000-000000000900",
				Initiator:         runtimeContextInitiatorSchedule,
			}, nil
		}),
		actorTokenIssuerFunc(func(context.Context, objectids.UserID) (string, error) {
			actorIssueCalls++
			return "", errors.New("actor issuer must not be used")
		}),
		projectSystemTokenIssuerFunc(func(_ context.Context, projectID objectids.ProjectID) (ProjectSystemToken, error) {
			projectIssueCalls++
			require.Equal(t, objectids.ProjectIDFromTestNumber(42), projectID)
			return ProjectSystemToken{projectID: objectids.ProjectIDFromTestNumber(42), userID: objectids.UserIDFromTestNumber(777), token: token}, nil
		}),
		projectTokenValidatorFunc(func(_ context.Context, got string) (auth.User, error) {
			require.Equal(t, token, got)
			return auth.User{
				ID: "00000000-0000-0000-0000-000000000777", UserID: "00000000-0000-0000-0000-000000000777", TokenID: "00000000-0000-0000-0000-000000000778",
				Email: "system_user_42@centry.user", AuthType: "token",
			}, nil
		}),
		stubProjectSecretsHeader("project-header-value"),
	)
	require.NoError(t, err)

	value, err := service.Resolve(context.Background(), ContentClaim{})
	require.NoError(t, err)
	require.Equal(t, objectids.ProjectIDFromTestNumber(42), value.ProjectID)
	require.Equal(t, token, value.Token)
	require.Zero(t, actorIssueCalls)
	require.Equal(t, 1, projectIssueCalls)
}

type projectSystemIdentityCheckerFunc func(context.Context, objectids.ProjectID) (objectids.UserID, error)

func (f projectSystemIdentityCheckerFunc) CheckProjectSystemIdentity(ctx context.Context, projectID objectids.ProjectID) (objectids.UserID, error) {
	return f(ctx, projectID)
}

// The schedule preflight checks the project system identity and mints
// nothing: a preflight must leave no credential behind (issue 2961).
func TestProjectSystemIdentityPreflightChecksWithoutMinting(t *testing.T) {
	t.Parallel()

	calls := 0
	service, err := NewProjectSystemIdentityService(projectSystemIdentityCheckerFunc(func(
		_ context.Context,
		projectID objectids.ProjectID,
	) (objectids.UserID, error) {
		calls++
		require.Equal(t, objectids.ProjectIDFromTestNumber(42), projectID)
		return objectids.UserIDFromTestNumber(777), nil
	}))
	require.NoError(t, err)
	require.NoError(t, service.CheckProjectSystemIdentity(context.Background(), objectids.ProjectIDFromTestNumber(42)))
	require.Equal(t, 1, calls)

	_, err = NewProjectSystemIdentityService(nil)
	require.Error(t, err)

	for name, check := range map[string]projectSystemIdentityCheckerFunc{
		"refused": func(context.Context, objectids.ProjectID) (objectids.UserID, error) {
			return objectids.UserID{}, errors.New("identity canary")
		},
		"no principal": func(context.Context, objectids.ProjectID) (objectids.UserID, error) { return objectids.UserID{}, nil },
	} {
		refusing, err := NewProjectSystemIdentityService(check)
		require.NoError(t, err)
		err = refusing.CheckProjectSystemIdentity(context.Background(), objectids.ProjectIDFromTestNumber(42))
		require.ErrorIs(t, err, ErrContentUnavailable, name)
		require.Equal(t, runtimeContextStageSystemPATIssuance, runtimeContextUnavailableStage(err), name)
		require.NotContains(t, err.Error(), "canary", name)
	}
}

func TestIndexRuntimeContextScheduledExecutionFailsClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		issued        ProjectSystemToken
		issue         error
		principal     auth.User
		validate      error
		expectedStage string
	}{
		{
			name:          "issuer unavailable",
			issue:         errors.New("system issuer secret canary"),
			expectedStage: runtimeContextStageSystemPATIssuance,
		},
		{
			name:          "wrong project",
			issued:        ProjectSystemToken{projectID: objectids.ProjectIDFromTestNumber(41), userID: objectids.UserIDFromTestNumber(777), token: "system-token"},
			expectedStage: runtimeContextStageSystemPATIssuance,
		},
		{
			name:          "missing system user",
			issued:        ProjectSystemToken{projectID: objectids.ProjectIDFromTestNumber(42), token: "system-token"},
			expectedStage: runtimeContextStageSystemPATIssuance,
		},
		{
			name:          "inactive system PAT",
			issued:        ProjectSystemToken{projectID: objectids.ProjectIDFromTestNumber(42), userID: objectids.UserIDFromTestNumber(777), token: "system-token"},
			validate:      errors.New("inactive token canary"),
			expectedStage: runtimeContextStagePATValidation,
		},
		{
			name:          "different principal",
			issued:        ProjectSystemToken{projectID: objectids.ProjectIDFromTestNumber(42), userID: objectids.UserIDFromTestNumber(777), token: "system-token"},
			principal:     validActorTokenPrincipal(),
			expectedStage: runtimeContextStagePrincipalBinding,
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			principal := test.principal
			if principal.ID == "" && test.validate == nil &&
				test.expectedStage != runtimeContextStageSystemPATIssuance {
				principal = auth.User{
					ID: "00000000-0000-0000-0000-000000000777", UserID: "00000000-0000-0000-0000-000000000777", TokenID: "00000000-0000-0000-0000-000000000778",
					Email: "system_user_42@centry.user", AuthType: "token",
				}
			}
			service, err := NewEliteaClientTokenServiceWithSchedules(
				runtimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
					return RuntimeContextAuthorization{
						ResourceProjectID: objectids.ProjectIDFromTestNumber(42),
						ActorID:           "00000000-0000-0000-0000-000000000900",
						Initiator:         runtimeContextInitiatorSchedule,
					}, nil
				}),
				actorTokenIssuerFunc(func(context.Context, objectids.UserID) (string, error) {
					t.Fatal("actor issuer must not be called")
					return "", nil
				}),
				projectSystemTokenIssuerFunc(func(context.Context, objectids.ProjectID) (ProjectSystemToken, error) {
					return test.issued, test.issue
				}),
				projectTokenValidatorFunc(func(context.Context, string) (auth.User, error) {
					return principal, test.validate
				}),
				stubProjectSecretsHeader("project-header-value"),
			)
			require.NoError(t, err)

			_, err = service.Resolve(context.Background(), ContentClaim{})
			require.ErrorIs(t, err, ErrContentUnavailable)
			require.Equal(t, test.expectedStage, runtimeContextUnavailableStage(err))
			require.NotContains(t, err.Error(), "canary")
		})
	}
}

func TestIndexRuntimeContextFailsClosedWithoutPrincipalFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		authorization RuntimeContextAuthorization
		token         string
		issue         error
		principal     auth.User
		validate      error
		expectedStage string
	}{
		{
			name:          "missing project",
			authorization: validRuntimeContextAuthorization(),
			token:         "actor-token",
			principal:     validActorTokenPrincipal(),
			expectedStage: runtimeContextStageProjectIdentity,
		},
		{
			name: "noncanonical actor",
			authorization: RuntimeContextAuthorization{
				ResourceProjectID: objectids.ProjectIDFromTestNumber(42), ActorID: "0900", Initiator: runtimeContextInitiatorUser,
			},
			token:         "actor-token",
			principal:     validActorTokenPrincipal(),
			expectedStage: runtimeContextStageExecutionActor,
		},
		{
			name: "scheduled execution",
			authorization: RuntimeContextAuthorization{
				ResourceProjectID: objectids.ProjectIDFromTestNumber(42), ActorID: "00000000-0000-0000-0000-000000000900", Initiator: "schedule",
			},
			token:         "actor-token",
			principal:     validActorTokenPrincipal(),
			expectedStage: runtimeContextStageExecutionMode,
		},
		{
			name:          "missing actor PAT",
			authorization: validRuntimeContextAuthorization(),
			issue:         errors.New("PAT details must not escape"),
			principal:     validActorTokenPrincipal(),
			expectedStage: runtimeContextStageActorPATIssuance,
		},
		{
			name:          "inactive PAT",
			authorization: validRuntimeContextAuthorization(),
			token:         "actor-token",
			principal:     validActorTokenPrincipal(),
			validate:      errors.New("inactive token details must not escape"),
			expectedStage: runtimeContextStagePATValidation,
		},
		{
			name:          "different principal",
			authorization: validRuntimeContextAuthorization(),
			token:         "actor-token",
			principal: auth.User{
				ID: "00000000-0000-0000-0000-000000000901", UserID: "00000000-0000-0000-0000-000000000901", TokenID: "00000000-0000-0000-0000-000000000902", Email: "other@example.test", AuthType: "token",
			},
			expectedStage: runtimeContextStagePrincipalBinding,
		},
	}
	tests[0].authorization.ResourceProjectID = objectids.ProjectID{}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			issueCalls := 0
			service, err := NewEliteaClientTokenService(
				runtimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
					return test.authorization, nil
				}),
				actorTokenIssuerFunc(func(context.Context, objectids.UserID) (string, error) {
					issueCalls++
					return test.token, test.issue
				}),
				projectTokenValidatorFunc(func(context.Context, string) (auth.User, error) {
					return test.principal, test.validate
				}),
				stubProjectSecretsHeader("project-header-value"),
			)
			require.NoError(t, err)

			_, err = service.Resolve(context.Background(), ContentClaim{})
			require.ErrorIs(t, err, ErrContentUnavailable)
			require.Equal(t, test.expectedStage, runtimeContextUnavailableStage(err))
			require.NotContains(t, err.Error(), "PAT details")
			if test.expectedStage == runtimeContextStageProjectIdentity ||
				test.expectedStage == runtimeContextStageExecutionActor ||
				test.expectedStage == runtimeContextStageExecutionMode {
				require.Zero(t, issueCalls)
			}
		})
	}
}

func TestIndexRuntimeContextDistinguishesClaimDenialFromDependencyFailure(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		authorize error
		want      error
		stage     string
	}{
		"claim mismatch": {
			authorize: ErrContentUnauthorized,
			want:      ErrContentUnauthorized,
			stage:     "unknown",
		},
		"claim store unavailable": {
			authorize: errors.New("claim-store-canary"),
			want:      ErrContentUnavailable,
			stage:     runtimeContextStageClaimAuthorize,
		},
	} {
		t.Run(name, func(t *testing.T) {
			service, err := NewEliteaClientTokenService(
				runtimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
					return RuntimeContextAuthorization{}, test.authorize
				}),
				actorTokenIssuerFunc(func(context.Context, objectids.UserID) (string, error) {
					t.Fatal("issuer must not be called")
					return "", nil
				}),
				projectTokenValidatorFunc(func(context.Context, string) (auth.User, error) {
					t.Fatal("validator must not be called")
					return auth.User{}, nil
				}),
				stubProjectSecretsHeader("project-header-value"),
			)
			require.NoError(t, err)
			_, err = service.Resolve(context.Background(), ContentClaim{})
			require.ErrorIs(t, err, test.want)
			require.Equal(t, test.stage, runtimeContextUnavailableStage(err))
			require.NotContains(t, err.Error(), "canary")
		})
	}
}

func TestIndexRuntimeContextRouteRejectsUntrustedOrNonEmptyRequests(t *testing.T) {
	t.Parallel()

	calls := 0
	service, err := NewEliteaClientTokenService(
		runtimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
			calls++
			return RuntimeContextAuthorization{}, ErrContentUnauthorized
		}),
		actorTokenIssuerFunc(func(context.Context, objectids.UserID) (string, error) {
			t.Fatal("issuer must not be called")
			return "", nil
		}),
		projectTokenValidatorFunc(func(context.Context, string) (auth.User, error) {
			t.Fatal("validator must not be called")
			return auth.User{}, nil
		}),
		stubProjectSecretsHeader("project-header-value"),
	)
	require.NoError(t, err)
	server := newIndexRuntimeContextTestServer(t, service)

	fence := make([]byte, sha256.Size)
	missingTLS := metadata.NewIncomingContext(context.Background(), metadata.Pairs(grpcauth.MetadataClaimID, "claim", grpcauth.MetadataClaimFence, string(fence)))
	response := serve(server, runtimeContextCall(missingTLS, "e", 1))
	require.Equal(t, codes.Unauthenticated, response.Code)
	require.Zero(t, calls)

	duplicateClaim := metadata.NewIncomingContext(contentPeerContext(context.Background(), nil), metadata.Pairs(
		grpcauth.MetadataClaimID, "claim-1", grpcauth.MetadataClaimID, "claim-2", grpcauth.MetadataClaimFence, string(fence)))
	response = serve(server, runtimeContextCall(duplicateClaim, "execution-1", 1))
	require.Equal(t, codes.Unauthenticated, response.Code)
	require.Zero(t, calls)

	response = serve(server, runtimeContextCall(validContentContext(), "execution-1", 9223372036854775808))
	require.Equal(t, codes.Unauthenticated, response.Code)
	require.Zero(t, calls)

	response = serve(server, runtimeContextCall(validContentContext(), "execution-1", 0))
	require.Equal(t, codes.Unauthenticated, response.Code)
	require.Zero(t, calls)
}

func TestIndexRuntimeContextRouteSharesContentCapacityAndIsNotMountedByDefault(t *testing.T) {
	t.Parallel()

	service, err := NewEliteaClientTokenService(
		runtimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
			t.Fatal("saturated request must not authorize")
			return RuntimeContextAuthorization{}, nil
		}),
		actorTokenIssuerFunc(func(context.Context, objectids.UserID) (string, error) {
			t.Fatal("saturated request must not issue")
			return "", nil
		}),
		projectTokenValidatorFunc(func(context.Context, string) (auth.User, error) {
			t.Fatal("saturated request must not validate")
			return auth.User{}, nil
		}),
		stubProjectSecretsHeader("project-header-value"),
	)
	require.NoError(t, err)
	server := newIndexRuntimeContextTestServer(t, service)
	server.requests <- struct{}{}
	response := serve(server, validRuntimeContextRequest(t))
	<-server.requests
	require.Equal(t, codes.Unavailable, response.Code)

	ordinary, err := NewContentServer(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			return ContentAuthorization{}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) {
			return nil, nil
		}),
		1024,
	)
	require.NoError(t, err)
	response = serve(ordinary, validRuntimeContextRequest(t))
	require.Equal(t, codes.Unimplemented, response.Code)
}

func TestIndexRuntimeContextFailureLogContainsOnlyOneBoundedStage(t *testing.T) {
	t.Parallel()

	service, err := NewEliteaClientTokenService(
		runtimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
			return validRuntimeContextAuthorization(), nil
		}),
		actorTokenIssuerFunc(func(context.Context, objectids.UserID) (string, error) {
			return "", errors.New("issuer-secret-canary")
		}),
		projectTokenValidatorFunc(func(context.Context, string) (auth.User, error) {
			t.Fatal("validator must not be called")
			return auth.User{}, nil
		}),
		stubProjectSecretsHeader("project-header-value"),
	)
	require.NoError(t, err)
	server := newIndexRuntimeContextTestServer(t, service)
	var logs bytes.Buffer
	server.logger = slog.New(slog.NewJSONHandler(&logs, nil))

	response := serve(server, validRuntimeContextRequest(t))

	require.Equal(t, codes.Unavailable, response.Code)
	require.NotContains(t, string(response.Body), "canary")
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	require.Len(t, lines, 1)
	require.Contains(t, lines[0], `"msg":"runtime context unavailable"`)
	require.Contains(t, lines[0], `"stage":"actor_pat_issuance"`)
	require.NotContains(t, lines[0], "issuer-secret-canary")
	require.NotContains(t, lines[0], "execution-1")

	unknown := runtimeContextUnavailable("untrusted-stage-canary")
	require.Equal(t, "unknown", runtimeContextUnavailableStage(unknown))
}

func newIndexRuntimeContextTestServer(t *testing.T, service *EliteaClientTokenService) *ContentServer {
	t.Helper()
	server, err := NewRuntimeContentServerWithLimits(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			t.Fatal("runtime-context route must not call content-entry authorization")
			return ContentAuthorization{}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) {
			t.Fatal("runtime-context route must not open input content")
			return nil, nil
		}),
		service,
		1024,
		1,
	)
	require.NoError(t, err)
	return server
}

// validRuntimeContextRequest prepares a GetEliteaClientToken call under a
// well-formed claim for execution-1 generation 1, naming the optional fields
// the worker can read.
func validRuntimeContextRequest(t *testing.T, accept ...string) contentCall {
	t.Helper()
	return runtimeContextCall(validContentContext(), "execution-1", 1, accept...)
}

func runtimeContextCall(ctx context.Context, executionID string, generation uint64, accept ...string) contentCall {
	return func(server *ContentServer) contentResult {
		response, err := server.GetEliteaClientToken(ctx, &runtimev1.GetEliteaClientTokenRequestV1{
			Scope:        contentScope(executionID, generation),
			AcceptFields: accept,
		})
		return resultOf(response.GetContextJson(), err)
	}
}

func validRuntimeContextAuthorization() RuntimeContextAuthorization {
	return RuntimeContextAuthorization{
		ResourceProjectID: objectids.ProjectIDFromTestNumber(42),
		ActorID:           "00000000-0000-0000-0000-000000000900",
		Initiator:         runtimeContextInitiatorUser,
	}
}

func validActorTokenPrincipal() auth.User {
	return auth.User{
		ID: "00000000-0000-0000-0000-000000000900", UserID: "00000000-0000-0000-0000-000000000900", TokenID: "00000000-0000-0000-0000-000000000901",
		Email: "actor@example.test", AuthType: "token",
	}
}
