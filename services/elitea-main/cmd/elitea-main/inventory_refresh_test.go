package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The refresh poller classifies a failed run by two sentences of the Rust
// engine. If the engine changes either, the poller would call a busy graph a
// failure or a size refusal a retry: this fails first.
func TestRefreshClassifiesRunsByTheEnginesOwnSentences(t *testing.T) {
	for path, phrase := range map[string]string{
		"../../../elitea-inventory-engine/src/ingest/mod.rs":      engineBusyText,
		"../../../elitea-inventory-engine/src/ingest/estimate.rs": engineConfirmText,
	} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.Contains(string(source), phrase) {
			t.Errorf("%s no longer says %q: the refresh poller classifies runs by it", path, phrase)
		}
	}
}

type recordedAudit struct{ events []audit.Event }

func (r *recordedAudit) Record(_ context.Context, event audit.Event) {
	r.events = append(r.events, event)
}

func refreshSource() refreshapp.Source {
	return refreshapp.Source{Key: refreshapp.Key{ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(40), SourceID: objectids.ToolkitIDFromTestNumber(41)}, Enabled: true, ActorUserID: objectids.UserIDFromTestNumber(9),
		ScopeHash: "scope-1", Fingerprint: "print-1", Settings: map[string]any{"llm_model": "m"}}
}

func TestRefreshInventoryCallsTheFacadeAsTheConfirmingPersonAndNeverConfirms(t *testing.T) {
	var seen []string
	var bodies []map[string]any
	var persons []string
	root := &inventoryRefreshRoot{}
	root.Set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		person, _ := auth.InProcessPrincipal(r.Context())
		persons = append(persons, person.UserID)
		if held, ok := refreshapp.ConfirmationFrom(r.Context()); !ok || held.SourceID != objectids.ToolkitIDFromTestNumber(41) || held.ScopeHash != "scope-1" || held.Fingerprint != "print-1" {
			t.Errorf("the request does not carry what the person confirmed: %+v %v", held, ok)
		}
		seen = append(seen, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			bodies = append(bodies, body)
			_, _ = w.Write([]byte(`{"invocation_id":"inv-1","status":"Started"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"Completed","result":"[{\"object_type\":\"message\",\"data\":\"ok\"}]"}`))
	}))
	events := &recordedAudit{}
	caller := &refreshInventory{root: root, audit: events, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	id, err := caller.Admit(t.Context(), refreshSource())
	if err != nil || id != "inv-1" {
		t.Fatalf("admit = %q %v", id, err)
	}
	if seen[0] != "POST /api/v2/inventory/tools/00000000-0000-0000-0000-000000000007/inventory/run_ingestion/invoke" {
		t.Fatalf("path = %q", seen[0])
	}
	params := bodies[0]["parameters"].(map[string]any)
	if _, forced := params["confirm"]; forced || params["full_rebuild"] != nil || params["toolkit_id"] != objectids.ToolkitIDFromTestNumber(41).String() {
		t.Fatalf("parameters = %v: an automatic run must be incremental, for the one source, and never confirmed", params)
	}
	if bodies[0]["configuration"].(map[string]any)["application_id"] != objectids.ToolkitIDFromTestNumber(40).String() {
		t.Fatalf("configuration = %v", bodies[0]["configuration"])
	}
	if len(events.events) != 1 || events.events[0].Action != "inventory.refresh.admitted" ||
		events.events[0].UserGUID == nil || *events.events[0].UserGUID != objectids.UserIDFromTestNumber(9) {
		t.Fatalf("the admission is audited as the person: %+v", events.events)
	}
	run, err := caller.Poll(t.Context(), refreshSource(), id)
	if err != nil || !run.Terminal || !run.OK {
		t.Fatalf("poll = %+v %v", run, err)
	}
	for _, person := range persons {
		if person != "00000000-0000-0000-0000-000000000009" {
			t.Fatalf("a call ran as %q, want the person who switched it on, 9", person)
		}
	}
}

func TestRefreshInventoryMapsRefusalsToTheRegisteredReasons(t *testing.T) {
	answer := func(status int, body string) *refreshInventory {
		root := &inventoryRefreshRoot{}
		root.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		return &refreshInventory{root: root, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"person no longer has the permission", 403, `{"message":"forbidden"}`, refreshapp.ErrActorLostAccess},
		{"person is inactive", 401, `{}`, refreshapp.ErrActorLostAccess},
		{"source not one of the toolkit's", 403, `That toolkit is not one of this Inventory toolkit's configured sources.`, refreshapp.ErrCredentialUnavailable},
		{"host not allowed", 403, `This deployment may not clone from that repository host.`, refreshapp.ErrCredentialUnavailable},
		{"source toolkit changed after the poll", 409, `The source toolkit changed after automatic refresh was confirmed.`, refreshapp.ErrSourceChanged},
		{"source entry changed after the poll", 409, `The source's settings changed after automatic refresh was confirmed.`, refreshapp.ErrNotConfirmed},
		{"server error", 502, `x`, refreshapp.ErrUnavailable},
	} {
		if _, err := answer(tc.status, tc.body).Admit(t.Context(), refreshSource()); !errors.Is(err, tc.want) {
			t.Errorf("%s: admit err = %v, want %v", tc.name, err, tc.want)
		}
		if _, err := answer(tc.status, tc.body).Status(t.Context(), refreshSource()); !errors.Is(err, tc.want) {
			t.Errorf("%s: status err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, err := (&refreshInventory{root: &inventoryRefreshRoot{}}).Admit(t.Context(), refreshSource()); !errors.Is(err, refreshapp.ErrUnavailable) {
		t.Errorf("before the router exists: %v", err)
	}
}

func TestRefreshPollClassifiesBusyAndSizeRefusals(t *testing.T) {
	poll := func(result string) refreshapp.Run {
		root := &inventoryRefreshRoot{}
		root.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			encoded, _ := json.Marshal(map[string]any{"status": "Error", "result": result})
			_, _ = w.Write(encoded)
		}))
		run, err := (&refreshInventory{root: root}).Poll(t.Context(), refreshSource(), "inv-1")
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	busy := `[{"object_type":"message","data":"Run_ingestion failed: another ingestion of this Inventory toolkit is running; wait for it to finish"}]`
	big := `[{"object_type":"message","data":"The ingestion of source 41 was not started: ... call run_ingestion again with confirm=true to run it."}]`
	if run := poll(busy); !run.Busy || run.NeedsConfirmation || !run.Terminal || run.OK {
		t.Errorf("busy = %+v", run)
	}
	if run := poll(big); run.Busy || !run.NeedsConfirmation {
		t.Errorf("size refusal = %+v", run)
	}
	if run := poll("boom"); run.Busy || run.NeedsConfirmation || !run.Terminal || run.OK {
		t.Errorf("other failure = %+v", run)
	}
}

func TestIndexStatusReadsTheCommitOfTheSourceAndNotOfAnother(t *testing.T) {
	document := `{"sources":[
	  {"toolkit_id":"00000000-0000-0000-0000-000000000041","running":false,"commit_sha":"0123456789abcdef0123456789abcdef01234567"},
	  {"toolkit_id":"00000000-0000-0000-0000-000000000042","running":true,"commit_sha":null}]}`
	got, err := indexStatusOf(document, objectids.ToolkitIDFromTestNumber(41))
	if err != nil || got.Commit != "0123456789abcdef0123456789abcdef01234567" || got.Running {
		t.Fatalf("source 41 = %+v %v", got, err)
	}
	if got, _ := indexStatusOf(document, objectids.ToolkitIDFromTestNumber(42)); !got.Running || got.Commit != "" {
		t.Fatalf("source 42 = %+v", got)
	}
	if got, err := indexStatusOf(document, objectids.ToolkitIDFromTestNumber(43)); err != nil || got.Commit != "" || got.Running {
		t.Fatalf("a source never ingested = %+v %v", got, err)
	}
	if _, err := indexStatusOf("not json", objectids.ToolkitIDFromTestNumber(41)); !errors.Is(err, refreshapp.ErrUnavailable) {
		t.Fatalf("garbage = %v", err)
	}
}
