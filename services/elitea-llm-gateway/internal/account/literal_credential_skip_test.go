package account

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

func newLiteralAccount(t *testing.T, db *fakeDB, resolver *fakeResolver) *EliteaAccount {
	t.Helper()
	a, err := New(Config{
		DB: db, Resolver: resolver.bind(db), ProviderConcurrency: 50,
		PublicProjectID: publicProject, RejectLiterals: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Review of #2964: in reject mode a row that still holds a plaintext key is
// skipped on an unlinked request, so the provider's sealed credential keeps
// serving; a request whose model links that row gets the named refusal. With
// #2974 the row is refused from the row itself and never sent to elitea-main,
// which returns a provider literal as it is.
func TestALiteralCredentialRowDoesNotPoisonTheProvider(t *testing.T) {
	rows := func() *fakeDB {
		return &fakeDB{rows: [][]any{
			openAIRow("plain", "plaintext-openai", "sk-plaintext", false),
			openAIRow("sealed", "sealed-openai", "{{secret.OPENAI}}", false),
		}}
	}
	resolver := func() *fakeResolver {
		return &fakeResolver{secrets: map[string]map[string]string{callerProject: {"OPENAI": "sk-from-vault"}}}
	}

	r := resolver()
	keys, err := newLiteralAccount(t, rows(), r).GetKeysForProvider(ctxWithProject(callerProject), schemas.OpenAI)
	if err != nil || len(keys) != 1 || keys[0].ID != "sealed" || keys[0].Value.Val != "sk-from-vault" {
		t.Fatalf("keys = %+v, err = %v, want the sealed credential with the plaintext row skipped", keys, err)
	}
	for _, batch := range r.calls() {
		for _, ref := range batch {
			if ref.ConfigurationID == "plain" {
				t.Fatal("a refused literal row was sent to elitea-main")
			}
		}
	}

	ctx := ctxWithLink(callerProject, LinkedCredential{ProjectID: callerProject, ConfigID: "plain", Title: "plaintext-openai"})
	keys, err = newLiteralAccount(t, rows(), resolver()).GetKeysForProvider(ctx, schemas.OpenAI)
	if !errors.Is(err, ErrLiteralCredential) || len(keys) != 0 {
		t.Fatalf("keys = %+v, err = %v, want the literal refusal for the linked row", keys, err)
	}

	only := &fakeDB{rows: [][]any{openAIRow("plain", "plaintext-openai", "sk-plaintext", false)}}
	if _, err := newLiteralAccount(t, only, resolver()).GetKeysForProvider(ctxWithProject(callerProject), schemas.OpenAI); !errors.Is(err, ErrLiteralCredential) {
		t.Fatalf("err = %v, want the literal refusal when no other row serves", err)
	}

	// Accept mode (the default) sends the literal row and serves it.
	a, err := New(Config{DB: rows(), Resolver: resolver().bind(rows()), PublicProjectID: publicProject})
	if err != nil {
		t.Fatal(err)
	}
	keys, err = a.GetKeysForProvider(ctxWithProject(callerProject), schemas.OpenAI)
	if err != nil || len(keys) != 2 {
		t.Fatalf("accept mode: keys = %+v, err = %v, want both rows", keys, err)
	}
}

func TestHoldsLiteral(t *testing.T) {
	for c, want := range map[credential]bool{
		{}:                                     false,
		{apiKeyRef: "{{secret.K}}"}:            false,
		{apiKeyRef: "sk-x"}:                    true,
		{apiKeyRef: "{{secret.}}"}:             true, // elitea-main does not resolve it as a reference
		{awsSecretAccessKeyRef: "aws-x"}:       true,
		{vertexCredentialsRef: `{"a":1}`}:      true,
		{apiKeyRef: " {{secret.K}}"}:           true,
		{vertexCredentialsRef: "{{secret.V}}"}: false,
	} {
		if got := c.holdsLiteral(); got != want {
			t.Errorf("%+v: holdsLiteral = %v, want %v", c, got, want)
		}
	}
	if reason := credentialRejectionReason(fmt.Errorf("wrap: %w", ErrLiteralCredential)); reason != LiteralCredentialReason {
		t.Fatalf("reason = %q, want %q", reason, LiteralCredentialReason)
	}
}

func TestRejectLiteralCredentialsFromEnv(t *testing.T) {
	for value, want := range map[string]bool{"": false, "accept": false, "reject": true, " reject ": true} {
		got, err := RejectLiteralCredentialsFromEnv(func(string) string { return value })
		if err != nil || got != want {
			t.Fatalf("%q: got %v, %v; want %v", value, got, err, want)
		}
	}
	_, err := RejectLiteralCredentialsFromEnv(func(string) string { return "maybe-secret" })
	if err == nil || !strings.Contains(err.Error(), LiteralCredentialsEnvVar) || strings.Contains(err.Error(), "maybe-secret") {
		t.Fatalf("invalid value: err = %v; want one naming the variable only", err)
	}
}

// Issue #3719: the counter moves once per selected plaintext row, by outcome
// only, in either mode, and never for a reference.
func TestLiteralCredentialCounterByOutcome(t *testing.T) {
	rows := func() *fakeDB {
		return &fakeDB{rows: [][]any{
			openAIRow("plain", "plaintext-openai", "sk-plaintext", false),
			openAIRow("sealed", "sealed-openai", "{{secret.OPENAI}}", false),
		}}
	}
	resolver := func() *fakeResolver {
		return &fakeResolver{secrets: map[string]map[string]string{callerProject: {"OPENAI": "sk-from-vault"}}}
	}
	accepted, rejected := metrics.LiteralCredentials.Value("accepted"), metrics.LiteralCredentials.Value("rejected")

	db := rows()
	a, err := New(Config{DB: db, Resolver: resolver().bind(db), ProviderConcurrency: 50, PublicProjectID: publicProject})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetKeysForProvider(ctxWithProject(callerProject), schemas.OpenAI); err != nil {
		t.Fatal(err)
	}
	if got := metrics.LiteralCredentials.Value("accepted") - accepted; got != 1 {
		t.Fatalf("accepted moved by %d, want 1 (the sealed row is not counted)", got)
	}
	if got := metrics.LiteralCredentials.Value("rejected") - rejected; got != 0 {
		t.Fatalf("rejected moved by %d in accept mode", got)
	}

	if _, err := newLiteralAccount(t, rows(), resolver()).GetKeysForProvider(ctxWithProject(callerProject), schemas.OpenAI); err != nil {
		t.Fatal(err)
	}
	if got := metrics.LiteralCredentials.Value("rejected") - rejected; got != 1 {
		t.Fatalf("rejected moved by %d, want 1", got)
	}
	if got := metrics.LiteralCredentials.Value("accepted") - accepted; got != 1 {
		t.Fatalf("accepted moved in reject mode: %d", got)
	}
}
