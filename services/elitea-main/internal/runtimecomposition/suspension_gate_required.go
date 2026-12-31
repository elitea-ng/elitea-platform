package runtimecomposition

import (
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

// requireSuspensionGate returns the kill switch's gate, or an error when the
// composition was given none. A place that starts a saved agent as the child
// of another run is built with the gate or not at all, so a missing gate stops
// startup instead of leaving that place unchecked.
func requireSuspensionGate(gate *safety.Gate, place string) (*safety.Gate, error) {
	if gate == nil {
		return nil, fmt.Errorf("construct %s: %w", place, errSuspensionGateMissing)
	}
	return gate, nil
}

var errSuspensionGateMissing = errors.New("the execution suspension gate is required")
