package faults

// The FU-299 gates. They are ordinary Go tests in this module, so the
// existing CI runs them (scripts/go/workspace-run.sh tests every go.work
// module) with no workflow change (C5).

import (
	"bufio"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	codeGrammar = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	// C7: no placeholder, format verb, id, path or URL in what a person reads.
	bannedText = []*regexp.Regexp{
		regexp.MustCompile(`[{%]`),
		regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-`),                  // uuid
		regexp.MustCompile(`\b[0-9a-f]{12,}\b`),                         // hex id
		regexp.MustCompile(`://`),                                       // URL
		regexp.MustCompile(`(^|\s)(/|\./|~/)[A-Za-z0-9_.-]+/`),          // unix path
		regexp.MustCompile(`\.(go|rs|json|yaml|yml|toml|sql|ts|tsx)\b`), // source file
		regexp.MustCompile(`[/\\]`),                                     // any path separator
		regexp.MustCompile(`[0-9]{5,}`),                                 // a long number (an id)
		regexp.MustCompile(`www\.`),                                     // a host
	}
	audiences  = map[string]bool{"operator": true, "user": true, "both": true}
	retryables = map[string]bool{"yes": true, "no": true, "n/a": true}
)

func TestRegistryIsWellFormed(t *testing.T) {
	entries := Registry()
	if len(entries) == 0 {
		t.Fatal("the registry is empty")
	}
	exempt := readList(t, "multi-sentence-exemptions.txt")
	for code := range exempt {
		if entry, ok := byCode[code]; !ok || entry.RuntimeKind == "" {
			t.Errorf("multi-sentence-exemptions.txt lists %q, which is not an imported runtime failure; delete the line", code)
		}
	}
	for _, entry := range entries {
		if !exempt[entry.Code] && !oneSentence(entry.Sentence) {
			t.Errorf("%s: %s: the sentence is more than one sentence; say it in one", entry.File, entry.Code)
		}
		where := entry.File + ": " + entry.Code
		if !codeGrammar.MatchString(entry.Code) {
			t.Errorf("%s: the code is not area.reason in lower snake case", where)
		}
		for field, text := range map[string]string{"sentence": entry.Sentence, "action": entry.Action} {
			switch {
			case strings.TrimSpace(text) == "":
				t.Errorf("%s: no %s", where, field)
			case len(text) > 256:
				t.Errorf("%s: the %s is %d bytes, more than 256", where, field, len(text))
			case !strings.HasSuffix(text, "."):
				t.Errorf("%s: the %s does not end with a period", where, field)
			}
			for _, banned := range bannedText {
				if banned.MatchString(text) {
					t.Errorf("%s: the %s holds %q, which a person must not read (no placeholder, verb, id, path or URL)", where, field, banned.FindString(text))
				}
			}
		}
		if !audiences[entry.Audience] {
			t.Errorf("%s: audience %q is not operator, user or both", where, entry.Audience)
		}
		if !retryables[entry.Retryable] {
			t.Errorf("%s: retryable %q is not yes, no or n/a", where, entry.Retryable)
		}
		if strings.TrimSpace(entry.Owner) == "" {
			t.Errorf("%s: no owner", where)
		}
	}
}

func TestGeneratedCodesAreCurrent(t *testing.T) {
	raw, err := os.ReadFile("codes_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != GeneratedCodesSource() {
		t.Fatal("codes_gen.go is stale: run `go generate ./libs/go/faults` and commit the result")
	}
}

func TestGuideIsCurrent(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), "docs", "errors", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != RenderGuide() {
		t.Fatal("docs/errors/README.md is stale: run `go generate ./libs/go/faults` and commit the result")
	}
}

// A code exists only as a generated constant: faults.Code("…") anywhere in
// the repository's Go code is refused, so a new code cannot ship without a
// registry entry (and so without its sentence).
func TestNoCodeIsMadeByHand(t *testing.T) {
	root := repositoryRoot(t)
	for _, file := range sourceFiles(t, root, ".go") {
		if strings.HasSuffix(file, "codes_gen.go") || strings.Contains(file, "/libs/go/faults/") && strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			continue // generated or build-tagged oddities are not this gate's concern
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			if !isCodeConversion(call.Fun, parsed.Name.Name) {
				return true
			}
			if _, literal := call.Args[0].(*ast.BasicLit); literal {
				rel, _ := filepath.Rel(root, file)
				t.Errorf("%s: a faults.Code is made from a string literal; add the code to libs/go/faults/registry and use its generated constant", rel)
			}
			return true
		})
	}
}

func isCodeConversion(fun ast.Expr, pkg string) bool {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		ident, ok := f.X.(*ast.Ident)
		return ok && ident.Name == "faults" && f.Sel.Name == "Code"
	case *ast.Ident:
		return pkg == "faults" && f.Name == "Code"
	}
	return false
}

// Every registered code is raised somewhere, so the guide documents no dead
// codes. A code counts as used when Go names its constant, Rust names its
// constant (codes::UPPER_SNAKE), or it is a runtime failure pinned by the
// Worker's parity test (runtime_kind).
func TestEveryRegisteredCodeIsUsed(t *testing.T) {
	root := repositoryRoot(t)
	var corpus strings.Builder
	for _, file := range append(sourceFiles(t, root, ".go"), sourceFiles(t, root, ".rs")...) {
		if strings.HasSuffix(file, "codes_gen.go") || strings.Contains(file, "/libs/go/faults/registry/") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err == nil {
			corpus.Write(raw)
			corpus.WriteByte('\n')
		}
	}
	text := corpus.String()
	for _, entry := range Registry() {
		if entry.RuntimeKind != "" {
			continue
		}
		goName := ConstName(entry.Code)
		rustName := strings.ToUpper(strings.NewReplacer(".", "_").Replace(entry.Code))
		if !strings.Contains(text, "faults."+goName) && !containsWord(text, goName) && !strings.Contains(text, "codes::"+rustName) {
			t.Errorf("%s (%s) is registered but nothing raises it; remove it or use it", entry.Code, entry.File)
		}
	}
}

// Old-style codes (Rust `fn code(&self) -> &'static str` and `as_str`
// literals, Go "reason" literals in error bodies) are frozen in
// legacy-codes.txt. A new one fails: register it instead. The sweep deletes
// lines as it migrates codes; the file can only shrink. ci-go runs this test
// only when its path filter matches, so scripts/ci/check-legacy-fault-codes.mjs
// runs the same gate over the same lists on every pull request (no-binaries.yml).
func TestLegacyCodesOnlyShrink(t *testing.T) {
	root := repositoryRoot(t)
	pairs := legacyCodes(t, root)
	// contract-enums.txt exempts single path:value pairs (a published
	// contract enum's dotless wire value, not a fault); every other literal
	// in the same file still counts. A stale pair fails.
	contractEnums := readList(t, "contract-enums.txt")
	for pair := range contractEnums {
		if !pairs[pair] {
			t.Errorf("contract-enums.txt lists %q, which that source does not hold any more; delete the line", pair)
		}
	}
	// A signal type or disposition of the published signal taxonomy, in the
	// one file that maps the taxonomy to Rust, is a wire value, not a fault:
	// the taxonomy file is its one source of truth.
	dropTaxonomyWords(pairs, taxonomyWords(t, root))
	found := map[string]string{}
	for pair := range pairs {
		if contractEnums[pair] {
			continue
		}
		at := strings.LastIndex(pair, ":")
		found[pair[at+1:]] = pair[:at]
	}
	registered := map[string]bool{}
	for _, entry := range Registry() {
		registered[entry.Code] = true
	}
	baseline := readBaseline(t)
	if os.Getenv("FAULTS_WRITE_LEGACY_BASELINE") == "1" {
		// Shrink only, as check-legacy-fault-codes.mjs --write: keep the old
		// lines a source still raises; a new code is refused below, not frozen.
		if fresh := newUnregisteredCodes(found, baseline, registered); len(fresh) > 0 {
			t.Fatalf("register %v first: the baseline write only drops lines", fresh)
		}
		kept := map[string]string{}
		for code := range baseline {
			if where, ok := found[code]; ok {
				kept[code] = where
			}
		}
		writeBaseline(t, kept)
		t.Skip("legacy-codes.txt shrunk to the codes a source still raises; review the diff")
	}
	for _, unregistered := range newUnregisteredCodes(found, baseline, registered) {
		t.Errorf("%s: %q is a new unregistered code; add it to libs/go/faults/registry and use the generated constant", found[unregistered], unregistered)
	}
	for code := range baseline {
		if _, ok := found[code]; !ok {
			t.Errorf("legacy-codes.txt lists %q, which no source raises any more; delete the line", code)
		}
	}
}

// newUnregisteredCodes answers the codes in found (code to where) that are
// neither in the baseline nor registered, sorted.
func newUnregisteredCodes(found map[string]string, baseline, registered map[string]bool) []string {
	var out []string
	for code := range found {
		if !baseline[code] && !registered[code] {
			out = append(out, code)
		}
	}
	sort.Strings(out)
	return out
}

// taxonomyHome is the one Rust file whose `as_str` bodies return the signal
// taxonomy's wire values; a taxonomy word anywhere else is still a code.
const taxonomyHome = "libs/rust/agent-runtime/src/security_signals.rs"

// dropTaxonomyWords removes from pairs ("path:code") every word of the
// published signal taxonomy found in taxonomyHome.
func dropTaxonomyWords(pairs, taxonomy map[string]bool) {
	for pair := range pairs {
		at := strings.LastIndex(pair, ":")
		if pair[:at] == taxonomyHome && taxonomy[pair[at+1:]] {
			delete(pairs, pair)
		}
	}
}

// taxonomyPath is the published signal taxonomy (ADR-0058 decision 2).
const taxonomyPath = "libs/jsonschema/audit/v1/signal-taxonomy.json"

// taxonomyWords answers every signal type and disposition of the published
// signal taxonomy: wire values a Rust `as_str` may return without being a
// fault code.
func taxonomyWords(t *testing.T, root string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(taxonomyPath)))
	if err != nil {
		t.Fatalf("read %s: %v", taxonomyPath, err)
	}
	var taxonomy struct {
		Types []struct {
			Type         string   `json:"type"`
			Dispositions []string `json:"dispositions"`
		} `json:"types"`
	}
	if err := json.Unmarshal(raw, &taxonomy); err != nil {
		t.Fatalf("parse %s: %v", taxonomyPath, err)
	}
	words := map[string]bool{}
	for _, entry := range taxonomy.Types {
		words[entry.Type] = true
		for _, disposition := range entry.Dispositions {
			words[disposition] = true
		}
	}
	if len(words) == 0 {
		t.Fatalf("%s has no signal types", taxonomyPath)
	}
	return words
}

// A word of the published signal taxonomy passes the legacy-code gate only in
// the file that maps the taxonomy to Rust; a made-up dotted word next to it,
// or a taxonomy word in any other file, still fails.
func TestLegacyCodeGateAcceptsOnlyTaxonomyWords(t *testing.T) {
	taxonomy := taxonomyWords(t, repositoryRoot(t))
	for _, word := range []string{"egress.host_refused", "tool.untrusted_read_then_act", "tool.denied", "approval_required"} {
		if !taxonomy[word] {
			t.Errorf("%q is not read from %s", word, taxonomyPath)
		}
	}
	pairs := map[string]bool{
		taxonomyHome + ":egress.host_refused":            true,
		taxonomyHome + ":approval_required":              true,
		taxonomyHome + ":egress.made_up_reason":          true,
		taxonomyHome + ":sandbox.not_in_taxonomy":        true,
		"libs/rust/elsewhere/src/example.rs:tool.denied": true,
	}
	dropTaxonomyWords(pairs, taxonomy)
	found := map[string]string{}
	for pair := range pairs {
		at := strings.LastIndex(pair, ":")
		found[pair[at+1:]] = pair[:at]
	}
	got := newUnregisteredCodes(found, map[string]bool{}, map[string]bool{})
	want := []string{"egress.made_up_reason", "sandbox.not_in_taxonomy", "tool.denied"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("unregistered codes = %v, want %v", got, want)
	}
}

var (
	rustCodeFn   = regexp.MustCompile(`fn (code|as_str)\(&?self\) -> &'static str \{`)
	stringLit    = regexp.MustCompile(`"([a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*)"`)
	goReasonLit  = regexp.MustCompile(`"reason":\s*"([a-z][a-z0-9_]*)"`)
	legacyCodeOK = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)*$`)
)

// legacyCodes answers every old-style code literal as "path:code", the path
// relative to the repository root. scripts/ci/check-legacy-fault-codes.mjs
// runs the same scan on every pull request (the always tier), so a Rust-only
// change that this package's ci-go filter does not see is still gated;
// TestLegacyScanFixture holds the two scanners to the same answers.
func legacyCodes(t *testing.T, root string) map[string]bool {
	t.Helper()
	var files []scanFile
	read := func(paths []string) {
		for _, file := range paths {
			raw, err := os.ReadFile(file)
			if err != nil {
				continue
			}
			rel, _ := filepath.Rel(root, file)
			files = append(files, scanFile{rel: filepath.ToSlash(rel), text: string(raw)})
		}
	}
	read(sourceFiles(t, root, ".rs"))
	read(sourceFiles(t, filepath.Join(root, filepath.FromSlash(goReasonDir)), ".go"))
	return legacyPairs(files)
}

// goReasonDir holds the Go handlers whose "reason" literals are old-style codes.
const goReasonDir = "services/elitea-main/internal/api"

// scanFile is one source file: its slash path relative to the repository
// root, and its text.
type scanFile struct{ rel, text string }

// legacyPairs answers the old-style code literals of files as "path:code": a
// dotted or underscored literal in a Rust `fn code`/`fn as_str` body (test,
// vendored and build output files excluded), and a Go "reason" literal in a
// non-test file under goReasonDir.
func legacyPairs(files []scanFile) map[string]bool {
	found := map[string]bool{}
	for _, file := range files {
		slashed := "/" + file.rel
		switch {
		case strings.HasSuffix(file.rel, ".rs"):
			if excludedRust(slashed) {
				continue
			}
			for _, loc := range rustCodeFn.FindAllStringIndex(file.text, -1) {
				body := braceBody(file.text, loc[1]-1)
				for _, m := range stringLit.FindAllStringSubmatch(body, -1) {
					if legacyCodeOK.MatchString(m[1]) && strings.ContainsAny(m[1], "._") {
						found[file.rel+":"+m[1]] = true
					}
				}
			}
		case strings.HasSuffix(file.rel, ".go"):
			if !strings.HasPrefix(file.rel, goReasonDir+"/") || strings.HasSuffix(file.rel, "_test.go") {
				continue
			}
			for _, m := range goReasonLit.FindAllStringSubmatch(file.text, -1) {
				found[file.rel+":"+m[1]] = true
			}
		}
	}
	return found
}

// rustExcluded are the path parts of a Rust file the scan does not read: test
// files, and the directories sourceFiles skips, so the rule holds for a file
// list that did not come from the walk (the shared fixture covers each).
var rustExcluded = []string{"_tests.rs", "/tests/", "/vendor/", "/target/", "/node_modules/", "/dist/", "/.worktrees/", "/.git/"}

func excludedRust(slashed string) bool {
	for _, part := range rustExcluded {
		if strings.Contains(slashed, part) {
			return true
		}
	}
	return false
}

// TestLegacyScanFixture runs the scan over testdata/legacy-scan-fixture.txt
// and requires its "--- want" pairs. scripts/ci/check-legacy-fault-codes.test.mjs
// runs the JavaScript scanner over the same file against the same pairs, so
// the always-tier gate and this one cannot drift apart unseen.
func TestLegacyScanFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy-scan-fixture.txt"))
	if err != nil {
		t.Fatal(err)
	}
	files, want := parseScanFixture(string(raw))
	if len(files) == 0 || len(want) == 0 {
		t.Fatal("the fixture holds no files or no wanted pairs")
	}
	got := legacyPairs(files)
	for pair := range want {
		if !got[pair] {
			t.Errorf("the scan misses %q", pair)
		}
	}
	for pair := range got {
		if !want[pair] {
			t.Errorf("the scan finds %q, which the fixture does not want", pair)
		}
	}
}

// parseScanFixture reads the fixture format: a "--- file: <path>" line starts
// a file whose text runs to the next marker line, and the lines after
// "--- want" are the wanted pairs. Lines before the first marker are comments.
func parseScanFixture(text string) ([]scanFile, map[string]bool) {
	var files []scanFile
	want := map[string]bool{}
	var current *scanFile
	var lines []string
	inWant := false
	flush := func() {
		if current != nil {
			current.text = strings.Join(lines, "\n")
			files = append(files, *current)
			current = nil
		}
		lines = nil
	}
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "--- file: "):
			flush()
			inWant = false
			current = &scanFile{rel: strings.TrimSpace(strings.TrimPrefix(line, "--- file: "))}
		case strings.TrimSpace(line) == "--- want":
			flush()
			inWant = true
		case inWant:
			if pair := strings.TrimSpace(line); pair != "" {
				want[pair] = true
			}
		case current != nil:
			lines = append(lines, line)
		}
	}
	flush()
	return files, want
}

// braceBody is the text between the brace at open and its match.
func braceBody(text string, open int) string {
	depth := 0
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[open : i+1]
			}
		}
	}
	return text[open:]
}

// oneSentence: one terminal period and no sentence boundary inside.
func oneSentence(text string) bool {
	inner := strings.TrimSuffix(text, ".")
	return !strings.Contains(inner, ". ") && !strings.Contains(inner, "? ") && !strings.Contains(inner, "! ")
}

func readBaseline(t *testing.T) map[string]bool {
	t.Helper()
	return readList(t, "legacy-codes.txt")
}

func readList(t *testing.T, name string) map[string]bool {
	t.Helper()
	baseline := map[string]bool{}
	file, err := os.Open(name)
	if err != nil {
		if os.IsNotExist(err) {
			return baseline
		}
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			baseline[line] = true
		}
	}
	return baseline
}

func writeBaseline(t *testing.T, found map[string]string) {
	t.Helper()
	codes := make([]string, 0, len(found))
	for code := range found {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	content := "# Old-style codes frozen by FU-299 (TestLegacyCodesOnlyShrink). This file only shrinks:\n# register a code in libs/go/faults/registry instead of adding a line.\n" + strings.Join(codes, "\n") + "\n"
	if err := os.WriteFile("legacy-codes.txt", []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// containsWord reports whether word occurs in text with no identifier character
// on either side: the meaning of regexp `\bword\b` for an identifier. It
// replaces a regexp compiled per registered code and matched against the whole
// Go and Rust corpus, which took 21 minutes of the CI Go job (measured
// 2026-11-19, the one package that made its shard 35 minutes long).
func containsWord(text, word string) bool {
	isWord := func(b byte) bool {
		return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		if (start == 0 || !isWord(text[start-1])) && (end == len(text) || !isWord(text[end])) {
			return true
		}
		from = start + 1
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.work is in no parent directory")
		}
		dir = parent
	}
}

func sourceFiles(t *testing.T, root, ext string) []string {
	t.Helper()
	var files []string
	skip := map[string]bool{"node_modules": true, "target": true, "vendor": true, ".git": true, "dist": true, ".worktrees": true}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if skip[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ext) {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestContainsWordMatchesRegexpWordBoundaries(t *testing.T) {
	for _, c := range []struct {
		text, word string
		want       bool
	}{
		{"ErrFoo", "ErrFoo", true},
		{"x ErrFoo y", "ErrFoo", true},
		{"ErrFooBar", "ErrFoo", false},
		{"MyErrFoo", "ErrFoo", false},
		{"ErrFoo_x", "ErrFoo", false},
		{"ErrFooBar ErrFoo.", "ErrFoo", true},
		{"faults.ErrFoo(", "ErrFoo", true},
		{"", "ErrFoo", false},
	} {
		if got := containsWord(c.text, c.word); got != c.want {
			t.Errorf("containsWord(%q, %q) = %v, want %v", c.text, c.word, got, c.want)
		}
		if got := regexp.MustCompile(`\b` + c.word + `\b`).MatchString(c.text); got != c.want {
			t.Errorf("regexp disagrees on (%q, %q): %v", c.text, c.word, got)
		}
	}
}
