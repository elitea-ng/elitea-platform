// Package credentialgrpc serves elitea.gateway.v1.ProviderCredentialService
// on elitea-main's platform listener (issue #2973): the one door through
// which the LLM gateway receives the plaintext of a provider credential.
// elitea-main alone holds the vault master key; the gateway receives the
// secret of the rows it chose for the GatewayService call it is serving, and
// nothing else.
//
// Every request passes, in this order:
//
//  1. the caller's workload identity (grpcauth.Allowlist,
//     ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS), checked again here
//     whatever the listener's policy did;
//  2. the shape of the request (bounded, no row twice);
//  3. the credential grant: Main's MAC, not expired (gatewaygrant). A refused
//     grant resolves nothing and is logged with its call id and reason;
//  4. for each row, the owner rule, decided from Main's OWN copy of the row:
//     the grant's project owns it; or the public project owns it and it is
//     published (shared = true); or the public project owns it and a
//     published model that is granted to the grant's project links it (the
//     model-owner rule the gateway applies to a published model). A row of
//     any other project is refused before it is read;
//  5. the grant's scope (issue #3501, call_rows.go): a ScopeNone grant
//     resolves no row at all; a ScopeModel grant resolves only a row the
//     bound model can use; a ScopeProject grant adds nothing to step 4;
//  6. only then the vault of the owning project, through
//     storage.SecretVaultLoader, for the references the stored row names.
//     Nothing in the request names a reference or a field value.
//
// Refusals are typed codes in the response. A gRPC status is returned only
// for an unauthenticated or unlisted peer, a malformed request, or a database
// or vault that cannot be read now (Unavailable).
//
// No decrypted value is cached here: each call loads each owner's vault at
// most once, and the handler keeps no reference to it after the call
// returns (the snapshot is then garbage).
//
// The grant binds a call to its project, user, expiry and scope. Main cannot
// know at mint time which rows the gateway will pick, so a model call binds
// the model the caller asked for, and Main decides here which rows that
// model can use (call_rows.go). Only the two multipart routes, whose body
// streams past the edge, keep a project-scoped grant: it reaches the rows
// any call of that project may use, and nothing of any other project.
package credentialgrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

// ClientsEnv lists the workload identities admitted to the service.
const ClientsEnv = "ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS"

// MaxCredentials bounds one batch.
const MaxCredentials = 64

// Outcomes of the resolution counter (label outcome). A bounded set: no
// project, row or field value ever becomes a label.
const (
	OutcomeResolved       = "resolved"
	OutcomeNotFound       = "not_found"
	OutcomeNotPermitted   = "not_permitted"
	OutcomeSecretMissing  = "secret_missing"
	OutcomeLiteralRefused = "literal_refused"
	OutcomeGrantRefused   = "grant_refused"
	OutcomeUnavailable    = "unavailable"
)

// metricResolutions is the counter; the Prometheus exporter writes it as
// elitea_provider_credential_resolutions_total.
const metricResolutions = "elitea.provider_credential.resolutions"

// The secret-bearing fields of an ai_credentials row (the gateway's
// credentialData) and of a guardrail detector (the gateway's adapters).
const (
	FieldAPIKey             = "api_key"
	FieldAWSSecretAccessKey = "aws_secret_access_key"
	FieldVertexCredentials  = "vertex_credentials"
)

// GuardrailSecretFields are the detector fields that hold a secret reference.
var GuardrailSecretFields = []string{
	"auth_secret", "api_key_secret", "access_key_id_secret",
	"secret_access_key_secret", "session_token_secret", "credentials_secret",
}

// ErrRowNotFound is a row the reader did not find: absent, not status_ok, in
// a schema that does not exist, or (for a guardrail) not enabled.
var ErrRowNotFound = errors.New("credential row not found")

// CredentialRow is one stored ai_credentials row, as Main reads it.
type CredentialRow struct {
	// ConfigurationID is the id of the row, a GUID.
	ConfigurationID string
	Title           string
	// Type is the row's type column (open_ai, azure_open_ai, ...).
	Type   string
	Shared bool
	Data   []byte
}

// RowReader reads the rows the handler decides from. Every method reads
// Main's database; none takes a value the gateway sent beyond the row's
// identity.
type RowReader interface {
	// CredentialRow reads the status_ok ai_credentials row of ownerProjectID
	// whose configuration id is configurationID, or ErrRowNotFound.
	CredentialRow(ctx context.Context, ownerProjectID objectids.ProjectID, configurationID string) (CredentialRow, error)
	// PublishedModelLinks reads, once, the published (shared, status_ok)
	// model rows of the public project that are granted to callerProjectID,
	// and returns a matcher: does one of them link row with private:false?
	PublishedModelLinks(ctx context.Context, publicProjectID, callerProjectID objectids.ProjectID) (func(CredentialRow) bool, error)
	// GuardrailRow returns the data of the enabled guardrail row with id
	// guardrailID, or ErrRowNotFound.
	GuardrailRow(ctx context.Context, guardrailID string) ([]byte, error)
	// CallRows reads, once per call, what a ScopeModel grant for model
	// admits for callerProjectID (call_rows.go). model is the caller's
	// request value: it is matched, never interpolated.
	CallRows(ctx context.Context, publicProjectID, callerProjectID objectids.ProjectID, model string) (*CallRowSet, error)
}

// GrantVerifier verifies a credential grant and its scope token
// (gatewaygrant.Verifier).
type GrantVerifier interface {
	Verify(encoded string) (gatewaygrant.Claims, error)
	ApplyScope(claims gatewaygrant.Claims, grant, scope string) (gatewaygrant.Claims, error)
}

// Config builds a Server. Every dependency is required: a nil one is a
// construction error, never a service that admits or refuses everything.
type Config struct {
	Rows    RowReader
	Vaults  storage.SecretVaultLoader
	Grants  GrantVerifier
	Clients grpcauth.Allowlist
	// PublicProjectID is the operator-configured public project. A valid GUID.
	PublicProjectID objectids.ProjectID
	// PublicProjectFor answers GetPublicProject: the public project for the
	// value that the gateway holds in ELITEA_AI_PROJECT_ID. Nil serves the public
	// project of this server for an empty value, a GUID as it is and refuses
	// anything else.
	PublicProjectFor func(ctx context.Context, value string) (objectids.ProjectID, string, error)
	// Logger and Meter may be nil for the default logger and global meter.
	Logger *slog.Logger
	Meter  metric.Meter
	// HostsRequirement reads the administrator setting "a project secret needs
	// a list of allowed hosts". Nil means the setting does not exist here.
	HostsRequirement secrethosts.Requirement
}

// Server is the service.
type Server struct {
	gatewayv1.UnimplementedProviderCredentialServiceServer

	requireHosts secrethosts.Requirement
	rows         RowReader
	vaults       storage.SecretVaultLoader
	grants       GrantVerifier
	clients      grpcauth.Allowlist
	public       objectids.ProjectID
	publicFor    func(ctx context.Context, value string) (objectids.ProjectID, string, error)
	logger       *slog.Logger
	outcomes     metric.Int64Counter
}

// NewServer builds the service.
func NewServer(cfg Config) (*Server, error) {
	for name, dependency := range map[string]any{"row reader": cfg.Rows, "vault loader": cfg.Vaults, "grant verifier": cfg.Grants} {
		if isNil(dependency) {
			return nil, fmt.Errorf("provider credential service requires a %s", name)
		}
	}
	if !cfg.Clients.Configured() {
		return nil, errors.New("provider credential service requires at least one client identity")
	}
	if !cfg.PublicProjectID.Valid() {
		return nil, errors.New("provider credential service requires the public project id")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Meter == nil {
		cfg.Meter = otel.Meter("elitea-main")
	}
	outcomes, err := cfg.Meter.Int64Counter(metricResolutions,
		metric.WithDescription("Provider credential and guardrail secret resolutions for the LLM gateway, by outcome."))
	if err != nil {
		// The service still works; only its counter is missing, and the log
		// says so.
		cfg.Logger.Warn("provider credential resolution counter not registered", "metric", metricResolutions, "error", err)
		outcomes = nil
	}
	publicFor := cfg.PublicProjectFor
	if publicFor == nil {
		public := cfg.PublicProjectID
		publicFor = func(_ context.Context, value string) (objectids.ProjectID, string, error) {
			return upgradesettings.PublicProjectFor(value, public, nil, nil)
		}
	}
	return &Server{
		publicFor:    publicFor,
		requireHosts: cfg.HostsRequirement,
		rows:         cfg.Rows, vaults: cfg.Vaults, grants: cfg.Grants, clients: cfg.Clients,
		public: cfg.PublicProjectID, logger: cfg.Logger, outcomes: outcomes,
	}, nil
}

// isNil reports a nil interface or an interface holding a nil pointer, map,
// func, channel or slice (the typed-nil case).
func isNil(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Chan, reflect.Slice, reflect.Interface:
		return v.IsNil()
	default:
		return false
	}
}

// PlatformService is the service as the platform listener registers it.
func (s *Server) PlatformService() runtimegrpc.PlatformService {
	return runtimegrpc.PlatformService{
		Name:    gatewayv1.ProviderCredentialService_ServiceDesc.ServiceName,
		Clients: s.clients,
		Register: func(registrar grpc.ServiceRegistrar) {
			gatewayv1.RegisterProviderCredentialServiceServer(registrar, s)
		},
	}
}

var (
	uuidPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	labelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

func validConfigurationID(id string) bool {
	_, ok := objectids.Param[objectids.ConfigurationID](id)
	return ok
}

// ResolveProviderCredentials resolves a batch of rows.
func (s *Server) ResolveProviderCredentials(ctx context.Context, request *gatewayv1.ResolveProviderCredentialsRequest) (*gatewayv1.ResolveProviderCredentialsResponse, error) {
	if _, err := s.clients.Authorize(ctx); err != nil {
		return nil, err
	}
	refs := request.GetCredentials()
	if len(refs) == 0 || len(refs) > MaxCredentials {
		return nil, status.Errorf(codes.InvalidArgument, "the request must name 1 to %d credentials", MaxCredentials)
	}
	seen := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		owner, ok := objectids.Param[objectids.ProjectID](ref.GetOwnerProjectId())
		if !ok || !validConfigurationID(ref.GetConfigurationId()) {
			return nil, status.Error(codes.InvalidArgument, "a credential reference is malformed")
		}
		key := owner.String() + "\x00" + ref.GetConfigurationId()
		if _, dup := seen[key]; dup {
			return nil, status.Error(codes.InvalidArgument, "a credential is named twice")
		}
		seen[key] = struct{}{}
	}
	claims, ok := s.verifyGrant(ctx, request.GetGrant(), request.GetGrantScope())
	if !ok {
		return &gatewayv1.ResolveProviderCredentialsResponse{GrantStatus: gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_REFUSED}, nil
	}
	call := newResolution(s, claims)
	out := make([]*gatewayv1.ResolvedProviderCredential, 0, len(refs))
	for _, ref := range refs {
		// Every owner parsed in the loop above, so the parse cannot fail here.
		owner, _ := objectids.Param[objectids.ProjectID](ref.GetOwnerProjectId())
		material, refusal, err := call.credential(ctx, owner, ref.GetConfigurationId())
		if err != nil {
			s.count(ctx, OutcomeUnavailable)
			s.logger.WarnContext(ctx, "provider credential resolution unavailable", "call_id", claims.CallID, "error_class", errorClass(err))
			return nil, status.Error(codes.Unavailable, "the credential store cannot be read now; retry")
		}
		s.count(ctx, outcomeOf(refusal))
		out = append(out, &gatewayv1.ResolvedProviderCredential{
			Credential: &gatewayv1.ProviderCredentialRef{OwnerProjectId: ref.GetOwnerProjectId(), ConfigurationId: ref.GetConfigurationId()},
			Refusal:    refusal,
			Material:   material,
		})
	}
	return &gatewayv1.ResolveProviderCredentialsResponse{
		GrantStatus: gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED,
		Credentials: out,
	}, nil
}

// ResolveGuardrailSecret resolves one secret field of one guardrail detector
// from the public project's vault.
func (s *Server) ResolveGuardrailSecret(ctx context.Context, request *gatewayv1.ResolveGuardrailSecretRequest) (*gatewayv1.ResolveGuardrailSecretResponse, error) {
	if _, err := s.clients.Authorize(ctx); err != nil {
		return nil, err
	}
	if !uuidPattern.MatchString(request.GetGuardrailId()) || !labelPattern.MatchString(request.GetDetector()) ||
		!slices.Contains(GuardrailSecretFields, request.GetField()) {
		return nil, status.Error(codes.InvalidArgument, "the guardrail reference is malformed")
	}
	claims, ok := s.verifyGrant(ctx, request.GetGrant(), request.GetGrantScope())
	if !ok {
		return &gatewayv1.ResolveGuardrailSecretResponse{GrantStatus: gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_REFUSED}, nil
	}
	secret, refusal, err := newResolution(s, claims).guardrail(ctx, request.GetGuardrailId(), request.GetDetector(), request.GetField())
	if err != nil {
		s.count(ctx, OutcomeUnavailable)
		s.logger.WarnContext(ctx, "guardrail secret resolution unavailable", "call_id", claims.CallID, "error_class", errorClass(err))
		return nil, status.Error(codes.Unavailable, "the credential store cannot be read now; retry")
	}
	s.count(ctx, outcomeOf(refusal))
	return &gatewayv1.ResolveGuardrailSecretResponse{
		GrantStatus: gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED,
		Refusal:     refusal,
		Secret:      secret,
	}, nil
}

// GetPublicProject implements ProviderCredentialServiceServer. It answers which
// project is the public project for the value the gateway holds, so that the
// gateway, which may read nothing in centry, never names another project than
// this server. A value that names no project is a FailedPrecondition with the
// reason in plain words.
func (s *Server) GetPublicProject(ctx context.Context, request *gatewayv1.GetPublicProjectRequest) (*gatewayv1.GetPublicProjectResponse, error) {
	if _, err := s.clients.Authorize(ctx); err != nil {
		return nil, err
	}
	value := strings.TrimSpace(request.GetValue())
	if len(value) > 64 {
		return nil, status.Error(codes.InvalidArgument, "the value is not a project id")
	}
	id, note, err := s.publicFor(ctx, value)
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	response := &gatewayv1.GetPublicProjectResponse{Note: note}
	if id.Valid() {
		response.ProjectId = id.String()
	}
	return response, nil
}

func (s *Server) verifyGrant(ctx context.Context, encoded, scope string) (gatewaygrant.Claims, bool) {
	claims, err := s.grants.Verify(encoded)
	if err != nil {
		s.count(ctx, OutcomeGrantRefused)
		// The call id only, never the grant: it is safe to log, and a
		// malformed grant has none.
		s.logger.WarnContext(ctx, "credential grant refused", "call_id", claims.CallID, "reason", gatewaygrant.Reason(err))
		return gatewaygrant.Claims{}, false
	}
	// The token must be present and verify for this grant: a missing, forged
	// or swapped one refuses the grant rather than widening it to the project
	// scope (issue #3558).
	scoped, err := s.grants.ApplyScope(claims, encoded, scope)
	if err != nil {
		s.count(ctx, OutcomeGrantRefused)
		reason := "scope"
		if errors.Is(err, gatewaygrant.ErrScopeMissing) {
			reason = "scope_missing"
		}
		s.logger.WarnContext(ctx, "credential grant refused", "call_id", claims.CallID, "reason", reason)
		return gatewaygrant.Claims{}, false
	}
	return scoped, true
}

func (s *Server) count(ctx context.Context, outcome string) {
	if s.outcomes == nil {
		return
	}
	s.outcomes.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

func outcomeOf(refusal gatewayv1.CredentialRefusal) string {
	switch refusal {
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_FOUND:
		return OutcomeNotFound
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED:
		return OutcomeNotPermitted
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_SECRET_MISSING:
		return OutcomeSecretMissing
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_LITERAL_REFUSED:
		return OutcomeLiteralRefused
	default:
		return OutcomeResolved
	}
}

// errorClass names a failure without its text: a database or vault error can
// carry a statement or a path, and neither belongs in a log line here.
func errorClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "context"
	case errors.Is(err, storage.ErrContentUnavailable):
		return "vault"
	default:
		return "database"
	}
}

// resolution is one call: its verified claims, the vaults it opened and the
// published models it read. They live for the call only.
type resolution struct {
	s      *Server
	claims gatewaygrant.Claims
	vaults map[objectids.ProjectID]storage.SecretVault
	// lends is the published-model matcher, read at most once per call.
	lends func(CredentialRow) bool
	// callRows is what a ScopeModel grant admits, read at most once per
	// call.
	callRows *CallRowSet
}

func newResolution(s *Server, claims gatewaygrant.Claims) *resolution {
	return &resolution{s: s, claims: claims, vaults: map[objectids.ProjectID]storage.SecretVault{}}
}

var (
	refusalNone          = gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_UNSPECIFIED
	refusalNotFound      = gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_FOUND
	refusalNotPermitted  = gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED
	refusalSecretMissing = gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_SECRET_MISSING
)

// credential decides and resolves one row. The returned error is an outage;
// a refusal is the second value.
func (r *resolution) credential(ctx context.Context, owner objectids.ProjectID, configurationID string) (map[string]string, gatewayv1.CredentialRefusal, error) {
	caller := r.claims.ProjectID
	// The owner rule, first half: no other project's schema is read at all.
	// The public project is the same constant the gateway reads, never a
	// request value.
	if owner != caller && owner != r.s.public {
		return nil, refusalNotPermitted, nil
	}
	// A call that resolves no credential reads no row.
	if r.claims.Scope == gatewaygrant.ScopeNone {
		return nil, refusalNotPermitted, nil
	}
	row, err := r.s.rows.CredentialRow(ctx, owner, configurationID)
	if errors.Is(err, ErrRowNotFound) {
		return nil, refusalNotFound, nil
	}
	if err != nil {
		return nil, refusalNone, err
	}
	if owner != caller && !row.Shared {
		// An unpublished public row: only a published model granted to the
		// caller may lend it (the gateway's model-owner rule).
		if r.lends == nil {
			lends, err := r.s.rows.PublishedModelLinks(ctx, r.s.public, caller)
			if err != nil {
				return nil, refusalNone, err
			}
			r.lends = lends
		}
		if !r.lends(row) {
			return nil, refusalNotPermitted, nil
		}
	}
	if admitted, err := r.callAdmits(ctx, owner, row); err != nil || !admitted {
		return nil, refusalNotPermitted, err
	}
	fields, ok := storedSecretFields(row.Data)
	if !ok {
		// The gateway skips a row it cannot decode; it is not a usable row.
		return nil, refusalNotFound, nil
	}
	// Where the row's secrets are sent: a secret with a list of allowed hosts
	// resolves only when every one of them is on it (issue 4105).
	dests, destsKnown := rowDestinations(row)
	material := make(map[string]string, len(fields))
	// A fixed order, so a row whose fields fail differently answers the
	// same outcome on every call.
	for _, name := range []string{FieldAPIKey, FieldAWSSecretAccessKey, FieldVertexCredentials} {
		stored, present := fields[name]
		if !present {
			continue
		}
		plain, refusal, err := r.resolveFor(ctx, owner, stored, dests, destsKnown)
		if err != nil || refusal != refusalNone {
			clearMaterial(material)
			return nil, refusal, err
		}
		material[name] = plain
	}
	return material, refusalNone, nil
}

// callAdmits applies the grant's scope to a row the owner rule admitted
// (issue #3501). A ScopeProject grant admits it; a ScopeModel grant admits
// it only when the bound model can use it.
func (r *resolution) callAdmits(ctx context.Context, owner objectids.ProjectID, row CredentialRow) (bool, error) {
	switch r.claims.Scope {
	case gatewaygrant.ScopeProject:
		return true, nil
	case gatewaygrant.ScopeModel:
		if r.callRows == nil {
			rows, err := r.s.rows.CallRows(ctx, r.s.public, r.claims.ProjectID, r.claims.Model)
			if err != nil {
				return false, err
			}
			r.callRows = rows
		}
		return r.callRows.Admits(owner, row), nil
	default:
		return false, nil
	}
}

// guardrail resolves one detector field of a guardrail row against the
// public project's vault. A ScopeNone grant (a call that dispatches no
// model, so runs no guardrail) resolves none.
func (r *resolution) guardrail(ctx context.Context, guardrailID, detector, field string) (string, gatewayv1.CredentialRefusal, error) {
	if r.claims.Scope == gatewaygrant.ScopeNone {
		return "", refusalNotPermitted, nil
	}
	data, err := r.s.rows.GuardrailRow(ctx, guardrailID)
	if errors.Is(err, ErrRowNotFound) {
		return "", refusalNotFound, nil
	}
	if err != nil {
		return "", refusalNone, err
	}
	stored, scoped, ok := guardrailSecretField(data, detector, field)
	if !ok {
		// Also a row whose project_ids hold an entry that is not a GUID: the
		// gateway rejects such a row, so it never runs for any call.
		return "", refusalNotFound, nil
	}
	if len(scoped) > 0 && !slices.Contains(scoped, r.claims.ProjectID) {
		// The row is scoped to projects and the grant's is not one of them:
		// the gateway never runs this row for the call.
		return "", refusalNotPermitted, nil
	}
	if _, isRef := secretReference(stored); !isRef {
		// The authoring surface and the gateway accept only a reference
		// here, so a literal is a row written around them.
		return "", gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_LITERAL_REFUSED, nil
	}
	return r.resolve(ctx, r.s.public, stored)
}

// resolve turns one stored value into its plaintext against the owner's
// vault. A value that is not a {{secret.NAME}} reference is returned
// verbatim (today's behaviour; the literal policy of #2964 applies here once
// it lands).
func (r *resolution) resolve(ctx context.Context, owner objectids.ProjectID, stored string) (string, gatewayv1.CredentialRefusal, error) {
	return r.resolveFor(ctx, owner, stored, nil, false)
}

// boundLookup is what a vault offers that answers a secret with a list of
// allowed hosts (centrysecrets.Vault).
type boundLookup interface {
	LookupBound(string) (centrysecrets.Secret, error)
}

// rowDestinations is where the secrets of a credential row are sent: the
// hosts its type declares and every address its data holds. known is false for
// a row type that declares none.
func rowDestinations(row CredentialRow) ([]string, bool) {
	var doc map[string]any
	if len(row.Data) > 0 && json.Unmarshal(row.Data, &doc) != nil {
		return nil, false
	}
	declared, kind := secrethosts.Declare(row.Type, doc)
	if kind != secrethosts.DeclHosts {
		return nil, false
	}
	return secrethosts.Merge(declared, secrethosts.DestinationsIn(doc)), true
}

// resolveFor is resolve for a value that is sent to dests (known: they are the
// complete list). A secret with a list of allowed hosts is refused when they
// are not known or one of them is not on the list.
func (r *resolution) resolveFor(ctx context.Context, owner objectids.ProjectID, stored string, dests []string, known bool) (string, gatewayv1.CredentialRefusal, error) {
	name, isRef := secretReference(stored)
	if !isRef {
		return stored, refusalNone, nil
	}
	vault, ok := r.vaults[owner]
	if !ok {
		loaded, err := r.s.vaults.LoadProjectVault(ctx, owner)
		if errors.Is(err, storage.ErrVaultAbsent) {
			return "", refusalSecretMissing, nil
		}
		if err != nil {
			return "", refusalNone, err
		}
		vault = loaded
		r.vaults[owner] = vault
	}
	var (
		secret centrysecrets.Secret
		err    error
	)
	if bound, ok := vault.(boundLookup); ok && known {
		secret, err = bound.LookupBound(name)
	} else {
		secret, err = vault.Lookup(name)
	}
	if errors.Is(err, centrysecrets.ErrSecretNotFound) || errors.Is(err, centrysecrets.ErrInvalidSecret) {
		return "", refusalSecretMissing, nil
	}
	if errors.Is(err, centrysecrets.ErrSecretBound) {
		return "", refusalNotPermitted, nil
	}
	if err != nil {
		return "", refusalNone, fmt.Errorf("%w: vault lookup", storage.ErrContentUnavailable)
	}
	if len(secret.AllowedHosts) > 0 {
		if checkErr := secrethosts.Check(name, secret.AllowedHosts, dests); checkErr != nil {
			r.s.logger.WarnContext(ctx, "gateway credential: a secret with a list of allowed hosts was refused", "code", refusalCode(checkErr), "reason", checkErr.Error())
			return "", refusalNotPermitted, nil
		}
	}
	if requireErr := secrethosts.RequireList(ctx, r.s.requireHosts, name, secret.AllowedHosts); requireErr != nil {
		r.s.logger.WarnContext(ctx, "gateway credential: a secret without a list of allowed hosts was refused", "code", refusalCode(requireErr), "reason", requireErr.Error())
		return "", refusalNotPermitted, nil
	}
	return secret.Value, refusalNone, nil
}

func clearMaterial(material map[string]string) {
	for name := range material {
		delete(material, name)
	}
}

// secretReference reports whether value is a {{secret.NAME}} reference, the
// gateway's own test (parseSecretRef).
func secretReference(value string) (string, bool) {
	const prefix, suffix = "{{secret.", "}}"
	if strings.HasPrefix(value, prefix) && strings.HasSuffix(value, suffix) && len(value) > len(prefix)+len(suffix) {
		return strings.TrimSuffix(strings.TrimPrefix(value, prefix), suffix), true
	}
	return "", false
}

// noValueSentinel is the stored "no value" of a credential field.
const noValueSentinel = "-"

func storedValue(raw string) string {
	if raw == noValueSentinel {
		return ""
	}
	return raw
}

// jsonText is a field stored as a JSON string or as a nested JSON object
// (vertex_credentials): the object is kept as its JSON text.
type jsonText string

func (t *jsonText) UnmarshalJSON(raw []byte) error {
	if len(raw) == 0 || string(raw) == "null" {
		*t = ""
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		*t = jsonText(s)
		return nil
	}
	*t = jsonText(raw)
	return nil
}

// credentialFields is the secret-bearing part of a row's data, decoded with
// the gateway's field types so a row it cannot decode is not served here
// either.
type credentialFields struct {
	APIKey             string   `json:"api_key"`
	APIToken           string   `json:"api_token"`
	AWSSecretAccessKey string   `json:"aws_secret_access_key"`
	VertexCredentials  jsonText `json:"vertex_credentials"`
}

// storedSecretFields returns the stored value of each secret-bearing field
// that holds one: api_key (or the legacy api_token), aws_secret_access_key
// and vertex_credentials. ok is false for data that does not decode.
func storedSecretFields(data []byte) (map[string]string, bool) {
	var d credentialFields
	if len(data) > 0 {
		if err := json.Unmarshal(data, &d); err != nil {
			return nil, false
		}
	}
	out := map[string]string{}
	apiKey := storedValue(d.APIKey)
	if apiKey == "" {
		apiKey = storedValue(d.APIToken)
	}
	for name, value := range map[string]string{
		FieldAPIKey:             apiKey,
		FieldAWSSecretAccessKey: storedValue(d.AWSSecretAccessKey),
		FieldVertexCredentials:  storedValue(string(d.VertexCredentials)),
	} {
		if value != "" {
			out[name] = value
		}
	}
	return out, true
}

// guardrailSecretField finds detector's field in a guardrail row's data, and
// the project ids the row is scoped to (empty: every project). A detector is
// named by its name, or by its type when it has none (the gateway's
// parseDetector).
func guardrailSecretField(data []byte, detector, field string) (string, []objectids.ProjectID, bool) {
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", nil, false
	}
	g, _ := doc["guardrail"].(map[string]any)
	detectors, _ := g["detectors"].([]any)
	for _, raw := range detectors {
		obj, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name, _ := obj["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			name, _ = obj["type"].(string)
		}
		if name != detector {
			continue
		}
		value, ok := obj[field].(string)
		if !ok || value == "" {
			return "", nil, false
		}
		projects, ok := guardrailProjects(doc)
		return value, projects, ok
	}
	return "", nil, false
}

// guardrailProjects reads scope.project_ids (or a top-level project_ids when
// there is no scope object) as the gateway reads it: an array of canonical
// project GUID strings. One entry that is not one rejects the row, so the
// answer is false then (a number counts as such an entry).
func guardrailProjects(doc map[string]any) ([]objectids.ProjectID, bool) {
	scope, _ := doc["scope"].(map[string]any)
	if len(scope) == 0 {
		scope = doc
	}
	field, present := scope["project_ids"]
	if !present || field == nil {
		return nil, true
	}
	raw, isList := field.([]any)
	if !isList {
		return nil, false
	}
	out := make([]objectids.ProjectID, 0, len(raw))
	for _, v := range raw {
		text, isText := v.(string)
		id, ok := objectids.Param[objectids.ProjectID](text)
		if !isText || !ok {
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

// refusalCode is the fault code of a secrethosts refusal, for the log line.
func refusalCode(err error) string {
	var refusal *secrethosts.Refusal
	if errors.As(err, &refusal) {
		return string(refusal.Code())
	}
	return ""
}
