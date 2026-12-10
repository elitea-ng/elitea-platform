package account

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

// rejectingVault is fakeVault under ELITEA_GATEWAY_LITERAL_CREDENTIALS=reject:
// a value that is not a {{secret.NAME}} reference is refused.
type rejectingVault struct{ fakeVault }

func (v *rejectingVault) Resolve(ctx context.Context, projectID, secretRef string) (string, error) {
	if !strings.HasPrefix(secretRef, "{{secret.") {
		return "", ErrLiteralCredential
	}
	return v.fakeVault.Resolve(ctx, projectID, secretRef)
}

// Review of #2964: in reject mode a row that still holds a plaintext key is
// skipped on an unlinked request, so the provider's sealed credential keeps
// serving; a request whose model links that row gets the named refusal.
func TestALiteralCredentialRowDoesNotPoisonTheProvider(t *testing.T) {
	rows := func() *fakeDB {
		return &fakeDB{rows: [][]any{
			openAIRow("plain", "plaintext-openai", "sk-plaintext", false),
			openAIRow("sealed", "sealed-openai", "{{secret.OPENAI}}", false),
		}}
	}
	vault := &rejectingVault{fakeVault{secrets: map[string]map[string]string{callerProject: {"OPENAI": "sk-from-vault"}}}}

	keys, err := newSharedAccount(t, rows(), vault).GetKeysForProvider(ctxWithProject(callerProject), schemas.OpenAI)
	if err != nil || len(keys) != 1 || keys[0].ID != "sealed" || keys[0].Value.Val != "sk-from-vault" {
		t.Fatalf("keys = %+v, err = %v, want the sealed credential with the plaintext row skipped", keys, err)
	}

	ctx := ctxWithLink(callerProject, LinkedCredential{ProjectID: callerProject, ConfigID: "plain", Title: "plaintext-openai"})
	keys, err = newSharedAccount(t, rows(), vault).GetKeysForProvider(ctx, schemas.OpenAI)
	if !errors.Is(err, ErrLiteralCredential) || len(keys) != 0 {
		t.Fatalf("keys = %+v, err = %v, want the literal refusal for the linked row", keys, err)
	}

	only := &fakeDB{rows: [][]any{openAIRow("plain", "plaintext-openai", "sk-plaintext", false)}}
	if _, err := newSharedAccount(t, only, vault).GetKeysForProvider(ctxWithProject(callerProject), schemas.OpenAI); !errors.Is(err, ErrLiteralCredential) {
		t.Fatalf("err = %v, want the literal refusal when no other row serves", err)
	}
}
