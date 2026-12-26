package eliteacore

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func agentFileText(front string) []byte {
	return []byte("---\nschema: elitea.agent/v1\nkey: scout\nname: Scout\n" + front + "---\n\nBe brief.\n")
}

func TestParseAgentFileReadsTheKeysEveryRouteNeeds(t *testing.T) {
	file, failure := parseAgentFile(agentFileText("version: draft-2\nagent_type: pipeline\n"))
	if failure != nil {
		t.Fatal(failure)
	}
	if file.Key != "scout" || file.Name != "Scout" || file.Version != "draft-2" || file.AgentType != "pipeline" {
		t.Fatalf("read %+v", file)
	}
	if len(file.Digest) != 64 {
		t.Fatalf("digest %q", file.Digest)
	}
	// An older file has none of the new keys and still reads.
	older, failure := parseAgentFile([]byte("---\nname: Old\n---\nbody"))
	if failure != nil || older.Key != "" || older.Version != "base" || older.AgentType != "agent" {
		t.Fatalf("older file: %+v %v", older, failure)
	}
}

func TestParseAgentFileRefusals(t *testing.T) {
	deep := "x: " + strings.Repeat("[", 40) + strings.Repeat("]", 40) + "\n"
	for name, tc := range map[string]struct {
		content []byte
		code    string
	}{
		"no front matter":   {[]byte("hello"), problemFileUnreadable},
		"bad yaml":          {[]byte("---\nname: [\n---\n"), problemFileUnreadable},
		"an alias":          {[]byte("---\na: &x 1\nb: *x\n---\n"), problemFileUnreadable},
		"too deep":          {[]byte("---\n" + deep + "---\n"), problemFileUnreadable},
		"a list":            {[]byte("---\n- a\n---\n"), problemFileUnreadable},
		"too large":         {append(agentFileText(""), bytes.Repeat([]byte("a"), agentFileMaxBytes)...), problemFileTooLarge},
		"another schema":    {[]byte("---\nschema: elitea.agent/v2\nname: A\n---\n"), problemSchemaUnsupported},
		"a key that is not": {[]byte("---\nkey: [a]\nname: A\n---\n"), problemKeyInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			_, failure := parseAgentFile(tc.content)
			if failure == nil || failure.code != tc.code {
				t.Fatalf("got %v, want %s", failure, tc.code)
			}
		})
	}
}

func zipOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, content := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write(content)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestParseAgentZipLimits(t *testing.T) {
	good := zipOf(t, map[string][]byte{"a.agent.md": agentFileText(""), "avatars/a/still.png": []byte("png")})
	file, failure := parseAgentFile(good)
	if failure != nil || !file.Zip || file.AvatarFiles != 1 {
		t.Fatalf("a good zip: %+v %v", file, failure)
	}
	many := map[string][]byte{"a.agent.md": agentFileText("")}
	for i := 0; i <= agentFileMaxZipEntries; i++ {
		many["f"+string(rune('a'+i%26))+strings.Repeat("x", i)] = []byte("x")
	}
	for name, tc := range map[string]struct {
		content []byte
		code    string
	}{
		"too many entries": {zipOf(t, many), problemFileTooLarge},
		"two agent files":  {zipOf(t, map[string][]byte{"a.agent.md": agentFileText(""), "b.agent.md": agentFileText("")}), problemFileUnreadable},
		"no agent file":    {zipOf(t, map[string][]byte{"a.txt": []byte("x")}), problemFileUnreadable},
		"a path out":       {zipOf(t, map[string][]byte{"../a.agent.md": agentFileText("")}), problemFileUnreadable},
		"a big avatar":     {zipOf(t, map[string][]byte{"a.agent.md": agentFileText(""), "big.png": bytes.Repeat([]byte("a"), agentFileMaxAvatarBytes+1)}), problemFileTooLarge},
		"a broken zip":     {[]byte("PK\x03\x04junk"), problemFileUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			_, failure := parseAgentFile(tc.content)
			if failure == nil || failure.code != tc.code {
				t.Fatalf("got %v, want %s", failure, tc.code)
			}
		})
	}
}

func TestAgentKeyPattern(t *testing.T) {
	for key, want := range map[string]bool{
		"a": true, "scout-1_x": true, strings.Repeat("a", 64): true,
		"": false, "A": false, "a b": false, "a.b": false, strings.Repeat("a", 65): false, "é": false,
	} {
		if agentKeyPattern.MatchString(key) != want {
			t.Errorf("key %q: want %v", key, want)
		}
	}
}

func TestDerivedAgentKeyIsAValidKey(t *testing.T) {
	for name, want := range map[string]string{
		"Research Scout": "research-scout", "  Hello,  World!! ": "hello-world", "日本語": "agent",
		"": "agent", "a_b": "a_b", strings.Repeat("ab ", 40): strings.TrimRight(strings.Repeat("ab-", 40)[:64], "-"),
	} {
		got := derivedAgentKey(name)
		if got != want || !agentKeyPattern.MatchString(got) {
			t.Errorf("derivedAgentKey(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestSecretPathsNameWhereAndNeverTheValue(t *testing.T) {
	file, failure := parseAgentFile([]byte(`---
name: A
variables:
  - name: api_key
    value: sk-abcdefghijklmnop
  - name: topic
    value: cats
toolkits:
  - toolkit: t
    type: github
    settings:
      token: ghp_secretsecretsecret
      password: "{{secret.pw}}"
      api_key: {sealed: true}
      limit: 5
---
`))
	if failure != nil {
		t.Fatal(failure)
	}
	paths := buildAgentEntry(file).secretPaths
	want := map[string]bool{"variables[0].value": true, "toolkits[0].settings.token": true}
	if len(paths) != len(want) {
		t.Fatalf("paths = %v", paths)
	}
	for _, path := range paths {
		if !want[path] || strings.Contains(path, "ghp_") {
			t.Fatalf("path %q", path)
		}
	}
}

func TestBuildAgentEntryReadsRefsNestedAndWarnings(t *testing.T) {
	file, failure := parseAgentFile([]byte(`---
name: A
toolkits:
  - ref: shared
    tools: [one]
  - toolkit: own
    type: github
  - toolkit: child
    type: application
nested_agents:
  - name: Helper
nested_pipelines:
  - name: Flow
    version: v2
skills:
  - name: s
avatar: default-1
---
`))
	if failure != nil {
		t.Fatal(failure)
	}
	built := buildAgentEntry(file)
	if len(built.wishes) != 2 || !built.wishes[0].ref || built.wishes[0].name != "shared" || built.wishes[1].ref {
		t.Fatalf("wishes = %+v", built.wishes)
	}
	if len(built.dependsOn) != 2 || built.dependsOn[0].Kind != "agent" || built.dependsOn[1].Version != "v2" || built.dependsOn[1].Kind != "pipeline" {
		t.Fatalf("dependsOn = %+v", built.dependsOn)
	}
	codes := map[string]bool{}
	for _, warning := range built.warnings {
		codes[warning.Code] = true
	}
	for _, want := range []string{warnNestedNotApplied, warnSkillsNotApplied, warnAvatarNotApplied} {
		if !codes[want] {
			t.Errorf("no %s warning in %v", want, built.warnings)
		}
	}
}

func TestRefusalStatusAndOrder(t *testing.T) {
	conflict := agentProblem{Code: problemDrift, Message: "drift"}
	fault := agentProblem{Code: problemReferenceMissing, Message: "missing"}
	bad := agentProblem{Code: problemExpectedRevisionMissing, Message: "need it"}
	if got := newAgentRefusal([]agentProblem{conflict, fault}); got.status() != 422 || got.Code != problemReferenceMissing {
		t.Fatalf("fault and conflict: %d %s", got.status(), got.Code)
	}
	if got := newAgentRefusal([]agentProblem{bad, conflict}); got.status() != 409 {
		t.Fatalf("conflict and bad request: %d", got.status())
	}
	if got := newAgentRefusal([]agentProblem{bad}); got.status() != 400 {
		t.Fatalf("bad request: %d", got.status())
	}
}

func TestLiveBindingReasons(t *testing.T) {
	webhook := agentBinding{Kind: bindingKindWebhook, State: "active"}
	granted := agentBinding{Kind: bindingKindWebhook, State: "active", Grant: true}
	if _, reason := liveBindingProblem([]agentBinding{webhook}, "low"); reason != "" {
		t.Fatalf("low tier, no grant: %q", reason)
	}
	if _, reason := liveBindingProblem([]agentBinding{webhook}, "medium"); reason != reasonTierNotLow {
		t.Fatalf("medium: %q", reason)
	}
	if _, reason := liveBindingProblem([]agentBinding{webhook, granted}, "low"); reason != reasonActiveGrant {
		t.Fatalf("grant: %q", reason)
	}
}
