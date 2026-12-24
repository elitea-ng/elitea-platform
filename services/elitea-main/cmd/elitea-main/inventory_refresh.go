package main

// The Inventory auto-refresh poller (issue 4213; setting 4214; epic 4209):
// the inventory.refresh.poll.v1 job on elitea-main's platform scheduler.
//
// The composition is the part that decides WHOSE access a refresh uses, so it
// is read first by a reviewer:
//
//   - the person is the one who switched the source on, as the server
//     recorded it when the Inventory toolkit was saved (inventory_refresh_grants);
//     never the toolkit's author and never a field of the settings, which a
//     client writes;
//   - what that person confirmed (the source's entry and where its toolkit
//     reads from) is carried on the context of every in-process request, and
//     the facade compares it with the exact rows it expands, before it
//     decrypts a credential: a change between the poll and the run refuses it;
//   - every call the poller makes to Inventory goes through the facade's own
//     route, in this process, as that person (auth.ContextWithInProcessPrincipal):
//     the Auth middleware asks whether the person is active, and the route's
//     own gates (project membership, the invoke permission) and source
//     expansion run exactly as for a run the person starts from the UI,
//     at every run;
//   - the GitHub credential of the source toolkit is resolved for that person
//     with the same settings resolver and the same visibility rule the CI
//     poller uses, at every poll.
//
// A person who lost access gets a registered refusal the sources page shows
// (inventory.refresh_actor_lost_access); nothing is run with any other
// identity. The in-process request skips the Audit middleware by design, so
// the admission writes its own audit row.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

// The facade's own paths (internal/api/v2/inventory), under /api/v2.
const (
	refreshInvokePath     = "/api/v2/inventory/tools/%d/%s/%s/invoke"
	refreshInvocationPath = "/api/v2/inventory/invocations/%d/%s/%s/%s"
	// The two toolkit families the descriptor advertises. get_index_status
	// is a tool of the read family only; run_ingestion belongs to the owning
	// toolkit's. Both are called with the Inventory toolkit as application_id,
	// as the web's Ask and sources screens do.
	refreshOwnerFamily  = "inventory"
	refreshSearchFamily = "inventory_search"
	// refreshReadBudget bounds one read of the graph's index status.
	refreshReadBudget = 12 * time.Second
	refreshReadPoll   = 250 * time.Millisecond
	// refreshMaxBody bounds an answer the poller reads.
	refreshMaxBody = 4 << 20
)

// The texts of the engine that the poller classifies a failed run by. They
// are pinned to the engine's source by inventory_refresh_test.go.
const (
	engineBusyText    = "another ingestion of this Inventory toolkit is running"
	engineConfirmText = "confirm=true"
)

// inventoryRefreshRoot is the finished router, set once it exists (the poller
// is composed before the router is built).
type inventoryRefreshRoot struct{ handler atomic.Pointer[http.Handler] }

func (r *inventoryRefreshRoot) Set(handler http.Handler) { r.handler.Store(&handler) }

func (r *inventoryRefreshRoot) get() http.Handler {
	if loaded := r.handler.Load(); loaded != nil {
		return *loaded
	}
	return nil
}

// inventoryRefreshDeps is what the composition takes.
type inventoryRefreshDeps struct {
	Pool       *pgxpool.Pool
	Toolkits   *dbrepos.CurrentToolkitsRepository
	Settings   *configurations.CurrentToolkitSettingsResolver
	Root       *inventoryRefreshRoot
	Expander   material.Expander
	Allowlist  string
	Audit      audit.Recorder
	InstanceID string
	Logger     *slog.Logger
}

// startInventoryRefreshRunner registers the job and starts its runner. It is
// registered even though every source defaults to off, so an operator can
// pause it from the Schedules page and its pass count is visible there.
func startInventoryRefreshRunner(ctx context.Context, deps inventoryRefreshDeps) error {
	if deps.Pool == nil || deps.Toolkits == nil || deps.Settings == nil || deps.Root == nil {
		return nil
	}
	allowed, err := egress.ParseExternalConditionAllowlist(deps.Allowlist)
	if err != nil {
		return fmt.Errorf("parse the refresh egress allowlist: %w", err)
	}
	client, err := githubci.NewClient(allowed)
	if err != nil {
		return err
	}
	store, err := dbrepos.NewInventoryRefreshRepository(deps.Pool)
	if err != nil {
		return err
	}
	service, err := refreshapp.NewService(refreshapp.Config{
		Catalog: store, Store: store,
		Toolkits:  refreshToolkits{reader: deps.Toolkits, settings: deps.Settings, expander: deps.Expander},
		GitHub:    refreshGitHub{client: client},
		Inventory: &refreshInventory{root: deps.Root, audit: deps.Audit, logger: deps.Logger},
		Metrics:   refreshapp.NewMetrics(nil), Logger: deps.Logger,
	})
	if err != nil {
		return err
	}
	job, err := refreshapp.NewJob(service)
	if err != nil {
		return err
	}
	cadence, err := schedulingapp.ParseCron(refreshapp.JobCadence)
	if err != nil {
		return fmt.Errorf("parse the refresh cadence: %w", err)
	}
	runnerConfig := schedulingapp.Config{
		InstanceID: pipelineScheduleInstanceID(deps.InstanceID), LeaseDuration: 2 * time.Minute,
		MaxParallel: 1, PageSize: 1, MaxPagesPerTick: 2,
	}
	registry, err := schedulingapp.NewRegistry(runnerConfig.LeaseDuration, schedulingapp.Job{
		ID: refreshapp.JobID, Revision: refreshapp.JobRevision, Mode: schedulingapp.ModeDurableAdmission,
		Schedule: cadence, Timeout: refreshapp.JobTimeout, Handler: job,
		Description: refreshapp.JobDescription, Cadence: refreshapp.JobCadence, MinInterval: time.Minute,
	})
	if err != nil {
		return fmt.Errorf("register the refresh job: %w", err)
	}
	occurrences, err := dbrepos.NewScheduleOccurrenceRepository(deps.Pool)
	if err != nil {
		return err
	}
	runner, err := schedulingapp.NewRunner(occurrences, registry, runnerConfig, deps.Logger)
	if err != nil {
		return fmt.Errorf("construct the refresh runner: %w", err)
	}
	controls, err := dbrepos.NewPlatformRoutineControls(deps.Pool)
	if err != nil {
		return err
	}
	runner.WithControls(controls)
	go func() {
		if err := runner.Run(ctx); err != nil && ctx.Err() == nil {
			deps.Logger.Error("the inventory refresh runner stopped", "err", err)
		}
	}()
	return nil
}

// refreshGitHub adapts the guarded client to the poller's sessions.
type refreshGitHub struct{ client *githubci.Client }

func (g refreshGitHub) Open(ctx context.Context, projectID objectids.ProjectID, source githubci.Source, repository string) (refreshapp.Session, error) {
	session, err := g.client.Open(ctx, projectID, source, repository)
	if err != nil {
		return nil, err
	}
	return session, nil
}

// refreshToolkitReader and refreshSettings are what refreshToolkits uses of the
// toolkit repository and the settings resolver, so a test can count the opens
// of the vault.
type refreshToolkitReader interface {
	GetMCPVisible(ctx context.Context, project objectids.ProjectID, user int32, toolkit objectids.ToolkitID) (dbrepos.CurrentToolkit, error)
}

type refreshSettings interface {
	Resolve(ctx context.Context, request configurations.CurrentToolkitSettingsRequest) (map[string]any, error)
}

// refreshToolkits resolves a source toolkit and its credential for the
// person, as the CI poller's waits do: visible to the person (the folder
// restriction), settings expanded in reference then claim mode.
type refreshToolkits struct {
	reader   refreshToolkitReader
	settings refreshSettings
	// expander is the Inventory facade's own: its fail-closed git allowlist
	// (ELITEA_INVENTORY_GIT_ALLOWLIST; empty refuses everything) and its
	// source types. It is asked FIRST, before the credential is decrypted,
	// with the code the facade uses, so the poller reaches no host a run from
	// the page could not.
	expander material.Expander
}

func (t refreshToolkits) Toolkit(ctx context.Context, key refreshapp.Key, actorUserID int64, fingerprint string) (refreshapp.SourceToolkit, error) {
	const max = 1<<31 - 1
	if !key.ProjectID.Valid() || key.ProjectID.Int64() > max || !key.SourceID.Valid() || key.SourceID.Int64() > max || actorUserID <= 0 || actorUserID > max {
		return refreshapp.SourceToolkit{}, refreshapp.ErrToolkitNotFound
	}
	project, actor := int32(key.ProjectID), int32(actorUserID)
	row, err := t.reader.GetMCPVisible(ctx, key.ProjectID, actor, key.SourceID)
	switch {
	case errors.Is(err, dbrepos.ErrCurrentToolkitNotFound), errors.Is(err, dbrepos.ErrInvalidCurrentToolkitRequest):
		return refreshapp.SourceToolkit{}, refreshapp.ErrToolkitNotFound
	case err != nil:
		return refreshapp.SourceToolkit{}, err
	}
	out := refreshapp.SourceToolkit{Type: strings.ToLower(row.Type)}
	settings := material.ObjectOf(row.Settings)
	// Where the toolkit reads from is what the person confirmed: a toolkit that
	// reads from somewhere else stops here, before any credential is read.
	if refreshapp.Fingerprint(row.Type, settings) != fingerprint {
		return refreshapp.SourceToolkit{}, refreshapp.ErrSourceChanged
	}
	if out.Type != "github" {
		return out, nil
	}
	// The deployment's own allowlist and source types, before the vault.
	if err := t.expander.Admit(ctx, project, actor, int32(key.SourceID), row); err != nil {
		switch {
		case errors.Is(err, material.ErrEgressRefused), errors.Is(err, material.ErrSourceRefused):
			return refreshapp.SourceToolkit{}, refreshapp.ErrHostNotAllowed
		default:
			return refreshapp.SourceToolkit{}, classifyRefreshResolve(err)
		}
	}
	references, err := t.settings.Resolve(ctx, configurations.CurrentToolkitSettingsRequest{ToolkitType: row.Type,
		Settings: settings, ProjectID: objectids.ProjectIDFromInt64(int64(project)), UserID: actor, Mode: configurations.CurrentToolkitSettingsReferenceMode})
	if err != nil {
		return refreshapp.SourceToolkit{}, classifyRefreshResolve(err)
	}
	resolved, err := t.settings.Resolve(ctx, configurations.CurrentToolkitSettingsRequest{ToolkitType: row.Type,
		Settings: references, ProjectID: objectids.ProjectIDFromInt64(int64(project)), UserID: actor, Mode: configurations.CurrentToolkitSettingsClaimMode})
	if err != nil {
		return refreshapp.SourceToolkit{}, classifyRefreshResolve(err)
	}
	out.Source, err = githubci.SourceFromSettings(resolved)
	if err != nil {
		return refreshapp.SourceToolkit{}, err
	}
	// The branches the engine reads when nothing narrower names one.
	out.ActiveBranch, out.BaseBranch = material.Text(resolved["active_branch"]), material.Text(resolved["base_branch"])
	return out, nil
}

func firstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// classifyRefreshResolve separates "the person may not use this credential"
// (a registered refusal) from a blip (tried again).
func classifyRefreshResolve(err error) error {
	var invalid *configurations.CurrentToolkitSettingsValidationError
	switch {
	case errors.Is(err, configurations.ErrCurrentExpansionForbidden),
		errors.Is(err, configurations.ErrCurrentExpansionNotFound),
		errors.Is(err, configurations.ErrInvalidCurrentToolkitSettings),
		errors.As(err, &invalid):
		return refreshapp.ErrCredentialUnavailable
	}
	return err
}

// refreshInventory calls the Inventory facade through the router, as the
// person.
type refreshInventory struct {
	root   *inventoryRefreshRoot
	audit  audit.Recorder
	logger *slog.Logger
}

func (c *refreshInventory) person(source refreshapp.Source) auth.User {
	id := strconv.FormatInt(source.ActorUserID, 10)
	return auth.User{ID: id, UserID: id}
}

// do serves one request through the finished router.
func (c *refreshInventory) do(ctx context.Context, source refreshapp.Source, method, path string, body any) (int, []byte, error) {
	root := c.root.get()
	if root == nil {
		return 0, nil, refreshapp.ErrUnavailable
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	// The context of the pass holds no route context, but a router that finds
	// one would serve the request with it.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
	// What the person confirmed travels on the context of this in-process
	// request: no header or body field can carry it, and the facade compares
	// it with the rows it expands, before it decrypts a credential.
	ctx = refreshapp.WithConfirmation(ctx, refreshapp.Confirmation{
		SourceID: source.Key.SourceID, ScopeHash: source.ScopeHash, Fingerprint: source.Fingerprint})
	request, err := http.NewRequestWithContext(auth.ContextWithInProcessPrincipal(ctx, c.person(source)), method, path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.RemoteAddr = "127.0.0.1:0"
	recorder := &refreshRecorder{header: http.Header{}, status: http.StatusOK}
	root.ServeHTTP(recorder, request)
	if recorder.over {
		return recorder.status, nil, refreshapp.ErrUnavailable
	}
	return recorder.status, recorder.body.Bytes(), nil
}

// refreshRecorder keeps an answer up to a bound.
type refreshRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
	over   bool
}

func (r *refreshRecorder) Header() http.Header    { return r.header }
func (r *refreshRecorder) WriteHeader(status int) { r.status = status }
func (r *refreshRecorder) Write(p []byte) (int, error) {
	if r.body.Len()+len(p) > refreshMaxBody {
		r.over = true
		return len(p), nil
	}
	return r.body.Write(p)
}

// refusal maps an answer that is not a success to the poller's errors.
func refusal(status int, body []byte) error {
	text := string(body)
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusForbidden && (strings.Contains(text, "not one of this Inventory toolkit's configured sources") ||
		strings.Contains(text, "may not clone from that repository host")):
		return refreshapp.ErrCredentialUnavailable
	case status == http.StatusConflict && strings.Contains(text, "toolkit changed after automatic refresh was confirmed"):
		return refreshapp.ErrSourceChanged
	case status == http.StatusConflict && strings.Contains(text, "settings changed after automatic refresh was confirmed"):
		return refreshapp.ErrNotConfirmed
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return refreshapp.ErrActorLostAccess
	default:
		return refreshapp.ErrUnavailable
	}
}

func (c *refreshInventory) envelope(source refreshapp.Source, params map[string]any) map[string]any {
	return map[string]any{
		"configuration": map[string]any{"application_id": source.Key.ToolkitID, "parameters": source.Settings},
		"parameters":    params,
	}
}

// invoke starts one tool and answers its invocation id.
func (c *refreshInventory) invoke(ctx context.Context, source refreshapp.Source, family, tool string, params map[string]any) (string, error) {
	status, body, err := c.do(ctx, source, http.MethodPost,
		fmt.Sprintf(refreshInvokePath, source.Key.ProjectID, family, url.PathEscape(tool)), c.envelope(source, params))
	if err != nil {
		return "", err
	}
	if err := refusal(status, body); err != nil {
		return "", err
	}
	var accepted struct {
		InvocationID string `json:"invocation_id"`
	}
	if json.Unmarshal(body, &accepted) != nil || accepted.InvocationID == "" || len(accepted.InvocationID) > 128 {
		return "", refreshapp.ErrUnavailable
	}
	return accepted.InvocationID, nil
}

// pollBody is the invocation's poll.
type pollBody struct {
	Status        string `json:"status"`
	Result        string `json:"result"`
	Message       string `json:"message"`
	ErrorCategory string `json:"error_category"`
}

func (c *refreshInventory) poll(ctx context.Context, source refreshapp.Source, family, tool, id string) (pollBody, bool, error) {
	status, body, err := c.do(ctx, source, http.MethodGet,
		fmt.Sprintf(refreshInvocationPath, source.Key.ProjectID, family, url.PathEscape(tool), url.PathEscape(id)), nil)
	if err != nil {
		return pollBody{}, false, err
	}
	if status == http.StatusNotFound {
		// The invocation is gone (the engine restarted, or it expired): the
		// graph's own indexed commit says what is owed.
		return pollBody{Status: "Error"}, true, nil
	}
	if err := refusal(status, body); err != nil {
		return pollBody{}, false, err
	}
	var answer pollBody
	if json.Unmarshal(body, &answer) != nil {
		return pollBody{}, false, refreshapp.ErrUnavailable
	}
	switch answer.Status {
	case "Completed", "Error", "Stopped":
		return answer, true, nil
	}
	return answer, false, nil
}

// peel reads the tool's own text out of the SPI result, a JSON string holding
// a list of result objects (entities/inventory/lib/toolResult.ts reads it the
// same way).
func peel(result string) string {
	raw := strings.TrimSpace(result)
	if !strings.HasPrefix(raw, "[") {
		return raw
	}
	var objects []struct {
		ObjectType string `json:"object_type"`
		Data       any    `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &objects) != nil {
		return raw
	}
	for _, object := range objects {
		if object.ObjectType == "message" {
			text, _ := object.Data.(string)
			return text
		}
	}
	return ""
}

// Status reads the graph's index status for the source: the commit of its
// last completed run, and whether a run is going.
func (c *refreshInventory) Status(ctx context.Context, source refreshapp.Source) (refreshapp.IndexStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, refreshReadBudget)
	defer cancel()
	id, err := c.invoke(ctx, source, refreshSearchFamily, "get_index_status", map[string]any{"output_format": "json"})
	if err != nil {
		return refreshapp.IndexStatus{}, err
	}
	for {
		answer, terminal, err := c.poll(ctx, source, refreshSearchFamily, "get_index_status", id)
		if err != nil {
			return refreshapp.IndexStatus{}, err
		}
		if terminal {
			if answer.Status != "Completed" {
				return refreshapp.IndexStatus{}, refreshapp.ErrUnavailable
			}
			return indexStatusOf(peel(answer.Result), source.Key.SourceID)
		}
		select {
		case <-ctx.Done():
			return refreshapp.IndexStatus{}, refreshapp.ErrUnavailable
		case <-time.After(refreshReadPoll):
		}
	}
}

// indexStatusOf reads one source's row out of the get_index_status document.
func indexStatusOf(text string, sourceID objectids.ToolkitID) (refreshapp.IndexStatus, error) {
	var document struct {
		Sources []struct {
			ToolkitID any     `json:"toolkit_id"`
			Running   bool    `json:"running"`
			Commit    *string `json:"commit_sha"`
		} `json:"sources"`
	}
	if json.Unmarshal([]byte(text), &document) != nil {
		return refreshapp.IndexStatus{}, refreshapp.ErrUnavailable
	}
	want := sourceID.String()
	for _, row := range document.Sources {
		if fmt.Sprint(row.ToolkitID) != want {
			continue
		}
		status := refreshapp.IndexStatus{Running: row.Running}
		if row.Commit != nil {
			status.Commit = *row.Commit
		}
		return status, nil
	}
	// No row: the source has never been ingested.
	return refreshapp.IndexStatus{}, nil
}

// Admit starts ONE incremental run_ingestion for the source: no full_rebuild,
// and never confirm, so a run above the deployment's size threshold is
// refused by the engine and recorded, not forced.
func (c *refreshInventory) Admit(ctx context.Context, source refreshapp.Source) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, refreshReadBudget)
	defer cancel()
	id, err := c.invoke(ctx, source, refreshOwnerFamily, "run_ingestion", map[string]any{"toolkit_id": source.Key.SourceID.Int64()})
	if err != nil {
		return "", err
	}
	if c.audit != nil {
		person, project, toolkit := source.ActorUserID, source.Key.ProjectID, source.Key.ToolkitID.Int64()
		c.audit.Record(ctx, audit.Event{
			Timestamp: time.Now().UTC(), UserID: &person, ProjectID: &project, EventType: audit.EventTypeSchedule,
			Action: "inventory.refresh.admitted", HTTPMethod: http.MethodPost,
			HTTPRoute:  "/api/v2/inventory/tools/{project}/inventory/run_ingestion/invoke",
			EntityType: "inventory_toolkit", EntityID: &toolkit,
			// The person it ran as, and that the scheduler started it: no person
			// clicked anything.
			EntityName: "source=" + source.Key.SourceID.String() +
				" run_as_user=" + strconv.FormatInt(person, 10) + " started_by=scheduler:" + refreshapp.JobID,
		})
	}
	return id, nil
}

// Poll looks at a run this poller admitted.
func (c *refreshInventory) Poll(ctx context.Context, source refreshapp.Source, id string) (refreshapp.Run, error) {
	ctx, cancel := context.WithTimeout(ctx, refreshReadBudget)
	defer cancel()
	answer, terminal, err := c.poll(ctx, source, refreshOwnerFamily, "run_ingestion", id)
	if err != nil || !terminal {
		return refreshapp.Run{}, err
	}
	if answer.Status == "Completed" {
		return refreshapp.Run{Terminal: true, OK: true}, nil
	}
	text := peel(firstText(answer.Result, answer.Message))
	run := refreshapp.Run{Terminal: true}
	switch {
	case strings.Contains(text, engineBusyText) || strings.Contains(text, "SERVICE_BUSY"):
		run.Busy = true
	case strings.Contains(text, engineConfirmText):
		run.NeedsConfirmation = true
	}
	return run, nil
}
