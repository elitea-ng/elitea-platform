// Package indexschedule owns the current index schedule PATCH contract.
//
// It deliberately does not own schedule discovery or execution. Main persists
// the exact nested schedule shape consumed by the current contract; the
// platform scheduling adapter reads that same shape.
package indexschedule

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"time"
)

const (
	MaxCronBytes            = 256
	MaxTimezoneBytes        = 256
	MaxIndexMetaIDBytes     = 4 << 10
	MaxCredentialTitleBytes = 4 << 10
	DailyProbeFirings       = 32
)

var (
	ErrInvalidRequest         = errors.New("invalid index schedule request")
	ErrInvalidCron            = errors.New("invalid cron expression")
	ErrFrequencyAboveDaily    = errors.New("frequency cannot be more than once per day")
	ErrInvalidTimezone        = errors.New("invalid schedule timezone")
	ErrToolkitNotFound        = errors.New("schedule toolkit was not found")
	ErrInvalidToolkit         = errors.New("schedule toolkit is invalid")
	ErrScheduleUnavailable    = errors.New("index schedule storage is unavailable")
	ErrScheduleResultTooLarge = errors.New("index schedule metadata exceeds its limit")
)

type Credentials struct {
	// Private is nullable because the current Pydantic contract preserves an
	// explicitly supplied JSON null. The HTTP decoder supplies false when the
	// field is omitted, matching the current model default.
	Private     *bool  `json:"private"`
	EliteaTitle string `json:"elitea_title"`
}

// Update is transport-decoded input after authentication and project RBAC.
// RequestedUserID is the zero id when the payload omits user_id: the schedule
// of the project.
type Update struct {
	ProjectID       objectids.ProjectID
	ActorUserID     objectids.UserID
	ToolkitID       objectids.ToolkitID
	IndexMetaID     string
	Cron            string
	Enabled         bool
	RequestedUserID objectids.UserID
	Credentials     *Credentials
	Timezone        string
}

// Schedule is the exact current object persisted below
// meta.indexes_meta[indexMetaID].schedules[userID].
type Schedule struct {
	Cron        string           `json:"cron"`
	Enabled     bool             `json:"enabled"`
	Credentials *Credentials     `json:"credentials"`
	CreatedBy   objectids.UserID `json:"created_by"`
	Timezone    string           `json:"timezone"`
	LastRun     string           `json:"last_run"`
}

// projectScheduleKey is the key of the schedule of the project, the one that
// names no user, below meta.indexes_meta[indexMetaID].schedules.
const projectScheduleKey = "-1"

// ScheduleKey is the key a schedule is stored under: the GUID of the user, or
// the key of the project for no user.
func ScheduleKey(userID objectids.UserID) string {
	if userID.IsZero() {
		return projectScheduleKey
	}
	return userID.String()
}

// ParseScheduleKey reads a key ScheduleKey wrote. ok is false for any other
// text.
func ParseScheduleKey(key string) (userID objectids.UserID, ok bool) {
	if key == projectScheduleKey {
		return objectids.UserID{}, true
	}
	return objectids.Param[objectids.UserID](key)
}

type Mutation struct {
	ProjectID       objectids.ProjectID
	ActorUserID     objectids.UserID
	ToolkitID       objectids.ToolkitID
	IndexMetaID     string
	RequestedUserID objectids.UserID
	Schedule        Schedule
}

type MutationResult struct {
	IndexesMeta     map[string]any
	EffectiveUserID objectids.UserID
}

type Store interface {
	Patch(context.Context, Mutation) (MutationResult, error)
}

type Service struct {
	store Store
	now   func() time.Time
}

func NewService(store Store) (*Service, error) {
	return newService(store, time.Now)
}

func newService(store Store, now func() time.Time) (*Service, error) {
	if store == nil || now == nil {
		return nil, errors.New("index schedule dependencies are required")
	}
	return &Service{store: store, now: now}, nil
}

func (service *Service) Update(
	ctx context.Context,
	update Update,
) (MutationResult, error) {
	if service == nil || service.store == nil || service.now == nil || ctx == nil ||
		!update.ProjectID.Valid() ||
		!update.ActorUserID.Valid() ||
		!update.ToolkitID.Valid() ||
		!validIndexMetaID(update.IndexMetaID) {
		return MutationResult{}, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return MutationResult{}, err
	}
	normalizedCron, err := ValidateUpdateCron(update.Cron)
	if err != nil {
		return MutationResult{}, err
	}
	if err := ValidateTimezone(update.Timezone); err != nil {
		return MutationResult{}, err
	}
	if update.Credentials != nil &&
		(len(update.Credentials.EliteaTitle) > MaxCredentialTitleBytes ||
			strings.ContainsRune(update.Credentials.EliteaTitle, '\x00')) {
		return MutationResult{}, ErrInvalidRequest
	}
	// A positive schedule key selects a personal credential scope. Only the
	// authenticated owner may select that scope; no user is the project/team
	// schedule key. Trusting an arbitrary caller-supplied user ID would allow
	// one project member to redeem another member's private configuration.
	if !update.RequestedUserID.IsZero() &&
		update.RequestedUserID != update.ActorUserID {
		return MutationResult{}, ErrInvalidRequest
	}

	return service.store.Patch(ctx, Mutation{
		ProjectID:       update.ProjectID,
		ActorUserID:     update.ActorUserID,
		ToolkitID:       update.ToolkitID,
		IndexMetaID:     update.IndexMetaID,
		RequestedUserID: update.RequestedUserID,
		Schedule: Schedule{
			Cron:        normalizedCron,
			Enabled:     update.Enabled,
			Credentials: cloneCredentials(update.Credentials),
			CreatedBy:   update.ActorUserID,
			Timezone:    update.Timezone,
			LastRun:     formatCurrentUTC(service.now()),
		},
	})
}

func validIndexMetaID(value string) bool {
	return value != "" && len(value) <= MaxIndexMetaIDBytes &&
		!strings.ContainsAny(value, "\x00\r\n/")
}

func cloneCredentials(value *Credentials) *Credentials {
	if value == nil {
		return nil
	}
	cloned := *value
	if value.Private != nil {
		private := *value.Private
		cloned.Private = &private
	}
	return &cloned
}

func formatCurrentUTC(value time.Time) string {
	value = value.UTC().Truncate(time.Microsecond)
	if value.Nanosecond() == 0 {
		return value.Format("2006-01-02T15:04:05+00:00")
	}
	return value.Format("2006-01-02T15:04:05.000000+00:00")
}
