// Package vectorintrospection serves elitea.vector.v1.TokenIntrospectionService
// on elitea-main's private mTLS control listener (ADR-0031 decision 1) and on
// its platform gRPC listener (ELITEA_RUNTIME_PLATFORM_ADDRESS, which needs no
// runtime plane), and mints the per-claim worker token it verifies.
//
// elitea-vector calls it to learn which project a request's token is bound
// to, and which sources the token may use. It answers only the client
// certificate identities it is configured with, and it admits two kinds of
// token:
//
//   - A worker claim token ("elvc_…", TOKEN_KIND_WORKER_CLAIM), minted by
//     ClaimTokenIssuer when a worker claims an execution. Main keeps only its
//     SHA-256 (elitea_runtime.vector_claim_tokens, shared/0160). It is active
//     only while its claim is live and its execution is CLAIMED or RUNNING
//     with desired state RUNNING; it may use the sources recorded with it
//     (toolkit_index).
//
//   - A provider callback token (TOKEN_KIND_ENGINE_CALLBACK): a valid
//     signature, an active owner, a binding to an active project, an expiry
//     in the future, and a callback grant recorded for that project by the
//     minting facade (elitea_identity.callback_token_grant, shared/0159). A
//     personal access token with the same name, binding and expiry has no
//     grant and is inactive here. The grant's provider decides the one source
//     the token may use (ProviderSource); a provider with no source is
//     inactive. The DeepWiki and Inventory facades record a grant for every
//     bearer they mint (material.GrantingMinter).
//
//   - A platform token ("elvp_…", TOKEN_KIND_ENGINE_CALLBACK), minted by
//     elitea-main itself for its own agent-memory embedding and recall
//     (PlatformTokens, issue 1657). It is verified by its MAC and expiry
//     alone, names one project and the one source agent_memory, and has no
//     user identity.
//
// A server built with NewCallbackServer verifies callback tokens only: it is
// what the platform listener serves when the runtime plane is off, and there
// no worker claim exists to verify, so every claim token is inactive there.
package vectorintrospection

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"strconv"
	"strings"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// maxTokenBytes bounds a bearer string; elitea-vector sends no longer one.
const maxTokenBytes = 4096

// TokenValidator is the PAT validator (authcomposition.FormGraph): the
// signature, the token row and its owner, and the project binding.
type TokenValidator interface {
	ValidateToken(ctx context.Context, token string) (auth.User, error)
}

// CallbackFacts reads what makes a token a live callback token
// (*repos.CallbackTokenGrants).
type CallbackFacts interface {
	Facts(ctx context.Context, tokenID objectids.TokenID) (repos.CallbackTokenFacts, error)
}

// ClaimTokenFacts reads a live worker claim token by its hash
// (*repos.VectorClaimTokens).
type ClaimTokenFacts interface {
	Facts(ctx context.Context, tokenSHA256 [32]byte, intent repos.MemoryIntent) (repos.VectorClaimTokenFacts, error)
}

var (
	_ CallbackFacts   = (*repos.CallbackTokenGrants)(nil)
	_ ClaimTokenFacts = (*repos.VectorClaimTokens)(nil)
)

// providerSources maps the provider a callback grant records to the one
// source its tokens may use. Both facades record a grant for every bearer
// they mint (material.GrantingMinter): DeepWiki's for its build's and its
// queries' vectors, Inventory's for its own (ADR-0031 decision 7). Inventory
// `investigate`'s source-tool grant keeps the provider "inventory".
var providerSources = map[string]vectorv1.Source{
	"deepwiki":  vectorv1.Source_SOURCE_DEEPWIKI,
	"inventory": vectorv1.Source_SOURCE_INVENTORY,
}

// ProviderSource is the source a callback token minted by provider may use.
func ProviderSource(provider string) (vectorv1.Source, bool) {
	source, ok := providerSources[provider]
	return source, ok
}

// sourceKeywords maps the payload keyword stored with a claim token to the
// wire enum.
var sourceKeywords = map[string]vectorv1.Source{
	"toolkit_index": vectorv1.Source_SOURCE_TOOLKIT_INDEX,
	"deepwiki":      vectorv1.Source_SOURCE_DEEPWIKI,
	"inventory":     vectorv1.Source_SOURCE_INVENTORY,
	"memory":        vectorv1.Source_SOURCE_MEMORY,
}

// memoryIntent maps the wire intent to the repository's. An intent this build
// cannot name is no intent: no memory decision is made for it.
func memoryIntent(intent vectorv1.MemoryIntent) repos.MemoryIntent {
	switch intent {
	case vectorv1.MemoryIntent_MEMORY_INTENT_PERSONAL_READ:
		return repos.MemoryIntentPersonalRead
	case vectorv1.MemoryIntent_MEMORY_INTENT_PERSONAL_WRITE:
		return repos.MemoryIntentPersonalWrite
	case vectorv1.MemoryIntent_MEMORY_INTENT_PROJECT_WRITE:
		return repos.MemoryIntentProjectWrite
	case vectorv1.MemoryIntent_MEMORY_INTENT_SHARED_INDEX_WRITE:
		return repos.MemoryIntentSharedIndexWrite
	}
	return repos.MemoryIntentNone
}

// ObjectGUIDs answers the GUIDs that elitea-vector writes onto new points
// (ADR-0068, issue 4472), from the platform database
// (vectorguids.Resolver).
type ObjectGUIDs interface {
	Resolve(ctx context.Context, projectID int64, source vectorv1.Source, namespaceID string, toolkitID int64) (projectGUID, ownerGUID string, err error)
}

// Server is the introspection service.
type Server struct {
	vectorv1.UnimplementedTokenIntrospectionServiceServer

	validator   TokenValidator
	facts       CallbackFacts
	claimTokens ClaimTokenFacts
	clients     grpcauth.Allowlist
	logger      *slog.Logger
	platform    *PlatformTokens
	guids       ObjectGUIDs
}

// WithObjectGUIDs makes the server answer ResolveObjectGuids. Without it every
// answer is empty: new points are written without GUID keys, and the GUID pass
// adds them. It returns the server for chaining.
func (s *Server) WithObjectGUIDs(guids ObjectGUIDs) *Server {
	s.guids = guids
	return s
}

// WithPlatformTokens makes the server answer elitea-main's own platform
// tokens (PlatformTokens). Without it every platform token is inactive. It
// returns the server for chaining.
func (s *Server) WithPlatformTokens(tokens *PlatformTokens) *Server {
	s.platform = tokens
	return s
}

// NewServer builds a server that answers only the client identities in
// clients ("dns:<name>" or a spiffe:// URI, as workloadidentity spells
// them).
func NewServer(validator TokenValidator, facts CallbackFacts, claimTokens ClaimTokenFacts, clients []string, logger *slog.Logger) (*Server, error) {
	if validator == nil || facts == nil || claimTokens == nil {
		return nil, errors.New("vector token introspection requires a token validator, callback facts and claim token facts")
	}
	allowed, err := grpcauth.NewAllowlist(clients)
	if err != nil {
		return nil, fmt.Errorf("vector token introspection clients: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{validator: validator, facts: facts, claimTokens: claimTokens, clients: allowed, logger: logger}, nil
}

// NewCallbackServer builds a server that verifies provider callback tokens
// only, for a deployment with no runtime plane: no worker claims anything
// there, so no claim token can be live, and every one introspects inactive.
func NewCallbackServer(validator TokenValidator, facts CallbackFacts, clients []string, logger *slog.Logger) (*Server, error) {
	if validator == nil || facts == nil {
		return nil, errors.New("vector token introspection requires a token validator and callback facts")
	}
	allowed, err := grpcauth.NewAllowlist(clients)
	if err != nil {
		return nil, fmt.Errorf("vector token introspection clients: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{validator: validator, facts: facts, clients: allowed, logger: logger}, nil
}

// PlatformService is this server as the platform listener registers it,
// admitting the SAME client identities it answers itself.
func (s *Server) PlatformService() runtimegrpc.PlatformService {
	return runtimegrpc.PlatformService{
		Name:     vectorv1.TokenIntrospectionService_ServiceDesc.ServiceName,
		Clients:  s.clients,
		Register: func(registrar grpc.ServiceRegistrar) { vectorv1.RegisterTokenIntrospectionServiceServer(registrar, s) },
	}
}

// IntrospectToken answers whether request.Token is usable for vector access.
func (s *Server) IntrospectToken(ctx context.Context, request *vectorv1.IntrospectTokenRequest) (*vectorv1.IntrospectTokenResponse, error) {
	if _, err := s.clients.Authorize(ctx); err != nil {
		return nil, err
	}
	token := request.GetToken()
	if token == "" || len(token) > maxTokenBytes {
		return &vectorv1.IntrospectTokenResponse{}, nil
	}
	// A platform token is verified by its MAC alone: no PAT validator, no row.
	if strings.HasPrefix(token, PlatformTokenPrefix) {
		return s.platform.verify(token), nil
	}
	// A claim token never reaches the PAT validator, and a PAT never reaches
	// the claim token store.
	if strings.HasPrefix(token, ClaimTokenPrefix) {
		return s.introspectClaimToken(ctx, token, memoryIntent(request.GetMemoryIntent()))
	}
	return s.introspectCallbackToken(ctx, token)
}

func (s *Server) introspectClaimToken(ctx context.Context, token string, intent repos.MemoryIntent) (*vectorv1.IntrospectTokenResponse, error) {
	inactive := &vectorv1.IntrospectTokenResponse{}
	if s.claimTokens == nil {
		// NewCallbackServer: no runtime plane, so no live claim.
		return inactive, nil
	}
	hash, ok := HashClaimToken(token)
	if !ok {
		return inactive, nil
	}
	facts, err := s.claimTokens.Facts(ctx, hash, intent)
	if err != nil {
		if errors.Is(err, repos.ErrVectorClaimTokenFactsNotFound) {
			return inactive, nil
		}
		s.logger.WarnContext(ctx, "vector token introspection: claim token facts unavailable", "error", err)
		return nil, status.Error(codes.Unavailable, "Token validation is unavailable.")
	}
	sources := make([]vectorv1.Source, 0, len(facts.Sources))
	for _, keyword := range facts.Sources {
		source, known := sourceKeywords[keyword]
		if !known {
			// A keyword this build cannot name admits nothing rather than less.
			return inactive, nil
		}
		sources = append(sources, source)
	}
	if !facts.ProjectID.Valid() || !facts.ActorID.Valid() || len(sources) == 0 {
		return inactive, nil
	}
	return &vectorv1.IntrospectTokenResponse{
		Active:         true,
		ProjectId:      facts.ProjectID.String(),
		Principal:      userref.Ref(facts.ActorID),
		Kind:           vectorv1.TokenKind_TOKEN_KIND_WORKER_CLAIM,
		ExpiresAtUnix:  facts.ExpiresAt.Unix(),
		AllowedSources: sources,
		// Decided at this introspection, for the intent the request carried;
		// elitea-vector enforces both.
		PersonalMemoryAllowed:     facts.PersonalMemoryAllowed,
		ProjectMemoryWriteRefused: facts.ProjectMemoryWriteRefused,
		// The memory toolkits the claim was given, all of its own project;
		// elitea-vector refuses a memory request for any other toolkit.
		MemoryToolkitIds: toolkitIDTexts(facts.MemoryToolkits),
		// A token bound to no conversation needs no shared-write question;
		// the default (false) means "ask".
		ConversationUnbound: facts.ConversationUnbound,
	}, nil
}

func (s *Server) introspectCallbackToken(ctx context.Context, token string) (*vectorv1.IntrospectTokenResponse, error) {
	inactive := &vectorv1.IntrospectTokenResponse{}
	// A native token, refresh token or code is never a callback token.
	if strings.HasPrefix(token, "eln") {
		return inactive, nil
	}
	user, err := s.validator.ValidateToken(ctx, token)
	if err != nil {
		if errors.Is(err, auth.ErrCredentialRejected) {
			return inactive, nil
		}
		s.logger.WarnContext(ctx, "vector token introspection: validation unavailable", "error", err)
		return nil, status.Error(codes.Unavailable, "Token validation is unavailable.")
	}
	if user.TokenProjectID == nil || !user.TokenProjectID.Valid() ||
		user.TokenProjectActive == nil || !*user.TokenProjectActive {
		return inactive, nil
	}
	tokenID, err := objectids.ParseTokenID(user.TokenID)
	if err != nil || !tokenID.Valid() {
		return inactive, nil
	}
	userID, err := objectids.ParseUserID(user.UserID)
	if err != nil || !userID.Valid() {
		return inactive, nil
	}

	facts, err := s.facts.Facts(ctx, tokenID)
	if err != nil {
		if errors.Is(err, repos.ErrCallbackTokenFactsNotFound) {
			return inactive, nil
		}
		s.logger.WarnContext(ctx, "vector token introspection: callback facts unavailable", "error", err)
		return nil, status.Error(codes.Unavailable, "Token validation is unavailable.")
	}
	// The grant and the binding the validator read must agree.
	if facts.ProjectID != *user.TokenProjectID || facts.UserID != userID {
		return inactive, nil
	}
	source, ok := ProviderSource(facts.Provider)
	if !ok {
		return inactive, nil
	}
	return &vectorv1.IntrospectTokenResponse{
		Active:         true,
		ProjectId:      facts.ProjectID.String(),
		Principal:      userref.Ref(userID),
		Kind:           vectorv1.TokenKind_TOKEN_KIND_ENGINE_CALLBACK,
		ExpiresAtUnix:  facts.ExpiresAt.Unix(),
		AllowedSources: []vectorv1.Source{source},
	}, nil
}

// toolkitIDTexts writes toolkit ids as the canonical GUID text the wire message
// holds.
func toolkitIDTexts(ids []objectids.ToolkitID) []string {
	if ids == nil {
		return nil
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

// wireNumber reads the decimal number that a request of the number-to-GUID pass
// holds in a project or toolkit field (see vectorguids). Text that is no number
// reads as 0, which names no object.
func wireNumber(text string) int64 {
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil || number < 0 {
		return 0
	}
	return number
}

// ResolveObjectGuids answers the GUIDs of the project and of the owner of one
// namespace. Only the client identities of this server may ask. An object that
// does not exist is a normal answer with an empty GUID; only a failure to read
// the database is an error, and elitea-vector then writes without the keys.
//
// The request names the project and the toolkit by their old number, as decimal
// text: this is a question of the switch to GUIDs, asked about objects that
// have not been converted yet. elitea-vector no longer asks it.
func (s *Server) ResolveObjectGuids(ctx context.Context, request *vectorv1.ResolveObjectGuidsRequest) (*vectorv1.ResolveObjectGuidsResponse, error) {
	if _, err := s.clients.Authorize(ctx); err != nil {
		return nil, err
	}
	projectNumber := wireNumber(request.GetProjectId())
	if s.guids == nil || projectNumber <= 0 {
		return &vectorv1.ResolveObjectGuidsResponse{}, nil
	}
	project, owner, err := s.guids.Resolve(ctx, projectNumber, request.GetSource(), request.GetNamespaceId(), wireNumber(request.GetToolkitId()))
	if err != nil {
		s.logger.WarnContext(ctx, "vector token introspection: the GUIDs of a namespace could not be read", "error", err)
		return nil, status.Error(codes.Unavailable, "GUIDs are unavailable.")
	}
	return &vectorv1.ResolveObjectGuidsResponse{ProjectGuid: project, OwnerGuid: owner}, nil
}
