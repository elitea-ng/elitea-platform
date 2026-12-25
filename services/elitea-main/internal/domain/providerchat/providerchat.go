// Package providerchat is the contract between a provider facade that
// observes a chat turn (internal/providerhost/chathistory) and the tenant chat
// repository that stores it.
//
// Two features file a chat this way: the DeepWiki wiki chat drawer and the
// Inventory Ask panel (issue 3973). Each is an ORDINARY TENANT CONVERSATION;
// what distinguishes one is two values — the conversation's `source` and its
// participant's `entity_name` — and both are named here so the writer and
// every reader filter on the same string.
//
// IT EXISTS BECAUSE THE OBVIOUS PLACE FOR IT IS A CYCLE. The support
// assistant declares its own store interface inside its handler package and
// has internal/infra/db/repos satisfy it, which works because nothing under
// repos imports that handler. The facades are not in that position: their
// credential resolvers reach providerhost/material, which imports repos, so a
// repository that named a facade's types would close the loop
// (repos → facade → material → repos). The types below are the whole
// contract, they depend on nothing, and both sides import them.
package providerchat

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The `chat_conversations.source` values a provider chat is filed under.
const (
	// DeepWikiSource is the wiki chat drawer's.
	DeepWikiSource = "deepwiki"
	// InventorySource is the Inventory Ask panel's (issue 3973).
	InventorySource = "inventory"
)

// ParticipantEntity is the `chat_participants.entity_name` the toolkit takes
// part under, and what a session list filters by
// (`?source=<source>&entity_name=toolkit&entity_meta_id=<toolkit id>`).
const ParticipantEntity = "toolkit"

// ChatKeyField is the conversation `meta` key the browser's opaque session key
// is stored under. DeepWiki's has been `wiki_chat_key` since its history
// shipped, and the drawer reads it by that name; every later source uses the
// neutral `chat_key`.
func ChatKeyField(source string) string {
	if source == DeepWikiSource {
		return "wiki_chat_key"
	}
	return "chat_key"
}

// Question is one recorded turn's question.
type Question struct {
	// Source is the conversation's `source`; see the constants above.
	Source    string
	ProjectID objectids.ProjectID
	UserID    objectids.UserID
	// ChatKey is the browser's opaque handle on one conversation. It is
	// client-chosen, and choosing it is not a privilege: every statement that
	// resolves it also requires the row to belong to the caller and to the
	// toolkit the turn names.
	ChatKey     string
	ToolkitID   objectids.ToolkitID
	ToolkitName string
	// Capability is which agent ran, when a feature has more than one (the
	// wiki drawer's `ask` or `research`). It is stored on the turn rather than
	// derived on read because a toggle can move while a question is in
	// flight, and a transcript must say what actually ran. Empty for a
	// feature with one agent.
	Capability string
	// Model is the `llm_model` the question asked for, when the client named
	// one. Empty means the toolkit's own model.
	Model        string
	Question     string
	InvocationID string
}

// Answer is the reply to the turn one invocation opened.
type Answer struct {
	Source       string
	ProjectID    objectids.ProjectID
	UserID       objectids.UserID
	InvocationID string
	Content      string
	// IsError marks a turn the provider ended with `Error` or `Stopped`. It
	// is recorded rather than dropped: a conversation that shows a question
	// and then nothing cannot be told apart from one whose answer was never
	// drained.
	IsError bool
	// Result is the structured part of the answer a feature keeps beside the
	// text (Inventory: citations, token counts), stored on the message's
	// `meta.result` so a resumed session renders what a live one did. Nil for
	// a feature whose answer is text alone.
	Result map[string]any
}

// Store is where a recorded turn goes.
type Store interface {
	// RecordQuestion opens or resumes the caller's conversation and appends
	// the question, keyed by the accepted invocation.
	RecordQuestion(ctx context.Context, question Question) error
	// RecordAnswer appends the answer to the turn that invocation opened,
	// and reports whether THIS call is the one that wrote it. False with no
	// error means the answer was already there — the ordinary outcome of a
	// second poll, and not a failure.
	RecordAnswer(ctx context.Context, answer Answer) (bool, error)
}
