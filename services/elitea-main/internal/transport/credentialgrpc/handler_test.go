package credentialgrpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
)

// The three projects the tests name, by GUID.
var (
	callerProject = objectids.ProjectIDFromTestNumber(7)
	publicProject = objectids.ProjectIDFromTestNumber(1)
	otherProject  = objectids.ProjectIDFromTestNumber(9)
)

const (
	gatewayPeer  = "elitea-llm-gateway"
	rowOwn       = "11111111-1111-4111-8111-111111111111"
	rowShared    = "22222222-2222-4222-8222-222222222222"
	rowUnshared  = "33333333-3333-4333-8333-333333333333"
	rowOther     = "44444444-4444-4444-8444-444444444444"
	rowUnshared2 = "66666666-6666-4666-8666-666666666666"
	guardrailID  = "55555555-5555-4555-8555-555555555555"
)

type rowKey struct {
	owner objectids.ProjectID
	id    string
}

// fakeRows serves rows from memory and records every read.
type fakeRows struct {
	mu         sync.Mutex
	rows       map[rowKey]CredentialRow
	linked     map[string]bool // by title, for PublishedModelLinks
	guardrails map[string][]byte
	reads      []rowKey
	modelReads int
	// callRows is the CallRows answer by model; callReads counts the reads.
	callRows  map[string]*CallRowSet
	callReads int
	err       error
}

func (f *fakeRows) CredentialRow(_ context.Context, owner objectids.ProjectID, id string) (CredentialRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, rowKey{owner, id})
	if f.err != nil {
		return CredentialRow{}, f.err
	}
	row, ok := f.rows[rowKey{owner, id}]
	if !ok {
		return CredentialRow{}, ErrRowNotFound
	}
	return row, nil
}

func (f *fakeRows) PublishedModelLinks(_ context.Context, public objectids.ProjectID, caller objectids.ProjectID) (func(CredentialRow) bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modelReads++
	if public != publicProject || caller != callerProject {
		return func(CredentialRow) bool { return false }, nil
	}
	linked := f.linked
	return func(row CredentialRow) bool { return linked[row.Title] }, nil
}

// CallRows serves the per-model sets from memory and counts the reads.
func (f *fakeRows) CallRows(_ context.Context, public objectids.ProjectID, caller objectids.ProjectID, model string) (*CallRowSet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callReads++
	if f.err != nil {
		return nil, f.err
	}
	set := f.callRows[model]
	if set == nil || public != publicProject || caller != callerProject {
		return &CallRowSet{}, nil
	}
	return set, nil
}

func (f *fakeRows) GuardrailRow(_ context.Context, id string) ([]byte, error) {
	data, ok := f.guardrails[id]
	if !ok {
		return nil, ErrRowNotFound
	}
	return data, nil
}

// spyVaults records every vault load: a refused row must never cause one.
type spyVaults struct {
	mu      sync.Mutex
	secrets map[objectids.ProjectID]map[string]string
	loads   []objectids.ProjectID
}

func (s *spyVaults) LoadProjectVault(_ context.Context, project objectids.ProjectID) (storage.SecretVault, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads = append(s.loads, project)
	secrets, ok := s.secrets[project]
	if !ok {
		return nil, storage.ErrVaultAbsent
	}
	return fakeVault(secrets), nil
}

func (s *spyVaults) LoadAdminVault(context.Context) (storage.SecretVault, error) {
	return nil, errors.New("the admin vault is never read")
}

type fakeVault map[string]string

func (v fakeVault) Lookup(name string) (centrysecrets.Secret, error) {
	value, ok := v[name]
	if value == "<broken>" {
		return centrysecrets.Secret{}, errors.New("vault entry cannot be read")
	}
	if !ok {
		return centrysecrets.Secret{}, centrysecrets.ErrSecretNotFound
	}
	return centrysecrets.Secret{Value: value}, nil
}
func (v fakeVault) LookupRegular(name string) (centrysecrets.Secret, error)   { return v.Lookup(name) }
func (v fakeVault) LookupProjectID(name string) (centrysecrets.Secret, error) { return v.Lookup(name) }
func (v fakeVault) LookupRegularProjectID(name string) (centrysecrets.Secret, error) {
	return v.Lookup(name)
}
func (v fakeVault) LookupRegularInteger(name string) (centrysecrets.Secret, error) {
	return v.Lookup(name)
}

// fixedGrants accepts exactly one grant string.
type fixedGrants struct{ claims gatewaygrant.Claims }

func (g fixedGrants) Verify(encoded string) (gatewaygrant.Claims, error) {
	if encoded != "good-grant" {
		return gatewaygrant.Claims{CallID: "c0ffee"}, gatewaygrant.ErrSignature
	}
	return g.claims, nil
}

// ApplyScope refuses no token (as the real verifier does since issue #3558)
// and any token but "good-scope".
func (g fixedGrants) ApplyScope(claims gatewaygrant.Claims, _, scope string) (gatewaygrant.Claims, error) {
	if scope == "" {
		return gatewaygrant.Claims{}, gatewaygrant.ErrScopeMissing
	}
	if scope != "good-scope" {
		return gatewaygrant.Claims{}, gatewaygrant.ErrScope
	}
	return claims, nil
}

type fixture struct {
	server  *Server
	rows    *fakeRows
	vaults  *spyVaults
	logs    *strings.Builder
	metrics *sdkmetric.ManualReader
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	rows := &fakeRows{
		rows: map[rowKey]CredentialRow{
			{callerProject, rowOwn}:      {ConfigurationID: rowOwn, Title: "own", Data: []byte(`{"api_key":"{{secret.own_key}}","aws_secret_access_key":"{{secret.own_aws}}","vertex_credentials":{"type":"service_account"}}`)},
			{publicProject, rowShared}:   {ConfigurationID: rowShared, Title: "platform", Shared: true, Data: []byte(`{"api_key":"{{secret.platform_key}}"}`)},
			{publicProject, rowUnshared}: {ConfigurationID: rowUnshared, Title: "private-platform", Data: []byte(`{"api_key":"{{secret.private_key}}"}`)},
			{otherProject, rowOther}:     {ConfigurationID: rowOther, Title: "theirs", Shared: true, Data: []byte(`{"api_key":"{{secret.their_key}}"}`)},
		},
		linked: map[string]bool{},
		guardrails: map[string][]byte{
			guardrailID: []byte(`{"guardrail":{"stage":"input","detectors":[{"type":"http","name":"moderator","url":"https://guard.example","auth_secret":"{{secret.guard_token}}"}]}}`),
		},
	}
	vaults := &spyVaults{secrets: map[objectids.ProjectID]map[string]string{
		callerProject: {"own_key": "sk-own", "own_aws": "aws-own"},
		publicProject: {"platform_key": "sk-platform", "private_key": "sk-private", "guard_token": "guard-plain"},
		otherProject:  {"their_key": "sk-theirs"},
	}}
	logs := &strings.Builder{}
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + gatewayPeer})
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(Config{
		Rows: rows, Vaults: vaults, Clients: clients, PublicProjectID: publicProject,
		Grants: fixedGrants{claims: gatewaygrant.Claims{ProjectID: callerProject, UserID: objectids.UserIDFromTestNumber(3), CallID: "abc123", NotAfter: time.Now().Add(time.Minute), Scope: gatewaygrant.ScopeProject}},
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
		Meter:  provider.Meter("t"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{server: server, rows: rows, vaults: vaults, logs: logs, metrics: reader}
}

func peerContext(dnsNames ...string) context.Context {
	certificate := &x509.Certificate{DNSNames: dnsNames}
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{certificate}}},
	}})
}

func gatewayContext(t *testing.T) context.Context {
	t.Helper()
	return peerContext(gatewayPeer)
}

// outcomes reads the counter: outcome -> count, and every attribute key.
func (f fixture) outcomes(t *testing.T) (map[string]int64, map[string]bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := f.metrics.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out, keys := map[string]int64{}, map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricResolutions {
				continue
			}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				for _, kv := range p.Attributes.ToSlice() {
					keys[string(kv.Key)] = true
				}
				outcome, _ := p.Attributes.Value("outcome")
				out[outcome.AsString()] += p.Value
			}
		}
	}
	return out, keys
}

func ref(owner objectids.ProjectID, id string) *gatewayv1.ProviderCredentialRef {
	return &gatewayv1.ProviderCredentialRef{OwnerProjectId: owner.String(), ConfigurationId: id}
}

func (f fixture) resolve(t *testing.T, refs ...*gatewayv1.ProviderCredentialRef) []*gatewayv1.ResolvedProviderCredential {
	t.Helper()
	response, err := f.server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{Grant: "good-grant", GrantScope: "good-scope", Credentials: refs})
	if err != nil {
		t.Fatal(err)
	}
	if response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED || len(response.GetCredentials()) != len(refs) {
		t.Fatalf("response = %v", response)
	}
	return response.GetCredentials()
}

func TestOwnRowAndSharedPublicRowResolve(t *testing.T) {
	f := newFixture(t)
	got := f.resolve(t, ref(callerProject, rowOwn), ref(publicProject, rowShared))
	own := got[0].GetMaterial()
	if got[0].GetRefusal() != refusalNone || own[FieldAPIKey] != "sk-own" || own[FieldAWSSecretAccessKey] != "aws-own" ||
		own[FieldVertexCredentials] != `{"type":"service_account"}` || len(own) != 3 {
		t.Fatalf("own row = %v", got[0])
	}
	if got[1].GetRefusal() != refusalNone || got[1].GetMaterial()[FieldAPIKey] != "sk-platform" || len(got[1].GetMaterial()) != 1 {
		t.Fatalf("shared public row = %v", got[1])
	}
	// Each reference resolves against the vault of the project that owns
	// the row, never the caller's.
	if want := []objectids.ProjectID{callerProject, publicProject}; !equalLoads(f.vaults.loads, want) {
		t.Fatalf("vault loads = %v, want %v", f.vaults.loads, want)
	}
}

func TestAnotherProjectsRowAndAnUnsharedPublicRowAreNotPermitted(t *testing.T) {
	f := newFixture(t)
	got := f.resolve(t, ref(otherProject, rowOther), ref(publicProject, rowUnshared))
	for i, answer := range got {
		if answer.GetRefusal() != refusalNotPermitted || len(answer.GetMaterial()) != 0 {
			t.Fatalf("answer %d = %v, want not_permitted with no material", i, answer)
		}
	}
	if len(f.vaults.loads) != 0 {
		t.Fatalf("the vault loader was called for refused rows: %v", f.vaults.loads)
	}
	// Another project's schema is not even read: the refusal does not say
	// whether the row exists.
	for _, read := range f.rows.reads {
		if read.owner == otherProject {
			t.Fatalf("another project's row was read: %v", f.rows.reads)
		}
	}
}

// The model-owner rule: an unshared public row resolves only when a
// published model granted to the caller links it.
func TestAnUnsharedPublicRowLinkedByAGrantedPublishedModelResolves(t *testing.T) {
	f := newFixture(t)
	f.rows.linked["private-platform"] = true
	f.rows.rows[rowKey{publicProject, rowUnshared2}] = CredentialRow{ConfigurationID: rowUnshared2, Title: "private-platform-2", Data: []byte(`{"api_key":"{{secret.private_key}}"}`)}
	got := f.resolve(t, ref(publicProject, rowUnshared), ref(publicProject, rowUnshared2))
	if got[0].GetRefusal() != refusalNone || got[0].GetMaterial()[FieldAPIKey] != "sk-private" {
		t.Fatalf("linked unshared public row = %v", got[0])
	}
	if got[1].GetRefusal() != refusalNotPermitted {
		t.Fatalf("unlinked unshared public row = %v", got[1])
	}
	// One call reads the published models once, however many public rows
	// it names.
	if f.rows.modelReads != 1 {
		t.Fatalf("published models read %d times in one call, want 1", f.rows.modelReads)
	}
}

// A row whose fields fail differently answers the same outcome every time:
// the fields resolve in a fixed order, api_key first, so a missing api_key
// is SECRET_MISSING even when a later field's entry cannot be read.
func TestARowWithSeveralUnresolvableFieldsAnswersOneOutcome(t *testing.T) {
	f := newFixture(t)
	f.vaults.secrets[callerProject]["broken"] = "<broken>"
	f.rows.rows[rowKey{callerProject, rowOwn}] = CredentialRow{ConfigurationID: rowOwn, Title: "own",
		Data: []byte(`{"api_key":"{{secret.absent}}","aws_secret_access_key":"{{secret.broken}}","vertex_credentials":"{{secret.broken}}"}`)}
	for range 30 {
		if got := f.resolve(t, ref(callerProject, rowOwn)); got[0].GetRefusal() != refusalSecretMissing || len(got[0].GetMaterial()) != 0 {
			t.Fatalf("row = %v", got[0])
		}
	}
}

// The request names rows only; there is no field in which it could carry a
// reference or a value. A row named with the material the gateway would
// like resolves to what the STORED row names.
func TestTheHandlerResolvesWhatTheStoredRowNames(t *testing.T) {
	f := newFixture(t)
	// The stored row changes under the gateway's feet: Main reads it again.
	f.rows.rows[rowKey{callerProject, rowOwn}] = CredentialRow{ConfigurationID: rowOwn, Title: "own", Data: []byte(`{"api_key":"{{secret.own_aws}}"}`)}
	request := &gatewayv1.ResolveProviderCredentialsRequest{Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)}}
	response, err := f.server.ResolveProviderCredentials(gatewayContext(t), request)
	if err != nil {
		t.Fatal(err)
	}
	material := response.GetCredentials()[0].GetMaterial()
	if material[FieldAPIKey] != "aws-own" || len(material) != 1 {
		t.Fatalf("material = %v, want the stored row's reference resolved", material)
	}
	// The shared flag is Main's too: a row the gateway believes shared but
	// that is not is refused.
	f.rows.rows[rowKey{publicProject, rowShared}] = CredentialRow{ConfigurationID: rowShared, Title: "platform", Shared: false, Data: []byte(`{"api_key":"{{secret.platform_key}}"}`)}
	if got := f.resolve(t, ref(publicProject, rowShared)); got[0].GetRefusal() != refusalNotPermitted {
		t.Fatalf("an unshared row = %v, want not_permitted", got[0])
	}
}

func TestRefusalCodes(t *testing.T) {
	f := newFixture(t)
	f.rows.rows[rowKey{callerProject, "00000000-0000-0000-0000-000000000008"}] = CredentialRow{ConfigurationID: "00000000-0000-0000-0000-000000000008", Data: []byte(`{"api_key":"{{secret.absent}}"}`)}
	f.rows.rows[rowKey{callerProject, "00000000-0000-0000-0000-000000000009"}] = CredentialRow{ConfigurationID: "00000000-0000-0000-0000-000000000009", Data: []byte(`{"api_key":"sk-literal"}`)}
	got := f.resolve(t, ref(callerProject, "00000000-0000-0000-0000-000000000012"), ref(callerProject, "00000000-0000-0000-0000-000000000008"), ref(callerProject, "00000000-0000-0000-0000-000000000009"))
	if got[0].GetRefusal() != refusalNotFound {
		t.Errorf("absent row = %v", got[0])
	}
	if got[1].GetRefusal() != refusalSecretMissing || len(got[1].GetMaterial()) != 0 {
		t.Errorf("missing secret = %v", got[1])
	}
	// No literal policy yet (#2964): a literal is returned verbatim, as the
	// gateway uses it today.
	if got[2].GetRefusal() != refusalNone || got[2].GetMaterial()[FieldAPIKey] != "sk-literal" {
		t.Errorf("literal = %v", got[2])
	}
}

func TestARefusedGrantResolvesNothingAndIsLoggedByCallID(t *testing.T) {
	f := newFixture(t)
	response, err := f.server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
		Grant: "forged", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)},
	})
	if err != nil || response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_REFUSED || len(response.GetCredentials()) != 0 {
		t.Fatalf("response = %v, %v", response, err)
	}
	if len(f.rows.reads) != 0 || len(f.vaults.loads) != 0 {
		t.Fatalf("a refused grant read rows %v or vaults %v", f.rows.reads, f.vaults.loads)
	}
	logs := f.logs.String()
	if !strings.Contains(logs, "call_id=c0ffee") || !strings.Contains(logs, "reason=signature") || strings.Contains(logs, "forged") {
		t.Fatalf("log = %q", logs)
	}
}

func TestMalformedCallsAndUnlistedPeersAreStatuses(t *testing.T) {
	f := newFixture(t)
	for name, request := range map[string]*gatewayv1.ResolveProviderCredentialsRequest{
		"empty":     {Grant: "good-grant", GrantScope: "good-scope"},
		"bad id":    {Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, "x'; drop")}},
		"bad owner": {Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(objectids.ProjectID{}, rowOwn)}},
		"twice":     {Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn), ref(callerProject, rowOwn)}},
	} {
		if _, err := f.server.ResolveProviderCredentials(gatewayContext(t), request); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	worker := peerContext("elitea-worker")
	if _, err := f.server.ResolveProviderCredentials(worker, &gatewayv1.ResolveProviderCredentialsRequest{Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)}}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("worker = %v, want PermissionDenied", err)
	}
	if _, err := f.server.ResolveProviderCredentials(context.Background(), &gatewayv1.ResolveProviderCredentialsRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no peer = %v, want Unauthenticated", err)
	}
}

func TestAnOutageIsUnavailableWithNoMaterial(t *testing.T) {
	f := newFixture(t)
	f.rows.err = errors.New("connection refused to 10.0.0.5")
	_, err := f.server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)}})
	if status.Code(err) != codes.Unavailable || strings.Contains(err.Error(), "10.0.0.5") || strings.Contains(f.logs.String(), "10.0.0.5") {
		t.Fatalf("outage = %v; log %q", err, f.logs.String())
	}
}

func TestGuardrailSecretResolvesFromThePublicProject(t *testing.T) {
	f := newFixture(t)
	request := &gatewayv1.ResolveGuardrailSecretRequest{Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "moderator", Field: "auth_secret"}
	response, err := f.server.ResolveGuardrailSecret(gatewayContext(t), request)
	if err != nil || response.GetRefusal() != refusalNone || response.GetSecret() != "guard-plain" {
		t.Fatalf("response = %v, %v", response, err)
	}
	if !equalLoads(f.vaults.loads, []objectids.ProjectID{publicProject}) {
		t.Fatalf("vault loads = %v", f.vaults.loads)
	}
	for name, mutate := range map[string]func(*gatewayv1.ResolveGuardrailSecretRequest){
		"unknown detector": func(r *gatewayv1.ResolveGuardrailSecretRequest) { r.Detector = "other" },
		"unknown row":      func(r *gatewayv1.ResolveGuardrailSecretRequest) { r.GuardrailId = rowOwn },
		"absent field":     func(r *gatewayv1.ResolveGuardrailSecretRequest) { r.Field = "api_key_secret" },
	} {
		r := &gatewayv1.ResolveGuardrailSecretRequest{Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "moderator", Field: "auth_secret"}
		mutate(r)
		response, err := f.server.ResolveGuardrailSecret(gatewayContext(t), r)
		if err != nil || response.GetRefusal() != refusalNotFound || response.GetSecret() != "" {
			t.Errorf("%s: %v, %v", name, response, err)
		}
	}
	if _, err := f.server.ResolveGuardrailSecret(gatewayContext(t), &gatewayv1.ResolveGuardrailSecretRequest{Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "moderator", Field: "api_key"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("a field that is not a guardrail secret field = %v", err)
	}
}

// A guardrail scoped to other projects never runs for the grant's project,
// so its secret is not handed out for that call.
func TestAGuardrailScopedToOtherProjectsIsNotPermitted(t *testing.T) {
	f := newFixture(t)
	f.rows.guardrails[guardrailID] = []byte(`{"scope":{"project_ids":["` + otherProject.String() + `"]},"guardrail":{"stage":"input","detectors":[{"type":"http","auth_secret":"{{secret.guard_token}}"}]}}`)
	response, err := f.server.ResolveGuardrailSecret(gatewayContext(t), &gatewayv1.ResolveGuardrailSecretRequest{Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "http", Field: "auth_secret"})
	if err != nil || response.GetRefusal() != refusalNotPermitted || len(f.vaults.loads) != 0 {
		t.Fatalf("response = %v, %v, loads %v", response, err, f.vaults.loads)
	}
}

// The principal-validation bypass class: a missing dependency is a
// construction error, a typed nil included.
func TestNewServerRefusesAMissingDependency(t *testing.T) {
	clients, _ := grpcauth.NewAllowlist([]string{"dns:" + gatewayPeer})
	good := Config{Rows: &fakeRows{}, Vaults: &spyVaults{}, Grants: fixedGrants{}, Clients: clients, PublicProjectID: publicProject}
	var typedNil *fakeRows
	for name, mutate := range map[string]func(*Config){
		"rows":           func(c *Config) { c.Rows = nil },
		"typed nil rows": func(c *Config) { c.Rows = typedNil },
		"vaults":         func(c *Config) { c.Vaults = nil },
		"grants":         func(c *Config) { c.Grants = nil },
		"clients":        func(c *Config) { c.Clients = grpcauth.Allowlist{} },
		"public project": func(c *Config) { c.PublicProjectID = objectids.ProjectID{} },
	} {
		cfg := good
		mutate(&cfg)
		if _, err := NewServer(cfg); err == nil {
			t.Errorf("%s: built", name)
		}
	}
	if _, err := NewServer(good); err != nil {
		t.Fatal(err)
	}
}

func equalLoads(got, want []objectids.ProjectID) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// The counter is labelled by outcome only: no project, row or field value.
func TestTheCounterCarriesTheOutcomeOnly(t *testing.T) {
	f := newFixture(t)
	f.resolve(t, ref(callerProject, rowOwn), ref(otherProject, rowOther), ref(callerProject, "00000000-0000-0000-0000-000000000012"))
	_, _ = f.server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
		Grant: "forged", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)},
	})
	counts, keys := f.outcomes(t)
	if counts[OutcomeResolved] != 1 || counts[OutcomeNotPermitted] != 1 || counts[OutcomeNotFound] != 1 || counts[OutcomeGrantRefused] != 1 {
		t.Fatalf("counts = %v", counts)
	}
	if len(keys) != 1 || !keys["outcome"] {
		t.Fatalf("attribute keys = %v, want outcome only", keys)
	}
}

// The gateway reads nothing in centry, so it asks which project is the public
// project: an empty value is this server's own, a GUID is itself, and an old
// number nothing translates is a refusal. An unlisted peer is refused first.
func TestGetPublicProjectAnswersForTheGateway(t *testing.T) {
	f := newFixture(t)
	response, err := f.server.GetPublicProject(gatewayContext(t), &gatewayv1.GetPublicProjectRequest{})
	if err != nil || response.GetProjectId() != publicProject.String() {
		t.Fatalf("empty: %v %v", response, err)
	}
	named := objectids.ProjectIDFromTestNumber(5).String()
	response, err = f.server.GetPublicProject(gatewayContext(t), &gatewayv1.GetPublicProjectRequest{Value: named})
	if err != nil || response.GetProjectId() != named {
		t.Fatalf("a GUID: %v %v", response, err)
	}
	if _, err = f.server.GetPublicProject(gatewayContext(t), &gatewayv1.GetPublicProjectRequest{Value: "42"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("a number nothing translates: %v", err)
	}
	if _, err = f.server.GetPublicProject(peerContext("dns:stranger"), &gatewayv1.GetPublicProjectRequest{}); err == nil {
		t.Fatal("an unlisted peer was answered")
	}
}
