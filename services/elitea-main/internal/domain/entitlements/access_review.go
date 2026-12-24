package entitlements

// The access review sets of the entitlement export (ADR-0059, Rollout P2,
// story R4.3, issue 2549): who holds an administration role and since when,
// every change of those roles in the period, the personal access tokens with
// administration access, and the elevations of the period with their review
// outcome.
//
// NO SECRET AND NO FREE TEXT. A token row carries its id, name, owner, access
// and scopes, never its value, its uuid or a digest. An elevation row carries
// its reason code and its review outcome, never the reason text, the denial
// text or a note. A role change row carries its source, never its reason.

import (
	"encoding/csv"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The access review sets, in the order the export writes them.
const (
	SetRoleHolders = "role_holders"
	SetRoleHistory = "role_history"
	SetTokens      = "tokens"
	SetElevations  = "elevations"
)

// AccessReviewSets are every set, in export order.
var AccessReviewSets = []string{SetRoleHolders, SetRoleHistory, SetTokens, SetElevations}

// IsAccessReviewSet reports whether name is a set of the access review.
func IsAccessReviewSet(name string) bool {
	for _, set := range AccessReviewSets {
		if set == name {
			return true
		}
	}
	return false
}

// AccessReviewPeriod is the period of an export: From is the first instant
// in it, To the first instant after it. A zero time is an open end.
type AccessReviewPeriod struct {
	From, To time.Time
}

// RoleHolder is one standing assignment of an administration role, now.
// Since, GrantedBy and Source come from the latest `granted` row of the grant
// history for the assignment; they are empty for an assignment older than
// the history (shared 0260).
type RoleHolder struct {
	UserID         objectids.UserID  `json:"user_id"`
	UserName       string            `json:"user_name"`
	UserEmail      string            `json:"user_email"`
	UserActive     bool              `json:"user_active"`
	RoleName       string            `json:"role_name"`
	Since          *time.Time        `json:"since"`
	GrantedByID    *objectids.UserID `json:"granted_by_user_id"`
	GrantedByEmail *string           `json:"granted_by_email"`
	Source         *string           `json:"source"`
}

// RoleChange is one row of the grant history (elitea_auth.admin_role_grants).
type RoleChange struct {
	ID          int64             `json:"id"`
	OccurredAt  time.Time         `json:"occurred_at"`
	UserID      objectids.UserID  `json:"user_id"`
	UserName    *string           `json:"user_name"`
	UserEmail   *string           `json:"user_email"`
	RoleName    string            `json:"role_name"`
	RoleMode    string            `json:"role_mode"`
	Action      string            `json:"action"`
	ActorUserID *objectids.UserID `json:"actor_user_id"`
	ActorEmail  *string           `json:"actor_email"`
	Source      string            `json:"source"`
	SourceRef   *string           `json:"source_ref"`
}

// AdminToken is one personal access token with administration access, now.
type AdminToken struct {
	ID             objectids.TokenID `json:"id"`
	Name           *string           `json:"name"`
	OwnerID        objectids.UserID  `json:"owner_id"`
	OwnerName      string            `json:"owner_name"`
	OwnerEmail     string            `json:"owner_email"`
	OwnerSuspended bool              `json:"owner_suspended"`
	AdminAccess    string            `json:"admin_access"`
	AdminScopes    []string          `json:"admin_scopes"`
	Expires        *time.Time        `json:"expires"`
}

// Elevation is one elevation of the period with its review outcome.
type Elevation struct {
	ID               string            `json:"id"`
	UserID           objectids.UserID  `json:"user_id"`
	UserEmail        *string           `json:"user_email"`
	RequesterUserID  objectids.UserID  `json:"requester_user_id"`
	ApproverUserID   *objectids.UserID `json:"approver_user_id"`
	ApproverEmail    *string           `json:"approver_email"`
	Path             string            `json:"path"`
	Level            *string           `json:"level"`
	ReasonCode       string            `json:"reason_code"`
	Ticket           *string           `json:"ticket"`
	RequestedAt      time.Time         `json:"requested_at"`
	Decision         *string           `json:"decision"`
	DenialReasonCode *string           `json:"denial_reason_code"`
	DecidedAt        *time.Time        `json:"decided_at"`
	StartedAt        *time.Time        `json:"started_at"`
	ExpiresAt        *time.Time        `json:"expires_at"`
	EndedAt          *time.Time        `json:"ended_at"`
	EndReason        *string           `json:"end_reason"`
	ReviewState      *string           `json:"review_state"`
	ReviewOutcome    *string           `json:"review_outcome"`
	ReviewedByUserID *objectids.UserID `json:"reviewed_by_user_id"`
	ReviewedByEmail  *string           `json:"reviewed_by_email"`
	ReviewedAt       *time.Time        `json:"reviewed_at"`
	Acknowledged     bool              `json:"acknowledged"`
}

// AccessReviewHeaders are the CSV header rows of the sets.
var AccessReviewHeaders = map[string][]string{
	SetRoleHolders: {"user_id", "user_name", "user_email", "user_active", "role_name",
		"since", "granted_by_user_id", "granted_by_email", "source"},
	SetRoleHistory: {"id", "occurred_at", "user_id", "user_name", "user_email", "role_name", "role_mode",
		"action", "actor_user_id", "actor_email", "source", "source_ref"},
	SetTokens: {"id", "name", "owner_id", "owner_name", "owner_email", "owner_suspended",
		"admin_access", "admin_scopes", "expires"},
	SetElevations: {"id", "user_id", "user_email", "requester_user_id", "approver_user_id", "approver_email",
		"path", "level", "reason_code", "ticket", "requested_at", "decision", "denial_reason_code",
		"decided_at", "started_at", "expires_at", "ended_at", "end_reason", "review_state",
		"review_outcome", "reviewed_by_user_id", "reviewed_by_email", "reviewed_at", "acknowledged"},
}

// AccessReviewRow is a row of one set.
type AccessReviewRow interface {
	Record() []string
}

// Record renders the row in AccessReviewHeaders order.
func (h RoleHolder) Record() []string {
	return []string{
		h.UserID.String(), formulaSafe(h.UserName), formulaSafe(h.UserEmail),
		strconv.FormatBool(h.UserActive), formulaSafe(h.RoleName),
		timeCell(h.Since), idCell(h.GrantedByID), textCell(h.GrantedByEmail), textCell(h.Source),
	}
}

// Record renders the row in AccessReviewHeaders order.
func (c RoleChange) Record() []string {
	return []string{
		strconv.FormatInt(c.ID, 10), c.OccurredAt.UTC().Format(time.RFC3339Nano),
		c.UserID.String(), textCell(c.UserName), textCell(c.UserEmail),
		formulaSafe(c.RoleName), c.RoleMode, c.Action,
		idCell(c.ActorUserID), textCell(c.ActorEmail), c.Source, textCell(c.SourceRef),
	}
}

// Record renders the row in AccessReviewHeaders order. Scopes are
// space-separated (a permission name holds no space).
func (t AdminToken) Record() []string {
	return []string{
		t.ID.String(), textCell(t.Name), t.OwnerID.String(),
		formulaSafe(t.OwnerName), formulaSafe(t.OwnerEmail), strconv.FormatBool(t.OwnerSuspended),
		t.AdminAccess, strings.Join(t.AdminScopes, " "), timeCell(t.Expires),
	}
}

// Record renders the row in AccessReviewHeaders order.
func (e Elevation) Record() []string {
	return []string{
		e.ID, e.UserID.String(), textCell(e.UserEmail),
		e.RequesterUserID.String(), idCell(e.ApproverUserID), textCell(e.ApproverEmail),
		e.Path, textCell(e.Level), e.ReasonCode, textCell(e.Ticket),
		e.RequestedAt.UTC().Format(time.RFC3339Nano), textCell(e.Decision), textCell(e.DenialReasonCode),
		timeCell(e.DecidedAt), timeCell(e.StartedAt), timeCell(e.ExpiresAt), timeCell(e.EndedAt),
		textCell(e.EndReason), textCell(e.ReviewState), textCell(e.ReviewOutcome),
		idCell(e.ReviewedByUserID), textCell(e.ReviewedByEmail), timeCell(e.ReviewedAt),
		strconv.FormatBool(e.Acknowledged),
	}
}

func textCell(value *string) string {
	if value == nil {
		return ""
	}
	return formulaSafe(*value)
}

func idCell[T ~[16]byte](value *T) string {
	if value == nil {
		return ""
	}
	return objectids.ObjectID(*value).String()
}

func timeCell(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// AccessReviewCSV streams the rows of one set as RFC 4180 CSV, like
// CSVWriter: a header row, CRLF line ends, a flush every 256 rows.
type AccessReviewCSV struct {
	out  *csv.Writer
	rows int
}

// NewAccessReviewCSV writes the header row of set and returns the writer.
func NewAccessReviewCSV(w io.Writer, set string) (*AccessReviewCSV, error) {
	out := csv.NewWriter(w)
	out.UseCRLF = true
	if err := out.Write(AccessReviewHeaders[set]); err != nil {
		return nil, err
	}
	return &AccessReviewCSV{out: out}, nil
}

// Write writes one row.
func (c *AccessReviewCSV) Write(row AccessReviewRow) error {
	if err := c.out.Write(row.Record()); err != nil {
		return err
	}
	c.rows++
	if c.rows%256 == 0 {
		c.out.Flush()
		return c.out.Error()
	}
	return nil
}

// Close flushes what is buffered.
func (c *AccessReviewCSV) Close() error {
	c.out.Flush()
	return c.out.Error()
}

// Rows is the number of rows written, not counting the header.
func (c *AccessReviewCSV) Rows() int { return c.rows }
