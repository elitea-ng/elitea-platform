package toolkits

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
)

var (
	// ErrUnknownToolkitType is a type no catalogue source of this deployment
	// describes: the save refuses it 400, and so does an import (#4510).
	ErrUnknownToolkitType = errors.New(errUnknownToolkitType)
	// ErrToolkitTypesUnavailable is a type that could not be judged because a
	// schema source could not be read: the save answers 503, and an import
	// does not call the type unknown.
	ErrToolkitTypesUnavailable = errors.New("toolkit type schemas are unavailable")
)

// ImportTypeChecker is the rule a toolkit type must pass before an import
// writes a row of it: the one a save of the same type is judged by
// (writeSchemaFor), not a second copy of the type list. Take one per request:
// it reads each schema source once, however many toolkits the request holds.
//
// The returned function answers nil for a type a save accepts,
// ErrUnknownToolkitType for a type none of the sources describes, and
// ErrToolkitTypesUnavailable when a source cannot be read.
func (h *Handler) ImportTypeChecker() func(ctx context.Context, toolkitType string) error {
	once := h.withSchemasReadOnce()
	return func(ctx context.Context, toolkitType string) error {
		_, failure := once.writeSchemaFor(ctx, toolkitType)
		if failure == nil {
			return nil
		}
		if failure.status == http.StatusBadRequest {
			return ErrUnknownToolkitType
		}
		slog.ErrorContext(ctx, "toolkit import: the type schemas cannot be read",
			"toolkit_type", toolkitType, "reason", failure.message)
		return ErrToolkitTypesUnavailable
	}
}
