package projectbackup

import (
	"os"
	"strings"
	"testing"
)

// The docs page lists every type that a backup leaves out, with the reason that
// the person reads in the app. A reason that changes in the code and not in the
// page fails here.
func TestTheDocsListEveryLeftOutTypeWithItsReason(t *testing.T) {
	data, err := os.ReadFile("../../../../apps/elitea-docs/src/content/docs/how-tos/administration/back-up-and-restore-a-project.mdx")
	if err != nil {
		t.Fatal(err)
	}
	page := string(data)
	for _, lists := range []map[string]LeftOutTable{LeftOut, SharedLeftOut} {
		for name, left := range lists {
			if !strings.Contains(page, "`"+name+"` | "+left.Reason+" |") {
				t.Errorf("the docs page has no row for %s with the reason %q", name, left.Reason)
			}
		}
	}
	lines := map[string]string{
		"configuration": ReasonCredentialNames, "shared_credentials": ReasonSharedCredentials, "sign_in_tokens": ReasonSignInTokens,
	}
	for name, reason := range PartlyLeftOut {
		lines[name] = reason
	}
	for name, reason := range lines {
		if !strings.Contains(page, "`"+name+"` | "+reason+" |") {
			t.Errorf("the docs page has no row for %s with the reason %q", name, reason)
		}
	}
}

func TestEveryLeftOutTypeHasAReasonInSimpleWords(t *testing.T) {
	for _, lists := range []map[string]LeftOutTable{LeftOut, SharedLeftOut} {
		for name, left := range lists {
			if strings.TrimSpace(left.Reason) == "" || !strings.HasSuffix(left.Reason, ".") {
				t.Errorf("%s: the reason %q is empty or is not a sentence", name, left.Reason)
			}
		}
	}
}
