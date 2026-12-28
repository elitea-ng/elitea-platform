// Package indexmeta holds the request, item and error vocabulary of the
// current index metadata routes. The index registry (application/indexregistry)
// serves them; HTTP authorization and route parsing remain transport concerns,
// and this package accepts only already-authorized numeric identities. The
// per-project PgVector reader it once held went with that store (#1359).
package indexmeta

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	MaxCurrentIndexMetaRows    = 10_000
	MaxCurrentIndexMetaIDBytes = 4 << 10
)

var (
	ErrInvalidCurrentIndexMetaRequest = errors.New("invalid current index meta request")
	ErrCurrentIndexMetaToolkitMissing = errors.New("current index meta toolkit is not visible")
	ErrCurrentIndexMetaTargetMissing  = errors.New("current index meta storage target is unavailable")
	ErrCurrentIndexMetaUnavailable    = errors.New("current index meta is unavailable")
	ErrCurrentIndexMetaLimitExceeded  = errors.New("current index meta result exceeds its limit")
)

// Request contains only identities derived from the authenticated request.
// No storage target is accepted from HTTP input.
type Request struct {
	ProjectID   objectids.ProjectID
	ActorUserID objectids.UserID
	ToolkitID   objectids.ToolkitID
}

// Item is the exact current UI list element. A non-nil empty []Item serializes
// as [] rather than the incompatible {items,total} prototype response.
type Item struct {
	ID       string         `json:"id"`
	Metadata map[string]any `json:"metadata"`
	Stale    bool           `json:"stale"`
	// Target and TargetBranch are the repository or project, and the branch,
	// the index's last run read (ADR-0044 amendment 2). Only the exact read of
	// one index fills them, for the schedule; they are never part of a list.
	Target       string `json:"-"`
	TargetBranch string `json:"-"`
}
