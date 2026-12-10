package mask

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Test values are assembled from pieces so that no credential-shaped literal
// sits in the source.
var (
	ghToken     = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	awsKeyID    = "AKIA" + "Q7F2LKZXTQ3VBRNW"
	awsSecret   = "wJalrXUtnFEMI/K7MDENG" + "/bPxRfiCYzz9q8Lm2Ab"
	pemKey      = "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIBOgIBAAJBAKj34GkxFhD90vcNLYLInFEX6Ppy1tPf9Cnzj4p4WGeKLs1Pt8Qu\n-----END RSA " + "PRIVATE KEY-----"
	fineGrained = "github_pat_" + strings.Repeat("A1b2C3d4E5", 8) + "Zz"
	gitlabTok   = "glpat" + "-" + "abcdefghijklmnopqrst"
	slackTok    = "xoxb" + "-" + "1234567890-abcdefghij"
	slackHook   = "https://hooks.slack" + ".com/services/" + "T0000000/B0000000/abcdefghijklmnopqrstuvwx"
	jwtTok      = "eyJhbGciOiJIUzI1NiJ9" + ".eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlMTIzNA"
	eliteaPAT   = "elitea_pat_" + "42_q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2k"
	providerKey = "sk-" + "ant-api03-" + "Q7f2Lk9xTq3Vb8NwR4mZp6Yc1Hd5Jg0Ks"
)

// secretVectors holds one planted secret per rule id of the rule set.
var secretVectors = []struct {
	rule, text, secret, want string
}{
	{"aws-access-key-id", "id " + awsKeyID + " end", awsKeyID, "id [secret] end"},
	{"aws-secret-access-key", "aws_secret_access_key = " + awsSecret + " end", awsSecret, "aws_secret_access_key = [secret] end"},
	{"private-key", "key:\n" + pemKey + "\nafter", pemKey, "key:\n[secret]\nafter"},
	{"github-token", "token " + ghToken + " used", ghToken, "token [secret] used"},
	{"github-fine-grained-token", "pat " + fineGrained + " used", fineGrained, "pat [secret] used"},
	{"gitlab-token", "gl " + gitlabTok + " used", gitlabTok, "gl [secret] used"},
	{"slack-token", "slack " + slackTok + " used", slackTok, "slack [secret] used"},
	{"slack-webhook", "post to " + slackHook + " now", slackHook, "post to [secret] now"},
	{"llm-provider-key", "key " + providerKey + " used", providerKey, "key [secret] used"},
	{"connection-string-password", "dsn postgres://admin:Zq7Wv9Pass@db/app", "Zq7Wv9Pass", "dsn postgres://admin:[secret]@db/app"},
	{"password-assignment", "password=Hunter2Strong; next", "Hunter2Strong", "password=[secret]; next"},
	{"elitea-personal-access-token", "token " + eliteaPAT + " used", eliteaPAT, "token [secret] used"},
	{"jwt", "bearer " + jwtTok + " ok", jwtTok, "bearer [secret] ok"},
}

func TestEverySecretRuleIsMasked(t *testing.T) {
	var doc struct {
		Rules []struct {
			ID string `json:"id"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(secretRulesJSON, &doc); err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, v := range secretVectors {
		covered[v.rule] = true
	}
	for _, r := range doc.Rules {
		if !covered[r.ID] {
			t.Errorf("rule %s has no vector", r.ID)
		}
	}
	for _, v := range secretVectors {
		t.Run(v.rule, func(t *testing.T) {
			got, found := Mask(v.text)
			if !found || got != v.want {
				t.Fatalf("Mask = %q, %v; want %q", got, found, v.want)
			}
			assertNoPieceOf(t, got, v.secret)
		})
	}
}

// assertNoPieceOf fails when out holds any 4-byte run of the value.
func assertNoPieceOf(t *testing.T, out, value string) {
	t.Helper()
	for i := 0; i+4 <= len(value); i++ {
		piece := value[i : i+4]
		if strings.ContainsAny(piece, " \n-:/=.") {
			continue // separators and markers, not the value
		}
		if strings.Contains(out, piece) {
			t.Fatalf("the output holds a piece of the value at %d", i)
		}
	}
}

type sharedCase struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	Masked   string `json:"masked"`
	Findings []struct {
		Rule  string `json:"rule"`
		Value string `json:"value"`
	} `json:"findings"`
}

func readSharedCases(t *testing.T) (map[string]int, []sharedCase) {
	t.Helper()
	raw, err := os.ReadFile("../../../../../elitea-llm-gateway/internal/guardrail/testdata/personal_data_cases.json")
	if err != nil {
		t.Fatalf("read the shared case file: %v", err)
	}
	var doc struct {
		IBANLengths map[string]int `json:"iban_lengths"`
		Cases       []sharedCase   `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 20 {
		t.Fatalf("only %d cases", len(doc.Cases))
	}
	return doc.IBANLengths, doc.Cases
}

// TestPersonalDataMatchesTheSharedCases reads the case file the gateway's
// personal_data detector also reads: every finding there is masked with its
// token (a look-alike value whole, issue 3295; each of two adjacent IBANs,
// issue 3296), and a text with none (a digit run, a date, icon@2x.png) is
// left as it is.
func TestPersonalDataMatchesTheSharedCases(t *testing.T) {
	lengths, cases := readSharedCases(t)
	if !maps.Equal(lengths, ibanLengths) {
		t.Error("iban_lengths of the shared file differs from ibanLengths")
	}
	kinds := map[string]bool{}
	for _, c := range cases {
		want, cursor := strings.Builder{}, 0
		for _, f := range c.Findings {
			kinds[f.Rule] = true
			at := strings.Index(c.Text[cursor:], f.Value)
			if at < 0 {
				t.Fatalf("%s: the finding is not in the text after offset %d", c.Name, cursor)
			}
			token, _ := tokenOf(f.Rule)
			want.WriteString(c.Text[cursor : cursor+at])
			want.WriteString(token)
			cursor += at + len(f.Value)
		}
		want.WriteString(c.Text[cursor:])
		if c.Masked != "" {
			// The masker covers the union of a folded finding and the
			// finding read as written that the gateway reports.
			want.Reset()
			want.WriteString(c.Masked)
		}
		got, found := Mask(c.Text)
		if got != want.String() || found != (len(c.Findings) > 0) {
			t.Errorf("%s: Mask = %q, %v; want %q", c.Name, got, found, want.String())
		}
	}
	for _, rule := range []string{ruleEmail, rulePhone, ruleCard, ruleIBAN} {
		if !kinds[rule] {
			t.Errorf("no shared case finds %s", rule)
		}
	}
}

// corpus is every vector and shared case plus generated mixtures.
func corpus(t *testing.T) []string {
	t.Helper()
	_, cases := readSharedCases(t)
	var out []string
	pieces := []string{" ", "\n", "password=", "pwd: ", "x://u:", "@", "[secret]", "[email]", "[", "]", "é", "日本", "+44 20 7946 0958", "4111 1111 1111 1111", "jane@corp.io", "DE89 3704 0044 0532 0130 00", "123", "-----END RSA PRIVATE KEY-----"}
	for _, v := range secretVectors {
		out = append(out, v.text)
		pieces = append(pieces, v.secret)
	}
	for _, c := range cases {
		out = append(out, c.Text)
	}
	rng := rand.New(rand.NewPCG(2683, 1))
	for range 400 {
		var b strings.Builder
		for range 1 + rng.IntN(8) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		out = append(out, b.String())
	}
	return out
}

// TestMaskIsIdempotent: a second pass changes nothing and finds nothing, and
// no rule reports anything in the output.
func TestMaskIsIdempotent(t *testing.T) {
	rules, err := loadSecretRules()
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range corpus(t) {
		once, _ := Mask(text)
		twice, found := Mask(once)
		if twice != once || found {
			t.Fatalf("case %d: Mask(Mask(x)) = %q (found %v), Mask(x) = %q", i, twice, found, once)
		}
		if reps := findings(rules, once); len(reps) != 0 {
			t.Fatalf("case %d: the output still holds %d findings", i, len(reps))
		}
		if !utf8.ValidString(once) {
			t.Fatalf("case %d: the output is not valid UTF-8", i)
		}
	}
}

// FuzzMask checks the same properties on fuzzed input (go test runs the
// seeds; go test -fuzz explores).
func FuzzMask(f *testing.F) {
	for _, v := range secretVectors {
		f.Add(v.text)
	}
	f.Add("password=[secret]x jane@corp.io")
	f.Fuzz(func(t *testing.T, text string) {
		once, _ := Mask(text)
		if !utf8.ValidString(once) {
			t.Fatal("the output is not valid UTF-8")
		}
		if twice, found := Mask(once); twice != once || found {
			t.Fatalf("not idempotent: %q then %q", once, twice)
		}
	})
}

// TestATokenAloneIsNeverAFinding: a rule that would read a token as a value
// (a password value, a connection-string password) leaves it.
func TestATokenAloneIsNeverAFinding(t *testing.T) {
	for _, text := range []string{"password=[secret]", "x://u:[secret]@host", "[email] [phone] [card] [iban]"} {
		if got, found := Mask(text); found || got != text {
			t.Errorf("Mask(%q) = %q, %v", text, got, found)
		}
	}
	// A token that is part of a longer value is masked with the rest of it.
	got, found := Mask("password=[secret]abc123")
	if !found || got != "password=[secret]" {
		t.Errorf("got %q, %v", got, found)
	}
}

func TestOverlappingFindingsBecomeOneToken(t *testing.T) {
	// A password value that is also an e-mail address: one token, the
	// secret's.
	got, found := Mask("pwd=jane.doe@corp.io;")
	if !found || got != "pwd=[secret];" {
		t.Fatalf("got %q, %v", got, found)
	}
}

// TestBoundedWork: the work is bounded by the input cap and the pass cap,
// whatever the input. Counted work, not wall-clock time; the deadline only
// turns a hang into a failure.
func TestBoundedWork(t *testing.T) {
	huge := strings.Repeat("a@", 1_000_000)
	r := run(huge)
	if !r.closed || r.out != TokenSecret || !r.found || r.scanned != 0 {
		t.Fatalf("an input over the cap: closed %v found %v scanned %d", r.closed, r.found, r.scanned)
	}
	pathological := map[string]string{
		"a@":       strings.Repeat("a@", MaxInputBytes/2),
		"digits":   strings.Repeat("4", MaxInputBytes),
		"spaced":   strings.Repeat("4 ", MaxInputBytes/2),
		"plus":     strings.Repeat("+1 ", MaxInputBytes/3),
		"pem":      strings.Repeat("-----BEGIN PRIVATE KEY-----", MaxInputBytes/27),
		"brackets": strings.Repeat("[", MaxInputBytes),
		"tokens":   strings.Repeat("[secret]", MaxInputBytes/8),
		"password": strings.Repeat("password=", MaxInputBytes/9),
		"dots":     strings.Repeat("a.", MaxInputBytes/2),
		"cards":    strings.Repeat("4111111111111111 ", MaxInputBytes/17),
		// Look-alike shapes (issue 3295): the fold reads each pass a second
		// time, never more.
		"fullwidth":      strings.Repeat("４", MaxInputBytes/3),
		"zero-width":     strings.Repeat("4\u200b", MaxInputBytes/4),
		"fullwidth card": strings.Repeat("４１１１１１１１１１１１１１１１ ", MaxInputBytes/49),
		"split card":     strings.Repeat("4111\u200b1111\u200b1111\u200b1111 ", MaxInputBytes/26),
		"fullwidth at":   strings.Repeat("ａ＠", MaxInputBytes/6),
		"ibans":          strings.Repeat("NL91ABNA0417164300 ", MaxInputBytes/19),
	}
	for name, text := range pathological {
		done := make(chan result, 1)
		go func() { done <- run(text) }()
		select {
		case r := <-done:
			// A pass reads its input and at most a folded copy no longer
			// than it.
			if r.scanned > 2*maxPasses*MaxInputBytes*8 {
				t.Errorf("%s: scanned %d bytes", name, r.scanned)
			}
			if len(r.passes) > maxPasses {
				t.Errorf("%s: %d passes", name, len(r.passes))
			}
			if !r.closed {
				if _, again := Mask(r.out); again {
					t.Errorf("%s: the output still holds a finding", name)
				}
			}
		case <-time.After(5 * time.Minute):
			t.Fatalf("%s: no result", name)
		}
	}
	for _, name := range []string{"cards", "fullwidth card", "split card"} {
		if got, _ := Mask(pathological[name]); strings.Contains(got, "4111") || strings.Contains(got, "４１１１") {
			t.Errorf("a card survived the %s input", name)
		}
	}
	if got, _ := Mask(pathological["ibans"]); strings.Contains(got, "NL91") {
		t.Error("an IBAN survived the adjacent-IBAN input")
	}
}

func TestInvalidUTF8FailsClosed(t *testing.T) {
	if got, found := Mask("jane@corp.io \xff"); got != TokenSecret || !found {
		t.Fatalf("got %q, %v", got, found)
	}
}

// TestLookalikesAreDeterministicAndKeepRunes: look-alike characters are read
// through the fold (the shared cases pin which), the result is the same on
// every call, and no multi-byte rune is split.
func TestLookalikesAreDeterministicAndKeepRunes(t *testing.T) {
	for _, text := range []string{
		"ｊａｎｅ＠ｃｏｒｐ．ｉｏ and jane@corp.io",
		"\u200bjane@corp.io\u200b",
		"é4111111111111111é",
		"日本jane@corp.io語",
		"g\u0068p_" + "abcdefghijklmnopqrstuvwxyz012345678\u0399",
		"АKIA" + "Q7F2LKZXTQ3VBRNW", // Cyrillic first letter
	} {
		first, _ := Mask(text)
		for range 3 {
			if again, _ := Mask(text); again != first {
				t.Fatalf("Mask(%q) is not deterministic", text)
			}
		}
		if !utf8.ValidString(first) {
			t.Fatalf("Mask(%q) split a rune: %q", text, first)
		}
		if strings.Contains(first, "jane@corp.io") || strings.Contains(first, "4111111111111111") {
			t.Fatalf("Mask(%q) left an ASCII value: %q", text, first)
		}
	}
}

// TestMaskWindowMasksBeforeTheCut: a value that straddles an edge of the
// window is masked whole and its token is kept whole; a cut before masking
// would leave half of it in the clear.
func TestMaskWindowMasksBeforeTheCut(t *testing.T) {
	padded := strings.Repeat("x", 40) + " " + ghToken + " middle text " + "mail jane@corp.io end" + strings.Repeat("y", 40)
	tokStart := strings.Index(padded, ghToken)
	mailStart := strings.Index(padded, "jane@corp.io")
	lo, hi := tokStart+10, mailStart+4 // both edges inside a value
	cutFirst, _ := Mask(padded[lo:hi])
	if !strings.Contains(cutFirst, ghToken[10:]) {
		t.Fatalf("precondition: a cut before masking should leave the tail in the clear, got %q", cutFirst)
	}
	got, found, err := MaskWindow(padded, lo, hi)
	if err != nil || !found {
		t.Fatalf("MaskWindow: %v, %v", found, err)
	}
	if got != "[secret] middle text mail [email]" {
		t.Fatalf("got %q", got)
	}
	assertNoPieceOf(t, got, ghToken)

	// Edges outside every value cut plain text only.
	got, _, err = MaskWindow(padded, 2, 10)
	if err != nil || got != "xxxxxxxx" {
		t.Fatalf("got %q, %v", got, err)
	}
	// An edge exactly at a value's start or end.
	got, _, _ = MaskWindow(padded, tokStart, tokStart+len(ghToken))
	if got != TokenSecret {
		t.Fatalf("exact window: %q", got)
	}
	got, _, _ = MaskWindow(padded, tokStart+len(ghToken), mailStart)
	if got != " middle text mail " {
		t.Fatalf("window between values: %q", got)
	}
}

func TestMaskWindowRefusesBadBounds(t *testing.T) {
	text := "é" + ghToken
	for _, b := range [][2]int{{-1, 2}, {3, 2}, {0, len(text) + 1}, {1, 3}} {
		if _, _, err := MaskWindow(text, b[0], b[1]); err == nil {
			t.Errorf("bounds %v were accepted", b)
		} else if strings.Contains(err.Error(), "ghp") || strings.Contains(err.Error(), strconv.Itoa(len(text))) {
			t.Errorf("the error quotes the input: %v", err)
		}
	}
	if got, found, err := MaskWindow("a\xffb", 0, 1); err != nil || got != TokenSecret || !found {
		t.Errorf("invalid UTF-8: %q %v %v", got, found, err)
	}
}

// TestThePackageNeverLogs: nothing in the package can write the unmasked
// text to a log.
func TestThePackageNeverLogs(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			switch path, _ := strconv.Unquote(imp.Path.Value); path {
			case "log", "log/slog", "fmt", "os":
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}

// TestContainsSecret pins what signal ingest refuses (grammar.go keptValue):
// a finding of the secret rules anywhere in a value, and nothing that only
// looks random. The non-matches are the values a signal legitimately
// carries: ids, digests, keyed digests, trace ids and long names.
func TestContainsSecret(t *testing.T) {
	for _, v := range secretVectors {
		if !ContainsSecret(v.text) {
			t.Errorf("%s: ContainsSecret missed the planted value", v.rule)
		}
	}
	matches := []string{
		"here is my key " + providerKey + " please use it",
		"sk-" + "proj-" + strings.Repeat("Ab3dE", 10),
		"sk-" + strings.Repeat("Ab3dE9", 8),                       // a key with no vendor prefix
		"key " + asFullWidth(ghToken) + " used",                   // a key in full-width forms
		"key " + ghToken[:10] + "\u200b" + ghToken[10:] + " used", // a key split by a zero-width space
		"label:" + ghToken,
		strings.Repeat("x", MaxInputBytes+1),
		"\xff\xfe",
	}
	for _, m := range matches {
		if !ContainsSecret(m) {
			t.Errorf("ContainsSecret(%.40q) = false, want true", m)
		}
	}
	nonMatches := []string{
		"",
		"3f2504e0-4f89-41d3-9a0c-0305e82c3301", // uuid
		strings.Repeat("9f86d081884c7d65", 4),  // hex digest (sha-256)
		"dk1:" + strings.Repeat("9f86d081884c7d65", 4),                     // keyed digest
		"k2026:" + strings.Repeat("a1b2c3d4e5f60718", 4),                   // pseudonym
		"4bf92f3577b34da6a3ce929d0e0e4736",                                 // trace id
		"00f067aa0ba902b7",                                                 // span id
		"sharepoint_document_library_synchronisation_toolkit_for_projects", // long lowercase toolkit name
		"sk-learn-classification-toolkit-for-tabular-data",                 // a name with the prefix
		"sk-learn-2024-classification-toolkit-for-tabular-data",            // a hyphenated name with a digit
		"task-0123456789abcdef0123456789abcdef0123",                        // the prefix inside a word
		"reason:policy_denied",
		"audit_event:01J9Z3K4M5N6P7Q8R9S0T1V2W3",
		"password_reset_requested",
	}
	for _, n := range nonMatches {
		if ContainsSecret(n) {
			t.Errorf("ContainsSecret(%q) = true, want false", n)
		}
	}
}

// asFullWidth writes the printable ASCII of s in its full-width forms.
func asFullWidth(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r > ' ' && r <= '~' {
			r += 0xFEE0
		}
		b.WriteRune(r)
	}
	return b.String()
}
