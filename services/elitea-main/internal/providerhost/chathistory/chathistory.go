// Package chathistory records a provider facade's embedded chat as an
// ordinary tenant conversation.
//
// Two features need this and they are the same mechanism: the DeepWiki wiki
// chat drawer and the Inventory Ask panel (issue 3973). Each keeps its chat in
// `p_{id}.chat_conversations` with its own `source` and a participant of
// `entity_name = 'toolkit'`, through internal/domain/providerchat.Store. What
// differs between them is DATA — two header names, which tools are chats, the
// parameter a question travels in, what an answer document carries — and that
// is a Spec. Until Inventory arrived this lived in the DeepWiki facade
// (ADR-0012's budget recorded that it "cannot follow without inventing a
// framework for one caller"); with a second caller it is shared rather than
// copied.
//
// # BOTH TURNS ARE WRITTEN HERE, NEVER BY THE BROWSER
//
// A client-authorable assistant turn is forgery — it would let any caller put
// words in the model's mouth in a transcript that is then read back as a
// record of what the model said. There is also no message-create route to do
// it with. So:
//
//   - The QUESTION is written from the invoke, through material's observer:
//     after the hop, from the body the CLIENT sent (never the rewritten one,
//     which carries credentials) and the invocation id the provider answered
//     with.
//   - The ANSWER is written from the terminal poll, through providerhost/run's
//     tee. The browser drains its answer THROUGH the facade — the invocation
//     GET is a proxy route — so the facade does see the terminal payload, and
//     that is the only moment it does.
//
// `chat_message_group.task_id` carries the invocation id on the question, and
// the answer is inserted as the reply to that group. That is what makes the
// tee idempotent: a poll loop that reaches the terminal payload twice finds
// the reply already there and writes nothing.
//
// # THE ACCEPTED GAP (v1)
//
// If the tab closes between the invoke and the terminal poll, the QUESTION is
// stored and the ANSWER is not. The invocation still runs and still finishes;
// nothing re-polls it, because a poll only happens when a browser asks. The
// conversation then shows a question with no reply. Reconciling would mean
// elitea-main polling the provider on its own — a feature, not a detail of
// this one. Every recorded question logs at info with its invocation id, so an
// unanswered turn can be traced to the invocation that was never drained.
//
// # A FAILED WRITE NEVER FAILS THE CHAT
//
// The question is written after the response has been sent and the answer
// after the poll has been answered. A store error is logged and dropped:
// losing the transcript is worse than nothing and better than failing a
// question that succeeded.
package chathistory

import (
	"context"
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/providerchat"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/run"
)

// Spec is what one facade's chat is, as data.
type Spec struct {
	// Source is the `chat_conversations.source` the chat is filed under
	// (providerchat.DeepWikiSource, providerchat.InventorySource), and the
	// facade's name in log lines.
	Source string
	// ChatHeader carries the conversation a question belongs to: a
	// client-chosen opaque key. Absent means the turn is not recorded.
	//
	// HEADERS AND NOT BODY FIELDS. The body is an SPI envelope that travels to
	// the provider verbatim apart from the rewrite; a key put there for
	// elitea-main's own bookkeeping would be forwarded to a service that has
	// no idea what it means. Both headers are read and DELETED before the
	// hop, whether or not this tool records anything.
	ChatHeader string
	// ToolkitHeader carries the toolkit row the chat is open on, which is
	// what the conversation is filed under and what a session list lists by.
	ToolkitHeader string
	// Tools, when set, are the only `toolkit/tool` pairs that are chats; every
	// other invoke on the route forwards with the headers stripped and records
	// nothing. Empty means every tool (DeepWiki: its generations carry no
	// conversation key, so the key alone decides).
	Tools []string
	// Capability, when set, labels which agent a tool is; it is stored on the
	// question. Nil stores none.
	Capability func(toolName string) string
	// ToolkitInBody requires the body's `configuration.application_id` to name
	// the same toolkit as ToolkitHeader. A facade whose envelope carries the
	// toolkit (Inventory) sets it, so a header naming another toolkit cannot
	// file a question about this one under that one's session list.
	ToolkitInBody bool
	// AnswerFields, when set, reads the answer as a JSON document: its
	// `answer` is the turn's text and these fields are kept beside it on the
	// message's `meta.result` (Inventory: citations, token counts). Nil keeps
	// the answer text as it is.
	AnswerFields []string
}

// noAnswer is the text of a turn whose answer document carried neither an
// answer nor an error.
const noAnswer = "The question ended without an answer."

// maxChatKeyLength bounds the opaque key. A UUID is 36 characters; the bound
// exists so a caller cannot make the store compare megabyte strings.
const maxChatKeyLength = 64

// History records one facade's chat. A nil History records nothing and serves
// everything, which is what a deployment with no database pool gets; every
// method is nil-safe.
type History struct {
	spec   Spec
	store  providerchat.Store
	logger *slog.Logger
}

// New builds the recorder. A nil store yields a nil History rather than one
// that fails on every turn: the facade must serve a chat that is not being
// recorded exactly as it did before this feature existed.
func New(spec Spec, store providerchat.Store, logger *slog.Logger) *History {
	if store == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &History{spec: spec, store: store, logger: logger}
}

// chatContextKey carries the two headers from WrapInvoke to the observer,
// which runs inside material.Invocation.Serve and never sees the request.
type chatContextKey struct{}

type chatContext struct {
	key       string
	toolkitID objectids.ToolkitID
}

// WrapInvoke reads the chat's two headers, strips them, and — for a tool that
// is a chat and a request that names a conversation — asks material to
// observe the invoke. It is a no-op wrapper on a nil History.
//
// THE OBSERVER TRAVELS WITH THE REQUEST, so material captures bodies only for
// an invoke that is a recorded chat turn: an ingestion or a wiki generation on
// the same route is forwarded with no capture at all.
func (h *History) WrapInvoke(next http.HandlerFunc) http.HandlerFunc {
	if h == nil || next == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		chat := chatContext{key: strings.TrimSpace(r.Header.Get(h.spec.ChatHeader))}
		if id, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get(h.spec.ToolkitHeader)), 10, 64); err == nil {
			chat.toolkitID = objectids.ToolkitIDFromInt64(id)
		}
		// Deleted whether or not they were readable: a header this platform
		// gives a meaning to must not also reach the provider, where it means
		// something else or nothing.
		r.Header.Del(h.spec.ChatHeader)
		r.Header.Del(h.spec.ToolkitHeader)
		if chat.key == "" || !h.isChat(r) {
			// NOT a warning: most invokes on these routes are not chat turns
			// (generations, ingestions, reads), and a line per one would
			// fill the log with requests that are behaving correctly.
			next(w, r)
			return
		}
		if len(chat.key) > maxChatKeyLength || chat.toolkitID <= 0 {
			// A key with no usable toolkit IS worth a line: the client meant
			// to record this turn and something about the request stopped it.
			// The question is still asked and still answered — it is simply
			// not filed, because filing it under a made-up toolkit would put
			// it in a list that never shows it.
			h.logger.Warn(h.spec.Source+": chat turn is not recorded",
				"reason", "the request named a conversation key but no usable toolkit")
			next(w, r)
			return
		}
		ctx := context.WithValue(r.Context(), chatContextKey{}, chat)
		next(w, r.WithContext(material.WithObserver(ctx, h.observe)))
	}
}

// isChat reports whether the invoked tool is one this facade records.
func (h *History) isChat(r *http.Request) bool {
	if len(h.spec.Tools) == 0 {
		return true
	}
	return slices.Contains(h.spec.Tools,
		chi.URLParam(r, "toolkit_name")+"/"+chi.URLParam(r, "tool_name"))
}

// observe writes the question of one served invoke.
func (h *History) observe(ctx context.Context, served material.Served) {
	chat, ok := ctx.Value(chatContextKey{}).(chatContext)
	if !ok || chat.key == "" {
		return
	}
	if served.Status < 200 || served.Status >= 300 {
		// A refused invoke started nothing. Recording the question would put
		// a turn in the transcript that no answer can ever join.
		return
	}
	invocationID := run.InvocationIDOf(served.Response)
	if invocationID == "" {
		h.logger.Warn(h.spec.Source+": accepted invoke carried no invocation id; the question is not recorded",
			"project", served.ProjectID.Int64())
		return
	}
	body := readBody(served.Request)
	question := strings.TrimSpace(body.Question)
	if question == "" {
		return
	}
	if h.spec.ToolkitInBody && body.ToolkitID != chat.toolkitID {
		h.logger.Warn(h.spec.Source+": chat turn is not recorded",
			"reason", "the conversation's toolkit is not the toolkit the request invoked",
			"project", served.ProjectID.Int64())
		return
	}

	record := providerchat.Question{
		Source:       h.spec.Source,
		ProjectID:    served.ProjectID,
		UserID:       served.UserID,
		ChatKey:      chat.key,
		ToolkitID:    chat.toolkitID,
		ToolkitName:  served.ToolkitName,
		Model:        strings.TrimSpace(body.Model),
		Question:     question,
		InvocationID: invocationID,
	}
	if h.spec.Capability != nil {
		record.Capability = h.spec.Capability(served.ToolName)
	}
	if err := h.store.RecordQuestion(ctx, record); err != nil {
		h.logger.Error(h.spec.Source+": record chat question",
			"project", record.ProjectID, "invocation", invocationID, "err", err)
		return
	}
	// The gap this line exists for is in the package header: nothing re-polls
	// an invocation the browser abandons, so a question logged here with no
	// matching "record chat answer" is a turn whose answer was never drained.
	h.logger.Info(h.spec.Source+": chat question recorded",
		"project", record.ProjectID, "toolkit", record.ToolkitID,
		"invocation", invocationID, "capability", record.Capability)
}

// Poll is the GET-invocation hop with the terminal payload teed off it — for
// a tool that is a chat only. Every other tool's poll (an ingestion, a read)
// goes straight to the hop: it can match no recorded question, and teeing it
// would cost a database transaction per terminal poll for nothing.
func (h *History) Poll(inner run.Forwarder) run.Forwarder {
	if h == nil || inner == nil {
		return inner
	}
	teed := run.Tee(inner, 0, h.logger, h.record)
	return func(w http.ResponseWriter, r *http.Request, providerPath, projectID, userID string) {
		if !h.isChat(r) {
			inner(w, r, providerPath, projectID, userID)
			return
		}
		teed(w, r, providerPath, projectID, userID)
	}
}

// record writes the answer one terminal poll carried.
func (h *History) record(ctx context.Context, observed run.Observed) {
	project, projectErr := strconv.ParseInt(observed.ProjectID, 10, 64)
	user, userErr := strconv.ParseInt(observed.UserID, 10, 64)
	if projectErr != nil || userErr != nil || project <= 0 || user <= 0 {
		return
	}
	answer := providerchat.Answer{
		Source:       h.spec.Source,
		ProjectID:    objectids.ProjectIDFromInt64(project),
		UserID:       user,
		InvocationID: observed.InvocationID,
		Content:      observed.Content,
		IsError:      observed.Failed,
	}
	if !answer.IsError && len(h.spec.AnswerFields) > 0 {
		answer.Content, answer.Result, answer.IsError = answerDocument(observed.Content, h.spec.AnswerFields)
	}
	written, err := h.store.RecordAnswer(ctx, answer)
	if err != nil {
		h.logger.Error(h.spec.Source+": record chat answer",
			"project", project, "invocation", answer.InvocationID, "err", err)
		return
	}
	if written {
		h.logger.Info(h.spec.Source+": chat answer recorded",
			"project", project, "invocation", answer.InvocationID, "is_error", answer.IsError)
	}
}

// invokeBody is the part of a client's invoke envelope a chat reads.
//
// The CLIENT's body: DeepWiki's attachment feature prepends resolved page text
// to `question` downstream of the facade (#806), so what is stored is what the
// user typed, and the expanded context stays out of the transcript without
// anything here having to strip it.
//
// EACH FIELD IS READ ON ITS OWN. One struct decoded in one go fails as a
// whole on any mistyped field, so an `application_id` sent as a string, or an
// `llm_model` sent as an object, would silently cost the turn its question.
// Here a field of the wrong type reads as absent and the others still count.
type invokeBody struct {
	Question string
	Model    string
	// ToolkitID is the toolkit the client invoked. The envelope sends it as
	// "application_id".
	ToolkitID objectids.ToolkitID
}

func readBody(body []byte) invokeBody {
	var envelope struct {
		Configuration map[string]json.RawMessage `json:"configuration"`
		Parameters    map[string]json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return invokeBody{}
	}
	var payload invokeBody
	_ = json.Unmarshal(envelope.Parameters["question"], &payload.Question)
	_ = json.Unmarshal(envelope.Parameters["llm_model"], &payload.Model)
	_ = json.Unmarshal(envelope.Configuration["application_id"], &payload.ToolkitID)
	return payload
}

// answerDocument reads a JSON answer document: its `answer` is the text and
// the named fields are kept beside it.
//
// A document is an object carrying `answer` or `error`. One whose `answer` is
// not a non-empty string is a FAILED turn — its text is the engine's `error`
// when it gave one — and keeps its fields all the same, so an error-only
// document is never stored as a successful reply of raw JSON.
//
// A text that is not such a document is kept as it is, with nothing beside
// it: a provider that answered prose still answered.
func answerDocument(content string, fields []string) (string, map[string]any, bool) {
	var document map[string]any
	if err := json.Unmarshal([]byte(content), &document); err != nil {
		return content, nil, false
	}
	_, hasAnswer := document["answer"]
	_, hasError := document["error"]
	if !hasAnswer && !hasError {
		return content, nil, false
	}
	kept := map[string]any{}
	for _, field := range fields {
		if value, ok := document[field]; ok && value != nil {
			kept[field] = value
		}
	}
	if len(kept) == 0 {
		kept = nil
	}
	if text, ok := document["answer"].(string); ok && strings.TrimSpace(text) != "" {
		return text, kept, false
	}
	// No answer: a failed turn, with the engine's own reason when it gave one.
	// An empty text row would be dropped on read, leaving a question with no
	// visible reply.
	if failure, ok := document["error"].(string); ok && strings.TrimSpace(failure) != "" {
		return failure, kept, true
	}
	return noAnswer, kept, true
}
