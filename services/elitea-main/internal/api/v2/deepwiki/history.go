package deepwiki

// Server-side history for the wiki chat drawer.
//
// Until this feature the drawer's conversation lived in the BROWSER — a
// namespaced localStorage key per (project, toolkit),
// apps/elitea-web/src/widgets/deepwiki/lib/chatStorage.ts. That is history in
// the sense that a sticky note is a filing cabinet: it is gone on another
// device, in another browser, and on a cleared profile.
//
// A wiki chat is now an ORDINARY TENANT CONVERSATION — `p_{id}.chat_conversations`
// with `source = 'deepwiki'` and a participant of `entity_name = 'toolkit'`.
// The recorder itself is provider-neutral and lives in
// internal/providerhost/chathistory, which the Inventory Ask panel shares
// (issue 3973); its header documents why both turns are written by the facade
// and never by the browser, and the gap it accepts.
//
// What is in THIS file is only what names DeepWiki: the two headers the drawer
// sends, the map from a tool name to which agent ran, and the conversation
// source.

import (
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/providerchat"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/chathistory"
)

// The two request headers the drawer sends with an invoke; both are read and
// DELETED before the hop.
const (
	// ChatKeyHeader carries the conversation this question belongs to: a
	// client-chosen opaque key. Choosing it is not a privilege — every
	// statement that resolves it also requires the row to be the caller's.
	ChatKeyHeader = "X-Elitea-Wiki-Chat"
	// ToolkitHeader carries the toolkit row the drawer is open on. The invoke
	// body cannot supply it: `Wikis` names a code toolkit, `wikis_query`
	// names a Wikis toolkit and `wiki_query` names nothing at all (wikis.go),
	// so there is no one field that means "the wiki I am looking at".
	ToolkitHeader = "X-Elitea-Wiki-Toolkit"
)

// ChatHistory is the wiki chat, as chathistory records it. Every tool: a
// generation carries no conversation key, so the key alone decides.
var ChatHistory = chathistory.Spec{
	Source:     providerchat.DeepWikiSource,
	ChatHeader: ChatKeyHeader, ToolkitHeader: ToolkitHeader, Capability: CapabilityOf,
}

// NewHistory builds the drawer's recorder; nil for a nil store.
func NewHistory(store providerchat.Store, logger *slog.Logger) *chathistory.History {
	return chathistory.New(ChatHistory, store, logger)
}

// CapabilityOf names which of the two agents a tool is. It is the label the
// drawer renders on the answer, and the reason it is stored rather than
// derived on read: the toggle can move, and a transcript must say what
// actually ran.
func CapabilityOf(toolName string) string {
	if toolName == "deep_research" {
		return "research"
	}
	return "ask"
}
