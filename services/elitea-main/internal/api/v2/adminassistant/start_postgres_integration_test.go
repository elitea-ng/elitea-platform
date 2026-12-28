package adminassistant

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	executionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/executions"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

func seed(t *testing.T) (*dbtest.Database, objectids.ProjectID, objectids.UserID) {
	t.Helper()
	database := dbtest.New(t)
	project := database.CreateProject(t, objectids.ProjectIDFromTestNumber(4401), "assistant")
	var person objectids.UserID
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'assistant') RETURNING id`,
		"assistant-"+uuid.NewString()+"@autotest.local").Scan(&person))
	return database, project, person
}

// Replicas that start a turn together make one agent, and the model of the
// assistant reaches the version at the next turn.
func TestTheAgentIsMadeOnceFromManyReplicas(t *testing.T) {
	database, project, person := seed(t)
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := EnsureAgent(context.Background(), database.Pool, project, person, "")
			require.NoError(t, err)
		}()
	}
	group.Wait()
	schema := tenantschema.QuoteOrInvalid(project.String())
	var applications, versions int
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`SELECT count(*) FROM `+schema+`.applications WHERE meta @> '{"console_assistant": true}'::jsonb`).Scan(&applications))
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`SELECT count(*) FROM `+schema+`.application_versions v JOIN `+schema+`.applications a ON a.id = v.application_id
		  WHERE a.meta @> '{"console_assistant": true}'::jsonb`).Scan(&versions))
	require.Equal(t, 1, applications)
	require.Equal(t, 1, versions)

	_, err := EnsureAgent(t.Context(), database.Pool, project, person, "a-model")
	require.NoError(t, err)
	var model, instructions string
	require.NoError(t, database.Pool.QueryRow(t.Context(),
		`SELECT llm_settings->>'model_name', instructions FROM `+schema+`.application_versions v
		  JOIN `+schema+`.applications a ON a.id = v.application_id WHERE a.meta @> '{"console_assistant": true}'::jsonb`).Scan(&model, &instructions))
	require.Equal(t, "a-model", model)
	require.Equal(t, agentInstructions, instructions, "the prompt is the fixed one")
}

// Turns of one panel that start together share ONE conversation.
func TestTurnsOfOnePanelShareOneConversation(t *testing.T) {
	database, project, person := seed(t)
	var session int64
	require.NoError(t, database.Pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', now() + interval '1 day', 0) RETURNING ref`, uuid.NewString()+uuid.NewString(), person).Scan(&session))
	panel, err := assistantgrant.OpenPanel(t.Context(), database.Pool, person, session)
	require.NoError(t, err)
	h := New(Config{Pool: database.Pool})

	found := make(chan string, 6)
	var group sync.WaitGroup
	for range 6 {
		group.Add(1)
		go func() {
			defer group.Done()
			id, err := h.conversation(context.Background(), project, panel.ID, person)
			require.NoError(t, err)
			found <- id
		}()
	}
	group.Wait()
	close(found)
	first := ""
	for id := range found {
		if first == "" {
			first = id
		}
		require.Equal(t, first, id)
	}
	// A closed panel gives no conversation.
	require.NoError(t, assistantgrant.ClosePanel(t.Context(), database.Pool, panel.ID, person, assistantgrant.PanelClose))
	_, err = h.conversation(t.Context(), project, panel.ID, person)
	require.ErrorIs(t, err, assistantgrant.ErrPanelClosed)
}

type standing struct{}

func (standing) ResolvePermissions(_ context.Context, principal auth.User, _ string, _ string) (auth.PermissionResolution, error) {
	id, _ := principal.OwningUserID()
	return auth.PermissionResolution{UserID: id, Permissions: []string{"admin.users.view"}}, nil
}

type fakeStart struct {
	requests  []agentexecutionapp.CurrentApplicationStartRequest
	execution string
	response  string
	err       error
}

type fakeCancel struct {
	requests []agentexecutionapp.CurrentAgentCancelRequest
}

func (f *fakeCancel) Cancel(_ context.Context, request agentexecutionapp.CurrentAgentCancelRequest) (agentexecutionapp.CurrentAgentCancelOutcome, error) {
	f.requests = append(f.requests, request)
	return agentexecutionapp.CurrentAgentCancelOutcome{}, nil
}

// publicProject is the public project of the catalogue in these tests.
var publicProject = objectids.ProjectIDFromTestNumber(99)

// fakeModels is the catalogue of the hidden project: the models it holds and
// the default the platform names.
type fakeModels struct {
	items []configurationapp.CurrentModelCatalogItem
	def   string
	err   error
}

func (f *fakeModels) Get(context.Context, configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error) {
	response := configurationapp.CurrentModelCatalogResponse{Items: f.items, Total: len(f.items)}
	if f.def != "" {
		name, project := f.def, publicProject
		response.DefaultModelName, response.DefaultModelProjectID = &name, &project
	}
	return response, f.err
}

// platformModel is a model of the public project that every project may use.
func platformModel(name string) configurationapp.CurrentModelCatalogItem {
	return configurationapp.CurrentModelCatalogItem{Name: name, ProjectID: publicProject, Shared: true}
}

func (f *fakeStart) StartCurrentApplication(_ context.Context, request agentexecutionapp.CurrentApplicationStartRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	f.requests = append(f.requests, request)
	return agentexecutionapp.CurrentApplicationStartOutcome{ExecutionID: f.execution, ResponseMessageID: f.response}, f.err
}

type fakeChat struct{ calls [][]map[string]any }

func (f *fakeChat) AddParticipants(_ context.Context, _, _ string, bodies []map[string]any) ([]objectids.ParticipantID, error) {
	f.calls = append(f.calls, bodies)
	ids := make([]objectids.ParticipantID, len(bodies))
	for i := range ids {
		ids[i] = objectids.ParticipantIDFromTestNumber(uint64(i + 1))
	}
	return ids, nil
}

// hiddenWorld is a database with a ready hidden project and a signed-in person
// with an open panel.
type hiddenWorld struct {
	t       *testing.T
	db      *dbtest.Database
	project objectids.ProjectID
	person  objectids.UserID
	session int64
	panel   assistantgrant.Panel
	start   *fakeStart
	chat    *fakeChat
	cancel  *fakeCancel
	models  *fakeModels
	state   agenticadmin.State
	handler *Handler
}

func newHiddenWorld(t *testing.T) *hiddenWorld {
	t.Helper()
	database, project, person := seed(t)
	_, err := database.Pool.Exec(t.Context(),
		`INSERT INTO elitea_auth.admin_assistant_project (project_guid, ready_at) VALUES ($1, now())`, project)
	require.NoError(t, err)
	w := &hiddenWorld{t: t, db: database, project: project, person: person, start: &fakeStart{execution: "exec-" + uuid.NewString(), response: uuid.NewString()}, chat: &fakeChat{},
		cancel: &fakeCancel{}, models: &fakeModels{items: []configurationapp.CurrentModelCatalogItem{platformModel("platform-model")}, def: "platform-model"},
		state: agenticadmin.State{Enabled: true, AssistantEnabled: true}}
	w.session = w.sessionOf(person)
	w.panel, err = assistantgrant.OpenPanel(t.Context(), database.Pool, person, w.session)
	require.NoError(t, err)
	w.handler = New(Config{
		Pool: database.Pool, Resolver: standing{}, Start: w.start, Chat: w.chat, Cancel: w.cancel,
		Models: w.models, PublicProject: publicProject,
		Settings: func(context.Context) agenticadmin.State { return w.state },
	})
	return w
}

func (w *hiddenWorld) sessionOf(person objectids.UserID) int64 {
	var ref int64
	require.NoError(w.t, w.db.Pool.QueryRow(w.t.Context(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', now() + interval '1 day', 0) RETURNING ref`, strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", ""), person).Scan(&ref))
	return ref
}

func (w *hiddenWorld) user(person objectids.UserID, session int64) auth.User {
	return auth.User{ID: person.String(), UserID: person.String(), CredentialKind: auth.CredentialKindSession, BrowserSessionRef: session}
}

func (w *hiddenWorld) post(panel, message string) (int, string) {
	router := chi.NewRouter()
	w.handler.Register(router)
	request := httptest.NewRequest(http.MethodPost, PanelPath+"/"+panel+"/turns", bytes.NewBufferString(`{"message":"`+message+`"}`)).WithContext(
		auth.ContextWithAuthenticatedUser(context.Background(), w.user(w.person, w.session), auth.AuthenticationSourceSession))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response.Code, response.Body.String()
}

func (w *hiddenWorld) turns() int {
	var n int
	require.NoError(w.t, w.db.Pool.QueryRow(w.t.Context(), `SELECT count(*) FROM elitea_auth.admin_assistant_turns WHERE panel_id = $1::uuid`, w.panel.ID).Scan(&n))
	return n
}

func TestATurnStartsInTheHiddenProjectAndIsBound(t *testing.T) {
	w := newHiddenWorld(t)
	code, body := w.post(w.panel.ID, "which projects have no budget")
	require.Equal(t, http.StatusAccepted, code, body)
	require.Len(t, w.start.requests, 1)
	request := w.start.requests[0]
	require.Equal(t, w.project, request.ProjectID)
	require.Equal(t, w.person, request.ActorUserID)
	owner, found, err := assistantgrant.TurnOwner(t.Context(), w.db.Pool, w.start.execution)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, w.person, owner)
	require.Contains(t, body, "/api/v2/console/assistant/turns/"+w.project.String()+"/"+w.start.execution+"/events")
	// A second turn of the panel uses the same conversation.
	w.start.execution = "exec-" + uuid.NewString()
	code, body = w.post(w.panel.ID, "and the second")
	require.Equal(t, http.StatusAccepted, code, body)
	require.Equal(t, w.start.requests[0].ConversationUUID, w.start.requests[1].ConversationUUID)
}

// The run started and the bind failed: the turn is dropped, so the run's
// redemption finds nothing and issues no grant.
func TestARunWhoseBindFailedGetsNoGrant(t *testing.T) {
	w := newHiddenWorld(t)
	// The execution the start answers is bound to another turn already.
	other, err := assistantgrant.AddTurn(t.Context(), w.db.Pool, w.panel.ID, w.person)
	require.NoError(t, err)
	require.NoError(t, assistantgrant.BindExecution(t.Context(), w.db.Pool, other, w.start.execution))
	code, _ := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Equal(t, 1, w.turns(), "the turn of the failed bind was dropped")
	// The run does not go on without tools: it is stopped through the chat's
	// own stop use case, as the person who started it.
	require.Len(t, w.cancel.requests, 1)
	require.Equal(t, w.project, w.cancel.requests[0].ProjectID)
	require.Equal(t, w.person, w.cancel.requests[0].ActorUserID)
	require.Equal(t, w.start.response, w.cancel.requests[0].ResponseMessageID)
}

// A panel takes one turn at a time: while the last turn has no run, a second
// start is refused and starts nothing.
func TestASecondTurnWaitsForTheFirstToBeBound(t *testing.T) {
	w := newHiddenWorld(t)
	_, err := assistantgrant.AddTurn(t.Context(), w.db.Pool, w.panel.ID, w.person)
	require.NoError(t, err)
	code, body := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusConflict, code)
	require.Contains(t, body, string(faults.AdminAssistantTurnPending))
	require.Empty(t, w.start.requests)
	require.Equal(t, 1, w.turns())
}

func (w *hiddenWorld) agentModel() (applications int, model string) {
	schema := tenantschema.QuoteOrInvalid(w.project.String())
	require.NoError(w.t, w.db.Pool.QueryRow(w.t.Context(),
		`SELECT count(*) FROM `+schema+`.applications WHERE meta @> '{"console_assistant": true}'::jsonb`).Scan(&applications))
	if applications > 0 {
		require.NoError(w.t, w.db.Pool.QueryRow(w.t.Context(),
			`SELECT COALESCE(llm_settings->>'model_name', '') FROM `+schema+`.application_versions v
			  JOIN `+schema+`.applications a ON a.id = v.application_id WHERE a.meta @> '{"console_assistant": true}'::jsonb`).Scan(&model))
	}
	return applications, model
}

// An empty assistant_model names no model: the agent pins none, so the start
// resolves the platform's default by its own rule (CatalogDefaultModel is that
// rule), and the turn starts.
func TestAnEmptyAssistantModelRunsOnThePlatformDefault(t *testing.T) {
	w := newHiddenWorld(t)
	w.state.AssistantModel = ""
	code, body := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusAccepted, code, body)
	applications, model := w.agentModel()
	require.Equal(t, 1, applications)
	require.Equal(t, "", model, "no model is pinned on the version")
	require.Len(t, w.start.requests, 1)
}

// With no default model at all the start is "not ready" before any turn, agent
// or run exists.
func TestWithNoModelTheStartIsNotReadyBeforeAnyTurnOrRun(t *testing.T) {
	w := newHiddenWorld(t)
	w.models.items, w.models.def = nil, ""
	code, body := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, body, "admin_assistant.not_ready")
	require.Equal(t, 0, w.turns())
	require.Empty(t, w.start.requests)
	applications, _ := w.agentModel()
	require.Equal(t, 0, applications, "no agent was made either")
	// A catalogue that cannot be read is the same answer.
	w.models.items, w.models.def, w.models.err = []configurationapp.CurrentModelCatalogItem{platformModel("platform-model")}, "platform-model", errors.New("down")
	code, _ = w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Equal(t, 0, w.turns())
}

// A named model that is no longer in the catalogue is not silently replaced by
// the default: the start is "not ready" until the setting names a model that
// exists.
func TestAModelThatNoLongerExistsIsNotReplaced(t *testing.T) {
	w := newHiddenWorld(t)
	w.state.AssistantModel = "retired-model"
	code, body := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, body, "admin_assistant.not_ready")
	require.Equal(t, 0, w.turns())
	require.Empty(t, w.start.requests)
	w.models.items = append(w.models.items, platformModel("retired-model"))
	code, body = w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusAccepted, code, body)
	_, model := w.agentModel()
	require.Equal(t, "retired-model", model)
}

func TestARunThatDidNotStartLeavesNoTurn(t *testing.T) {
	w := newHiddenWorld(t)
	w.start.err = errors.New("the admission refused")
	code, _ := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusBadGateway, code)
	require.Equal(t, 0, w.turns())
}

func TestAClosedPanelStartsNoTurn(t *testing.T) {
	w := newHiddenWorld(t)
	require.NoError(t, assistantgrant.ClosePanel(t.Context(), w.db.Pool, w.panel.ID, w.person, assistantgrant.PanelClose))
	code, _ := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusConflict, code)
	require.Empty(t, w.start.requests)
}

// The events of a turn are read by the person it was started for. A second
// administrator, with every permission, is refused, and so is any other project.
func TestTheEventsOfATurnAreForItsOwnPersonOnly(t *testing.T) {
	w := newHiddenWorld(t)
	code, _ := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusAccepted, code)
	events := TurnEvents{Pool: w.db.Pool, Settings: w.handler.cfg.Settings}
	ask := func(person objectids.UserID, session int64, project objectids.ProjectID) error {
		ctx := auth.ContextWithAuthenticatedUser(context.Background(), w.user(person, session), auth.AuthenticationSourceSession)
		return events.AuthorizeExecutionEvents(ctx, project.String(), w.start.execution)
	}
	require.NoError(t, ask(w.person, w.session, w.project))
	var second objectids.UserID
	require.NoError(t, w.db.Pool.QueryRow(t.Context(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'second') RETURNING id`,
		"second-"+uuid.NewString()+"@autotest.local").Scan(&second))
	err := ask(second, w.sessionOf(second), w.project)
	require.ErrorIs(t, err, executionapi.ErrExecutionEventsForbidden)
	err = ask(w.person, w.session, objectids.ProjectIDFromTestNumber(77))
	require.ErrorIs(t, err, executionapi.ErrExecutionEventsForbidden)
}

// The start fails after the run was enqueued: the person sees the failure, and
// the run is stopped, not left going on behind it.
func TestARunThatFailedToStartAfterItWasEnqueuedIsStopped(t *testing.T) {
	w := newHiddenWorld(t)
	w.start.err = errors.New("the outbox is down")
	code, _ := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusBadGateway, code)
	require.Len(t, w.cancel.requests, 1)
	require.Equal(t, w.start.response, w.cancel.requests[0].ResponseMessageID)
	require.Zero(t, w.turns())
}

// The close of a panel stops the run of a turn that still goes on.
func TestClosingAPanelStopsTheRunOfItsTurn(t *testing.T) {
	w := newHiddenWorld(t)
	code, body := w.post(w.panel.ID, "question")
	require.Equal(t, http.StatusAccepted, code, body)
	require.Empty(t, w.cancel.requests)
	router := chi.NewRouter()
	w.handler.Register(router)
	request := httptest.NewRequest(http.MethodDelete, PanelPath+"/"+w.panel.ID, nil).WithContext(
		auth.ContextWithAuthenticatedUser(context.Background(), w.user(w.person, w.session), auth.AuthenticationSourceSession))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusNoContent, response.Code)
	require.Len(t, w.cancel.requests, 1)
	require.Equal(t, w.start.response, w.cancel.requests[0].ResponseMessageID)
	require.Equal(t, w.project, w.cancel.requests[0].ProjectID)
}
