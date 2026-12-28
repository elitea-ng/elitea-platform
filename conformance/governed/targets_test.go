//go:build conformance

package governed_test

// The conformance cases of the toolkit target scope (ADR-0044 amendment 2,
// issue #4598). Under the governed profile the scope is `required` whatever the
// stored setting says, so this is the stack leg of the checks that need the
// running Main, the database and the Rust worker's catalogue. Each case builds
// its own toolkit. The names carry the check number of the issue: TGT-01 and
// the rest. EVIDENCE.md says which Go test (on a real PostgreSQL) holds the
// other checks.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const targetsRefusal = "toolkit.allowed_targets_required"

// approveToolkitType makes a toolkit type usable in the fixture project, as
// approveJiraConnector does for jira: the governed profile forces the
// approved_only catalogue mode, so the type needs an approved request.
func (w *world) approveToolkitType(ctx context.Context, t *testing.T, toolkitType string) {
	t.Helper()
	requests := "/api/v2/elitea_core/connector_requests/prompt_lib/" + w.p()
	var approved struct {
		Rows []struct {
			Target string `json:"target"`
		} `json:"rows"`
	}
	w.admin.do(ctx, t, http.MethodGet, requests+"?state=approved", nil, http.StatusOK).JSON(t, &approved)
	for _, row := range approved.Rows {
		if row.Target == toolkitType {
			return
		}
	}
	request := w.admin.do(ctx, t, http.MethodPost, requests, map[string]any{
		"target_kind": "toolkit_type", "target": toolkitType,
		"justification": "target scope conformance", "submit": true,
	}, http.StatusCreated).Object(t)
	w.approver.do(ctx, t, http.MethodPost,
		"/api/v2/console/connector_requests/"+idOf(t, request, "id")+"/approve", nil, http.StatusOK)
}

// githubSettings is the body of a GitHub toolkit that can write.
func (w *world) githubSettings(ctx context.Context, t *testing.T, label string, targets []string) map[string]any {
	t.Helper()
	secret := "tgt_" + strings.ReplaceAll(label, "-", "_") + "_" + shortID()
	w.admin.do(ctx, t, http.MethodPost, "/api/v2/secrets/secrets/default/"+w.p(),
		map[string]any{"name": secret, "value": "ghp_" + shortID()}, http.StatusCreated, http.StatusOK)
	title := "tgt-" + label + "-" + shortID()
	w.admin.do(ctx, t, http.MethodPost, "/api/v2/configurations/configurations/"+w.p(), map[string]any{
		"type": "github", "elitea_title": title, "label": title, "shared": false,
		"data": map[string]any{"base_url": "https://github.governed.test", "access_token": "{{secret." + secret + "}}"},
	}, http.StatusCreated, http.StatusOK)
	settings := map[string]any{
		"github_configuration": map[string]any{"elitea_title": title, "private": false},
		"repository":           "acme/service",
		"selected_tools":       []string{"create_issue", "update_issue"},
	}
	if targets != nil {
		settings["allowed_targets"] = targets
	}
	return map[string]any{"name": title, "type": "github", "description": "target scope conformance", "settings": settings}
}

func (w *world) saveGithub(ctx context.Context, t *testing.T, body map[string]any) response {
	t.Helper()
	return w.admin.raw(ctx, t, http.MethodPost, "/api/v2/elitea_core/tools/prompt_lib/"+w.p(), body, nil)
}

func mustRefuseForTargets(t *testing.T, r response) {
	t.Helper()
	if r.Status != http.StatusBadRequest || !bytes.Contains(r.Body, []byte(targetsRefusal)) {
		t.Fatalf("want 400 %s, got %s", targetsRefusal, r)
	}
}

// TestGovernedTargets is TGT-01 to TGT-06 with the governance flag on.
func TestGovernedTargets(t *testing.T) {
	ctx := testContext(t, 15*time.Minute)
	w := newWorld(ctx, t, phaseOn)
	w.approveToolkitType(ctx, t, "github")

	t.Run("TGT-01/no_list_is_refused", func(t *testing.T) {
		// Check 1: a toolkit that can write, with no list, is not saved.
		for name, targets := range map[string][]string{"absent": nil, "empty": {}} {
			body := w.githubSettings(ctx, t, "none-"+name, targets)
			mustRefuseForTargets(t, w.saveGithub(ctx, t, body))
		}
	})

	t.Run("TGT-02/a_one_repository_list_saves_and_another_target_is_not_on_it", func(t *testing.T) {
		// Check 2, the save side: the default must be on the list.
		off := w.githubSettings(ctx, t, "off-list", []string{"acme/other"})
		if r := w.saveGithub(ctx, t, off); r.Status < 400 || r.Status >= 500 {
			t.Fatalf("a default that is not on the list was not refused as a client error: %s", r)
		}
		ok := w.githubSettings(ctx, t, "one-repo", []string{"acme/service"})
		created := w.admin.do(ctx, t, http.MethodPost, "/api/v2/elitea_core/tools/prompt_lib/"+w.p(), ok,
			http.StatusCreated).Object(t)
		id := idOf(t, created, "id")
		// The list is stored as written and read back.
		got := w.admin.do(ctx, t, http.MethodGet, fmt.Sprintf("/api/v2/elitea_core/tool/prompt_lib/%s/%s", w.p(), id),
			nil, http.StatusOK).Object(t)
		if raw := messageRaw(got); !strings.Contains(raw, "acme/service") || !strings.Contains(raw, "allowed_targets") {
			t.Fatalf("the saved toolkit does not hold its list: %s", raw)
		}
		// Clearing the list of a saved toolkit is refused on the next save.
		clear := map[string]any{"settings": ok["settings"]}
		clear["settings"].(map[string]any)["allowed_targets"] = []string{}
		r := w.admin.raw(ctx, t, http.MethodPatch,
			fmt.Sprintf("/api/v2/elitea_core/tool/prompt_lib/%s/%s", w.p(), id), clear, nil)
		mustRefuseForTargets(t, r)
	})

	t.Run("TGT-06/the_governed_profile_requires_a_list_whatever_the_setting_says", func(t *testing.T) {
		// Check 6: nobody set the setting, so the stored value is the default
		// `open`; the connector catalogue answer shows the effective scope.
		catalogue := w.admin.do(ctx, t, http.MethodGet, "/api/v2/elitea_core/connector_catalogue/prompt_lib/"+w.p(),
			nil, http.StatusOK).Object(t)
		if catalogue["toolkit_target_scope"] != "required" || catalogue["governed"] != true {
			t.Fatalf("the catalogue does not say the governed profile requires a list: %v", catalogue)
		}
		// The report route says the same, with the stored value beside it. The
		// fixture admin's token holds the scope `agents.governance.manage`, the one the setting needs.
		report := w.admin.do(ctx, t, http.MethodGet, "/api/v2/console/toolkit_target_report", nil, http.StatusOK).Object(t)
		if report["stored_scope"] != "open" || report["effective_scope"] != "required" || report["governed_profile"] != true {
			t.Fatalf("the report does not say the governed profile requires a list: %v", report)
		}
		// A toolkit saved with no list is refused although nobody set the scope.
		mustRefuseForTargets(t, w.saveGithub(ctx, t, w.githubSettings(ctx, t, "stored-open", nil)))
	})
}
