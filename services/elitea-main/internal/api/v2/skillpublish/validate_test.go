package skillpublish

// The parts of the publish gate that are pure functions of their inputs. They
// are tested without a database so `task test` exercises them on every run —
// the behaviour suite next door needs ELITEA_TEST_DATABASE_URL and skips
// without it.

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

func passingRow() skillVersionRow {
	return skillVersionRow{
		VersionID:        objectids.SkillVersionIDFromTestNumber(11),
		SkillID:          objectids.SkillIDFromTestNumber(3),
		SkillName:        "pr-reviewer",
		SkillDescription: "Helps reviewers analyze pull request diffs and generates a concise risk summary.",
		Instructions:     "Review the pull request diff, summarise the risky changes, and propose concrete follow-up actions for the reviewer before merging.",
		Tags:             []string{"review"},
		Meta:             map[string]any{"icon_meta": map[string]any{"name": "reviewer.png", "url": "/icons/reviewer.png"}},
	}
}

// A skill without a custom icon is refused: the missing icon is a critical issue
// in the validation results (#4392), so no validation token is minted and the
// web Publish button stays disabled.
func TestMissingIconIsCritical(t *testing.T) {
	for name, meta := range map[string]map[string]any{
		"no meta":          nil,
		"no icon_meta":     {"other": true},
		"empty icon_meta":  {"icon_meta": map[string]any{}},
		"icon_meta string": {"icon_meta": "reviewer.png"},
		"reset to default": {"icon_meta": map[string]any{"name": "", "url": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			row := passingRow()
			row.Meta = meta
			result := runDeterministicChecks(row, "v1.0-initial", "Development", defaultSkillCategories, false)
			if result.Status != "FAIL" {
				t.Fatalf("status = %s, want FAIL (warnings %v)", result.Status, result.Warnings)
			}
			if len(result.CriticalIssues) != 1 || result.CriticalIssues[0].Field != "icon" {
				t.Errorf("critical issues = %v, want one on icon", result.CriticalIssues)
			}
			if result.CriticalIssues[0].Fix != "Add a custom icon before publishing" {
				t.Errorf("fix = %q", result.CriticalIssues[0].Fix)
			}
			if len(result.Warnings) != 0 {
				t.Errorf("warnings = %v, want none", result.Warnings)
			}
		})
	}
}

func TestDeterministicChecksPassAGoodSkill(t *testing.T) {
	result := runDeterministicChecks(passingRow(), "v1.0-initial", "Development", defaultSkillCategories, false)
	if result.Status != "PASS" {
		t.Fatalf("status = %s, want PASS (critical %v, warnings %v)", result.Status, result.CriticalIssues, result.Warnings)
	}
	if result.AIValidationRun {
		t.Error("ai_validation_available is true, but no AI validation runs in this stack")
	}
}

func TestDeterministicChecksFailOnBlockingContent(t *testing.T) {
	cases := []struct {
		name        string
		mutate      func(*skillVersionRow)
		versionName string
		category    string
		nameTaken   bool
		wantField   string
	}{
		{"missing instructions", func(r *skillVersionRow) { r.Instructions = "" }, "v1.0-initial", "", false, "instructions"},
		{"short instructions", func(r *skillVersionRow) { r.Instructions = "do stuff" }, "v1.0-initial", "", false, "instructions"},
		{"placeholder instructions", func(r *skillVersionRow) { r.Instructions += " TODO finish this" }, "v1.0-initial", "", false, "instructions"},
		{"short description", func(r *skillVersionRow) { r.SkillDescription = "helps" }, "v1.0-initial", "", false, "description"},
		{"no tags", func(r *skillVersionRow) { r.Tags = nil }, "v1.0-initial", "", false, "tags"},
		{"unknown category", func(*skillVersionRow) {}, "v1.0-initial", "Nonsense", false, "category"},
		{"empty version name", func(*skillVersionRow) {}, "", "", false, "version_name"},
		{"illegal version name", func(*skillVersionRow) {}, "v1 initial!", "", false, "version_name"},
		{"duplicate version name", func(*skillVersionRow) {}, "v1.0-initial", "", true, "version_name"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			row := passingRow()
			testCase.mutate(&row)
			result := runDeterministicChecks(row, testCase.versionName, testCase.category, defaultSkillCategories, testCase.nameTaken)
			if result.Status != "FAIL" {
				t.Fatalf("status = %s, want FAIL", result.Status)
			}
			found := false
			for _, item := range result.CriticalIssues {
				if item.Field == testCase.wantField {
					found = true
				}
			}
			if !found {
				t.Errorf("no critical issue on %q; got %v", testCase.wantField, result.CriticalIssues)
			}
			if result.Counts["critical"] != len(result.CriticalIssues) {
				t.Errorf("counts.critical = %d, want %d", result.Counts["critical"], len(result.CriticalIssues))
			}
		})
	}
}

// A secret in the instructions blocks publishing, as it does for an agent
// (issue 4240, owner decision; issue 3534 for the agent side).
func TestSecretInInstructionsBlocks(t *testing.T) {
	row := passingRow()
	row.Instructions += " Use api_key: sk-abcdefghijklmnopqrstuvwxyz012345 when calling the service."
	result := runDeterministicChecks(row, "v1.0-initial", "", defaultSkillCategories, false)
	if result.Status != "FAIL" {
		t.Fatalf("status = %s, want FAIL (warnings %v)", result.Status, result.Warnings)
	}
	if len(result.CriticalIssues) != 1 || result.CriticalIssues[0].Field != "instructions" {
		t.Fatalf("critical = %v, want one on instructions", result.CriticalIssues)
	}
	if result.ValidationToken != "" {
		t.Error("a FAIL result carries a validation token")
	}
	// The finding never repeats the secret.
	if strings.Contains(fmt.Sprint(result), "sk-abcdefghijklmnopqrstuvwxyz012345") {
		t.Errorf("the result repeats the secret: %v", result)
	}
}

// A provider key with hyphens after the prefix (`sk-proj-...`) is a secret
// too; the pattern shared with agent publish validation matches it (issue 3534).
// The name and the description go to the same Catalog under the same content
// hash, so a key there blocks too, and the finding names the field.
func TestSecretInNameOrDescriptionBlocks(t *testing.T) {
	for field, mutate := range map[string]func(*skillVersionRow){
		"name":        func(r *skillVersionRow) { r.SkillName = "reviewer sk-abcdefghijklmnopqrstuvwxyz012345" },
		"description": func(r *skillVersionRow) { r.SkillDescription += " Key is sk-abcdefghijklmnopqrstuvwxyz012345 ok." },
	} {
		row := passingRow()
		mutate(&row)
		result := runDeterministicChecks(row, "v1.0-initial", "", defaultSkillCategories, false)
		found := false
		for _, item := range result.CriticalIssues {
			found = found || item.Field == field
		}
		if result.Status != "FAIL" || !found {
			t.Errorf("%s: status %s, critical %v", field, result.Status, result.CriticalIssues)
		}
	}
}

func TestHyphenatedKeyInInstructionsBlocks(t *testing.T) {
	row := passingRow()
	row.Instructions += " The demo key is sk-proj-abcdefghij-0123456789abcdef."
	result := runDeterministicChecks(row, "v1.0-initial", "", defaultSkillCategories, false)
	if result.Status != "FAIL" {
		t.Fatalf("status = %s, want FAIL (warnings %v)", result.Status, result.Warnings)
	}
}

func TestValidationTokenPinsTheContentItApproved(t *testing.T) {
	handler := NewHandler(nil)
	hash := contentHash("pr-reviewer", "description", "instructions", "")
	token := handler.issueValidationToken("00000000-0000-0000-0000-000000000011", hash)

	if !handler.verifyValidationToken(token, "00000000-0000-0000-0000-000000000011", hash) {
		t.Fatal("a freshly issued token did not verify")
	}
	if handler.verifyValidationToken(token, "00000000-0000-0000-0000-000000000012", hash) {
		t.Error("a token issued for version 11 verified against version 12")
	}
	if handler.verifyValidationToken(token, "00000000-0000-0000-0000-000000000011", contentHash("pr-reviewer", "description", "edited instructions", "")) {
		t.Error("a token verified after the content it approved changed")
	}
	if handler.verifyValidationToken("", "00000000-0000-0000-0000-000000000011", hash) {
		t.Error("an empty token verified")
	}
	// Another process's token must not be accepted here.
	if NewHandler(nil).verifyValidationToken(token, "00000000-0000-0000-0000-000000000011", hash) {
		t.Error("a token minted with a different secret verified")
	}
}

// Issue 2972: under the fallback kid the token keeps the form before kids
// (the bare signature, today's key), which a replica of the previous release
// verifies during a rolling update; a keys-file kid names itself, and a
// token of a retired kid verifies only inside its overlap window.
func TestValidationTokenNamesItsKidAndRotates(t *testing.T) {
	const secret = "shared-application-secret-key-0123456789"
	hash := contentHash("pr-reviewer", "description", "instructions", "")
	fallback, err := keys.New(keys.Options{ApplicationSecret: secret})
	if err != nil {
		t.Fatal(err)
	}
	before := NewHandlerWithKeys(nil, fallback.Purpose(keys.PublishValidation))
	token := before.issueValidationToken("00000000-0000-0000-0000-000000000011", hash)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(validationLabel))
	if previous := validationSignature(mac.Sum(nil), "00000000-0000-0000-0000-000000000011", hash); token != previous {
		t.Fatalf("the fallback kid's token %q differs from the previous release's %q", token, previous)
	}
	if !before.verifyValidationToken(token, "00000000-0000-0000-0000-000000000011", hash) {
		t.Fatal("a token issued before the upgrade is refused")
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	file := []byte(`{"purposes":{"publish_validation":{"active":"k2","keys":{` +
		`"k2":{"key":"` + strings.Repeat("A", 42) + `w"},` +
		`"app":{"verify_until":"2026-12-11T00:00:00Z"}}}}}`)
	clock := now
	rotated, err := keys.New(keys.Options{ApplicationSecret: secret, File: file, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	after := NewHandlerWithKeys(nil, rotated.Purpose(keys.PublishValidation))
	if !after.verifyValidationToken(token, "00000000-0000-0000-0000-000000000011", hash) {
		t.Fatal("a token of the retired kid is refused inside its overlap window")
	}
	if fresh := after.issueValidationToken("00000000-0000-0000-0000-000000000011", hash); len(fresh) != validationSignatureChars+keys.KeyIDTagChars ||
		!strings.HasSuffix(fresh, keys.KeyIDTag("k2")) ||
		!after.verifyValidationToken(fresh, "00000000-0000-0000-0000-000000000011", hash) {
		t.Fatal("a new token does not name and verify under the active kid")
	}
	clock = now.Add(13 * time.Hour)
	if after.verifyValidationToken(token, "00000000-0000-0000-0000-000000000011", hash) {
		t.Fatal("a token of the retired kid verified after its overlap window")
	}
}

func TestApplyCategoryToTags(t *testing.T) {
	cases := []struct {
		name     string
		tags     []string
		category string
		want     []string
	}{
		{"named category is appended", []string{"review"}, "Development", []string{"review", "Development"}},
		{"category replaces an existing one", []string{"review", "DevOps"}, "Development", []string{"review", "Development"}},
		{"case-insensitive names canonicalise", []string{"review"}, "development", []string{"review", "Development"}},
		{"no category keeps the existing one", []string{"review", "DevOps"}, "", []string{"review", "DevOps"}},
		{"no category at all falls back", []string{"review"}, "", []string{"review", "Other"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := applyCategoryToTags(defaultSkillCategories, testCase.tags, testCase.category)
			if len(got) != len(testCase.want) {
				t.Fatalf("got %v, want %v", got, testCase.want)
			}
			for index := range got {
				if got[index] != testCase.want[index] {
					t.Fatalf("got %v, want %v", got, testCase.want)
				}
			}
		})
	}
}

func TestProjectSchemaRejectsWhatIsNotAProjectGUID(t *testing.T) {
	for _, raw := range []string{`1"; DROP SCHEMA public; --`, "abc", "-1", "0", "42", "007", "", "1 OR 1=1",
		"00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-000000000000"} {
		if _, ok := projectSchema(raw); ok {
			t.Errorf("projectSchema(%q) was accepted; only a canonical project GUID may reach an interpolated identifier", raw)
		}
	}
	// The name that does pass is QUOTED as a PostgreSQL identifier, ready to
	// interpolate with %s. The expected value is built the same way the
	// handlers build theirs, so the test cannot drift from the quoting.
	const project = "00000000-0000-0000-0000-000000000042"
	want, err := tenantschema.Quote(project)
	if err != nil {
		t.Fatalf("Quote(%s) failed: %v", project, err)
	}
	if schema, ok := projectSchema(project); !ok || schema != want {
		t.Errorf("projectSchema(%q) = %q, %v; want %q, true", project, schema, ok, want)
	}
}

// The category list an operator's additions produce. The merge rule is where a
// tenth category either reaches the publish dialog or silently does not, and it
// has three edges the reference states explicitly and this stack now shares.
func TestMergeCategoriesFoldsExtrasWithoutDisplacingTheFallback(t *testing.T) {
	cases := []struct {
		name     string
		defaults []string
		extras   []string
		want     []string
	}{
		{
			"no extras leaves the defaults alone",
			[]string{"Development", "Other"},
			nil,
			[]string{"Development", "Other"},
		},
		{
			"an extra is appended before the fallback",
			[]string{"Development", "Other"},
			[]string{"Security"},
			[]string{"Development", "Security", "Other"},
		},
		{
			"a re-typed default does not create a second bucket",
			[]string{"Development", "Other"},
			[]string{"development"},
			[]string{"Development", "Other"},
		},
		{
			"re-adding the fallback does not move it out of last place",
			[]string{"Development", "Other"},
			[]string{"other", "Security"},
			[]string{"Development", "Security", "Other"},
		},
		{
			"blank and whitespace-only extras are dropped",
			[]string{"Development", "Other"},
			[]string{"", "   ", " Security "},
			[]string{"Development", "Security", "Other"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := mergeCategories(testCase.defaults, testCase.extras)
			if len(got) != len(testCase.want) {
				t.Fatalf("got %v, want %v", got, testCase.want)
			}
			for index := range got {
				if got[index] != testCase.want[index] {
					t.Fatalf("got %v, want %v", got, testCase.want)
				}
			}
		})
	}
}

// An operator-added category must be publishable, not merely listed: the
// publish and validate paths both judge `category` against the SAME active
// list, so a name that appears in the dialog and is then refused by the publish
// is the defect this asserts against.
func TestResolveCategoryAcceptsAnOperatorAddition(t *testing.T) {
	active := mergeCategories(defaultSkillCategories, []string{"Security"})
	if got := resolveCategory(active, "security"); got != "Security" {
		t.Errorf("resolveCategory(%q) = %q, want the canonical %q", "security", got, "Security")
	}
	if got := resolveCategory(defaultSkillCategories, "Security"); got != "" {
		t.Errorf("resolveCategory over the built-ins alone accepted %q", got)
	}
}

// issue 3398: the minimums count characters, not bytes, and the wording is a
// contract. The web client's publish dialog
// (apps/elitea-web/src/features/skills/lib/publishIssueText.ts) matches
// "too short" in the issue and "currently N" in the fix to say the same thing
// in the user's language: reword these and change that file with them.
func TestMinimumsCountCharactersAndKeepTheirWording(t *testing.T) {
	short := passingRow()
	short.SkillDescription = "Helps " + strings.Repeat("я", 30) // 36 characters, 66 bytes
	short.Instructions = strings.Repeat("я", 60)                // 60 characters, 120 bytes
	result := runDeterministicChecks(short, "v1.0-initial", "", defaultSkillCategories, false)
	want := map[string]issue{
		"description":  {"description", "Description is too short (min 50 chars)", "Expand description (currently 36 chars)"},
		"instructions": {"instructions", "Instructions are too short (min 100 chars)", "Expand instructions (currently 60 chars)"},
	}
	for _, got := range result.CriticalIssues {
		if expected, ok := want[got.Field]; ok && got == expected {
			delete(want, got.Field)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing too-short issues %v in %v", want, result.CriticalIssues)
	}

	long := passingRow()
	long.SkillDescription = "Helps " + strings.Repeat("я", 44) // exactly 50 characters
	long.Instructions = strings.Repeat("я", 100)
	for _, got := range runDeterministicChecks(long, "v1.0-initial", "", defaultSkillCategories, false).CriticalIssues {
		if got.Field == "description" || got.Field == "instructions" {
			t.Errorf("a field that meets its minimum in characters is refused: %v", got)
		}
	}
}
