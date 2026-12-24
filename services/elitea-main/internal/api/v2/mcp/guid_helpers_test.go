package mcp

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// guidText is the canonical text of the test GUID for the number n: what an
// argument or a JSON body carries where the number of a row once stood.
func guidText(n uint64) string { return objectids.ObjectIDFromTestNumber(n).String() }
