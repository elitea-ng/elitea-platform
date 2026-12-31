package objectkeys

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots/conformance"
)

// The vault key ring is a root like the others: it passes the suite that every
// provider passes. It has no network, so the cases about faults are not part of it.
func TestTheRingPassesTheRootConformanceSuite(t *testing.T) {
	conformance.RunWith(t, conformance.Capabilities{}, func(t *testing.T) conformance.Subject {
		return conformance.Subject{Root: ringRoot(t, legacyRing())}
	})
}
