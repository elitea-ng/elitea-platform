package repos

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// evalID is the text of the test object id n of an evaluation object.
func evalID(n uint64) string { return objectids.ObjectIDFromTestNumber(n).String() }

// evalCall is the attribution id of a model call of a run for one case.
func evalCall(run uint64, role string, item uint64) string {
	return "eval:" + evalID(run) + ":" + role + ":" + evalID(item)
}
