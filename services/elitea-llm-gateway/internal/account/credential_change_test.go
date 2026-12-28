package account

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/credentialgrant"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func guardrailCalls(svc *credentialService) int {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return len(svc.guardrail)
}

// A row event drops every cached copy of that row, whatever grant project
// fetched it, and the next request calls elitea-main again. Another row of the
// same owner stays cached (issue #3515).
func TestApplyCredentialChange_RowEventDropsTheRow(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"00000000-0000-4000-8000-000000000042": "sk-old", "00000000-0000-4000-8000-000000000043": "sk-other"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	until := time.Now().Add(time.Minute)
	changed := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000001", ConfigurationID: "00000000-0000-4000-8000-000000000042"}
	other := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000001", ConfigurationID: "00000000-0000-4000-8000-000000000043"}
	for _, project := range []int64{7, 8} {
		p := guid(project)
		if _, err := r.ResolveCredentials(callCtx(p, testGrant(t, project, until)), []CredentialRef{changed, other}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}

	if n := r.ApplyCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(1), ConfigurationID: "00000000-0000-4000-8000-000000000042"}); n != 2 {
		t.Fatalf("dropped %d entries, want the row's 2 copies", n)
	}
	svc.set(func(s *credentialService) { s.keys["00000000-0000-4000-8000-000000000042"] = "sk-new" })
	got, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), []CredentialRef{changed, other})
	if err != nil {
		t.Fatal(err)
	}
	if key := got[changed].Material[materialAPIKey]; key != "sk-new" {
		t.Fatalf("api key = %q, want the changed secret", key)
	}
	calls := svc.calls()
	if len(calls) != 3 || len(calls[2].GetCredentials()) != 1 || calls[2].GetCredentials()[0].GetConfigurationId() != "00000000-0000-4000-8000-000000000042" {
		t.Fatalf("the next request asked for %v, want only the changed row", calls[len(calls)-1].GetCredentials())
	}
}

// A vault event drops every row of its owner and keeps the rows of other
// owners.
func TestApplyCredentialChange_VaultEventDropsTheOwnersRows(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"00000000-0000-4000-8000-000000000042": "a", "00000000-0000-4000-8000-000000000043": "b", "44": "c"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	r.publicProjectID = objectids.ProjectIDFromTestNumber(1)
	until := time.Now().Add(time.Minute)
	refs := []CredentialRef{
		{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "00000000-0000-4000-8000-000000000042"},
		{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "00000000-0000-4000-8000-000000000043"},
		{OwnerProjectID: "00000000-0000-0000-0000-000000000001", ConfigurationID: "44"},
	}
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), refs); err != nil {
		t.Fatal(err)
	}
	if n := r.ApplyCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(7)}); n != 2 {
		t.Fatalf("dropped %d, want the 2 rows of project 7", n)
	}
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), refs); err != nil {
		t.Fatal(err)
	}
	calls := svc.calls()
	if len(calls) != 2 || len(calls[1].GetCredentials()) != 2 {
		t.Fatalf("calls = %d, last asked %v; want only project 7's two rows", len(calls), calls[len(calls)-1].GetCredentials())
	}
	// An invalid change drops nothing.
	if n := r.ApplyCredentialChange(natsconn.CredentialChange{}); n != 0 {
		t.Fatalf("an invalid change dropped %d", n)
	}
}

// A vault event of the public project drops the guardrail secrets, which
// resolve from that vault; a vault event of another project keeps them.
func TestApplyCredentialChange_PublicVaultDropsGuardrailSecrets(t *testing.T) {
	svc := &credentialService{}
	r, err := NewRemoteResolver(RemoteResolverConfig{
		Client: startCredentialService(t, svc), CacheTTL: DefaultCredentialCacheTTL, PublicProjectID: objectids.ProjectIDFromTestNumber(1),
	})
	if err != nil {
		t.Fatal(err)
	}
	grant := testGrant(t, 7, time.Now().Add(time.Minute))
	req := GuardrailSecretRequest{GuardrailID: "6f1c2d4e-0000-4000-8000-000000000001", Detector: "pii", Field: "auth_secret"}
	resolve := func() {
		t.Helper()
		if _, err := r.ResolveGuardrailSecret(callCtx("00000000-0000-0000-0000-000000000007", grant), req); err != nil {
			t.Fatal(err)
		}
	}
	resolve()
	r.ApplyCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(7)})
	resolve()
	if got := guardrailCalls(svc); got != 1 {
		t.Fatalf("guardrail calls = %d, a vault event of another project dropped the guardrail secret", got)
	}
	if n := r.ApplyCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(1)}); n != 1 {
		t.Fatalf("dropped %d, want the guardrail secret", n)
	}
	resolve()
	if got := guardrailCalls(svc); got != 2 {
		t.Fatalf("guardrail calls = %d, want the next request to call elitea-main", got)
	}
}

// A flush drops every entry; a nil resolver is safe.
func TestFlushCredentialCache(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"00000000-0000-4000-8000-000000000042": "a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	grant := testGrant(t, 7, time.Now().Add(time.Minute))
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", grant), []CredentialRef{{OwnerProjectID: "00000000-0000-0000-0000-000000000001", ConfigurationID: "00000000-0000-4000-8000-000000000042"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ResolveGuardrailSecret(callCtx("00000000-0000-0000-0000-000000000007", grant), GuardrailSecretRequest{
		GuardrailID: "6f1c2d4e-0000-4000-8000-000000000001", Detector: "pii", Field: "f",
	}); err != nil {
		t.Fatal(err)
	}
	if n := r.FlushCredentialCache(); n != 2 {
		t.Fatalf("flushed %d, want 2", n)
	}
	var nilResolver *RemoteResolver
	if nilResolver.FlushCredentialCache() != 0 || nilResolver.ApplyCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(1)}) != 0 {
		t.Fatal("a nil resolver dropped entries")
	}
}

// A change event that arrives while a fetch of the old secret is in flight
// is not undone by that fetch: the fetch answers its own call, but caches
// nothing, so the next request asks elitea-main again.
func TestApplyCredentialChange_InFlightFetchDoesNotCacheTheOldSecret(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"00000000-0000-4000-8000-000000000042": "sk-old"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	svc.during = func() {
		// The row changed and was announced after elitea-main read it for
		// this call.
		r.ApplyCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(1), ConfigurationID: "00000000-0000-4000-8000-000000000042"})
	}
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000001", ConfigurationID: "00000000-0000-4000-8000-000000000042"}
	until := time.Now().Add(time.Minute)
	got, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), []CredentialRef{ref})
	if err != nil || got[ref].Material[materialAPIKey] != "sk-old" {
		t.Fatalf("in-flight call = %v, %v; want its own answer", got, err)
	}
	svc.set(func(s *credentialService) { s.during, s.keys["00000000-0000-4000-8000-000000000042"] = nil, "sk-new" })
	got, err = r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), []CredentialRef{ref})
	if err != nil || got[ref].Material[materialAPIKey] != "sk-new" {
		t.Fatalf("next call = %v, %v; want the new secret from elitea-main", got, err)
	}
	if n := len(svc.calls()); n != 2 {
		t.Fatalf("calls = %d, want the old secret not cached", n)
	}
}

// A put that read its generation before a drop stores nothing; a guardrail
// fetch with no drop in flight is cached as before.
func TestCredentialCache_PutAfterADropStoresNothing(t *testing.T) {
	svc := &credentialService{}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	req := GuardrailSecretRequest{GuardrailID: "g", Detector: "d", Field: "auth_secret"}
	until := time.Now().Add(time.Minute)
	generation := r.cache.snapshot()
	r.FlushCredentialCache()
	if r.cache.put(cacheKey{project: "00000000-0000-0000-0000-000000000007", kind: kindGuardrail, a: "g"}, map[string]string{"auth_secret": "x"}, until, generation) {
		t.Fatal("a put after a drop stored its entry")
	}
	for range 2 {
		if _, err := r.ResolveGuardrailSecret(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), req); err != nil {
			t.Fatal(err)
		}
	}
	if n := guardrailCalls(svc); n != 1 {
		t.Fatalf("guardrail calls = %d, want the second served from the cache", n)
	}
}

// A models event (a model row or a routing rule changed) drops every entry
// cached for a model scope, of every project, and keeps project-scoped and
// guardrail entries (issue #3501).
func TestApplyCredentialChange_ModelsEventDropsModelScopedEntries(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}
	until := time.Now().Add(time.Minute)
	for _, ctx := range []*schemas.BifrostContext{
		modelCall(t, 7, until, "gpt-4o"),
		modelCall(t, 8, until, "claude"),
		callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)),
	} {
		if _, err := r.ResolveCredentials(ctx, []CredentialRef{ref}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.ResolveGuardrailSecret(modelCall(t, 7, until, "gpt-4o"),
		GuardrailSecretRequest{GuardrailID: "g", Detector: "d", Field: "auth_secret"}); err != nil {
		t.Fatal(err)
	}
	if n := r.ApplyCredentialChange(natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromTestNumber(1), Models: true}); n != 2 {
		t.Fatalf("dropped %d entries, want the 2 model-scoped rows", n)
	}
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), []CredentialRef{ref}); err != nil {
		t.Fatal(err)
	}
	if got := len(svc.calls()); got != 3 {
		t.Fatalf("calls = %d, want the project-scoped entry kept", got)
	}
}

// An address and a key stay together: an unchanged row is served from the
// cache, and a changed row is fetched again with no event needed.
func TestACachedKeyStaysWithTheAddressOfItsRow(t *testing.T) {
	row := func(address, secret string) *fakeDB {
		return &fakeDB{rows: [][]any{{"cfg-a", "A", []byte(`{"api_base":"` + address + `","api_key":"{{secret.` + secret + `}}"}`)}}}
	}
	svc := &credentialService{keys: map[string]string{"cfg-a": "key-one"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	serve := func(db *fakeDB) (string, string) {
		t.Helper()
		keys, err := remoteAccount(t, db, r).GetKeysForProvider(
			callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, time.Now().Add(time.Minute))), schemas.VLLM)
		if err != nil || len(keys) != 1 || keys[0].VLLMKeyConfig == nil {
			t.Fatalf("got %d keys, err %v", len(keys), err)
		}
		return keys[0].VLLMKeyConfig.URL.GetValue(), keys[0].Value.GetValue()
	}
	for range 2 {
		if address, key := serve(row("http://one.example.test", "a")); address != "http://one.example.test" || key != "key-one" {
			t.Fatalf("an unchanged row served %q with %q", address, key)
		}
	}
	if got := len(svc.calls()); got != 1 {
		t.Fatalf("calls = %d, want one for an unchanged row", got)
	}
	svc.set(func(s *credentialService) { s.keys["cfg-a"] = "key-two" })
	if address, key := serve(row("http://two.example.test", "b")); address != "http://two.example.test" || key != "key-two" {
		t.Fatalf("a changed row served %q with %q", address, key)
	}
	batch := func(version string) []CredentialRef {
		return []CredentialRef{{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a", Version: version}}
	}
	scope := credentialgrant.Scope{ProjectID: "00000000-0000-0000-0000-000000000007"}
	if flightKey(scope, batch("1")) == flightKey(scope, batch("2")) {
		t.Fatal("two versions of a row share one call")
	}
}

// changingDB serves the row before a save to the first read and the row after
// it to every later read.
type changingDB struct {
	fakeDB
	after *fakeDB
}

func (d *changingDB) Query(ctx context.Context, sql string, args ...any) (pgxRows, error) {
	if len(d.gotSQL) > 0 {
		return d.after.Query(ctx, sql, args...)
	}
	return d.fakeDB.Query(ctx, sql, args...)
}

// A row that a save changes during the call is refused once, and the next
// call reads it again.
func TestARowChangedDuringTheCallIsReadAgain(t *testing.T) {
	row := func(address, secret string) fakeDB {
		return fakeDB{rows: [][]any{{"cfg-a", "A", []byte(`{"api_base":"` + address + `","api_key":"{{secret.` + secret + `}}"}`)}}}
	}
	svc := &credentialService{keys: map[string]string{"cfg-a": "key-two"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	after := row("http://two.example.test", "b")
	a, err := New(Config{
		DB: &changingDB{fakeDB: row("http://one.example.test", "a"), after: &after}, Resolver: r, ProviderConcurrency: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := func() context.Context {
		return callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, time.Now().Add(time.Minute)))
	}
	if keys, err := a.GetKeysForProvider(ctx(), schemas.VLLM); !errors.Is(err, ErrCredentialSecretUnresolved) {
		t.Fatalf("got %d keys, err %v", len(keys), err)
	}
	keys, err := a.GetKeysForProvider(ctx(), schemas.VLLM)
	if err != nil || len(keys) != 1 || keys[0].VLLMKeyConfig.URL.GetValue() != "http://two.example.test" ||
		keys[0].Value.GetValue() != "key-two" {
		t.Fatalf("the next call got %d keys, err %v", len(keys), err)
	}
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, want the refused key not cached", got)
	}
}
