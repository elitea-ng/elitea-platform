package llmproxy

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// pid is the project id of a test number (the zero id for 0).
func pid(n uint64) objectids.ProjectID {
	if n == 0 {
		return objectids.ProjectID{}
	}
	return objectids.ProjectIDFromTestNumber(n)
}

func mustProject(text string) objectids.ProjectID {
	id, err := objectids.ParseProjectID(text)
	if err != nil {
		panic(err)
	}
	return id
}
