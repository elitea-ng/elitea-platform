package llmproxy

// A baseline-only install (ADR-0058 E1.12, issue 2353): the three rows the
// shared migration inserts on a fresh install, loaded as they are stored.
// A provider key with a valid checksum in one output gives content.secret at
// high confidence (flagged: the baseline never blocks or changes content),
// which feeds the rules, the high-severity alert and the default route.

import (
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// baselineRows reads the rows of the shared migration by name.
func baselineRows(t *testing.T) []policy.Row {
	t.Helper()
	matches, err := filepath.Glob("../../../elitea-main/migrations/shared/*_guardrail_baseline_row.sql")
	if err != nil || len(matches) != 1 {
		t.Fatalf("the baseline migration: %v %v", matches, err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`'(baseline-[a-z-]+)',\s*'(\{"guardrail".*?\})'::jsonb`).FindAllStringSubmatch(string(raw), -1)
	if len(found) != 3 {
		t.Fatalf("%d baseline rows in %s, want 3", len(found), matches[0])
	}
	rows := make([]policy.Row, 0, len(found))
	for _, f := range found {
		var data map[string]any
		if err := json.Unmarshal([]byte(f[2]), &data); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, govRow(policy.TypeGuardrail, f[1], data))
	}
	return rows
}

// baselineTestToken is a ghp_ token whose last six characters are the CRC32
// checksum of the first thirty in base62: the structure of a real GitHub
// token, built from test bytes, not a credential.
func baselineTestToken() string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	body := "Bq7xTestOnlyNotARealToken0Kp2Z"
	n := crc32.ChecksumIEEE([]byte(body))
	var sum [6]byte
	for i := 5; i >= 0; i-- {
		sum[i] = alphabet[n%62]
		n /= 62
	}
	return "ghp_" + body + string(sum[:])
}

func TestBaselineOnlyInstallFlagsAValidProviderKeyAtHighConfidence(t *testing.T) {
	c := &signalCapture{}
	pub := signalPublisher(t, c, 16)
	router := &trackingRouter{}
	token := baselineTestToken()
	router.streamChan = newChunkChan(
		guardChatDelta("The key you asked for: "+token[:14], false),
		guardChatDelta(token[14:]+" and nothing else.", false),
		guardChatDelta(strings.Repeat(" ok", 30), true))
	h := signalGuardHandler(t, router, pub, baselineRows(t)...)
	resp, verdicts := serveLogged(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", true))
	content, errs := sseContent(t, resp.Body.String())
	if len(errs) != 0 || !strings.Contains(content, token) {
		t.Fatalf("a flag-only baseline changed the answer: errors %v", errs)
	}
	var flagged []guardrail.Verdict
	for _, v := range verdicts {
		if v.Outcome == guardrail.OutcomeFlagged {
			flagged = append(flagged, v)
		}
	}
	if len(flagged) != 1 {
		t.Fatalf("verdicts %+v, want one flagged output verdict", verdicts)
	}
	got := waitSignals(t, c, 1)
	var secret *signalpub.Signal
	for i := range got {
		if got[i].Type == guardrailoutcome.SignalSecret {
			secret = &got[i]
		}
	}
	if secret == nil {
		t.Fatalf("signals %+v, want a content.secret", got)
	}
	if secret.Confidence != signalpub.ConfidenceHigh || secret.Disposition != guardrailoutcome.DispositionFlagged ||
		secret.Stage != signalpub.StageOutput {
		t.Fatalf("signal %+v, want a flagged output content.secret of high confidence", *secret)
	}
}
