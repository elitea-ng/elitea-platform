package evaluation

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"
)

// Cases from chats and runs (issue 4139).
//
// A TURN is one question a person (or a trigger acting for one) sent to an
// agent, and the agent's finished answer to it. The list offers the turns the
// CALLER may already read, and the write takes only the answer's id: the
// server reads the text itself, under the same access rule, in the
// transaction that stores the case. No text and no access claim comes from
// the client.
//
// The stored case is a COPY in a project dataset. Everyone who may read the
// project's datasets can read it, also when the chat is private; the UI says
// so before the save. For a PRIVATE chat the request itself must confirm the
// copy, so an API client cannot make it by accident either.

// Case turn kinds: the two tabs of the dialog.
const (
	CaseTurnKindChats = "chats"
	CaseTurnKindRuns  = "runs"
)

const (
	DefaultCaseTurnLimit = 20
	MaxCaseTurnLimit     = 50
	// MaxCaseTurnOffset bounds how far back the list pages. The search is the
	// way to an older turn.
	MaxCaseTurnOffset = 1000
	// MaxCaseTurnQueryRunes bounds the search text.
	MaxCaseTurnQueryRunes = 200
	// CaseTurnPreviewRunes bounds the question and answer text of a list row.
	// The case gets the whole text.
	CaseTurnPreviewRunes = 600
)

// CaseTurnFilter selects the turns of one agent.
type CaseTurnFilter struct {
	ApplicationID objectids.ApplicationID
	Kind          string
	Query         string
	Limit         int
	Offset        int
}

// CaseTurn is one selectable turn.
type CaseTurn struct {
	// MessageID is the id of the agent's answer; the write takes it back.
	MessageID        string `json:"message_id"`
	ConversationID   string `json:"conversation_id"`
	ConversationName string `json:"conversation_name"`
	// IsPrivate says that not every project member can open the chat, so the
	// UI can warn about the copy.
	IsPrivate bool `json:"is_private"`
	// Input and ExpectedOutput are previews; Truncated says a text is longer.
	Input          string    `json:"input"`
	ExpectedOutput string    `json:"expected_output"`
	Truncated      bool      `json:"truncated"`
	CreatedAt      time.Time `json:"created_at"`
}

// CaseTurnPage is one page of turns, newest first.
type CaseTurnPage struct {
	Rows    []CaseTurn `json:"rows"`
	HasMore bool       `json:"has_more"`
}

// CaseSourceRepository stores cases that come from a file or from a chat turn.
type CaseSourceRepository interface {
	// ImportCases stores every case with the source `import`, or none.
	ImportCases(ctx context.Context, projectID, datasetID string, cases []CaseWriteInput) ([]DatasetCase, error)
	// ListCaseTurns lists the turns of one agent that the caller in ctx may read.
	ListCaseTurns(ctx context.Context, projectID string, filter CaseTurnFilter) (CaseTurnPage, error)
	// AddCaseFromTurn re-checks that the caller in ctx may read the turn, and
	// stores it as a case with the source `conversation`. A turn of a private
	// chat is refused unless copyPrivate confirms the copy.
	AddCaseFromTurn(ctx context.Context, projectID, datasetID, messageID string, copyPrivate bool) (DatasetCase, error)
}
