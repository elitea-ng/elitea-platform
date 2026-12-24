package runcaps

import "strconv"

// internalTestNumber is the number a test id was built from (the last twelve digits of
// objectids.<Kind>IDFromTestNumber(n)), so a fake can keep its fixtures keyed
// by the small numbers the test reads.
func internalTestNumber(id interface{ String() string }) int64 {
	text := id.String()
	n, err := strconv.ParseInt(text[len(text)-12:], 10, 64)
	if err != nil {
		panic("not a test id: " + text)
	}
	return n
}
