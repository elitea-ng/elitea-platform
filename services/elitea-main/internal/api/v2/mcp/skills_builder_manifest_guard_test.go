package mcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const guardTestCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"%s","arguments":%s}}`

func guardTestRouter(t *testing.T) (*memSkillsRepo, func(tool, args string) (bool, map[string]any), func(csID string)) {
	t.Helper()
	repo := newMemSkillsRepo()
	repo.seedSkill(guidText(10), guidText(20), "guarded", "d", "i", "draft")
	repo.seedFile(guidText(20), "references/guide.md", []byte("v1"))
	repo.seedFile(guidText(20), "references/other.md", []byte("other"))
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {
			"models.applications.skills.list",
			"models.applications.skills.details",
			"models.applications.skills.create",
			"models.applications.skills.update",
		},
	}}
	r := newSkillTestRouterWithAudit(t, repo, NewMemoryBuilderChangesetStore(), &recordingBuilderAudit{}, perms, "00000000-0000-0000-0000-000000000041", nil, false)
	call := func(tool, args string) (bool, map[string]any) {
		isErr, body := decodeBuilderResultText(t, resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/builder", fmt.Sprintf(guardTestCall, tool, args))))
		return isErr, body
	}
	confirm := func(csID string) {
		if rec := post(t, r, "/api/v2/elitea_core/builder/changesets/"+guidText(7)+"/"+csID+"/confirm", `{}`); rec.Code != http.StatusOK {
			t.Fatalf("confirm failed: %d %s", rec.Code, rec.Body.String())
		}
	}
	return repo, call, confirm
}

func guardTestFileContent(t *testing.T, repo *memSkillsRepo, path string) string {
	t.Helper()
	_, data, err := repo.GetVersionFile(context.Background(), guidText(7), guidText(10), guidText(20), path)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(data)
}

func TestSkillFileApplyNeverOverwritesASaveMadeAfterTheCheck(t *testing.T) {
	cases := []struct {
		name    string
		changes string
		confirm bool
		check   func(t *testing.T, repo *memSkillsRepo)
	}{
		{
			name:    "put",
			changes: `{"files":[{"path":"references/guide.md","content":"mine"}]}`,
			check: func(t *testing.T, repo *memSkillsRepo) {
				if got := guardTestFileContent(t, repo, "references/guide.md"); got != "theirs" {
					t.Fatalf("the other save was overwritten: %q", got)
				}
			},
		},
		{
			name:    "rename",
			changes: `{"rename_files":[{"from":"references/guide.md","to":"references/guide-v2.md"}]}`,
			check: func(t *testing.T, repo *memSkillsRepo) {
				if got := guardTestFileContent(t, repo, "references/guide.md"); got != "theirs" {
					t.Fatalf("the file moved although it changed: %q", got)
				}
				if got := guardTestFileContent(t, repo, "references/guide-v2.md"); !strings.HasPrefix(got, "<") {
					t.Fatalf("destination must not exist: %q", got)
				}
			},
		},
		{
			name:    "delete",
			changes: `{"delete_files":["references/guide.md"]}`,
			confirm: true,
			check: func(t *testing.T, repo *memSkillsRepo) {
				if got := guardTestFileContent(t, repo, "references/guide.md"); got != "theirs" {
					t.Fatalf("the file was deleted although it changed: %q", got)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, call, confirm := guardTestRouter(t)
			isErr, prop := call("builder_propose", `{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":`+tc.changes+`}`)
			if isErr {
				t.Fatalf("propose failed: %+v", prop)
			}
			csID := prop["changeset_id"].(string)
			if tc.confirm {
				confirm(csID)
			}
			// Someone else saves the same file after the proposal, at the moment of the write.
			repo.beforeWrite = func() { repo.seedFile(guidText(20), "references/guide.md", []byte("theirs")) }
			isErr, applied := call("builder_apply", `{"changeset_id":"`+csID+`"}`)
			if !isErr || applied["status"] != "conflict" {
				t.Fatalf("apply must answer with the conflict: isErr=%v %+v", isErr, applied)
			}
			tc.check(t, repo)
		})
	}
}

func TestSkillFileApplyChecksTheManifestOfThePreviousStep(t *testing.T) {
	repo, call, _ := guardTestRouter(t)
	isErr, prop := call("builder_propose", `{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":{"rename_files":[{"from":"references/guide.md","to":"references/guide-v2.md"}],"files":[{"path":"references/new.md","content":"new"},{"path":"references/more.md","content":"more"}]}}`)
	if isErr {
		t.Fatalf("propose failed: %+v", prop)
	}
	// A save lands between the rename and the second write.
	repo.beforeWriteSkip = 2
	repo.beforeWrite = func() { repo.seedFile(guidText(20), "references/theirs.md", []byte("theirs")) }
	isErr, applied := call("builder_apply", `{"changeset_id":"`+prop["changeset_id"].(string)+`"}`)
	if !isErr || applied["status"] != "partial_failure" {
		t.Fatalf("expected a partial failure: isErr=%v %+v", isErr, applied)
	}
	if applied["failed_file"] != "references/more.md" {
		t.Fatalf("the step after the other save must be the one refused: %+v", applied)
	}
	remaining, _ := applied["remaining"].(map[string]any)
	files, _ := remaining["files"].([]any)
	if len(files) != 1 || files[0] != "references/more.md" {
		t.Fatalf("remaining files must name what is left: %+v", applied["remaining"])
	}
	if hint, _ := applied["next_step"].(string); hint == "" {
		t.Fatalf("the answer must say how to continue: %+v", applied)
	}
	if got := guardTestFileContent(t, repo, "references/more.md"); !strings.HasPrefix(got, "<") {
		t.Fatalf("refused file must not exist: %q", got)
	}
	if got := guardTestFileContent(t, repo, "references/new.md"); got != "new" {
		t.Fatalf("the step before the other save must stay applied: %q", got)
	}
}

func TestSkillProposalShowsAnUpsertThatReplacesAFile(t *testing.T) {
	_, call, _ := guardTestRouter(t)
	isErr, prop := call("builder_propose", `{"entity_type":"skill","op":"update","entity_id":"00000000-0000-0000-0000-000000000010","changes":{"files":[{"path":"references/guide.md","content":"changed"},{"path":"references/other.md","content":"other"},{"path":"references/fresh.md","content":"fresh"}]}}`)
	if isErr {
		t.Fatalf("propose failed: %+v", prop)
	}
	if prop["destructive"] != false {
		t.Fatalf("an upsert must not need a confirmation: %+v", prop)
	}
	byPath := map[string]map[string]any{}
	for _, d := range prop["diff"].([]any) {
		item := d.(map[string]any)
		if item["field"] != "file_upserts" {
			continue
		}
		for _, f := range item["after"].([]any) {
			m := f.(map[string]any)
			byPath[m["path"].(string)] = m
		}
	}
	guide := byPath["references/guide.md"]
	if guide["replaces_existing"] != true || guide["old_sha256"] == nil || guide["old_size_bytes"] != float64(2) || guide["size_bytes"] != float64(7) {
		t.Fatalf("replaced file must show old and new size and digest: %+v", guide)
	}
	for _, p := range []string{"references/other.md", "references/fresh.md"} {
		if _, marked := byPath[p]["replaces_existing"]; marked {
			t.Fatalf("%s is not replaced with other content: %+v", p, byPath[p])
		}
	}
}

func TestSkillCreatePartialFailureSaysWhatIsLeft(t *testing.T) {
	repo, call, _ := guardTestRouter(t)
	repo.putFailOn = "scripts/b.py"
	isErr, prop := call("builder_propose", `{"entity_type":"skill","op":"create","changes":{"name":"half","description":"d","instructions":"i","files":[{"path":"references/a.md","content":"a"},{"path":"scripts/b.py","content":"print(1)\n"},{"path":"references/c.md","content":"c"}]}}`)
	if isErr {
		t.Fatalf("propose failed: %+v", prop)
	}
	isErr, applied := call("builder_apply", `{"changeset_id":"`+prop["changeset_id"].(string)+`"}`)
	if !isErr || applied["status"] != "partial_failure" {
		t.Fatalf("expected a partial failure: isErr=%v %+v", isErr, applied)
	}
	remaining, _ := applied["remaining"].(map[string]any)
	files, _ := remaining["files"].([]any)
	if len(files) != 2 || files[0] != "scripts/b.py" || files[1] != "references/c.md" {
		t.Fatalf("remaining must list the failed file and the ones after it: %+v", applied["remaining"])
	}
	if hint, _ := applied["next_step"].(string); !strings.Contains(hint, "propose an update") {
		t.Fatalf("the answer must say how to continue: %+v", applied)
	}
}

func TestDirectSkillFileToolsIgnoreTheApplyOnlyPrecondition(t *testing.T) {
	repo := newMemSkillsRepo()
	repo.seedSkill(guidText(10), guidText(20), "direct", "d", "i", "draft")
	repo.seedFile(guidText(20), "references/guide.md", []byte("v1"))
	perms := &rolePermissionResolver{permsByUser: map[string][]string{
		"00000000-0000-0000-0000-000000000041": {"models.applications.skills.details", "models.applications.skills.update"},
	}}
	r := newSkillTestRouter(t, repo, NewMemoryBuilderChangesetStore(), perms, "00000000-0000-0000-0000-000000000041", nil)
	put := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"put_elitea_core_skill_file","arguments":{"skill_id":"00000000-0000-0000-0000-000000000010","path":"references/guide.md","content":"direct","expected_manifest_sha256":"not-the-manifest"}}}`
	if res := resultOf(t, post(t, r, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/skills", put)); res["isError"] == true {
		t.Fatalf("a direct call must not be refused by an apply-only argument: %+v", res)
	}
	if got := guardTestFileContent(t, repo, "references/guide.md"); got != "direct" {
		t.Fatalf("direct write did not land: %q", got)
	}
}
