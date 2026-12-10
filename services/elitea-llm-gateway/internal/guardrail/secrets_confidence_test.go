package guardrail

import (
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// githubTestToken builds a ghp_ token whose last six characters are the
// checksum of the first thirty: the structure of a real GitHub token, from
// test bytes, not a credential.
func githubTestToken(body30 string) string {
	return "ghp_" + body30 + githubChecksum(body30)
}

func TestGithubChecksumIsSixBase62Characters(t *testing.T) {
	for _, s := range []string{"", "a", strings.Repeat("Z", 30)} {
		c := githubChecksum(s)
		if len(c) != 6 || strings.Trim(c, base62Alphabet) != "" {
			t.Fatalf("checksum of %q = %q", s, c)
		}
	}
}

// The vendor prefixes are joined at run time so that no literal in this file
// reads as a live credential to a secret scanner.
var (
	gitlabPrefix = "glpat" + "-"
	slackPrefix  = "xoxb" + "-"
	llmKeyPrefix = "sk" + "-"
)

func TestSecretFindingConfidence(t *testing.T) {
	valid := githubTestToken("Q7f2Lk9xTq3Vb8Nw1Rz5Ym4Hc6Jd0P")
	wrongChecksum := valid[:len(valid)-1] + map[bool]string{true: "A", false: "B"}[valid[len(valid)-1] != 'A']
	cases := []struct {
		name, text, rule, want string
	}{
		{"github token with a valid checksum", "token " + valid, "github-token", guardrailoutcome.ConfidenceHigh},
		{"github token with a wrong checksum", "token " + wrongChecksum, "github-token", guardrailoutcome.ConfidenceLow},
		{"aws key id with a random body", "id AKIAQ7F2LKZXTQ3VBRNW", "aws-access-key-id", guardrailoutcome.ConfidenceHigh},
		{"aws key id placeholder", "id AKIAXXXXXXXXXXXXXXXX", "aws-access-key-id", guardrailoutcome.ConfidenceLow},
		{"aws key id carrying an example marker", "id AKIAEXAMPLEQ7F2LKZXT", "aws-access-key-id", guardrailoutcome.ConfidenceLow},
		{"gitlab token carrying an example marker", gitlabPrefix + "Q7f2Lk9xSampleVb8Nw1Rz", "gitlab-token", guardrailoutcome.ConfidenceLow},
		{"gitlab token with a random body", gitlabPrefix + "Q7f2Lk9xTq3Vb8Nw1Rz5", "gitlab-token", guardrailoutcome.ConfidenceHigh},
		{"gitlab token placeholder", gitlabPrefix + "aaaaaaaaaaaaaaaaaaaa", "gitlab-token", guardrailoutcome.ConfidenceLow},
		{"slack token with a random body", slackPrefix + "2718281828-3141592653-Q7f2Lk9xTq3Vb8Nw", "slack-token", guardrailoutcome.ConfidenceHigh},
		{"anthropic key with a random body", "key " + llmKeyPrefix + "ant-api03-Q7f2Lk9xTq3Vb8NwR4mZp6Yc1Hd5Jg0Ks", "llm-provider-key", guardrailoutcome.ConfidenceHigh},
		{"anthropic key placeholder", "key " + llmKeyPrefix + "ant-api03-" + strings.Repeat("x", 40), "llm-provider-key", guardrailoutcome.ConfidenceLow},
		{"bare sk- key (no vendor prefix)", "key " + llmKeyPrefix + "Q7f2Lk9xTq3Vb8NwR4mZp6Yc1Hd5Jg0Ks9", "llm-provider-key", guardrailoutcome.ConfidenceLow},
		{"pem private key block", "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----", "private-key", guardrailoutcome.ConfidenceHigh},
		{"password assignment (bare pattern)", "password=Q7f2Lk9xTq3Vb8Nw", "password-assignment", guardrailoutcome.ConfidenceLow},
		{"personal access token (bare pattern)", "token elitea_pat_" + "42_q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2k", "elitea-personal-access-token", guardrailoutcome.ConfidenceLow},
		{"jwt (bare pattern)", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlMTIzNA", "jwt", guardrailoutcome.ConfidenceLow},
		{"connection string password (bare pattern)", "postgres://app:Q7f2Lk9x@db.internal/app", "connection-string-password", guardrailoutcome.ConfidenceLow},
	}
	det, err := newSecretsDetector(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			found, err := det.detect(context.Background(), Env{}, StageInput, c.text)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, f := range found {
				if f.Label == c.rule {
					got = guardrailoutcome.MaxConfidence(got, f.Confidence)
				}
			}
			if got != c.want {
				t.Fatalf("rule %s confidence = %q, want %q (findings %+v)", c.rule, got, c.want, found)
			}
		})
	}
}

// TestEveryValidatedRuleIsARuleID keeps the validator table on the rule ids
// of the pinned rule set.
func TestEveryValidatedRuleIsARuleID(t *testing.T) {
	ids := map[string]bool{}
	for _, id := range SecretRuleIDs() {
		ids[id] = true
	}
	for id := range secretValidators {
		if !ids[id] {
			t.Errorf("validator for %q, which is not a secret rule id", id)
		}
	}
}

func TestSecretVerdictCarriesTheHighestConfidence(t *testing.T) {
	row := mustRow(t, rowData(StageInput, map[string]any{"type": "secrets", "action": "flag"}))
	col := NewCollector()
	p := &Pipeline{Stage: StageInput, Rows: []*Row{row}, Collector: col}
	valid := githubTestToken("Q7f2Lk9xTq3Vb8Nw1Rz5Ym4Hc6Jd0P")
	if _, blocked := p.CheckAll(context.Background(), []string{"password=Q7f2Lk9xTq3V", "key " + valid}); blocked != nil {
		t.Fatal("flag blocked")
	}
	v := col.Verdicts()
	if len(v) != 1 || v[0].Confidence != guardrailoutcome.ConfidenceHigh {
		t.Fatalf("verdicts = %+v", v)
	}
	if !contains(v[0].Labels, "confidence:high") || contains(v[0].Labels, "confidence:low") {
		t.Fatalf("labels = %v, want exactly confidence:high", v[0].Labels)
	}
	assertNoContent(t, v, valid, "Q7f2Lk9x")
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestPublishedExampleKeysAreNotValidated: the AWS documentation key clears
// the entropy floor; its marker keeps it low even if the rule's allow list
// (which already drops it as a finding) changes.
func TestPublishedExampleKeysAreNotValidated(t *testing.T) {
	if shannonEntropy("IOSFODNN7EXAMPLE") < 3.0 {
		t.Fatal("the example key no longer clears the floor; this test proves nothing")
	}
	if got := secretConfidence("aws-access-key-id", "AKIAIOSFODNN7EXAMPLE"); got != guardrailoutcome.ConfidenceLow {
		t.Fatalf("documentation key confidence = %s", got)
	}
}
