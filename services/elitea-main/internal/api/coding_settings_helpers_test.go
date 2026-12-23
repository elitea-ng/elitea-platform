package api

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// wireCodingSettings installs the coding_clients section the tests of this
// package read: the stored rows are values, and nothing else. The wiring is
// undone when the test ends. It returns a function that replaces the rows, so
// a test can switch a resource off in the middle of a run.
func wireCodingSettings(t *testing.T, boot codingclients.Boot, values platformconfig.Values) func(platformconfig.Values) {
	t.Helper()
	current := values
	codingclients.Wire(func(context.Context, codingclients.Querier) (platformconfig.Values, error) {
		return current, nil
	}, boot, nil)
	t.Cleanup(func() { codingclients.Wire(nil, codingclients.Boot{}, nil) })
	return func(next platformconfig.Values) { current = next }
}

// openCodingSettings opens both coding resources with the native issuer.
func openCodingSettings(t *testing.T) func(platformconfig.Values) {
	t.Helper()
	return wireCodingSettings(t, codingclients.Boot{Issuer: codingmeta.IssuerNative}, platformconfig.Values{
		codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelEnabled: true,
	})
}
