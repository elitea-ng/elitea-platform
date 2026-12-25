package evaluation_test

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// oid is the text of the test object id n.
func oid(n uint64) string { return objectids.ObjectIDFromTestNumber(n).String() }
