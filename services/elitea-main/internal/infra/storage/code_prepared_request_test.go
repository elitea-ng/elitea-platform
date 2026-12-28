package storage

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const codePreparedFixtureDirectory = "../../../../../libs/proto/elitea/runtime/v1/"

func codePreparedFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(codePreparedFixtureDirectory + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCodePreparedCrossLanguageRevisionAndRawByteIdentity(t *testing.T) {
	var cases []struct {
		File           string `json:"file"`
		SHA256         string `json:"sha256"`
		Fingerprint    string `json:"fingerprint"`
		PreSHA256      string `json:"pre_workspace_sha256"`
		PreFingerprint string `json:"pre_workspace_fingerprint"`
	}
	if json.Unmarshal(codePreparedFixture(t, "code_prepared_workspace_cases_v1.json"), &cases) != nil {
		t.Fatal("invalid source fixture")
	}
	for _, fixture := range cases {
		t.Run(fixture.File, func(t *testing.T) {
			raw := codePreparedFixture(t, fixture.File)
			parsed, err := ParseCodePreparedRequest(raw)
			if err != nil {
				t.Fatal(err)
			}
			if parsed.PreparedSHA256 != fixture.SHA256 || parsed.Fingerprint != fixture.Fingerprint || parsed.PreWorkspaceSHA256 != fixture.PreSHA256 || parsed.PreWorkspaceFingerprint != fixture.PreFingerprint {
				t.Fatal("exact Rust bytes or pre-workspace reconstruction changed")
			}
			base, err := ParseCodePreparedRequest(parsed.PreWorkspaceBytes)
			if err != nil {
				t.Fatal(err)
			}
			if base.Workspace != nil || base.Fingerprint != fixture.PreFingerprint {
				t.Fatal("pre-workspace retains repository authority")
			}
			var original struct {
				Bundle string `json:"dependency_bundle_sha256"`
			}
			if json.Unmarshal(raw, &original) != nil || parsed.DependencyBundleSHA256 != original.Bundle || base.DependencyBundleSHA256 != original.Bundle {
				t.Fatal("validated immutable dependency bundle changed during workspace removal")
			}
			if parsed.Broker != nil && (base.Revision != 5 || base.Broker == nil || *base.Broker != *parsed.Broker) {
				t.Fatal("workspace removal changes broker authority")
			}
			if !bytes.Contains(parsed.Input, []byte("9007199254740993")) || !bytes.Contains(parsed.Input, []byte("λ\u2028\u2029")) {
				t.Fatal("selected input lost numeric or Unicode bytes")
			}
		})
	}
}

func TestCodePreparedRejectsSmugglingNullUnknownAndChangedNativeSource(t *testing.T) {
	workspace := codePreparedFixture(t, "code_prepared_workspace_only_v4.json")
	broker := codePreparedFixture(t, "code_prepared_workspace_broker_v5.json")
	native := codePreparedFixture(t, "code_prepared_workspace_native_v3.json")
	var cases [][]byte
	for _, revision := range []string{"1", "2", "3", "5"} {
		cases = append(cases, bytes.Replace(workspace, []byte(`"revision":4,`), []byte(`"revision":`+revision+`,`), 1))
	}
	cases = append(cases,
		bytes.Replace(broker, []byte(`"revision":5,`), []byte(`"revision":1,`), 1),
		bytes.Replace(workspace, []byte(`"workspace":{`), []byte(`"unknown":true,"workspace":{`), 1),
		bytes.Replace(workspace, []byte(`"revision":4,`), []byte(`"revision":4,"revision":4,`), 1),
		bytes.Replace(native, []byte(`"source":"return 7;"`), []byte(`"source":"return 8;"`), 1),
		bytes.Replace(native, []byte(`"kind":"deno"`), []byte(`"kind":"cargo"`), 1),
		bytes.Replace(workspace, []byte(`"large":9007199254740993,`), []byte(`"large":9007199254740993,"large":9007199254740993,`), 1),
		append(bytes.Clone(workspace), '\n'),
	)
	var record map[string]json.RawMessage
	if json.Unmarshal(workspace, &record) != nil {
		t.Fatal("fixture")
	}
	record["workspace"] = json.RawMessage("null")
	null, _ := json.Marshal(record)
	cases = append(cases, null)
	for index, raw := range cases {
		if _, err := ParseCodePreparedRequest(raw); err == nil {
			t.Fatalf("accepted invalid schema case %d", index)
		}
	}
}

func TestCodePreparedChecksStructureBeforeCanonicalization(t *testing.T) {
	raw := codePreparedFixture(t, "code_prepared_workspace_legacy_v1.json")
	needle := []byte(`"input":`)
	start := bytes.Index(raw, needle) + len(needle)
	end := bytes.Index(raw[start:], []byte(`,"image_digest":`)) + start
	if start < len(needle) || end < start {
		t.Fatal("fixture input boundary")
	}
	deep := `{"nested":` + strings.Repeat("[", 65) + "0" + strings.Repeat("]", 65) + "}"
	changed := append(bytes.Clone(raw[:start]), []byte(deep)...)
	changed = append(changed, raw[end:]...)
	if _, err := ParseCodePreparedRequest(changed); err == nil {
		t.Fatal("accepted selected input beyond depth64")
	}
	invalid := bytes.Replace(raw, []byte(`"source":"`), []byte(`"source":"\ud800`), 1)
	if _, err := ParseCodePreparedRequest(invalid); err == nil {
		t.Fatal("accepted unpaired surrogate not admitted by Rust serde")
	}
	if _, err := ParseCodePreparedRequest(bytes.Repeat([]byte(" "), 1024*1024+1)); err == nil {
		t.Fatal("accepted unbounded request")
	}
}

func TestCodePreparedLegacyRoundtripDoesNotAddOptionalAuthority(t *testing.T) {
	for _, name := range []string{"code_prepared_workspace_legacy_v1.json", "code_prepared_workspace_python_v2.json", "code_prepared_workspace_native_v3.json"} {
		raw := codePreparedFixture(t, name)
		parsed, err := ParseCodePreparedRequest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Workspace != nil || parsed.Broker != nil || !bytes.Equal(parsed.PreWorkspaceBytes, raw) || parsed.PreWorkspaceFingerprint != parsed.Fingerprint {
			t.Fatal("omitted fields changed legacy request")
		}
	}
}

func buildNodePreparedRequest(t *testing.T, language, arch, manifest string, sourceDigest string) []byte {
	t.Helper()
	if sourceDigest == "" {
		sourceDigest = workspaceContentSHA256([]byte(manifest))
	}
	encodedManifest, err := sandboxJSON(manifest)
	if err != nil {
		t.Fatal(err)
	}
	native := `{"kind":"node","platform":{"os":"linux","arch":"` + arch + `","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + sourceDigest + `","dependencies_manifest":` + string(encodedManifest) + `}`
	raw := `{"revision":3,"language":"` + language + `","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":` + native + `}`
	return []byte(raw)
}

func TestCodePreparedNodeManifestValidCasesAndRevisions(t *testing.T) {
	maxEntry := "npm:" + strings.Repeat("a", 252)
	maxEntryJSON, err := sandboxJSON([]string{maxEntry})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		language string
		arch     string
		manifest string
	}{
		{"empty js amd64", "javascript", "amd64", "[]"},
		{"sorted semver ts arm64", "typescript", "arm64", `["jsr:@std/path@1.0.0","npm:@scope/pkg@>=1.0.0 <2.0.0"]`},
		{"max entry length 256", "javascript", "amd64", string(maxEntryJSON)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildNodePreparedRequest(t, tc.language, tc.arch, tc.manifest, "")
			parsed, err := ParseCodePreparedRequest(raw)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if parsed.Revision != 3 || parsed.Language != tc.language || !bytes.Equal(parsed.PreWorkspaceBytes, raw) {
				t.Fatalf("unexpected parsed result: rev=%d lang=%s", parsed.Revision, parsed.Language)
			}
		})
	}
	t.Run("revision 4 workspace and revision 5 broker", func(t *testing.T) {
		ws := codePreparedFixture(t, "code_prepared_workspace_only_v4.json")
		var wsWire struct {
			Workspace json.RawMessage `json:"workspace"`
		}
		if err := json.Unmarshal(ws, &wsWire); err != nil {
			t.Fatal(err)
		}
		broker := codePreparedFixture(t, "code_prepared_workspace_broker_v5.json")
		var brWire struct {
			Broker json.RawMessage `json:"platform_client"`
		}
		if err := json.Unmarshal(broker, &brWire); err != nil {
			t.Fatal(err)
		}
		base := buildNodePreparedRequest(t, "javascript", "amd64", `["npm:lodash@4.17.21"]`, "")
		rev4 := bytes.Replace(base, []byte(`"revision":3,`), []byte(`"revision":4,`), 1)
		rev4 = append(rev4[:len(rev4)-1], []byte(`,"workspace":`+string(wsWire.Workspace)+`}`)...)
		parsed4, err := ParseCodePreparedRequest(rev4)
		if err != nil {
			t.Fatalf("rev4 failed: %v", err)
		}
		if parsed4.Revision != 4 || !bytes.Equal(parsed4.PreWorkspaceBytes, base) {
			t.Fatal("rev4 pre-workspace mismatch")
		}
		rev5 := bytes.Replace(rev4, []byte(`"revision":4,`), []byte(`"revision":5,`), 1)
		rev5 = append(rev5[:len(rev5)-1], []byte(`,"platform_client":`+string(brWire.Broker)+`}`)...)
		parsed5, err := ParseCodePreparedRequest(rev5)
		if err != nil {
			t.Fatalf("rev5 failed: %v", err)
		}
		if parsed5.Revision != 5 || parsed5.Broker == nil {
			t.Fatal("rev5 parse mismatch")
		}
		if _, err := ParseCodePreparedRequest(parsed5.PreWorkspaceBytes); err != nil {
			t.Fatalf("rev5 pre-workspace invalid: %v", err)
		}
	})
}

func TestCodePreparedNodeManifestRejectsInvalidInputs(t *testing.T) {
	many := make([]string, 129)
	for i := range many {
		many[i] = "npm:pkg-" + strings.Repeat("0", 3-len(itoa(i))) + itoa(i)
	}
	manyJSON, _ := sandboxJSON(many)
	tooLongEntryJSON, _ := sandboxJSON([]string{"npm:" + strings.Repeat("a", 253)})
	oversizedManifest := `["` + strings.Repeat("a", 64*1024) + `"]`
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"wrong language rust", buildNodePreparedRequest(t, "rust", "amd64", "[]", "")},
		{"wrong language python", buildNodePreparedRequest(t, "python", "amd64", "[]", "")},
		{"empty manifest string", buildNodePreparedRequest(t, "javascript", "amd64", "", "")},
		{"null manifest json", buildNodePreparedRequest(t, "javascript", "amd64", "null", "")},
		{"object manifest json", buildNodePreparedRequest(t, "javascript", "amd64", "{}", "")},
		{"string manifest json", buildNodePreparedRequest(t, "javascript", "amd64", `"npm:a"`, "")},
		{"trailing tokens", buildNodePreparedRequest(t, "javascript", "amd64", "[][]", "")},
		{"null array entry", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:a",null]`, "")},
		{"non-canonical space", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:a", "npm:b"]`, "")},
		{"leading space", buildNodePreparedRequest(t, "javascript", "amd64", ` []`, "")},
		{"trailing newline", buildNodePreparedRequest(t, "javascript", "amd64", "[]\n", "")},
		{"escaped slash", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:a\/b"]`, "")},
		{"unicode escape", buildNodePreparedRequest(t, "javascript", "amd64", `["\u006epm:a"]`, "")},
		{"unsorted", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:b","npm:a"]`, "")},
		{"duplicate", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:a","npm:a"]`, "")},
		{"wrong prefix", buildNodePreparedRequest(t, "javascript", "amd64", `["pypi:requests"]`, "")},
		{"bare npm prefix", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:"]`, "")},
		{"bare jsr prefix", buildNodePreparedRequest(t, "javascript", "amd64", `["jsr:"]`, "")},
		{"jsr unscoped", buildNodePreparedRequest(t, "javascript", "amd64", `["jsr:unscoped"]`, "")},
		{"jsr dotted scope", buildNodePreparedRequest(t, "javascript", "amd64", `["jsr:@my.scope/pkg"]`, "")},
		{"jsr dotted name", buildNodePreparedRequest(t, "javascript", "amd64", `["jsr:@scope/my.pkg"]`, "")},
		{"traversal bare", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:.."]`, "")},
		{"traversal dot", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:."]`, "")},
		{"traversal prefix", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:../evil"]`, "")},
		{"traversal middle", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo/../bar"]`, "")},
		{"traversal dot middle", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo/./bar"]`, "")},
		{"traversal suffix", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo/.."]`, "")},
		{"traversal backslash", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo\..\bar"]`, "")},
		{"backslash subpath", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo\bar"]`, "")},
		{"trailing slash", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo/"]`, "")},
		{"empty subpath segment", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo//bar"]`, "")},
		{"empty version", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo@"]`, "")},
		{"double version at", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo@1@2"]`, "")},
		{"whitespace-only version", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:pkg@ "]`, "")},
		{"bare dot version", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:pkg@."]`, "")},
		{"leading space version", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:pkg@ 1.0.0"]`, "")},
		{"trailing space version", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:pkg@1.0.0 "]`, "")},
		{"uppercase package name", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:UPPER"]`, "")},
		{"space in package name", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:foo bar"]`, "")},
		{"control newline", buildNodePreparedRequest(t, "javascript", "amd64", "[\"npm:foo\nb\"]", "")},
		{"control nul", buildNodePreparedRequest(t, "javascript", "amd64", "[\"npm:foo\x00b\"]", "")},
		{"control del", buildNodePreparedRequest(t, "javascript", "amd64", "[\"npm:foo\x7f\"]", "")},
		{"non-ascii", buildNodePreparedRequest(t, "javascript", "amd64", `["npm:λ"]`, "")},
		{"entry too long", buildNodePreparedRequest(t, "javascript", "amd64", string(tooLongEntryJSON), "")},
		{"too many entries", buildNodePreparedRequest(t, "javascript", "amd64", string(manyJSON), "")},
		{"manifest over 64k", buildNodePreparedRequest(t, "javascript", "amd64", oversizedManifest, "")},
		{"source digest mismatch", buildNodePreparedRequest(t, "javascript", "amd64", "[]", workspaceContentSHA256([]byte("return 7;")))},
		{
			"missing dependencies_manifest",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"node","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("return 7;")) + `"}}`),
		},
		{
			"null dependencies_manifest field",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"node","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("[]")) + `","dependencies_manifest":null}}`),
		},
		{
			"array instead of string field",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"node","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte(`["npm:a"]`)) + `","dependencies_manifest":["npm:a"]}}`),
		},
		{
			"both toml and manifest",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"node","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("[]")) + `","dependencies_toml":"[dependencies]","dependencies_manifest":"[]"}}`),
		},
		{
			"deno with manifest",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"deno-native-v2","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"deno","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("return 7;")) + `","dependencies_manifest":"[]"}}`),
		},
		{
			"deno with null manifest",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"deno-native-v2","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"deno","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("return 7;")) + `","dependencies_manifest":null}}`),
		},
		{
			"cargo with manifest",
			[]byte(`{"revision":3,"language":"rust","source":"fn main() {}","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"rust-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"cargo","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("[dependencies]")) + `","dependencies_toml":"[dependencies]","dependencies_manifest":"[]"}}`),
		},
		{
			"non-canonical native field order",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"node","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","dependencies_manifest":"[]","source_sha256":"` + workspaceContentSHA256([]byte("[]")) + `"}}`),
		},
		{
			"outer unicode-escaped brackets",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"node","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("[]")) + `","dependencies_manifest":"\u005b\u005d"}}`),
		},
		{
			"oversized raw json string",
			[]byte(`{"revision":3,"language":"javascript","source":"return 7;","input":{},"image_digest":"sha256:` + strings.Repeat("a", 64) + `","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"` + strings.Repeat("3", 64) + `","native_dependencies":{"kind":"node","platform":{"os":"linux","arch":"amd64","abi":"gnu"},"preparation_sha256":"` + strings.Repeat("4", 64) + `","source_sha256":"` + workspaceContentSHA256([]byte("[]")) + `","dependencies_manifest":"` + strings.Repeat("x", 2*64*1024+1) + `"}}`),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseCodePreparedRequest(tc.raw); err == nil {
				t.Fatalf("accepted invalid node request: %s", tc.name)
			}
		})
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [4]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
