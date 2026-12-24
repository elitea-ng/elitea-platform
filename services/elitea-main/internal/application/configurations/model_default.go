package configurations

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// CurrentModelDefaultSelection is the typed internal form of the current
// Configurations default-model Vault update.
type CurrentModelDefaultSelection struct {
	ProjectID       objectids.ProjectID
	Name            string
	TargetProjectID objectids.ProjectID
	Section         string
}
