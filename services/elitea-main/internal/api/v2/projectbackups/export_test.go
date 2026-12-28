package projectbackups

// HoldPreviewSlot takes the slot of a person in the gate of previews and
// restores, and answers the function that gives it back. For tests of the
// "busy" answer.
func (h *Handler) HoldPreviewSlot(person string) (release func(), ok bool) {
	if !h.gate.enter(person) {
		return nil, false
	}
	return func() { h.gate.leave(person) }, true
}
