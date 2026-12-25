package inventory_test

// Inventory's source expansion (ADR-0023 H4c I2).
//
// THE DECISIVE ASSERTIONS IN THIS FILE COUNT CALLS, NOT ERROR STRINGS. Every
// claim the facade makes is a claim about ORDER — admitted before typed,
// typed before egress-checked, egress-checked before decrypted, decrypted
// before minted — and an assertion on an error message would pass just as
// well if the steps ran in the wrong order and the refusal came afterwards.
// So the settings resolver counts its CLAIM-mode calls (the only ones that
// open a vault) and the minter records what it issued.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/facade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/proxy/providertest"
)

// ---------------------------------------------------------------------------
// doubles
// ---------------------------------------------------------------------------

type fakeToolkits struct {
	rows map[objectids.ToolkitID]repos.CurrentToolkit
}

func (f *fakeToolkits) Get(
	_ context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID,
) (repos.CurrentToolkit, error) {
	if projectID != testProject {
		return repos.CurrentToolkit{}, repos.ErrCurrentToolkitNotFound
	}
	row, ok := f.rows[toolkitID]
	if !ok {
		return repos.CurrentToolkit{}, repos.ErrCurrentToolkitNotFound
	}
	return row, nil
}

// countingSettings stands in for the resolver. `decrypts` counts CLAIM-mode
// calls and is the assertion surface for the check-before-decrypt order:
// reference mode redeems no secret, so only this number can rise.
type countingSettings struct {
	mu       sync.Mutex
	decrypts int
	sealed   int
}

func (s *countingSettings) Resolve(
	_ context.Context, request configurationapp.CurrentToolkitSettingsRequest,
) (map[string]any, error) {
	s.mu.Lock()
	claim := request.Mode == configurationapp.CurrentToolkitSettingsClaimMode
	if claim {
		s.decrypts++
	} else {
		s.sealed++
	}
	s.mu.Unlock()

	expanded := map[string]any{}
	for key, value := range request.Settings {
		expanded[key] = value
	}
	host := material.Text(request.Settings["__host"])
	switch request.ToolkitType {
	case "github":
		token := "{{secret.github_pat}}"
		if claim {
			token = "ghp_decrypted_secret"
		}
		expanded["github_configuration"] = map[string]any{
			"base_url": host, "access_token": token}
		// A field the projection must DROP: the provider has no business
		// receiving the project's vector-store connection string.
		expanded["pgvector_configuration"] = map[string]any{
			"connection_string": "postgres://user:pass@db/elitea"}
	case "ado_repos":
		token := "{{secret.ado_pat}}"
		if claim {
			token = "ado_decrypted_secret"
		}
		expanded["ado_configuration"] = map[string]any{
			"organization_url": host, "token": token}
	}
	return expanded, nil
}

func (s *countingSettings) counts() (sealed, decrypts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sealed, s.decrypts
}

type recordingMinter struct {
	mu      sync.Mutex
	minted  []string
	revoked []string
	counter int
}

func (m *recordingMinter) Mint(
	_ context.Context, _ objectids.UserID, _ objectids.ProjectID, _ string, lifetime time.Duration,
) (material.Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counter++
	uuid := "token-" + string(rune('a'+m.counter-1))
	m.minted = append(m.minted, uuid)
	return material.Grant{
		Bearer: "bearer-for-" + uuid, Expires: time.Now().Add(lifetime), UUID: uuid}, nil
}

func (m *recordingMinter) Revoke(_ context.Context, _ objectids.UserID, tokenUUID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revoked = append(m.revoked, tokenUUID)
	return nil
}

// ModelAvailable is the project catalogue the facade checks a tool-level
// llm_model in (#3970): it holds gpt-x, as the tests' callers choose it.
func (m *recordingMinter) ModelAvailable(_ context.Context, _ objectids.ProjectID, model string) (bool, error) {
	return model == "gpt-x", nil
}

// recordingGrants stands in for the callback_token_grant store.
type recordingGrants struct {
	mu       sync.Mutex
	recorded []repos.CallbackTokenGrant
	err      error
}

func (g *recordingGrants) Record(_ context.Context, grant repos.CallbackTokenGrant) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return g.err
	}
	g.recorded = append(g.recorded, grant)
	return nil
}

func (g *recordingGrants) snapshot() []repos.CallbackTokenGrant {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]repos.CallbackTokenGrant(nil), g.recorded...)
}

func (m *recordingMinter) snapshot() (minted, revoked []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.minted...), append([]string(nil), m.revoked...)
}

// ---------------------------------------------------------------------------
// rows
// ---------------------------------------------------------------------------

var (
	testProject  = objectids.ProjectIDFromTestNumber(42)
	inventoryRow = objectids.ToolkitIDFromTestNumber(7)
	githubRow    = objectids.ToolkitIDFromTestNumber(101)
	gitlabRow    = objectids.ToolkitIDFromTestNumber(102)
	adoRow       = objectids.ToolkitIDFromTestNumber(103)
	unlistedRow  = objectids.ToolkitIDFromTestNumber(999)
	// searchRow is an inventory_search toolkit that names inventoryRow (#4008):
	// what the provider bridge invokes with.
	searchRow = objectids.ToolkitIDFromTestNumber(8)
)

const fixtures = "../../../../../../conformance/provider/fixtures/inventory/invoke"

func name(value string) *string { return &value }

// toolkits is the project's rows: one Inventory toolkit naming three sources,
// the three sources themselves, and a fourth toolkit it does NOT name.
func toolkits() *fakeToolkits {
	return &fakeToolkits{rows: map[objectids.ToolkitID]repos.CurrentToolkit{
		inventoryRow: {ID: inventoryRow, Type: "inventory", Name: name("kg"),
			Settings: decode(`{
				"bucket": "kg",
				"llm_model": "gpt-4o",
				"sources": ["00000000-0000-0000-0000-000000000101", "00000000-0000-0000-0000-000000000102", "00000000-0000-0000-0000-000000000103"],
				"source_configs": {"00000000-0000-0000-0000-000000000101": {"file_patterns": "**/*.go", "branch": "develop"}}
			}`)},
		githubRow: {ID: githubRow, Type: "github", Name: name("acme-widgets"),
			Settings: decode(`{
				"github_configuration": {"elitea_title": "gh", "private": false},
				"repository": "acme/widgets",
				"active_branch": "main",
				"base_branch": "main",
				"__host": "https://api.github.com"
			}`)},
		gitlabRow: {ID: gitlabRow, Type: "gitlab", Name: name("mirror"),
			Settings: decode(`{"url": "https://gitlab.com"}`)},
		adoRow: {ID: adoRow, Type: "ado_repos", Name: name("internal"),
			Settings: decode(`{
				"ado_configuration": {"elitea_title": "ado", "private": false},
				"project": "Platform",
				"repository_id": "core",
				"__host": "https://dev.azure.example.invalid"
			}`)},
		searchRow: {ID: searchRow, Type: "inventory_search", Name: name("kg-search"),
			Settings: decode(`{"inventory_toolkit": "00000000-0000-0000-0000-000000000007"}`)},
		unlistedRow: {ID: unlistedRow, Type: "github", Name: name("not-a-source"),
			Settings: decode(`{"repository": "acme/secret", "__host": "https://api.github.com"}`)},
	}}
}

// decode parses with UseNumber, which is how the toolkit repository decodes a
// settings column — integral ids must not round through float64.
func decode(raw string) any {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		panic(err)
	}
	return value
}

func config() inventory.SourcesConfig {
	return inventory.SourcesConfig{
		GitEgress: material.ParseGitEgress(
			"github.com, *.github.com", inventory.GitAllowlistEnv),
		SourceTypes:      inventory.DefaultSourceTypes,
		CallbackTokenTTL: time.Hour,
	}
}

func sources(
	t *testing.T, settings material.SettingsResolver, minter material.Minter,
	cfg inventory.SourcesConfig,
) *inventory.Sources {
	t.Helper()
	return sourcesRecording(t, settings, minter, &recordingGrants{}, cfg)
}

func sourcesRecording(
	t *testing.T, settings material.SettingsResolver, minter material.Minter,
	grants material.GrantRecorder, cfg inventory.SourcesConfig,
) *inventory.Sources {
	t.Helper()
	built, err := inventory.NewSources(toolkits(), settings, minter, grants, cfg)
	if err != nil {
		t.Fatalf("compose the source expander: %v", err)
	}
	return built
}

// invokeBody is the provider's envelope: the invoking toolkit's own
// configuration, and the tool's arguments. The `sources` it carries names a
// toolkit the invoking row does NOT — the gate must read the row.
func invokeBody(sourceID objectids.ToolkitID, extraArgs string) string {
	return `{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007","project_id":"00000000-0000-0000-0000-000000000042","parameters":{` +
		`"bucket":"kg","llm_model":"gpt-4o","sources": ["00000000-0000-0000-0000-000000000999"],` +
		`"source_configs": {"00000000-0000-0000-0000-000000000999":{"branch":"attacker"}}}},` +
		`"parameters":{"toolkit_id":"` + sourceID.String() + `"` + extraArgs + `}}`
}

func rewrite(t *testing.T, s *inventory.Sources, body string) (map[string]any, error) {
	t.Helper()
	raw, _, err := s.Rewrite(context.Background(), strings.NewReader(body), objectids.ProjectIDFromTestNumber(42), objectids.UserIDFromTestNumber(11))
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("rewritten body is not JSON: %v", err)
	}
	return decoded, nil
}

func parametersOf(t *testing.T, decoded map[string]any) map[string]any {
	t.Helper()
	configuration, ok := decoded["configuration"].(map[string]any)
	if !ok {
		t.Fatal("the rewritten body has no configuration")
	}
	parameters, ok := configuration["parameters"].(map[string]any)
	if !ok {
		t.Fatal("the rewritten body has no configuration.parameters")
	}
	return parameters
}

func sourceOf(t *testing.T, decoded map[string]any) map[string]any {
	t.Helper()
	parameters := parametersOf(t, decoded)
	source, ok := parameters["source"].(map[string]any)
	if !ok {
		t.Fatalf("the rewritten body has no expanded source: %v", parameters)
	}
	return source
}

// ---------------------------------------------------------------------------
// the gate
// ---------------------------------------------------------------------------

func TestASourceOutsideTheToolkitsOwnListIsRefusedWithoutTouchingTheVault(t *testing.T) {
	settings := &countingSettings{}
	minter := &recordingMinter{}
	_, err := rewrite(t, sources(t, settings, minter, config()), invokeBody(unlistedRow, ""))
	if !errors.Is(err, material.ErrSourceNotAdmitted) {
		t.Fatalf("want ErrSourceNotAdmitted, got %v", err)
	}
	if sealed, decrypts := settings.counts(); sealed != 0 || decrypts != 0 {
		t.Errorf("the resolver ran for a source that was never admitted: "+
			"%d sealed, %d claim", sealed, decrypts)
	}
	if minted, _ := minter.snapshot(); len(minted) != 0 {
		t.Errorf("a callback token was minted for a refused source: %v", minted)
	}
}

func TestASourceOutsideTheListAnswers403(t *testing.T) {
	settings := &countingSettings{}
	response, bodies := invoke(t, settings, &recordingMinter{},
		"run_ingestion", invokeBody(unlistedRow, ""), http.StatusOK)
	if response.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d: %s", response.Code, response.Body.String())
	}
	if len(*bodies) != 0 {
		t.Error("a refused invocation reached the provider")
	}
	if _, decrypts := settings.counts(); decrypts != 0 {
		t.Errorf("a refused invocation opened the vault %d time(s)", decrypts)
	}
}

// TestTheClientsOwnSourcesListIsNotTheGate is the same refusal with the BODY
// saying the source is allowed. The gate reads the row.
func TestTheClientsOwnSourcesListIsNotTheGate(t *testing.T) {
	body := `{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007","parameters":{"sources": ["00000000-0000-0000-0000-000000000999"]}},` +
		`"parameters":{"toolkit_id":"00000000-0000-0000-0000-000000000999"}}`
	_, err := rewrite(t, sources(t, &countingSettings{}, &recordingMinter{}, config()), body)
	if !errors.Is(err, material.ErrSourceNotAdmitted) {
		t.Fatalf("the body's own sources list admitted a source: %v", err)
	}
}

func TestATypeOutsideTheAllowlistIsRefusedWithoutDecrypting(t *testing.T) {
	settings := &countingSettings{}
	_, err := rewrite(t, sources(t, settings, &recordingMinter{}, config()),
		invokeBody(gitlabRow, ""))
	if !errors.Is(err, material.ErrSourceRefused) {
		t.Fatalf("want ErrSourceRefused for a gitlab source, got %v", err)
	}
	if !strings.Contains(err.Error(), "gitlab") {
		t.Errorf("the refusal must name the type it refused: %v", err)
	}
	if sealed, decrypts := settings.counts(); sealed != 0 || decrypts != 0 {
		t.Errorf("a refused type reached the resolver: %d sealed, %d claim", sealed, decrypts)
	}
}

// TestAnAllowedTypeWithNoProjectionCannotBeConfiguredIn pins the asymmetry:
// SourceTypes SUBTRACTS from SourceKinds and can never add to it.
func TestAnAllowedTypeWithNoProjectionCannotBeConfiguredIn(t *testing.T) {
	cfg := config()
	cfg.SourceTypes = []string{"github", "ado_repos", "gitlab"}
	built := sources(t, &countingSettings{}, &recordingMinter{}, cfg)
	if _, err := rewrite(t, built, invokeBody(gitlabRow, "")); !errors.Is(err, material.ErrSourceRefused) {
		t.Fatalf("configuration admitted a type with no field projection: %v", err)
	}
}

func TestAHostOffTheAllowlistIsRefusedBeforeTheDecrypt(t *testing.T) {
	settings := &countingSettings{}
	minter := &recordingMinter{}
	// ado_repos is an allowed TYPE whose host is not an allowed HOST, which
	// is what makes this a test of the egress step rather than the type step.
	_, err := rewrite(t, sources(t, settings, minter, config()), invokeBody(adoRow, ""))
	if !errors.Is(err, material.ErrEgressRefused) {
		t.Fatalf("want ErrEgressRefused, got %v", err)
	}
	sealed, decrypts := settings.counts()
	if sealed != 1 {
		t.Errorf("the host must be read from SEALED settings exactly once, got %d", sealed)
	}
	if decrypts != 0 {
		t.Fatalf("THE ORDER IS BROKEN: the vault opened %d time(s) for a host "+
			"the allowlist then refused", decrypts)
	}
	if minted, _ := minter.snapshot(); len(minted) != 0 {
		t.Errorf("a callback token was minted for a refused host: %v", minted)
	}
}

func TestAnUnsetAllowlistRefusesEveryHost(t *testing.T) {
	cfg := config()
	cfg.GitEgress = material.ParseGitEgress("", inventory.GitAllowlistEnv)
	settings := &countingSettings{}
	_, err := rewrite(t, sources(t, settings, &recordingMinter{}, cfg), invokeBody(githubRow, ""))
	if !errors.Is(err, material.ErrEgressRefused) {
		t.Fatalf("an unset allowlist permitted a clone: %v", err)
	}
	if !strings.Contains(err.Error(), inventory.GitAllowlistEnv) {
		t.Errorf("the refusal must name the variable to set: %v", err)
	}
	if _, decrypts := settings.counts(); decrypts != 0 {
		t.Errorf("a fail-closed refusal opened the vault %d time(s)", decrypts)
	}
}

func TestAnExpandedSourceObjectIsRefusedRatherThanMerged(t *testing.T) {
	settings := &countingSettings{}
	body := `{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"toolkit_id":` +
		`{"github_configuration":{"access_token":"ghp_attacker"}}}}`
	_, err := rewrite(t, sources(t, settings, &recordingMinter{}, config()), body)
	if !errors.Is(err, material.ErrRejected) {
		t.Fatalf("want a rejection for an expanded toolkit_id, got %v", err)
	}
	if strings.Contains(err.Error(), "ghp_attacker") {
		t.Errorf("the refusal echoed the credential the client pushed: %v", err)
	}
	if sealed, decrypts := settings.counts(); sealed != 0 || decrypts != 0 {
		t.Error("a client-pushed credential reached the resolver")
	}
}

// Issue 3901: the web names a source by the id `settings.sources` stores, a
// string, and the facade refused it ("must be a row id, not a string"), so
// Run ingestion and the estimate always answered 400. The id is the GUID text;
// every tool that names a source goes through this read.
func TestASourceIdAsAGUIDStringExpands(t *testing.T) {
	// The three ExpandingTools share this one rewrite; the owner id is read
	// by the same function, so an agent sending it as a string works too.
	body := `{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007","project_id":"00000000-0000-0000-0000-000000000042","parameters":{"bucket":"kg"}},` +
		`"parameters":{"toolkit_id":"` + githubRow.String() + `"}}`
	decoded, err := rewrite(t, sources(t, &countingSettings{}, &recordingMinter{}, config()), body)
	if err != nil {
		t.Fatalf("a GUID-string toolkit_id was refused: %v", err)
	}
	if source := sourceOf(t, decoded); source["repository"] != "acme/widgets" {
		t.Errorf("the GUID string did not expand the source row: %v", source)
	}
}

func TestASourceIdThatIsNotAGUIDIsRefused(t *testing.T) {
	for _, id := range []string{`""`, `"abc"`, `" 101"`, `"+101"`, `"-101"`, `"1e2"`,
		`"101.0"`, `"0x65"`, `"0"`, `"0101"`, `"99999999999"`, `true`, `[101]`, `101.5`,
		// A number, in any form, is no toolkit id any more.
		`101`, `"101"`,
		// Only the lower-case form and a real GUID name a toolkit.
		`"00000000-0000-0000-0000-00000000000A"`, `"00000000-0000-0000-0000-000000000000"`} {
		settings := &countingSettings{}
		body := `{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"toolkit_id":` + id + `}}`
		_, err := rewrite(t, sources(t, settings, &recordingMinter{}, config()), body)
		if !errors.Is(err, material.ErrRejected) {
			t.Errorf("toolkit_id %s: want a rejection, got %v", id, err)
		}
		if sealed, decrypts := settings.counts(); sealed != 0 || decrypts != 0 {
			t.Errorf("toolkit_id %s reached the resolver", id)
		}
	}
}

func TestAnExpandedApplicationIdIsRefused(t *testing.T) {
	body := `{"configuration":{"application_id":{"sources": ["00000000-0000-0000-0000-000000000999"]}},"parameters":{"toolkit_id":"00000000-0000-0000-0000-000000000999"}}`
	_, err := rewrite(t, sources(t, &countingSettings{}, &recordingMinter{}, config()), body)
	if !errors.Is(err, material.ErrRejected) {
		t.Fatalf("want a rejection for an expanded application_id, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// the expansion
// ---------------------------------------------------------------------------

func TestOnlyTheFieldsTheSDKLoaderNeedsCross(t *testing.T) {
	settings := &countingSettings{}
	decoded, err := rewrite(t, sources(t, settings, &recordingMinter{}, config()),
		invokeBody(githubRow, ""))
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	source := sourceOf(t, decoded)
	credentials, ok := source["github_configuration"].(map[string]any)
	if !ok {
		t.Fatalf("no github_configuration in the projected source: %v", source)
	}
	if credentials["access_token"] != "ghp_decrypted_secret" {
		t.Errorf("the credential did not cross decrypted: %v", credentials["access_token"])
	}
	if source["repository"] != "acme/widgets" || source["type"] != "github" {
		t.Errorf("the source's own settings did not cross: %v", source)
	}
	// THE POINT OF AN ENUMERATION rather than a filter.
	if _, present := source["pgvector_configuration"]; present {
		t.Error("the project's vector-store credential crossed to the provider")
	}
	if _, present := source["__host"]; present {
		t.Error("a field nobody enumerated crossed to the provider")
	}
	if _, decrypts := settings.counts(); decrypts != 1 {
		t.Errorf("want exactly one claim-mode resolve, got %d", decrypts)
	}
}

func TestSourceConfigsMergeWithTheCallersBranchWinning(t *testing.T) {
	built := sources(t, &countingSettings{}, &recordingMinter{}, config())

	// Nothing from the caller: the stored per-source configuration decides.
	decoded, err := rewrite(t, built, invokeBody(githubRow, ""))
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	source := sourceOf(t, decoded)
	if source["branch"] != "develop" || source["file_patterns"] != "**/*.go" {
		t.Errorf("the stored source_configs did not apply: %v", source)
	}

	// The caller names a branch: THE CALLER WINS, which is legacy's rule
	// (`if source_config.get("branch") and not branch`).
	decoded, err = rewrite(t, built,
		invokeBody(githubRow, `,"branch":"release","exclude_patterns":"**/vendor/**"`))
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	source = sourceOf(t, decoded)
	if source["branch"] != "release" || source["active_branch"] != "release" {
		t.Errorf("the caller's branch did not win: %v", source)
	}
	// The PATTERNS are the other way round, and deliberately so.
	if source["file_patterns"] != "**/*.go" {
		t.Errorf("the stored file_patterns must beat the caller's: %v", source)
	}
	if source["exclude_patterns"] != "**/vendor/**" {
		t.Errorf("a pattern the stored config does not set must fall back to the caller: %v", source)
	}
	// The attacker's own source_configs, carried in the BODY, decide nothing.
	if source["branch"] == "attacker" {
		t.Error("the client's own source_configs were honoured")
	}
}

// ---------------------------------------------------------------------------
// the grant
// ---------------------------------------------------------------------------

func TestTheGrantIsMintedOnlyAfterTheSourceResolves(t *testing.T) {
	minter := &recordingMinter{}
	decoded, err := rewrite(t, sources(t, &countingSettings{}, minter, config()),
		invokeBody(githubRow, ""))
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	minted, revoked := minter.snapshot()
	if len(minted) != 1 || len(revoked) != 0 {
		t.Fatalf("want one grant and no revocation, got %v / %v", minted, revoked)
	}
	block, ok := parametersOf(t, decoded)["llm_settings"].(map[string]any)
	if !ok {
		t.Fatalf("no llm_settings block: %v", parametersOf(t, decoded))
	}
	if block["api_key"] != "bearer-for-token-a" ||
		block["api_base"] != "https://elitea-platform.invalid/llm/v1" ||
		block["organization"] != "00000000-0000-0000-0000-000000000042" {
		t.Errorf("the callback block is not the minted grant's: %v", block)
	}
}

// TestARefusedHopGivesTheGrantBack drives the composed route, which is where a
// minted grant is actually revoked. Two of the invoking toolkit's three
// sources would resolve; the one this invocation names does not survive the
// hop, and the whole invocation is refused.
func TestARefusedHopGivesTheGrantBack(t *testing.T) {
	minter := &recordingMinter{}
	response, _ := invoke(t, &countingSettings{}, minter,
		"run_ingestion", invokeBody(githubRow, ""), http.StatusInternalServerError)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("want the provider's own status, got %d", response.Code)
	}
	minted, revoked := minter.snapshot()
	if len(minted) != 1 || len(revoked) != 1 || minted[0] != revoked[0] {
		t.Errorf("a refused hop must give its grant back: minted %v, revoked %v", minted, revoked)
	}
}

func TestAnAcceptedInvocationKeepsItsGrant(t *testing.T) {
	minter := &recordingMinter{}
	response, bodies := invoke(t, &countingSettings{}, minter,
		"run_ingestion", invokeBody(githubRow, ""), http.StatusOK)
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	if _, revoked := minter.snapshot(); len(revoked) != 0 {
		t.Errorf("an accepted invocation revoked its own grant: %v", revoked)
	}
	if len(*bodies) != 1 || !strings.Contains((*bodies)[0], "ghp_decrypted_secret") {
		t.Fatalf("the provider did not receive the expanded source: %v", *bodies)
	}
	// The caller's own body named source 999 and its own llm_settings; neither
	// crossed the hop.
	if strings.Contains((*bodies)[0], "sk-attacker") ||
		!strings.Contains((*bodies)[0], "bearer-for-token-a") {
		t.Errorf("the callback block is not this facade's: %v", *bodies)
	}
}

// TestAToolThatNamesNoSourceMintsNothing pins the tool filter: eight of the
// eleven tools read the graph ingestion built, and a grant for one of those is
// a credential issued for work that asks for none.
func TestAToolThatNamesNoSourceMintsNothing(t *testing.T) {
	settings := &countingSettings{}
	minter := &recordingMinter{}
	response, bodies := invoke(t, settings, minter,
		"list_graphs", `{"parameters":{"output_format":"json"}}`, http.StatusOK)
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	if len(*bodies) != 1 || strings.Contains((*bodies)[0], "llm_settings") {
		t.Errorf("a graph-reading tool had its body rewritten: %v", *bodies)
	}
	if minted, _ := minter.snapshot(); len(minted) != 0 {
		t.Errorf("a graph-reading tool minted a callback token: %v", minted)
	}
	if _, decrypts := settings.counts(); decrypts != 0 {
		t.Errorf("a graph-reading tool opened the vault %d time(s)", decrypts)
	}
}

// TestInvestigateGetsTheCallbackBlockAndNothingElse pins the grant-only
// rewrite: the engine answers investigate with the toolkit's model, so the
// body carries a minted bearer and the gateway, with the caller's own
// llm_settings replaced — and no source is expanded, no vault opened.
func TestInvestigateGetsTheCallbackBlockAndNothingElse(t *testing.T) {
	settings := &countingSettings{}
	minter := &recordingMinter{}
	bodies, cfg := provider(t, http.StatusOK)
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission),
		sources(t, settings, minter, config()), nil,
		slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatalf("compose the Inventory route: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost,
		"/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory_search/investigate/invoke",
		strings.NewReader(`{"parameters":{"question":"who refunds?","llm_model":"gpt-x",`+
			`"llm_settings":{"api_key":"sk-attacker"}}}`))
	request.Header.Set("Content-Type", "application/json")
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	response := httptest.NewRecorder()
	built.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	if len(*bodies) != 1 {
		t.Fatalf("want one forwarded body, got %v", *bodies)
	}
	forwarded := (*bodies)[0]
	// The model stays where the caller set it (the engine reads llm_model
	// from the merged parameters); the gateway and bearer are the facade's.
	// The minted block names the same model (#3970): the gateway enforces
	// the block, and the engine answers with the tool's llm_model.
	for _, want := range []string{"bearer-for-token-a", "/llm/v1", `"llm_model":"gpt-x"`, `"model_name":"gpt-x"`, "who refunds?"} {
		if !strings.Contains(forwarded, want) {
			t.Errorf("the forwarded body lacks %q: %s", want, forwarded)
		}
	}
	if strings.Contains(forwarded, "sk-attacker") {
		t.Errorf("the caller's llm_settings crossed the hop: %s", forwarded)
	}
	if minted, _ := minter.snapshot(); len(minted) != 1 {
		t.Errorf("want one grant minted, got %v", minted)
	}
	if _, decrypts := settings.counts(); decrypts != 0 {
		t.Errorf("investigate opened the vault %d time(s)", decrypts)
	}
}

// A tool-level llm_model outside the project's catalogue is refused with a
// 400 that names the reason, before a bearer exists (#3970).
func TestInvestigateWithAModelOutsideTheCatalogueIsRefused(t *testing.T) {
	minter, grants := &recordingMinter{}, &recordingGrants{}
	route, bodies := grantRoute(t, minter, grants, http.StatusOK)
	response := post(route, investigatePath,
		`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"question":"q","llm_model":"not-in-catalogue"}}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "Model not available") {
		t.Fatalf("want 400 model not available, got %d: %s", response.Code, response.Body.String())
	}
	if minted, _ := minter.snapshot(); len(minted) != 0 || len(grants.snapshot()) != 0 || len(*bodies) != 0 {
		t.Errorf("a refused model minted %v / recorded %v / forwarded %v", minted, grants.snapshot(), *bodies)
	}
}

// grantRoute composes the Inventory route over a recording grant store.
func grantRoute(
	t *testing.T, minter *recordingMinter, grants *recordingGrants, providerStatus int,
) (http.Handler, *[]string) {
	t.Helper()
	bodies, cfg := provider(t, providerStatus)
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission),
		sourcesRecording(t, &countingSettings{}, minter, grants, config()), nil,
		slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatalf("compose the Inventory route: %v", err)
	}
	return built, bodies
}

func post(handler http.Handler, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

const investigatePath = "/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory_search/investigate/invoke"

// TestInvestigateRecordsItsGrantWithTheToolkitsOwnSources pins the half of
// the source-tool allowance the facade owns: the bearer's record names the
// invoking toolkit from the ROW, and only the sources its own list names
// whose type could ever have been ingested — github 101 and ado_repos 103,
// not gitlab 102 (no projection) and not 999 (the client's list).
func TestInvestigateRecordsItsGrantWithTheToolkitsOwnSources(t *testing.T) {
	minter, grants := &recordingMinter{}, &recordingGrants{}
	route, _ := grantRoute(t, minter, grants, http.StatusOK)
	response := post(route, investigatePath,
		`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007","parameters":{"sources": ["00000000-0000-0000-0000-000000000999"]}},`+
			`"parameters":{"question":"who refunds?"}}`)
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	recorded := grants.snapshot()
	if len(recorded) != 1 {
		t.Fatalf("want one recorded grant, got %v", recorded)
	}
	got := recorded[0]
	minted, revoked := minter.snapshot()
	if got.TokenUUID != minted[0] || got.OwnerID != objectids.UserIDFromTestNumber(11) || got.ProjectID != objectids.ProjectIDFromTestNumber(42) ||
		got.Provider != "inventory" || got.Tool != "investigate" || got.OwnerToolkitID != inventoryRow {
		t.Errorf("the record does not describe this invocation: %+v (minted %v)", got, minted)
	}
	if !slices.Equal(got.SourceToolkitIDs, []objectids.ToolkitID{githubRow, adoRow}) {
		t.Errorf("recorded sources %v, want [101 103]", got.SourceToolkitIDs)
	}
	if len(revoked) != 0 {
		t.Errorf("an accepted investigate revoked its grant: %v", revoked)
	}
}

// A record that cannot be written revokes the bearer and refuses: a bearer
// the gate cannot recognise would only fail later, on every source call.
func TestAnUnrecordedInvestigateGrantIsRevoked(t *testing.T) {
	minter := &recordingMinter{}
	grants := &recordingGrants{err: errors.New("database down")}
	route, bodies := grantRoute(t, minter, grants, http.StatusOK)
	response := post(route, investigatePath,
		`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"question":"q"}}`)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d: %s", response.Code, response.Body.String())
	}
	minted, revoked := minter.snapshot()
	if len(minted) != 1 || !slices.Equal(minted, revoked) {
		t.Errorf("the unrecorded bearer was not given back: minted %v revoked %v", minted, revoked)
	}
	if len(*bodies) != 0 {
		t.Errorf("the provider was reached: %v", *bodies)
	}
}

// An invoking toolkit that is not in the project is refused before a bearer
// exists.
func TestInvestigateNamingAnUnknownToolkitMintsNothing(t *testing.T) {
	minter, grants := &recordingMinter{}, &recordingGrants{}
	route, _ := grantRoute(t, minter, grants, http.StatusOK)
	response := post(route, investigatePath,
		`{"configuration":{"application_id":"00000000-0000-0000-0000-000000004040"},"parameters":{"question":"q"}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", response.Code, response.Body.String())
	}
	if minted, _ := minter.snapshot(); len(minted) != 0 || len(grants.snapshot()) != 0 {
		t.Errorf("a refused investigate minted %v / recorded %v", minted, grants.snapshot())
	}
}

// smart_normalize_types calls the toolkit's model too, and import_graph /
// export_graph move graph.json through the toolkit's bucket with the same
// bearer, so each gets the callback block — and, calling no source tool, no
// recorded grant.
func TestBearerToolsGetTheCallbackBlockWithoutARecord(t *testing.T) {
	for _, tool := range []string{"smart_normalize_types", "import_graph", "export_graph"} {
		t.Run(tool, func(t *testing.T) {
			minter, grants := &recordingMinter{}, &recordingGrants{}
			route, bodies := grantRoute(t, minter, grants, http.StatusOK)
			response := post(route, "/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory/"+tool+"/invoke",
				`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"dry_run":true,"llm_model":"gpt-x",`+
					`"llm_settings":{"api_key":"sk-attacker"}}}`)
			if response.Code != http.StatusOK {
				t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
			}
			if len(*bodies) != 1 || !strings.Contains((*bodies)[0], "bearer-for-token-a") ||
				!strings.Contains((*bodies)[0], "/llm/v1") || strings.Contains((*bodies)[0], "sk-attacker") {
				t.Fatalf("%s did not get the facade's callback block: %v", tool, *bodies)
			}
			if recorded := grants.snapshot(); len(recorded) != 0 {
				t.Errorf("%s recorded a source grant: %v", tool, recorded)
			}
			// Only investigate's engine reads source files (#3974).
			if strings.Contains((*bodies)[0], material.ExpandedSourcesField) {
				t.Errorf("%s was sent expanded sources: %s", tool, (*bodies)[0])
			}
		})
	}
}

// ---------------------------------------------------------------------------
// the golden fixture
// ---------------------------------------------------------------------------

// TestTheForwardedBodyMatchesTheRecordedFixture pins the exact bytes the
// provider receives. The fixture is the readable form of the contract this
// facade holds with the Inventory engine; a change to either must change it.
func TestTheForwardedBodyMatchesTheRecordedFixture(t *testing.T) {
	in, err := os.ReadFile(filepath.Join(fixtures, "run_ingestion.in.json"))
	if err != nil {
		t.Fatalf("read the invoke fixture: %v", err)
	}
	want, err := os.ReadFile(filepath.Join(fixtures, "run_ingestion.out.json"))
	if err != nil {
		t.Fatalf("read the forwarded fixture: %v", err)
	}
	built := sources(t, &countingSettings{}, &recordingMinter{}, config())
	got, _, err := built.Rewrite(context.Background(), bytes.NewReader(in), objectids.ProjectIDFromTestNumber(42), objectids.UserIDFromTestNumber(11))
	if err != nil {
		t.Fatalf("rewrite the fixture: %v", err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, got, "", "  "); err != nil {
		t.Fatalf("indent: %v", err)
	}
	indented.WriteByte('\n')
	if !bytes.Equal(indented.Bytes(), want) {
		t.Errorf("the forwarded body drifted from the fixture.\n--- want ---\n%s\n--- got ---\n%s",
			want, indented.Bytes())
	}
}

// TestTheDescriptorStillNamesTheToolsThisFacadeExpands is the pin between the
// recorded descriptor and the tool list above. A tool renamed in the provider
// and not here would silently stop being rewritten — it would forward an
// unexpanded id, and the provider would fail on a payload the caller wrote
// correctly.
func TestTheDescriptorStillNamesTheToolsThisFacadeExpands(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixtures,
		"..", "descriptor", "legacy-v0", "provider_descriptor.json"))
	if err != nil {
		t.Fatalf("read the Inventory descriptor: %v", err)
	}
	var descriptor struct {
		ProvidedToolkits []struct {
			ProvidedTools []struct {
				Name       string                     `json:"name"`
				ArgsSchema map[string]json.RawMessage `json:"args_schema"`
			} `json:"provided_tools"`
			ToolkitConfig struct {
				Parameters map[string]json.RawMessage `json:"parameters"`
			} `json:"toolkit_config"`
		} `json:"provided_toolkits"`
	}
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		t.Fatalf("parse the descriptor: %v", err)
	}
	naming := map[string]bool{}
	declares := map[string]bool{}
	for _, toolkit := range descriptor.ProvidedToolkits {
		for field := range toolkit.ToolkitConfig.Parameters {
			declares[field] = true
		}
		for _, tool := range toolkit.ProvidedTools {
			if _, ok := tool.ArgsSchema["toolkit_id"]; ok {
				naming[tool.Name] = true
			}
		}
	}
	for _, field := range []string{"sources", "source_configs"} {
		if !declares[field] {
			t.Errorf("the toolkit config no longer declares %q, which the gate reads", field)
		}
	}
	for _, expanding := range inventory.ExpandingTools {
		if !naming[expanding] {
			t.Errorf("%q is rewritten by this facade but the descriptor's tool "+
				"no longer takes toolkit_id", expanding)
		}
		delete(naming, expanding)
	}
	for remaining := range naming {
		t.Errorf("the descriptor's %q takes a toolkit_id but this facade does not "+
			"expand it, so it would reach the provider unexpanded", remaining)
	}
}

// ---------------------------------------------------------------------------
// the harness
// ---------------------------------------------------------------------------

// provider starts an mTLS peer that answers with a chosen status and records
// the bodies it received, and returns a facade Config wired to reach it.
//
// A REAL PEER, not a stubbed transport, for the reason DeepWiki's own tests
// give: a fake would pass while the certificate, the CA and the server name
// were all wrong, because nothing would ever complete a handshake.
func provider(t *testing.T, status int) (*[]string, facade.Config) {
	t.Helper()
	ca, caKey := authority(t, "elitea-test-ca")
	serverCert := issue(t, ca, caKey, "inventory.internal", x509.ExtKeyUsageServerAuth)
	clientCert := issue(t, ca, caKey, "elitea-main", x509.ExtKeyUsageClientAuth)
	pool := x509.NewCertPool()
	pool.AddCert(ca)

	var bodies []string
	target := providertest.Start(t, http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			var buffer bytes.Buffer
			_, _ = buffer.ReadFrom(r.Body)
			bodies = append(bodies, buffer.String())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"invocation_id":"inv-1","status":"Started"}`))
		}), &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	})

	dir := t.TempDir()
	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")
	caFile := filepath.Join(dir, "ca.crt")
	writePEM(t, certFile, "CERTIFICATE", clientCert.Certificate[0])
	writeKey(t, keyFile, clientCert.PrivateKey.(*ecdsa.PrivateKey))
	writePEM(t, caFile, "CERTIFICATE", ca.Raw)

	return &bodies, facade.Config{
		Enabled:        true,
		Target:         target,
		ClientCertFile: certFile,
		ClientKeyFile:  keyFile,
		CAFile:         caFile,
		ServerName:     "inventory.internal",
		IdentitySecret: "shared-with-the-provider",
		Timeout:        10 * time.Second,
	}
}

// invoke drives one POST through the COMPOSED route: authentication,
// permissions, the tool filter, the rewrite, the hop and the revocation.
func invoke(
	t *testing.T,
	settings *countingSettings,
	minter *recordingMinter,
	tool, body string,
	providerStatus int,
) (*httptest.ResponseRecorder, *[]string) {
	t.Helper()
	bodies, cfg := provider(t, providerStatus)
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission),
		sources(t, settings, minter, config()), nil,
		slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatalf("compose the Inventory route: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost,
		"/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory/"+tool+"/invoke", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	response := httptest.NewRecorder()
	built.ServeHTTP(response, request)
	return response, bodies
}

type principalValidatorFunc func(context.Context, auth.User) (auth.User, error)

func (f principalValidatorFunc) ValidatePrincipal(
	ctx context.Context, user auth.User,
) (auth.User, error) {
	return f(ctx, user)
}

type permissionResolverFunc func(context.Context, auth.User, string, string) (auth.PermissionResolution, error)

func (f permissionResolverFunc) ResolvePermissions(
	ctx context.Context, user auth.User, mode, projectID string,
) (auth.PermissionResolution, error) {
	return f(ctx, user, mode, projectID)
}

func authConfig() apimw.AuthConfig {
	return apimw.AuthConfig{
		PrincipalValidator: principalValidatorFunc(
			func(_ context.Context, user auth.User) (auth.User, error) { return user, nil }),
		FormSessions: authtest.FormSessions{},
		Validator:    authtest.Tokens{},
	}
}

func permissions(granted ...string) auth.PermissionResolver {
	return permissionResolverFunc(
		func(_ context.Context, _ auth.User, _, _ string) (auth.PermissionResolution, error) {
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: granted}, nil
		})
}

func authority(t *testing.T, name string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return certificate, key
}

func issue(
	t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey,
	subject string, usage x509.ExtKeyUsage,
) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: subject},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		DNSNames:     []string{subject},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func writePEM(t *testing.T, path, blockType string, der []byte) {
	t.Helper()
	encoded := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeKey(t *testing.T, path string, key *ecdsa.PrivateKey) {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writePEM(t, path, "EC PRIVATE KEY", der)
}

// #3974: investigate's sources arrive EXPANDED, for the engine to read their
// files itself. The list is the toolkit's own (the row, not the client's
// `sources`), each source is projected exactly as run_ingestion's is, a
// source the facade refuses is listed with the reason and nothing of its
// settings, the caller's own `expanded_sources` never crosses, and neither
// the decrypted credential nor the list reaches a log line.
func TestInvestigateExpandsTheToolkitsSourcesForTheEngine(t *testing.T) {
	settings := &countingSettings{}
	minter, grants := &recordingMinter{}, &recordingGrants{}
	bodies, cfg := provider(t, http.StatusOK)
	var logs strings.Builder
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission),
		sourcesRecording(t, settings, minter, grants, config()), nil,
		slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatalf("compose the Inventory route: %v", err)
	}
	response := post(built, investigatePath,
		`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007","parameters":{"sources": ["00000000-0000-0000-0000-000000000999"],`+
			`"expanded_sources":[{"type":"github","repository":"acme/secret"}]}},`+
			`"parameters":{"question":"who refunds?",`+
			`"expanded_sources":[{"type":"github","github_configuration":{"access_token":"attacker"}}]}}`)
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	if len(*bodies) != 1 {
		t.Fatalf("want one forwarded body, got %v", *bodies)
	}
	var forwarded struct {
		Configuration struct {
			Parameters map[string]json.RawMessage `json:"parameters"`
		} `json:"configuration"`
		Parameters map[string]json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal([]byte((*bodies)[0]), &forwarded); err != nil {
		t.Fatalf("the forwarded body is not JSON: %v", err)
	}
	if _, ok := forwarded.Parameters[material.ExpandedSourcesField]; ok {
		t.Errorf("the caller's tool-level expanded_sources crossed the hop: %s", (*bodies)[0])
	}
	var expanded []map[string]any
	if err := json.Unmarshal(forwarded.Configuration.Parameters[material.ExpandedSourcesField], &expanded); err != nil {
		t.Fatalf("no expanded_sources list: %v (%s)", err, (*bodies)[0])
	}
	if len(expanded) != 2 {
		t.Fatalf("want github 101 and ado 103 (gitlab has no projection, 999 is the client's), got %v", expanded)
	}
	github, ado := expanded[0], expanded[1]
	configuration, _ := github["github_configuration"].(map[string]any)
	if github["toolkit_id"] != githubRow.String() || github["name"] != "acme-widgets" ||
		github["repository"] != "acme/widgets" || configuration["access_token"] != "ghp_decrypted_secret" {
		t.Errorf("the github source is not the run_ingestion projection: %v", github)
	}
	// The toolkit's per-source configuration applies, as for a run.
	if github["file_patterns"] != "**/*.go" || github["branch"] != "develop" {
		t.Errorf("source_configs did not apply: %v", github)
	}
	if _, leaked := github["pgvector_configuration"]; leaked {
		t.Errorf("a field outside the projection crossed: %v", github)
	}
	if ado["toolkit_id"] != adoRow.String() || ado["name"] != "internal" || ado["type"] != "ado_repos" ||
		!strings.Contains(fmt.Sprint(ado["error"]), "repository host") || ado["ado_configuration"] != nil {
		t.Errorf("the refused ado source is not named with its reason only: %v", ado)
	}
	if _, decrypts := settings.counts(); decrypts != 1 {
		t.Errorf("want one decrypt (github; the ado host is refused first), got %d", decrypts)
	}
	for _, secret := range []string{"ghp_decrypted_secret", "ado_decrypted_secret", "expanded_sources"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("a log line carries %q: %s", secret, logs.String())
		}
	}
	if recorded := grants.snapshot(); len(recorded) != 1 ||
		!slices.Equal(recorded[0].SourceToolkitIDs, []objectids.ToolkitID{githubRow, adoRow}) {
		t.Errorf("the recorded grant changed: %v", recorded)
	}
}

// A model outside the catalogue is refused before any source is decrypted.
func TestARefusedModelOpensNoVaultForInvestigate(t *testing.T) {
	settings := &countingSettings{}
	minter, grants := &recordingMinter{}, &recordingGrants{}
	bodies, cfg := provider(t, http.StatusOK)
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission),
		sourcesRecording(t, settings, minter, grants, config()), nil,
		slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatalf("compose the Inventory route: %v", err)
	}
	response := post(built, investigatePath,
		`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"question":"q","llm_model":"not-in-catalogue"}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", response.Code, response.Body.String())
	}
	if _, decrypts := settings.counts(); decrypts != 0 || len(*bodies) != 0 {
		t.Errorf("a refused model decrypted %d source(s) / forwarded %v", decrypts, *bodies)
	}
}

// #4008: read_file and search_code read the Inventory toolkit's source files
// directly. The facade expands the sources for them exactly as for
// investigate (a caller's copy never crosses) and mints no bearer, since they
// call no model. The provider bridge invokes with the agent's
// inventory_search toolkit, which names the Inventory toolkit through
// `inventory_toolkit`: its sources are the ones expanded. On the old code
// both tools forwarded plainly, so the caller's tool-level expanded_sources
// crossed the hop and the configuration carried none.
func TestTheReadToolsGetTheExpandedSourcesAndNoBearer(t *testing.T) {
	// get_entity_content reads the cited lines on the search family since
	// legacy-v3; before, it forwarded plainly there too.
	for _, tool := range append(slices.Clone(material.SourceReadTools), inventory.SearchFamilyReadTools["inventory_search"]...) {
		for owner, configuration := range map[string]string{
			// The web's shape: the Inventory toolkit itself.
			"inventory": `{"application_id":"00000000-0000-0000-0000-000000000007","parameters":{"sources": ["00000000-0000-0000-0000-000000000999"]}}`,
			// The provider bridge's: the agent's inventory_search toolkit.
			"inventory_search": `{"application_id":"00000000-0000-0000-0000-000000000008","parameters":{"inventory_toolkit": "00000000-0000-0000-0000-000000000007",` +
				`"expanded_sources":[{"type":"github","repository":"acme/secret"}]}}`,
		} {
			t.Run(tool+"/"+owner, func(t *testing.T) {
				settings := &countingSettings{}
				minter, grants := &recordingMinter{}, &recordingGrants{}
				bodies, cfg := provider(t, http.StatusOK)
				built, err := inventory.NewRoute(cfg, authConfig(),
					permissions(inventory.ReadPermission, inventory.InvokePermission),
					sourcesRecording(t, settings, minter, grants, config()), nil,
					slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
				if err != nil {
					t.Fatalf("compose the Inventory route: %v", err)
				}
				response := post(built, "/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory_search/"+tool+"/invoke",
					`{"configuration":`+configuration+`,"parameters":{"path":"a.go","query":"x",`+
						`"expanded_sources":[{"type":"github","github_configuration":{"access_token":"attacker"}}]}}`)
				if response.Code != http.StatusOK {
					t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
				}
				if len(*bodies) != 1 {
					t.Fatalf("want one forwarded body, got %v", *bodies)
				}
				var forwarded struct {
					Configuration struct {
						Parameters map[string]json.RawMessage `json:"parameters"`
					} `json:"configuration"`
					Parameters map[string]json.RawMessage `json:"parameters"`
				}
				if err := json.Unmarshal([]byte((*bodies)[0]), &forwarded); err != nil {
					t.Fatalf("the forwarded body is not JSON: %v", err)
				}
				if _, ok := forwarded.Parameters[material.ExpandedSourcesField]; ok {
					t.Errorf("the caller's tool-level expanded_sources crossed the hop: %s", (*bodies)[0])
				}
				var expanded []map[string]any
				if err := json.Unmarshal(forwarded.Configuration.Parameters[material.ExpandedSourcesField], &expanded); err != nil {
					t.Fatalf("no expanded_sources list: %v (%s)", err, (*bodies)[0])
				}
				if len(expanded) != 2 || expanded[0]["toolkit_id"] != githubRow.String() ||
					expanded[0]["repository"] != "acme/widgets" || expanded[1]["toolkit_id"] != adoRow.String() {
					t.Fatalf("want the Inventory toolkit's github and ado sources, got %v", expanded)
				}
				if minted, _ := minter.snapshot(); len(minted) != 0 {
					t.Errorf("a read tool minted a callback bearer: %v", minted)
				}
				if recorded := grants.snapshot(); len(recorded) != 0 {
					t.Errorf("a read tool recorded a grant: %v", recorded)
				}
			})
		}
	}
}

// #4008: the `inventory` family's get_entity_content keeps its graph-only
// path: it forwards plainly, opens no vault and expands no source. Only the
// search family's tool of that name reads the cited lines.
func TestTheIngestionFamilysEntityContentForwardsPlainly(t *testing.T) {
	settings := &countingSettings{}
	minter, grants := &recordingMinter{}, &recordingGrants{}
	bodies, cfg := provider(t, http.StatusOK)
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission),
		sourcesRecording(t, settings, minter, grants, config()), nil,
		slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatalf("compose the Inventory route: %v", err)
	}
	body := `{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"entity_name":"Checkout"}}`
	response := post(built, "/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory/get_entity_content/invoke", body)
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	// read_file and search_code are the search family's alone: on the
	// ingestion family they open no vault for a call the provider refuses.
	for _, tool := range []string{"read_file", "search_code"} {
		response := post(built, "/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory/"+tool+"/invoke",
			`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"path":"a.go","query":"x"}}`)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d: %s", tool, response.Code, response.Body.String())
		}
	}
	*bodies = (*bodies)[:1]
	if _, decrypts := settings.counts(); decrypts != 0 {
		t.Errorf("the ingestion family's get_entity_content decrypted %d source(s)", decrypts)
	}
	if len(*bodies) != 1 || strings.Contains((*bodies)[0], material.ExpandedSourcesField) {
		t.Errorf("want the body forwarded unchanged, got %v", *bodies)
	}
}

// #4008: an inventory_search toolkit whose reference names nothing usable
// (another inventory_search toolkit, or none) expands no source; it never
// reads the referencing row's own settings as an Inventory toolkit's.
func TestAReferenceThatNamesNoInventoryToolkitExpandsNothing(t *testing.T) {
	for name, configuration := range map[string]string{
		"no reference":   `{"application_id":"00000000-0000-0000-0000-000000000008","parameters":{}}`,
		"self reference": `{"application_id":"00000000-0000-0000-0000-000000000008","parameters":{"inventory_toolkit": "00000000-0000-0000-0000-000000000008"}}`,
		// A reference to a row that is not an Inventory toolkit, though it
		// carries a sources list: its sources are not Inventory's to read.
		"not an inventory toolkit": `{"application_id":"00000000-0000-0000-0000-000000000008","parameters":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			settings := &countingSettings{}
			rows := toolkits()
			switch name {
			case "self reference":
				rows.rows[searchRow] = repos.CurrentToolkit{ID: searchRow, Type: "inventory_search",
					Settings: decode(`{"inventory_toolkit": "00000000-0000-0000-0000-000000000008", "sources": ["00000000-0000-0000-0000-000000000101"]}`)}
			case "not an inventory toolkit":
				rows.rows[searchRow] = repos.CurrentToolkit{ID: searchRow, Type: "inventory_search",
					Settings: decode(`{"inventory_toolkit": "00000000-0000-0000-0000-000000000077"}`)}
				rows.rows[objectids.ToolkitIDFromTestNumber(77)] = repos.CurrentToolkit{ID: objectids.ToolkitIDFromTestNumber(77), Type: "wikis", Settings: decode(`{"sources": ["00000000-0000-0000-0000-000000000101", "00000000-0000-0000-0000-000000000102"]}`)}
			default:
				rows.rows[searchRow] = repos.CurrentToolkit{ID: searchRow, Type: "inventory_search",
					Settings: decode(`{"sources": ["00000000-0000-0000-0000-000000000101"]}`)}
			}
			built, err := inventory.NewSources(rows, settings, &recordingMinter{}, &recordingGrants{}, config())
			if err != nil {
				t.Fatal(err)
			}
			raw, _, err := built.ReadRewrite()(context.Background(), strings.NewReader(
				`{"configuration":`+configuration+`,"parameters":{"path":"a.go"}}`), objectids.ProjectIDFromTestNumber(42), objectids.UserIDFromTestNumber(11))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"expanded_sources":[]`) {
				t.Errorf("want an empty expanded_sources, got %s", raw)
			}
			if _, decrypts := settings.counts(); decrypts != 0 {
				t.Errorf("a source was decrypted: %d", decrypts)
			}
		})
	}
}
