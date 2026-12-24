package signaltest

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// The ids the fixtures of this package name. They are version 4 GUIDs, as the
// security audit chain requires.
var (
	fixtureProject = objectids.V4FromTestNumber[objectids.ProjectID](7)
	fixtureAgent   = objectids.V4FromTestNumber[objectids.ApplicationID](31)
)
