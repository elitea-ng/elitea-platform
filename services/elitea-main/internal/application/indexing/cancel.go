package indexing

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidCurrentIndexCancel = errors.New("invalid current index cancel request")
	ErrCurrentIndexCancelFailed  = errors.New("current index cancellation is unavailable")
)

// CurrentIndexCancelRequest identifies one admitted Go index execution. The
// execution ID shape intentionally excludes current Arbiter UUID task IDs so
// the compatibility router can send each task to its owning runtime.
type CurrentIndexCancelRequest struct {
	ProjectID   objectids.ProjectID
	ToolkitID   objectids.ToolkitID
	IndexName   string
	ExecutionID string
}

func (r CurrentIndexCancelRequest) Validate() error {
	if r.ProjectID <= 0 || r.ProjectID > math.MaxInt32 ||
		r.ToolkitID <= 0 || r.ToolkitID > math.MaxInt32 ||
		!validCurrentIndexCancelName(r.IndexName) ||
		!validCurrentIndexExecutionID(r.ExecutionID) {
		return ErrInvalidCurrentIndexCancel
	}
	return nil
}

type CurrentIndexCancellationStore interface {
	RequestCurrentIndexCancellation(context.Context, CurrentIndexCancelRequest) (bool, error)
}

// RegistryRunStopper ends the index registry row of a stopped run
// (indexregistry.StopRun). The Postgres implementation is
// infra/db/repos.IndexRegistryRepository.
type RegistryRunStopper interface {
	StopRegistryRun(context.Context, CurrentIndexCancelRequest) (bool, error)
}

// CurrentIndexCancellationService records cancellation intent on the job and
// then ends the index's registry row. The execution owner still observes
// desired_state and performs fenced settlement; an HTTP request never
// interrupts worker code. The registry row no longer waits for that
// settlement (issue 3428): a run whose worker never reached a check, or a
// row whose job had already ended, used to stay `in_progress` after Stop.
type CurrentIndexCancellationService struct {
	store    CurrentIndexCancellationStore
	registry RegistryRunStopper
}

func NewCurrentIndexCancellationService(
	store CurrentIndexCancellationStore,
	registry RegistryRunStopper,
) (*CurrentIndexCancellationService, error) {
	if store == nil {
		return nil, errors.New("current index cancellation store is required")
	}
	if registry == nil {
		return nil, errors.New("current index registry stopper is required")
	}
	return &CurrentIndexCancellationService{store: store, registry: registry}, nil
}

// Cancel reports whether this call changed the durable desired state. A false
// result is a successful idempotent no-op and is intentionally not an error.
// Either way the registry row is then ended as indexregistry.StopRun says, so
// a retried Stop also finishes a row an earlier attempt left `in_progress`.
func (s *CurrentIndexCancellationService) Cancel(
	ctx context.Context,
	request CurrentIndexCancelRequest,
) (bool, error) {
	if s == nil || s.store == nil || s.registry == nil || ctx == nil {
		return false, ErrInvalidCurrentIndexCancel
	}
	if err := request.Validate(); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	transitioned, err := s.store.RequestCurrentIndexCancellation(ctx, request)
	if err != nil {
		return false, cancelFailure(ctx, err)
	}
	// Two transactions, not one: the job's desired state is committed first.
	// A failure here answers an error with the Stop already recorded; a retry
	// is safe and finishes the row, because the registry step runs again
	// whether or not the desired state changes (StopRun reads the job's
	// desired state, not this call's transition).
	if _, err := s.registry.StopRegistryRun(ctx, request); err != nil {
		return false, cancelFailure(ctx, err)
	}
	return transitioned, nil
}

// cancelFailure keeps a context end recognisable and hides every other store
// error behind ErrCurrentIndexCancelFailed.
func cancelFailure(ctx context.Context, err error) error {
	if contextError := ctx.Err(); contextError != nil {
		return contextError
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ErrCurrentIndexCancelFailed
}

func validCurrentIndexCancelName(value string) bool {
	length := utf8.RuneCountInString(value)
	return length >= 1 &&
		length <= MaxCurrentIndexNameRunes &&
		utf8.ValidString(value) &&
		strings.TrimSpace(value) != "" &&
		!strings.ContainsAny(value, "\x00\r\n")
}

func validCurrentIndexExecutionID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for index := range value {
		character := value[index]
		if (character < '0' || character > '9') &&
			(character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
