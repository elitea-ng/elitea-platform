package account

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
)

// fakeResolver is an in-memory CredentialResolver. It models elitea-main's
// ProviderCredentialService for the account tests: it reads the row from the
// bound fakeDB by (owner project, configuration id), returns a literal value
// verbatim and resolves a {{secret.NAME}} reference against the OWNER's
// secrets. remote_resolver_test.go tests the real client.
type fakeResolver struct {
	// secrets maps owner project → secret name → value.
	secrets map[string]map[string]string
	// err fails every call (elitea-main unreachable, a refused grant).
	err error
	// refuse refuses a row with the given error.
	refuse map[CredentialRef]error

	mu      sync.Mutex
	db      *fakeDB
	batches [][]CredentialRef
}

// bind attaches the fake to the rows it resolves. A nil receiver builds an
// empty fake, so newTestAccount(t, db, nil) works.
func (f *fakeResolver) bind(db rowQuerier) *fakeResolver {
	if f == nil {
		f = &fakeResolver{}
	}
	if d, ok := db.(*fakeDB); ok {
		f.db = d
	}
	return f
}

// calls returns the batches the account sent, in order.
func (f *fakeResolver) calls() [][]CredentialRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]CredentialRef(nil), f.batches...)
}

func (f *fakeResolver) ResolveCredentials(_ context.Context, refs []CredentialRef) (map[CredentialRef]Resolution, error) {
	f.mu.Lock()
	f.batches = append(f.batches, append([]CredentialRef(nil), refs...))
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[CredentialRef]Resolution, len(refs))
	for _, ref := range refs {
		if err := f.refuse[ref.row()]; err != nil {
			out[ref] = Resolution{Refusal: err}
			continue
		}
		data, ok := f.row(ref)
		if !ok {
			out[ref] = Resolution{Refusal: ErrCredentialSecretUnresolved}
			continue
		}
		material := map[string]string{}
		refused := false
		for name, stored := range data {
			plain, ok := f.resolve(ref.OwnerProjectID, stored)
			if !ok {
				refused = true
				break
			}
			material[name] = plain
		}
		if refused {
			out[ref] = Resolution{Refusal: ErrCredentialSecretUnresolved}
			continue
		}
		out[ref] = Resolution{Material: material}
	}
	return out, nil
}

func (f *fakeResolver) ResolveGuardrailSecret(context.Context, GuardrailSecretRequest) (string, error) {
	return "", errors.New("fakeResolver: no guardrail secrets")
}

func (f *fakeResolver) Invalidate(context.Context, CredentialRef) {}

// row returns the stored secret fields of the row, as elitea-main reads them
// (storedSecretFields): api_key or the legacy api_token, aws_secret_access_key
// and vertex_credentials, each only when it holds a value.
func (f *fakeResolver) row(ref CredentialRef) (map[string]string, bool) {
	if f.db == nil {
		return nil, false
	}
	rows := f.db.rows
	if f.db.bySchema != nil {
		rows = f.db.rowsOf(ref.OwnerProjectID)
	}
	for _, row := range rows {
		if row[0].(string) != ref.ConfigurationID {
			continue
		}
		var d credentialData
		if raw := row[2].([]byte); len(raw) > 0 {
			if err := json.Unmarshal(raw, &d); err != nil {
				return nil, false
			}
		}
		out := map[string]string{}
		for name, value := range map[string]string{
			materialAPIKey:             d.credentialKeyRef(),
			materialAWSSecretAccessKey: storedValue(d.AWSSecretAccessKey),
			materialVertexCredentials:  storedValue(string(d.VertexCredentials)),
		} {
			if value != "" {
				out[name] = value
			}
		}
		return out, true
	}
	return nil, false
}

func (f *fakeResolver) resolve(owner, stored string) (string, bool) {
	const prefix, suffix = "{{secret.", "}}"
	if !strings.HasPrefix(stored, prefix) || !strings.HasSuffix(stored, suffix) {
		return stored, true
	}
	vault, found := f.secrets[owner]
	if !found {
		vault = f.secrets[testNumber(owner)]
	}
	value, ok := vault[stored[len(prefix):len(stored)-len(suffix)]]
	return value, ok
}

// fakeResolved returns cfg with a fakeResolver bound to cfg.DB.
func fakeResolved(cfg Config, resolver *fakeResolver) Config {
	cfg.Resolver = resolver.bind(cfg.DB)
	return cfg
}
