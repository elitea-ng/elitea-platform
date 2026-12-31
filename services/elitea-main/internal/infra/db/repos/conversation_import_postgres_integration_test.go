package repos

// The chat import (importConversation), through the real handler and
// repository. Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const importProject = "00000000-0000-0000-0000-000000000001"

type chatImportFixture struct {
	pool   *pgxpool.Pool
	router chi.Router
}

func newChatImportFixture(t *testing.T) *chatImportFixture {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(8))
	handler := conversations.NewHandler(NewConversationsRepo(pool)).WithPool(pool)
	router := chi.NewRouter()
	router.Post("/import/{projectID}", handler.Import)
	return &chatImportFixture{pool: pool, router: router}
}

func (f *chatImportFixture) post(t *testing.T, caller string, body []byte) (int, map[string]any) {
	t.Helper()
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("file", "chat.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(body)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/import/"+importProject, &form)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{UserID: caller}))
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	decoded := map[string]any{}
	_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	return recorder.Code, decoded
}

func importedExport(t *testing.T) []byte {
	t.Helper()
	at := time.Now().UTC().Add(-time.Hour)
	body, err := json.Marshal(map[string]any{
		"id": "99999999-9999-4999-8999-999999999999", "project_id": "88888888-8888-4888-8888-888888888888",
		"name": "Trip plan", "message_count": 2,
		"messages": []map[string]any{
			{"id": "77777777-7777-4777-8777-777777777777", "role": "user", "author": "root", "content": "Where to?",
				"created_at": at.Format(time.RFC3339), "metadata": map[string]any{"hitl_interrupt": map[string]any{"stale": true}}},
			{"role": "assistant", "content": "Lisbon <script>alert(1)</script>", "created_at": at.Add(time.Minute).Format(time.RFC3339),
				"metadata": map[string]any{"tool_calls": []any{"delete_everything"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestImportWritesAPrivateChatOfTheImporterAndTakesNothingElseFromTheFile(t *testing.T) {
	f := newChatImportFixture(t)
	code, row := f.post(t, "00000000-0000-0000-0000-000000000007", importedExport(t))
	if code != http.StatusCreated {
		t.Fatalf("import answered %d: %v", code, row)
	}
	if row["name"] != "Imported: Trip plan" {
		t.Fatalf("name = %v", row["name"])
	}
	id := rowID(t, row)
	if row["id"] == "99999999-9999-4999-8999-999999999999" {
		t.Fatal("the id of the file was taken")
	}
	ctx := context.Background()
	var author string
	var private bool
	var meta []byte
	if err := f.pool.QueryRow(ctx, `SELECT author_id::text, is_private, meta FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1`, id).
		Scan(&author, &private, &meta); err != nil {
		t.Fatal(err)
	}
	if author != "00000000-0000-0000-0000-000000000007" || !private || !strings.Contains(string(meta), `"imported_from_file": true`) {
		t.Fatalf("author %s, private %v, meta %s", author, private, meta)
	}
	if got := strings.Join(forkTranscript(t, f.pool, id), "|"); got != "Where to?|Lisbon <script>alert(1)</script>" {
		t.Fatalf("transcript = %q", got)
	}
	// The text is stored as it is; nothing is interpreted, and no group carries more than the marker.
	var extraMeta, streaming, tasks int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE meta <> '{"imported_from_file": true}'::jsonb),
		count(*) FILTER (WHERE is_streaming), count(*) FILTER (WHERE task_id IS NOT NULL)
		FROM p_00000000000000000000000000000001.chat_message_group WHERE conversation_id = $1`, id).Scan(&extraMeta, &streaming, &tasks); err != nil {
		t.Fatal(err)
	}
	if extraMeta != 0 || streaming != 0 || tasks != 0 {
		t.Fatalf("group meta of the file reached the database: %d, streaming %d, tasks %d", extraMeta, streaming, tasks)
	}
	// Authors are the importer and the neutral assistant: the "root" of the file is nobody.
	var participants []string
	if err := f.pool.QueryRow(ctx, `SELECT array_agg(p.entity_name || ':' || COALESCE(p.entity_meta->>'id', '') ORDER BY p.entity_name)
		FROM p_00000000000000000000000000000001.chat_participant_mapping m JOIN p_00000000000000000000000000000001.chat_participants p ON p.id = m.participant_id
		WHERE m.conversation_id = $1`, id).Scan(&participants); err != nil {
		t.Fatal(err)
	}
	if strings.Join(participants, ",") != "dummy:,user:00000000-0000-0000-0000-000000000007" {
		t.Fatalf("participants = %v", participants)
	}
	var userMessages int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group g
		JOIN p_00000000000000000000000000000001.chat_participants p ON p.id = g.author_participant_id
		WHERE g.conversation_id = $1 AND p.entity_name = 'user' AND p.entity_meta->>'id' = '00000000-0000-0000-0000-000000000007'`, id).Scan(&userMessages); err != nil {
		t.Fatal(err)
	}
	if userMessages != 1 {
		t.Fatalf("messages authored by the importer = %d, want 1", userMessages)
	}
}

func TestImportOfAnExportArchiveReadsItsTranscriptAndNamesTheFiles(t *testing.T) {
	f := newChatImportFixture(t)
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for name, body := range map[string][]byte{"transcript.json": importedExport(t), "attachments/a.txt": []byte("bytes")} {
		entry, _ := archive.Create(name)
		_, _ = entry.Write(body)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	code, row := f.post(t, "00000000-0000-0000-0000-000000000007", buffer.Bytes())
	if code != http.StatusCreated {
		t.Fatalf("import answered %d: %v", code, row)
	}
	var objects int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.chat_messages_attachment`).Scan(&objects); err != nil {
		t.Fatal(err)
	}
	if objects != 0 {
		t.Fatalf("an import wrote %d attachment rows", objects)
	}
}

func TestImportRefusesAFileThatIsNotAnExportAndWritesNothing(t *testing.T) {
	f := newChatImportFixture(t)
	for name, body := range map[string]string{
		"text":      "hello",
		"bad role":  `{"messages":[{"role":"system","content":"x","created_at":"2026-01-01T00:00:00Z"}]}`,
		"bad time":  `{"messages":[{"role":"user","content":"x","created_at":"never"}]}`,
		"cut short": `{"message_count":5,"messages":[]}`,
	} {
		code, answer := f.post(t, "00000000-0000-0000-0000-000000000007", []byte(body))
		if code != http.StatusBadRequest || answer["error"] == nil {
			t.Fatalf("%s: answered %d %v", name, code, answer)
		}
	}
	var chats int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM p_00000000000000000000000000000001.chat_conversations`).Scan(&chats); err != nil {
		t.Fatal(err)
	}
	if chats != 0 {
		t.Fatalf("a refused import left %d chats", chats)
	}
}

func TestImportRefusesABodyThatIsNotAFilePart(t *testing.T) {
	f := newChatImportFixture(t)
	request := httptest.NewRequest(http.MethodPost, "/import/"+importProject, bytes.NewReader(importedExport(t)))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{UserID: "00000000-0000-0000-0000-000000000007"}))
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "import_not_a_file") {
		t.Fatalf("answered %d: %s", recorder.Code, recorder.Body.String())
	}
}

// A failure in the middle of the write leaves no chat: the message that the
// database refuses (a NUL in its text) sits in the second batch, so the first
// batch of messages and the conversation row are already written in the
// transaction when it fails.
func TestImportThatFailsInTheMiddleOfTheWriteLeavesNothing(t *testing.T) {
	f := newChatImportFixture(t)
	caller := "00000000-0000-0000-0000-000000000007"
	ctx := auth.ContextWithUser(context.Background(), auth.User{UserID: caller})
	at := time.Now().UTC().Add(-time.Hour)
	messages := make([]conversations.ImportMessage, 0, 400)
	for index := range 400 {
		messages = append(messages, conversations.ImportMessage{Role: "user", Text: "message", CreatedAt: at.Add(time.Duration(index) * time.Second)})
	}
	messages[350].Text = "a\x00b"

	count := func(query string) int {
		t.Helper()
		var n int
		if err := f.pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const chats = `SELECT count(*) FROM p_00000000000000000000000000000001.chat_conversations WHERE name = 'Imported: rollback'`
	const groups = `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group`
	const texts = `SELECT count(*) FROM p_00000000000000000000000000000001.chat_messages_text`
	groupsBefore, textsBefore := count(groups), count(texts)

	_, err := NewConversationsRepo(f.pool).ImportConversation(ctx, importProject, conversations.ImportRequest{Name: "Imported: rollback", Messages: messages})
	if err == nil {
		t.Fatal("the import of a message the database refuses succeeded")
	}
	if n := count(chats); n != 0 {
		t.Fatalf("%d chats were left behind by the failed import", n)
	}
	if got := count(groups); got != groupsBefore {
		t.Fatalf("message groups: %d before, %d after the failed import", groupsBefore, got)
	}
	if got := count(texts); got != textsBefore {
		t.Fatalf("message texts: %d before, %d after the failed import", textsBefore, got)
	}

	// The same request without the refused message is written whole.
	messages[350].Text = "fine"
	if _, err := NewConversationsRepo(f.pool).ImportConversation(ctx, importProject, conversations.ImportRequest{Name: "Imported: rollback", Messages: messages}); err != nil {
		t.Fatal(err)
	}
	if n := count(chats); n != 1 {
		t.Fatalf("chats after the good import = %d, want 1", n)
	}
	if got := count(groups); got != groupsBefore+400 {
		t.Fatalf("message groups after the good import = %d, want %d", got, groupsBefore+400)
	}
}
