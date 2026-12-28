package repos

// A provider chat transcript (DeepWiki, Inventory), against a real tenant
// schema.
//
// These assertions cannot be made against a mock. What the feature turns on is
// whether TWO polls of the same invocation produce ONE answer, and the answer
// to that lives in the statements — an advisory lock plus a look-then-insert —
// not in the Go around them. A fake store that "already has this invocation"
// tests the fake.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/providerchat"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

var wikiHistoryUser = objectids.UserIDFromTestNumber(4242)

// wikiSchema is the tenant schema of the default test project.
var wikiSchema = g7Schema(uint64(postgresIntegrationTenant))

func newWikiHistoryRepo(t *testing.T) *ProviderChatRepo {
	t.Helper()
	repo, err := NewProviderChatRepo(newMigratedPostgresIntegrationPool(t))
	if err != nil {
		t.Fatalf("build the wiki history repository: %v", err)
	}
	return repo
}

func wikiQuestion(chatKey, invocation, text string) providerchat.Question {
	return providerchat.Question{
		Source:       providerchat.DeepWikiSource,
		ProjectID:    objectids.ProjectIDFromTestNumber(uint64(postgresIntegrationTenant)),
		UserID:       wikiHistoryUser,
		ChatKey:      chatKey,
		ToolkitID:    objectids.ToolkitIDFromTestNumber(77),
		ToolkitName:  "Wikis",
		Capability:   "ask",
		Question:     text,
		InvocationID: invocation,
	}
}

func wikiAnswer(invocation, text string, isError bool) providerchat.Answer {
	return providerchat.Answer{
		Source:       providerchat.DeepWikiSource,
		ProjectID:    objectids.ProjectIDFromTestNumber(uint64(postgresIntegrationTenant)),
		UserID:       wikiHistoryUser,
		InvocationID: invocation,
		Content:      text,
		IsError:      isError,
	}
}

// transcript reads one conversation's turns back in the order they were
// written, as `role: text`.
func transcript(t *testing.T, repo *ProviderChatRepo, chatKey string) []string {
	t.Helper()
	rows, err := repo.pool.Query(context.Background(), fmt.Sprintf(`
SELECT p.entity_name, mt.content
FROM %s.chat_conversations c
JOIN %s.chat_message_group mg ON mg.conversation_id = c.id
JOIN %s.chat_participants p ON p.id = mg.author_participant_id
JOIN %s.chat_message_items mi ON mi.message_group_id = mg.id
JOIN %s.chat_messages_text mt ON mt.id = mi.id
WHERE c.meta->>'wiki_chat_key' = $1
ORDER BY mg.seq`,
		wikiSchema, wikiSchema, wikiSchema,
		wikiSchema, wikiSchema), chatKey)
	if err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	defer rows.Close()

	var turns []string
	for rows.Next() {
		var author, content string
		if err := rows.Scan(&author, &content); err != nil {
			t.Fatalf("scan transcript: %v", err)
		}
		turns = append(turns, author+": "+content)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	return turns
}

func countConversations(t *testing.T, repo *ProviderChatRepo, chatKey string) int {
	t.Helper()
	var count int
	if err := repo.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT count(*) FROM %s.chat_conversations WHERE meta->>'wiki_chat_key' = $1`,
		wikiSchema), chatKey).Scan(&count); err != nil {
		t.Fatalf("count conversations: %v", err)
	}
	return count
}

func TestRecordingATurnWritesTheQuestionAndThenTheAnswer(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()

	if err := repo.RecordQuestion(ctx, wikiQuestion("chat-a", "inv-1", "Where do the pages live?")); err != nil {
		t.Fatalf("record question: %v", err)
	}
	written, err := repo.RecordAnswer(ctx, wikiAnswer("inv-1", "In wiki_pages/.", false))
	if err != nil {
		t.Fatalf("record answer: %v", err)
	}
	if !written {
		t.Fatal("the first answer reported that it wrote nothing")
	}

	got := transcript(t, repo, "chat-a")
	want := []string{"user: Where do the pages live?", "toolkit: In wiki_pages/."}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("transcript = %v, want %v", got, want)
	}
}

// A conversation is opened once and then RESUMED. Two questions under one key
// must not become two conversations, or a reload would show half a chat.
func TestASecondQuestionResumesTheSameConversation(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()

	for index, invocation := range []string{"inv-1", "inv-2"} {
		if err := repo.RecordQuestion(ctx,
			wikiQuestion("chat-b", invocation, fmt.Sprintf("question %d", index))); err != nil {
			t.Fatalf("record question %s: %v", invocation, err)
		}
		if _, err := repo.RecordAnswer(ctx,
			wikiAnswer(invocation, fmt.Sprintf("answer %d", index), false)); err != nil {
			t.Fatalf("record answer %s: %v", invocation, err)
		}
	}

	if count := countConversations(t, repo, "chat-b"); count != 1 {
		t.Fatalf("two questions produced %d conversations, want 1", count)
	}
	if got := transcript(t, repo, "chat-b"); len(got) != 4 {
		t.Fatalf("transcript = %v, want four turns", got)
	}
}

// THE IDEMPOTENCY THE TEE DEPENDS ON. The browser polls on an interval, and
// nothing stops it draining the terminal payload more than once.
func TestRepeatedPollsWriteTheAnswerOnce(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()
	if err := repo.RecordQuestion(ctx, wikiQuestion("chat-c", "inv-1", "a question")); err != nil {
		t.Fatalf("record question: %v", err)
	}

	writes := 0
	for range 5 {
		written, err := repo.RecordAnswer(ctx, wikiAnswer("inv-1", "the answer", false))
		if err != nil {
			t.Fatalf("record answer: %v", err)
		}
		if written {
			writes++
		}
	}

	if writes != 1 {
		t.Fatalf("five polls reported %d writes, want 1", writes)
	}
	if got := transcript(t, repo, "chat-c"); len(got) != 2 {
		t.Fatalf("transcript = %v, want one question and one answer", got)
	}
}

// The same, CONCURRENTLY. A plain `WHERE NOT EXISTS` passes the test above and
// fails this one: two transactions in flight at once both find nothing.
func TestConcurrentPollsWriteTheAnswerOnce(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()
	if err := repo.RecordQuestion(ctx, wikiQuestion("chat-d", "inv-1", "a question")); err != nil {
		t.Fatalf("record question: %v", err)
	}

	const pollers = 8
	var waiting sync.WaitGroup
	results := make(chan bool, pollers)
	failures := make(chan error, pollers)
	for range pollers {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			written, err := repo.RecordAnswer(ctx, wikiAnswer("inv-1", "the answer", false))
			if err != nil {
				failures <- err
				return
			}
			results <- written
		}()
	}
	waiting.Wait()
	close(results)
	close(failures)

	for err := range failures {
		t.Fatalf("record answer: %v", err)
	}
	writes := 0
	for written := range results {
		if written {
			writes++
		}
	}
	if writes != 1 {
		t.Fatalf("%d concurrent polls reported %d writes, want 1", pollers, writes)
	}
	if got := transcript(t, repo, "chat-d"); len(got) != 2 {
		t.Fatalf("transcript = %v, want one question and one answer", got)
	}
}

// Two questions asked at the same instant under a key that has no
// conversation yet must open ONE. Without the advisory lock both miss the
// lookup and the drawer ends up with two half-transcripts under one key.
func TestConcurrentFirstQuestionsOpenOneConversation(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()

	const askers = 6
	var waiting sync.WaitGroup
	failures := make(chan error, askers)
	for index := range askers {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			if err := repo.RecordQuestion(ctx, wikiQuestion(
				"chat-e", fmt.Sprintf("inv-%d", index), fmt.Sprintf("question %d", index))); err != nil {
				failures <- err
			}
		}()
	}
	waiting.Wait()
	close(failures)
	for err := range failures {
		t.Fatalf("record question: %v", err)
	}

	if count := countConversations(t, repo, "chat-e"); count != 1 {
		t.Fatalf("%d simultaneous first questions produced %d conversations, want 1", askers, count)
	}
}

// A wiki conversation must be HIDDEN and typed, or it surfaces in the user's
// ordinary chat list — and it must carry the `single_participant` shape the
// conversation listing filters on, or the drawer can never find it again.
func TestANewConversationIsHiddenTypedAndFilterable(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	if err := repo.RecordQuestion(context.Background(),
		wikiQuestion("chat-f", "inv-1", "a question")); err != nil {
		t.Fatalf("record question: %v", err)
	}

	var hidden, source, entityName, entityID, name string
	if err := repo.pool.QueryRow(context.Background(), fmt.Sprintf(`
SELECT c.meta->>'is_hidden', c.source,
       c.meta->'single_participant'->>'entity_name',
       c.meta->'single_participant'->'entity_meta'->>'id',
       c.name
FROM %s.chat_conversations c WHERE c.meta->>'wiki_chat_key' = $1`,
		wikiSchema), "chat-f").
		Scan(&hidden, &source, &entityName, &entityID, &name); err != nil {
		t.Fatalf("read conversation: %v", err)
	}
	if hidden != "true" {
		t.Errorf("is_hidden = %q, want true — the chat list would show it", hidden)
	}
	if source != providerchat.DeepWikiSource {
		t.Errorf("source = %q, want %q", source, providerchat.DeepWikiSource)
	}
	if entityName != providerchat.ParticipantEntity || entityID != objectids.ToolkitIDFromTestNumber(77).String() {
		t.Errorf("single_participant = %q/%q, want %q/%s", entityName, entityID, providerchat.ParticipantEntity, objectids.ToolkitIDFromTestNumber(77))
	}
	if name != "a question" {
		t.Errorf("name = %q, want the question that opened it", name)
	}
}

// An answer belongs to the caller who asked. Another user polling the same
// invocation writes nothing rather than replying into somebody else's chat.
func TestAnAnswerIsNotWrittenIntoAnotherCallersConversation(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()
	if err := repo.RecordQuestion(ctx, wikiQuestion("chat-g", "inv-1", "a question")); err != nil {
		t.Fatalf("record question: %v", err)
	}

	stranger := wikiAnswer("inv-1", "not yours", false)
	stranger.UserID = objectids.UserIDFromTestNumber(987651)
	written, err := repo.RecordAnswer(ctx, stranger)
	if err != nil {
		t.Fatalf("record answer: %v", err)
	}
	if written {
		t.Fatal("another caller's poll wrote into this conversation")
	}
	if got := transcript(t, repo, "chat-g"); len(got) != 1 {
		t.Fatalf("transcript = %v, want the question alone", got)
	}
}

// A poll for an invocation this platform never recorded — an older
// conversation, or a request that carried no conversation key — is the
// ORDINARY case, not an error.
func TestAnAnswerWithNoRecordedQuestionIsNotAnError(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	written, err := repo.RecordAnswer(context.Background(),
		wikiAnswer("inv-unknown", "an answer to nothing", false))
	if err != nil {
		t.Fatalf("record answer: %v", err)
	}
	if written {
		t.Fatal("an answer was written for a question that was never recorded")
	}
}

// A failed run is recorded as a turn, marked. Dropping it would leave a
// question with no reply — indistinguishable from the tab-closed gap.
func TestAFailedRunIsRecordedAsAnErrorTurn(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()
	if err := repo.RecordQuestion(ctx, wikiQuestion("chat-h", "inv-1", "a question")); err != nil {
		t.Fatalf("record question: %v", err)
	}
	if _, err := repo.RecordAnswer(ctx, wikiAnswer("inv-1", "the clone failed", true)); err != nil {
		t.Fatalf("record answer: %v", err)
	}

	var isError bool
	if err := repo.pool.QueryRow(context.Background(), fmt.Sprintf(`
SELECT (mg.meta->>'is_error')::boolean
FROM %s.chat_conversations c
JOIN %s.chat_message_group mg ON mg.conversation_id = c.id
WHERE c.meta->>'wiki_chat_key' = $1 AND mg.reply_to_id IS NOT NULL`,
		wikiSchema, wikiSchema), "chat-h").Scan(&isError); err != nil {
		t.Fatalf("read answer meta: %v", err)
	}
	if !isError {
		t.Fatal("a failed run was recorded as an ordinary answer")
	}
}

// ---- The Inventory Ask chat (issue 3973) ------------------------------------

func inventoryQuestion(chatKey, invocation string, toolkit int64) providerchat.Question {
	question := wikiQuestion(chatKey, invocation, "Which services call billing?")
	question.Source = providerchat.InventorySource
	question.ToolkitID = objectids.ToolkitIDFromTestNumber(uint64(toolkit))
	question.ToolkitName = "inventory_search"
	question.Capability = ""
	question.Model = "gpt-5"
	return question
}

// conversationsFor counts the conversations one key opened under one source,
// and reads the toolkit each is filed under.
func conversationsFor(t *testing.T, repo *ProviderChatRepo, source, chatKey string) []string {
	t.Helper()
	rows, err := repo.pool.Query(context.Background(), fmt.Sprintf(`
SELECT c.meta->'single_participant'->'entity_meta'->>'id'
FROM %s.chat_conversations c
WHERE c.source = $1 AND c.meta->>'chat_key' = $2 AND c.meta->>'is_hidden' = 'true'
ORDER BY c.meta->'single_participant'->'entity_meta'->>'id'`, wikiSchema), source, chatKey)
	if err != nil {
		t.Fatalf("read conversations: %v", err)
	}
	defer rows.Close()
	var toolkits []string
	for rows.Next() {
		var toolkit string
		if err := rows.Scan(&toolkit); err != nil {
			t.Fatalf("scan conversation: %v", err)
		}
		toolkits = append(toolkits, toolkit)
	}
	return toolkits
}

// An Inventory turn is its own source, keyed by `chat_key`, and its answer
// keeps the structured result a resumed session renders.
func TestAnInventoryTurnIsFiledUnderItsSourceWithItsResult(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()
	// The facade only knows the path's tool family; the label is the row's.
	// The label comes from the toolkit row, so the test files a real toolkit.
	toolkit := dbtest.On(repo.pool).SeedToolkit(t, objectids.ProjectIDFromTestNumber(uint64(postgresIntegrationTenant)),
		dbtest.ToolkitSeed{ID: objectids.ToolkitIDFromTestNumber(91), Name: "Payments graph"})
	if err := repo.RecordQuestion(ctx, inventoryQuestion("ask-a", "inv-i1", 91)); err != nil {
		t.Fatalf("record question: %v", err)
	}
	answer := wikiAnswer("inv-i1", "Two services do.", false)
	answer.Source = providerchat.InventorySource
	answer.Result = map[string]any{"citations": []any{map[string]any{"entity_id": "e1"}}, "tokens_in": 120}
	if written, err := repo.RecordAnswer(ctx, answer); err != nil || !written {
		t.Fatalf("record answer: written=%v err=%v", written, err)
	}

	if got := conversationsFor(t, repo, providerchat.InventorySource, "ask-a"); fmt.Sprint(got) != fmt.Sprintf("[%s]", toolkit) {
		t.Fatalf("conversations = %v, want one filed under toolkit %s", got, toolkit)
	}
	var model, tokens, citation string
	if err := repo.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT q.meta->>'llm_model', a.meta->'result'->>'tokens_in', a.meta->'result'->'citations'->0->>'entity_id'
FROM %s.chat_message_group q
JOIN %s.chat_message_group a ON a.reply_to_id = q.id
WHERE q.task_id = $1`, wikiSchema, wikiSchema), "inv-i1").
		Scan(&model, &tokens, &citation); err != nil {
		t.Fatalf("read turn meta: %v", err)
	}
	if model != "gpt-5" || tokens != "120" || citation != "e1" {
		t.Errorf("meta: model=%q tokens_in=%q citation=%q", model, tokens, citation)
	}
	var label string
	if err := repo.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT meta->'single_participant'->'entity_meta'->>'name' FROM %s.chat_conversations
WHERE source = 'inventory' AND meta->>'chat_key' = 'ask-a'`, wikiSchema)).Scan(&label); err != nil {
		t.Fatalf("read the conversation: %v", err)
	}
	if label != "Payments graph" {
		t.Errorf("toolkit label = %q, want the toolkit row's name", label)
	}
}

// A key cannot carry a turn across toolkits, or across features: the same key
// on another toolkit opens that toolkit its own conversation, and a DeepWiki
// answer does not land in an Inventory turn.
func TestAKeyFromAnotherToolkitOrSourceIsNeverAppendedTo(t *testing.T) {
	repo := newWikiHistoryRepo(t)
	ctx := context.Background()
	if err := repo.RecordQuestion(ctx, inventoryQuestion("ask-b", "inv-i2", 91)); err != nil {
		t.Fatalf("record question: %v", err)
	}
	if err := repo.RecordQuestion(ctx, inventoryQuestion("ask-b", "inv-i3", 92)); err != nil {
		t.Fatalf("record question: %v", err)
	}
	if got := conversationsFor(t, repo, providerchat.InventorySource, "ask-b"); fmt.Sprint(got) != fmt.Sprintf("[%s %s]", objectids.ToolkitIDFromTestNumber(91), objectids.ToolkitIDFromTestNumber(92)) {
		t.Fatalf("conversations = %v, want one per toolkit", got)
	}

	wrongSource := wikiAnswer("inv-i2", "a wiki answer", false)
	if written, err := repo.RecordAnswer(ctx, wrongSource); err != nil || written {
		t.Fatalf("a deepwiki answer was written into an inventory turn: written=%v err=%v", written, err)
	}
}
