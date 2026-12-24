package inventoryrefresh

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Confirmation is what a person confirmed for one source: the digest of the
// source's entry and the fingerprint of where its toolkit reads from. The
// poller puts it on the context of its in-process request to the Inventory
// facade, and the facade compares it with the exact rows it expands, before
// any credential is decrypted. The key is unexported, so only code in this
// process can set it: no header, query or body field of a request can.
type Confirmation struct {
	SourceID    objectids.ToolkitID
	ScopeHash   string
	Fingerprint string
}

type confirmationKey struct{}

// WithConfirmation marks ctx with the confirmation the run is allowed under.
func WithConfirmation(ctx context.Context, c Confirmation) context.Context {
	return context.WithValue(ctx, confirmationKey{}, c)
}

// ConfirmationFrom answers the confirmation an in-process caller set.
func ConfirmationFrom(ctx context.Context) (Confirmation, bool) {
	c, ok := ctx.Value(confirmationKey{}).(Confirmation)
	return c, ok
}

// Check compares the rows an expansion has just read with the confirmation.
// owner is the Inventory toolkit's settings, source the source toolkit's type
// and settings. A difference refuses: ErrNotConfirmed for the source's entry,
// ErrSourceChanged for the toolkit it reads from. The run is only for the
// source that was confirmed: any other id is refused as not confirmed.
func (c Confirmation) Check(sourceID objectids.ToolkitID, owner map[string]any, sourceType string, source map[string]any) error {
	if sourceID != c.SourceID || c.ScopeHash == "" || ScopeHash(owner, sourceID) != c.ScopeHash {
		return ErrNotConfirmed
	}
	if c.Fingerprint == "" || Fingerprint(sourceType, source) != c.Fingerprint {
		return ErrSourceChanged
	}
	return nil
}

// Confirm holds an automatic refresh to what a person confirmed. Only the
// poller, in this process, can put a Confirmation on the context; a call
// without one, a person's own run, is not held to anything here. It compares
// the exact rows the expansion has read, so a change made after the poll read
// them is caught, and it runs before the credential is decrypted.
func Confirm(ctx context.Context, sourceID objectids.ToolkitID, owner map[string]any, sourceType string, source map[string]any) error {
	confirmation, ok := ConfirmationFrom(ctx)
	if !ok {
		return nil
	}
	return confirmation.Check(sourceID, owner, sourceType, source)
}
