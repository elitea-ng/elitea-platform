package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// The import (issue 4138) and the cases from chat turns (issue 4139), through
// the routes and against a migrated schema. Requires ELITEA_TEST_DATABASE_URL.

func newCaseSourcesRouter(pool *pgxpool.Pool) *chi.Mux {
	repo := NewEvalDatasetsRepo(pool)
	handler := evaluation.NewDatasetHandler(repo)
	r := chi.NewRouter()
	r.Mount("/", newEvalDatasetsRouterOn(repo))
	r.Get("/sources/{projectID}/{applicationID}", handler.ListCaseTurns)
	r.Post("/promote/{projectID}/{datasetID}", handler.AddCaseFromTurn)
	return r
}

func callAsUser(t *testing.T, router http.Handler, user, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: user}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

type seededTurn struct {
	source, conversationMeta, answerMeta, agentMeta string
	question, answer                                string
	private, streaming                              bool
}

// seedTurn stores a chat of user 42 with one question and one answer, and
// returns the id of the answer.
func seedTurn(t *testing.T, pool *pgxpool.Pool, name string, turn seededTurn) string {
	t.Helper()
	if turn.source == "" {
		turn.source = "elitea"
	}
	for _, meta := range []*string{&turn.conversationMeta, &turn.answerMeta} {
		if *meta == "" {
			*meta = "{}"
		}
	}
	if turn.agentMeta == "" {
		turn.agentMeta = `{"id": "00000000-0000-0000-0000-000000000009", "project_id": "00000000-0000-0000-0000-000000000001"}`
	}
	ctx := context.Background()
	one := func(query string, args ...any) (id objectids.ObjectID) {
		t.Helper()
		if err := pool.QueryRow(ctx, query, args...).Scan(&id); err != nil {
			t.Fatalf("seed turn %q: %v", name, err)
		}
		return id
	}
	var conversation string
	if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_conversations (id, name, author_id, source, is_private, meta, created_at)
		VALUES (gen_random_uuid(), $1, '00000000-0000-0000-0000-000000000042', $2, $3, $4::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`,
		name, turn.source, turn.private, turn.conversationMeta).Scan(&conversation); err != nil {
		t.Fatalf("seed turn %q: %v", name, err)
	}
	participant := func(entity, meta string) objectids.ObjectID {
		id := one(`INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta)
			VALUES (gen_random_uuid(), $1, $2::jsonb) RETURNING id`, entity, meta)
		if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at)
			VALUES ($1::uuid, $2, now() AT TIME ZONE 'UTC')`, conversation, id); err != nil {
			t.Fatalf("seed participant: %v", err)
		}
		return id
	}
	user, agent := participant("user", `{"id": "00000000-0000-0000-0000-000000000042"}`), participant("application", turn.agentMeta)
	message := func(author objectids.ObjectID, replyTo *objectids.ObjectID, meta string, streaming bool, text string) objectids.ObjectID {
		group := one(`INSERT INTO p_00000000000000000000000000000001.chat_message_group
				(id, author_participant_id, conversation_id, reply_to_id, meta, is_streaming, created_at)
			VALUES (gen_random_uuid(), $1, $2::uuid, $3, $4::jsonb, $5, now() AT TIME ZONE 'UTC') RETURNING id`,
			author, conversation, replyTo, meta, streaming)
		item := one(`INSERT INTO p_00000000000000000000000000000001.chat_message_items (id, item_type, order_index, message_group_id, created_at)
			VALUES (gen_random_uuid(), 'text_message', 0, $1, now() AT TIME ZONE 'UTC') RETURNING id`, group)
		if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.chat_messages_text (id, content) VALUES ($1, $2)`, item, text); err != nil {
			t.Fatalf("seed text: %v", err)
		}
		return group
	}
	question := message(user, nil, "{}", false, turn.question)
	answer := message(agent, &question, turn.answerMeta, turn.streaming, turn.answer)
	var id string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1`, answer).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func listTurns(t *testing.T, router http.Handler, user, query string) evaluation.CaseTurnPage {
	t.Helper()
	response := callAsUser(t, router, user, http.MethodGet, "/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?"+query, "")
	if response.Code != http.StatusOK {
		t.Fatalf("list turns answered %d: %s", response.Code, response.Body)
	}
	var page evaluation.CaseTurnPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func turnNames(page evaluation.CaseTurnPage) string {
	names := make([]string, len(page.Rows))
	for i, row := range page.Rows {
		names[i] = row.ConversationName
	}
	return strings.Join(names, ",")
}

func promote(t *testing.T, router http.Handler, user, dataset, message string) *httptest.ResponseRecorder {
	t.Helper()
	return callAsUser(t, router, user, http.MethodPost, "/promote/00000000-0000-0000-0000-000000000001/"+dataset, `{"message_id":"`+message+`","confirm_private_copy":true}`)
}

// A copy of a private chat needs the confirmation in the request, and the
// server decides from the chat as it is NOW: made private or deleted after the
// list was read, it is not copied for a person who can no longer open it.
func TestCaseTurnCopyFollowsTheChatAsItIsNow(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	router := newCaseSourcesRouter(pool)
	dataset := createEvalDataset(t, router, `{"name":"d"}`)
	message := seedTurn(t, pool, "chat", seededTurn{question: "q", answer: "a"})
	unconfirmed := func(user string) *httptest.ResponseRecorder {
		return callAsUser(t, router, user, http.MethodPost, "/promote/00000000-0000-0000-0000-000000000001/"+dataset.ID, `{"message_id":"`+message+`"}`)
	}
	expectCases := func(want int) {
		t.Helper()
		if got := len(readEvalDataset(t, router, dataset.ID).Cases); got != want {
			t.Fatalf("the dataset has %d cases, want %d", got, want)
		}
	}
	if response := unconfirmed("00000000-0000-0000-0000-000000000077"); response.Code != http.StatusCreated {
		t.Fatalf("an open chat needs no confirmation: %d %s", response.Code, response.Body)
	}
	expectCases(1)

	if _, err := pool.Exec(context.Background(), `UPDATE p_00000000000000000000000000000001.chat_conversations SET is_private = true`); err != nil {
		t.Fatal(err)
	}
	if response := promote(t, router, "00000000-0000-0000-0000-000000000077", dataset.ID, message); response.Code != http.StatusNotFound {
		t.Errorf("a chat made private answered another user %d, want 404", response.Code)
	}
	if response := unconfirmed("00000000-0000-0000-0000-000000000042"); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "confirm_private_copy") {
		t.Errorf("an unconfirmed private copy answered %d %s", response.Code, response.Body)
	}
	expectCases(1)
	if response := promote(t, router, "00000000-0000-0000-0000-000000000042", dataset.ID, message); response.Code != http.StatusCreated {
		t.Fatalf("a confirmed private copy answered %d %s", response.Code, response.Body)
	}
	expectCases(2)

	for _, statement := range []string{
		`DELETE FROM p_00000000000000000000000000000001.chat_message_items WHERE message_group_id = (SELECT id FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid)`,
		`DELETE FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid`,
	} {
		if _, err := pool.Exec(context.Background(), statement, message); err != nil {
			t.Fatal(err)
		}
	}
	if response := promote(t, router, "00000000-0000-0000-0000-000000000042", dataset.ID, message); response.Code != http.StatusNotFound {
		t.Errorf("a deleted answer answered %d, want 404", response.Code)
	}
	expectCases(2)
}

// Two imports into the last places: one wins whole, the other stores nothing.
func TestCaseImportCapHoldsUnderConcurrentImports(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, router := NewEvalDatasetsRepo(pool), newCaseSourcesRouter(pool)
	dataset := createEvalDataset(t, router, `{"name":"d"}`)
	results := make(chan error, 4)
	for range cap(results) {
		go func() {
			cases := make([]evaluation.CaseWriteInput, 6)
			for i := range cases {
				cases[i] = evaluation.CaseWriteInput{Input: "q", Variables: map[string]any{}}
			}
			_, err := repo.ImportCases(context.Background(), "00000000-0000-0000-0000-000000000001", dataset.ID, cases)
			results <- err
		}()
	}
	stored := 0
	for range cap(results) {
		if err := <-results; err == nil {
			stored++
		}
	}
	if got := len(readEvalDataset(t, router, dataset.ID).Cases); stored != 1 || got != 6 {
		t.Fatalf("%d imports succeeded and the dataset has %d cases, want 1 and 6", stored, got)
	}
}

func TestCaseTurnsRespectWhoMayReadTheChat(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	router := newCaseSourcesRouter(pool)
	open := seedTurn(t, pool, "open", seededTurn{question: "Capital of Canada?", answer: "Ottawa."})
	private := seedTurn(t, pool, "private", seededTurn{question: "Capital of Chad?", answer: "N'Djamena.", private: true})
	// A dataset scoped to an agent names an agent of the project.
	dbtest.On(pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{
		ID: objectids.ApplicationIDFromTestNumber(9), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Name: "agent", Type: "agent"})
	dataset := createEvalDataset(t, router, `{"name":"d","application_id":"00000000-0000-0000-0000-000000000009"}`)

	// The participant sees both. Another user sees the open chat alone, also
	// when the search names the private one.
	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000042", "")); got != "private,open" {
		t.Fatalf("the participant sees %q", got)
	}
	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000077", "")); got != "open" {
		t.Errorf("another user sees %q, want the open chat alone", got)
	}
	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000077", "query=Chad")); got != "" {
		t.Errorf("the search of another user found %q", got)
	}

	// The write checks again: an id that leaked gives nothing, and the answer
	// is the one for an id that does not exist.
	refused := promote(t, router, "00000000-0000-0000-0000-000000000077", dataset.ID, private)
	missing := promote(t, router, "00000000-0000-0000-0000-000000000077", dataset.ID, "0f8fad5b-d9cb-469f-a165-70867728950e")
	if refused.Code != http.StatusNotFound || refused.Body.String() != missing.Body.String() {
		t.Errorf("a private turn answered %d %s; a missing one %s", refused.Code, refused.Body, missing.Body)
	}
	if cases := readEvalDataset(t, router, dataset.ID).Cases; len(cases) != 0 {
		t.Fatalf("a refused turn stored %+v", cases)
	}

	for _, stored := range []struct{ user, message string }{{"00000000-0000-0000-0000-000000000077", open}, {"00000000-0000-0000-0000-000000000042", private}} {
		if response := promote(t, router, stored.user, dataset.ID, stored.message); response.Code != http.StatusCreated {
			t.Fatalf("promote answered %d: %s", response.Code, response.Body)
		}
	}
	first := readEvalDataset(t, router, dataset.ID).Cases[0]
	if first.Input != "Capital of Canada?" || first.ExpectedOutput == nil || *first.ExpectedOutput != "Ottawa." ||
		first.SourceType != evaluation.CaseSourceConversation {
		t.Errorf("the stored case is %+v", first)
	}
}

// A project administrator may SEE that a private chat exists. That is not the
// right to read its text, here or in the transcript.
func TestCaseTurnsDoNotOpenPrivateChatsToAdministrators(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	router := newCaseSourcesRouter(pool)
	private := seedTurn(t, pool, "private", seededTurn{question: "q", answer: "a", private: true})
	dataset := createEvalDataset(t, router, `{"name":"d"}`)
	// The converted catalogue has the project roles; the administrator takes its admin role.
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO public.auth_core__user (id, email, name) VALUES ('00000000-0000-0000-0000-000000000077', 'admin77@example.test', 'Admin 77') ON CONFLICT (id) DO NOTHING;
		INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
		SELECT project_id, '00000000-0000-0000-0000-000000000077', id FROM public.auth_core__project_role
		WHERE project_id = '00000000-0000-0000-0000-000000000001' AND name = 'admin'`); err != nil {
		t.Fatalf("seed administrator: %v", err)
	}
	// The administrator really is one: the listing rule shows the chat.
	scope, err := chatauthority.Load(auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000077"}), pool, "00000000-0000-0000-0000-000000000001")
	if err != nil || !scope.Admin {
		t.Fatalf("user 77 is not an administrator: %+v, %v", scope, err)
	}
	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000077", "")); got != "" {
		t.Errorf("an administrator sees %q", got)
	}
	if response := promote(t, router, "00000000-0000-0000-0000-000000000077", dataset.ID, private); response.Code != http.StatusNotFound {
		t.Errorf("an administrator's promote answered %d", response.Code)
	}
}

func TestCaseTurnsListOnlyFinishedAnswersOfThisAgent(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	router := newCaseSourcesRouter(pool)
	// A dataset scoped to an agent names an agent of the project.
	dbtest.On(pool).SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{
		ID: objectids.ApplicationIDFromTestNumber(9), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Name: "agent", Type: "agent"})
	dataset := createEvalDataset(t, router, `{"name":"d","application_id":"00000000-0000-0000-0000-000000000009"}`)
	usable := func(turn seededTurn) seededTurn {
		if turn.question == "" {
			turn.question = "q"
		}
		if turn.answer == "" {
			turn.answer = "a"
		}
		return turn
	}
	refused := map[string]seededTurn{
		"streaming":          usable(seededTurn{streaming: true}),
		"error":              usable(seededTurn{answerMeta: `{"is_error": true}`}),
		"paused":             usable(seededTurn{answerMeta: `{"hitl_interrupt": {}}`}),
		"authorization":      usable(seededTurn{answerMeta: `{"authorization_requests": []}`}),
		"cut off":            usable(seededTurn{answerMeta: `{"output_limit_reached": true}`}),
		"blank":              {question: "q", answer: " \n"},
		"hidden":             usable(seededTurn{conversationMeta: `{"is_hidden": true}`}),
		"evaluation":         usable(seededTurn{source: EvalConversationSource}),
		"local work":         usable(seededTurn{source: "local_work"}),
		"other agent":        usable(seededTurn{agentMeta: `{"id": "00000000-0000-0000-0000-000000000010", "project_id": "00000000-0000-0000-0000-000000000001"}`}),
		"same id, project 2": usable(seededTurn{agentMeta: `{"id": "00000000-0000-0000-0000-000000000009", "project_id": "00000000-0000-0000-0000-000000000002"}`}),
	}
	for name, turn := range refused {
		id := seedTurn(t, pool, name, turn)
		want := http.StatusNotFound
		if name == "blank" { // The reader may know why: the answer has no text.
			want = http.StatusBadRequest
		}
		if response := promote(t, router, "00000000-0000-0000-0000-000000000042", dataset.ID, id); response.Code != want {
			t.Errorf("%s: promote answered %d, want %d", name, response.Code, want)
		}
	}
	seedTurn(t, pool, "chat", usable(seededTurn{question: "100% sure?"}))
	seedTurn(t, pool, "test run", usable(seededTurn{source: "editor_test", conversationMeta: `{"is_hidden": true}`, private: true}))
	seedTurn(t, pool, "trigger", usable(seededTurn{source: "pipeline_trigger"}))

	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000042", "kind=chats")); got != "chat" {
		t.Errorf("chats = %q", got)
	}
	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000042", "kind=runs")); got != "trigger,test run" {
		t.Errorf("runs = %q", got)
	}
	// % is text in a search, not a wildcard.
	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000042", "query=100%25")); got != "chat" {
		t.Errorf("search 100%% = %q", got)
	}
	if got := turnNames(listTurns(t, router, "00000000-0000-0000-0000-000000000042", "query=q%25")); got != "" {
		t.Errorf("search q%% = %q", got)
	}
}

func TestCaseTurnsPageAndKeepTheWholeText(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	router := newCaseSourcesRouter(pool)
	long := strings.Repeat("é", evaluation.CaseTurnPreviewRunes+50)
	id := seedTurn(t, pool, "long", seededTurn{question: "q", answer: long})
	tooLong := seedTurn(t, pool, "too long", seededTurn{question: "q", answer: strings.Repeat("x", evaluation.MaxCaseInputBytes+1)})
	dataset := createEvalDataset(t, router, `{"name":"d"}`)

	first := listTurns(t, router, "00000000-0000-0000-0000-000000000042", "limit=1")
	second := listTurns(t, router, "00000000-0000-0000-0000-000000000042", "limit=1&offset=1")
	if turnNames(first) != "too long" || !first.HasMore || turnNames(second) != "long" || second.HasMore {
		t.Fatalf("pages = %q (%v), %q (%v)", turnNames(first), first.HasMore, turnNames(second), second.HasMore)
	}
	if !second.Rows[0].Truncated || len([]rune(second.Rows[0].ExpectedOutput)) != evaluation.CaseTurnPreviewRunes {
		t.Errorf("the preview has %d characters", len([]rune(second.Rows[0].ExpectedOutput)))
	}
	if response := promote(t, router, "00000000-0000-0000-0000-000000000042", dataset.ID, tooLong); response.Code != http.StatusBadRequest {
		t.Errorf("an answer above the case limit answered %d", response.Code)
	}
	if response := promote(t, router, "00000000-0000-0000-0000-000000000042", dataset.ID, id); response.Code != http.StatusCreated {
		t.Fatalf("promote answered %d: %s", response.Code, response.Body)
	}
	if stored := readEvalDataset(t, router, dataset.ID).Cases; len(stored) != 1 || *stored[0].ExpectedOutput != long {
		t.Errorf("the case does not hold the whole answer")
	}
}

func TestCaseImportStoresAllRowsOrNone(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, router := NewEvalDatasetsRepo(pool), newCaseSourcesRouter(pool)
	dataset := createEvalDataset(t, router, `{"name":"d"}`)
	ctx := context.Background()
	rows := func(count int) []evaluation.CaseWriteInput {
		var csv strings.Builder
		csv.WriteString("input,expected_output\n")
		for i := range count {
			fmt.Fprintf(&csv, "question %d,\n", i)
		}
		parsed, err := evaluation.ParseCaseImport("c.csv", []byte(csv.String()))
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}

	if _, err := repo.ImportCases(ctx, "00000000-0000-0000-0000-000000000001", dataset.ID, rows(7)); err != nil {
		t.Fatal(err)
	}
	_, err := repo.ImportCases(ctx, "00000000-0000-0000-0000-000000000001", dataset.ID, rows(4))
	if err == nil || !strings.Contains(err.Error(), "room for 3") {
		t.Errorf("four rows into three places answered %v", err)
	}
	// The LAST row fails in the database: the rows before it must not stay.
	broken := rows(2)
	broken[1].Input = "nul \x00"
	if _, err := repo.ImportCases(ctx, "00000000-0000-0000-0000-000000000001", dataset.ID, broken); err == nil {
		t.Error("a row the database refuses was imported")
	}
	cases := readEvalDataset(t, router, dataset.ID).Cases
	if len(cases) != 7 {
		t.Fatalf("the dataset has %d cases, want the 7 of the first import", len(cases))
	}
	for i, stored := range cases {
		if stored.SourceType != evaluation.CaseSourceImport || stored.ExpectedOutput != nil || stored.Input != fmt.Sprintf("question %d", i) {
			t.Errorf("case %d = %+v", i, stored)
		}
	}
	if _, err := repo.ImportCases(ctx, "00000000-0000-0000-0000-000000000001", dataset.ID, rows(3)); err != nil {
		t.Errorf("three rows into three places: %v", err)
	}
	if _, err := repo.ImportCases(ctx, "00000000-0000-0000-0000-000000000001", evalID(999999), rows(1)); err == nil {
		t.Error("an import into a missing dataset succeeded")
	}
	seeded := seedTurn(t, pool, "chat", seededTurn{question: "q", answer: "a"})
	if response := promote(t, router, "00000000-0000-0000-0000-000000000042", dataset.ID, seeded); response.Code != http.StatusConflict {
		t.Errorf("a turn into a full dataset answered %d, want 409", response.Code)
	}
}
