package eliteacore

// The toolkit target scope on the routes that write a toolkit row without the
// toolkit form: an import, a fork of an agent and the apply of an agent file
// (ADR-0044 amendment 2, A2.3). Under `required` a toolkit of a family that can
// write is written only with a list of allowed targets, as a save of the form
// is. A toolkit the person chose to reuse is not written and is not judged.

import (
	"context"
	"errors"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// errToolkitTargetsRequired is a toolkit the platform will not store without a
// list of allowed targets. Its text is the sentence an import entry shows.
var errToolkitTargetsRequired = errors.New("the platform requires a list of allowed targets for this toolkit type")

// errToolkitTargetScopeUnreadable is a setting that could not be read: nothing
// is written on a guess.
var errToolkitTargetScopeUnreadable = errors.New("the platform setting for allowed targets could not be read, try again later")

// toolkitTargetScopeRefusal answers nil when a toolkit of this type and
// settings may be written, else one of the two errors above. A family that
// cannot write, or a toolkit with a list, never reads the setting.
func (h *Handler) toolkitTargetScopeRefusal(ctx context.Context, toolkitType string, settings map[string]any) error {
	if !toolkittargets.MissingRequired(toolkitType, settings) {
		return nil
	}
	scope, err := h.connectors.TargetScope(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "toolkit target scope: read failed; refusing the write", "toolkit_type", toolkitType, "err", err)
		return errToolkitTargetScopeUnreadable
	}
	if scope != platformconfig.ToolkitTargetScopeRequired {
		return nil
	}
	return errToolkitTargetsRequired
}
