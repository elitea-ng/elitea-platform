package eliteacore

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
)

// ToolkitTypeChecker answers the type rule of one import request
// (toolkits.Handler implements it over the type catalogue): the rule a
// toolkit save applies, so an import cannot create what a save refuses (#4510).
type ToolkitTypeChecker interface {
	ImportTypeChecker() func(ctx context.Context, toolkitType string) error
}

// WithToolkitTypeChecker wires the deployment's toolkit type catalogue into
// the import.
func WithToolkitTypeChecker(checker ToolkitTypeChecker) Option {
	return func(handler *Handler) { handler.toolkitTypes = checker }
}

// ToolkitTypeCheckerWired reports whether the deployment's catalogue is wired
// in: the composition root fails closed when it is not.
func (h *Handler) ToolkitTypeCheckerWired() bool { return h.toolkitTypes != nil }

// toolkitTypeChecker is the wired checker, else the one over the built-in
// types: an unwired handler refuses more, and never skips the check.
func (h *Handler) toolkitTypeChecker() func(ctx context.Context, toolkitType string) error {
	if h.toolkitTypes != nil {
		return h.toolkitTypes.ImportTypeChecker()
	}
	return toolkits.NewHandler(h.pool).ImportTypeChecker()
}

// importToolkitTypeRefusal is the sentence of an import entry whose type a
// save would refuse, or "" when the type passes. A type that could not be
// judged is not called unknown.
func importToolkitTypeRefusal(err error, toolkitType string) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, toolkits.ErrUnknownToolkitType):
		return fmt.Sprintf("Import function has been failed: unknown toolkit type %q", toolkitType)
	default:
		return "Import function has been failed: the toolkit types cannot be checked now, try again later"
	}
}
