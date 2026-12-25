package inventory_test

// The automatic refresh runs under what a person confirmed (issue 4213). The
// poller reads the rows, compares them with the confirmation, calls GitHub for
// up to 20 seconds and only then invokes the facade, which reads the rows
// again. These tests change a row between the poll and the invoke and count
// the vault's opens: a changed row must be refused before ANY credential is
// decrypted and before a callback token is minted.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

// confirmationOf is what the poller holds after it read the rows once.
func confirmationOf(fk *fakeToolkits, sourceID objectids.ToolkitID) refreshapp.Confirmation {
	owner := material.ObjectOf(fk.rows[inventoryRow].Settings)
	source := fk.rows[sourceID]
	return refreshapp.Confirmation{
		SourceID:    sourceID,
		ScopeHash:   refreshapp.ScopeHash(owner, sourceID),
		Fingerprint: refreshapp.Fingerprint(source.Type, material.ObjectOf(source.Settings)),
	}
}

// refreshInvoke drives the composed route in-process, as the poller does:
// the confirmation is on the request context, never in a header or the body.
func refreshInvoke(
	t *testing.T, fk *fakeToolkits, settings *countingSettings, minter *recordingMinter,
	confirmation *refreshapp.Confirmation, sourceID objectids.ToolkitID,
) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	bodies, cfg := provider(t, http.StatusOK)
	built, err := inventory.NewSources(fk, settings, minter, &recordingGrants{}, config())
	if err != nil {
		t.Fatal(err)
	}
	route, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission), built, nil,
		slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost,
		"/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/inventory/run_ingestion/invoke", strings.NewReader(invokeBody(sourceID, "")))
	request.Header.Set("Content-Type", "application/json")
	if confirmation != nil {
		request = request.WithContext(refreshapp.WithConfirmation(request.Context(), *confirmation))
	}
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	response := httptest.NewRecorder()
	route.ServeHTTP(response, request)
	return response, *bodies
}

func TestAnUnchangedConfirmedSourceRunsOnlyThatSource(t *testing.T) {
	fk := toolkits()
	confirmation := confirmationOf(fk, githubRow)
	settings, minter := &countingSettings{}, &recordingMinter{}
	response, bodies := refreshInvoke(t, fk, settings, minter, &confirmation, githubRow)
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	if len(bodies) != 1 {
		t.Fatalf("want one provider call, got %d", len(bodies))
	}
	// Point 2: the run names the one source it was admitted for, and the
	// engine receives that source alone: no list of the toolkit's other
	// sources, expanded or not.
	var sent struct {
		Configuration struct {
			Parameters map[string]any `json:"parameters"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &sent); err != nil {
		t.Fatal(err)
	}
	source, _ := sent.Configuration.Parameters["source"].(map[string]any)
	if source["toolkit_id"] != githubRow.String() {
		t.Fatalf("the run carries source %v, want only %s", source["toolkit_id"], githubRow)
	}
	if _, listed := sent.Configuration.Parameters[material.ExpandedSourcesField]; listed {
		t.Fatal("the run carries a list of expanded sources")
	}
	if _, decrypts := settings.counts(); decrypts != 1 {
		t.Fatalf("exactly one credential is decrypted, got %d", decrypts)
	}
	for _, other := range []string{"gitlab", "ado", "102", "103"} {
		if strings.Contains(bodies[0], other+"_decrypted") || strings.Contains(bodies[0], `"toolkit_id":`+other) {
			t.Fatalf("another source reached the run: %s", other)
		}
	}
}

func TestARowChangedAfterThePollIsRefusedBeforeAnyCredentialIsRead(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(*fakeToolkits)
		message string
	}{
		"the source's entry (the branch)": {
			change: func(fk *fakeToolkits) {
				row := fk.rows[inventoryRow]
				row.Settings = decode(`{"bucket":"kg","sources": ["00000000-0000-0000-0000-000000000101", "00000000-0000-0000-0000-000000000102", "00000000-0000-0000-0000-000000000103"],
					"source_configs": {"00000000-0000-0000-0000-000000000101":{"file_patterns":"**/*.go","branch":"attacker"}}}`)
				fk.rows[inventoryRow] = row
			},
			message: "settings changed after automatic refresh was confirmed",
		},
		"the patterns of the entry": {
			change: func(fk *fakeToolkits) {
				row := fk.rows[inventoryRow]
				row.Settings = decode(`{"bucket":"kg","sources": ["00000000-0000-0000-0000-000000000101", "00000000-0000-0000-0000-000000000102", "00000000-0000-0000-0000-000000000103"],
					"source_configs": {"00000000-0000-0000-0000-000000000101":{"file_patterns":"**/*","branch":"develop"}}}`)
				fk.rows[inventoryRow] = row
			},
			message: "settings changed after automatic refresh was confirmed",
		},
		"the repository of the source toolkit": {
			change: func(fk *fakeToolkits) {
				row := fk.rows[githubRow]
				row.Settings = decode(`{"github_configuration":{"elitea_title":"gh","private":false},
					"repository":"acme/other","active_branch":"main","base_branch":"main",
					"__host":"https://api.github.com"}`)
				fk.rows[githubRow] = row
			},
			message: "toolkit changed after automatic refresh was confirmed",
		},
		"the credential reference of the source toolkit": {
			change: func(fk *fakeToolkits) {
				row := fk.rows[githubRow]
				row.Settings = decode(`{"github_configuration":{"elitea_title":"another","private":true},
					"repository":"acme/widgets","active_branch":"main","base_branch":"main",
					"__host":"https://api.github.com"}`)
				fk.rows[githubRow] = row
			},
			message: "toolkit changed after automatic refresh was confirmed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			fk := toolkits()
			confirmation := confirmationOf(fk, githubRow) // the poll read the rows here
			tc.change(fk)                                 // an editor saves; then the invoke
			settings, minter := &countingSettings{}, &recordingMinter{}
			response, bodies := refreshInvoke(t, fk, settings, minter, &confirmation, githubRow)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), tc.message) {
				t.Fatalf("want 409 %q, got %d %s", tc.message, response.Code, response.Body.String())
			}
			if sealed, decrypts := settings.counts(); sealed != 0 || decrypts != 0 {
				t.Fatalf("THE ORDER IS BROKEN: the resolver ran (%d sealed, %d claim) for a changed row", sealed, decrypts)
			}
			if minted, _ := minter.snapshot(); len(minted) != 0 {
				t.Fatalf("a callback token was minted for a refused run: %v", minted)
			}
			if len(bodies) != 0 {
				t.Fatal("a run reached the engine")
			}
		})
	}
}

func TestAConfirmationForOneSourceDoesNotRunAnother(t *testing.T) {
	fk := toolkits()
	confirmation := confirmationOf(fk, githubRow)
	settings, minter := &countingSettings{}, &recordingMinter{}
	response, bodies := refreshInvoke(t, fk, settings, minter, &confirmation, adoRow)
	if response.Code != http.StatusConflict || len(bodies) != 0 {
		t.Fatalf("want 409 and no run, got %d (%d runs)", response.Code, len(bodies))
	}
	if sealed, decrypts := settings.counts(); sealed != 0 || decrypts != 0 {
		t.Fatalf("a credential of another source was read (%d sealed, %d claim)", sealed, decrypts)
	}
}

func TestARunAPersonStartsIsNotHeldToTheConfirmation(t *testing.T) {
	fk := toolkits()
	settings := &countingSettings{}
	response, bodies := refreshInvoke(t, fk, settings, &recordingMinter{}, nil, githubRow)
	if response.Code != http.StatusOK || len(bodies) != 1 {
		t.Fatalf("a person's own run: %d %s", response.Code, response.Body.String())
	}
}

func TestAConfirmationCannotComeFromTheRequest(t *testing.T) {
	// A header or a body field is not a confirmation: the context value has an
	// unexported key. A request that tries to carry one is an ordinary run
	// and cannot loosen or tighten anything.
	if _, ok := refreshapp.ConfirmationFrom(context.Background()); ok {
		t.Fatal("a bare context holds a confirmation")
	}
}
