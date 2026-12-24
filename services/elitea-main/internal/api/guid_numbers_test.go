package api

import (
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// projectOf names the project a fixture numbers n by its GUID. Tests keep a
// small number as a handle for a project, and the database holds the GUID.
func projectOf(n int) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(uint64(n)) }

// projectTexts is projectOf for a list, as the text array a SQL `uuid[]` takes.
func projectTexts(numbers ...int) []string {
	out := make([]string, len(numbers))
	for i, n := range numbers {
		out[i] = projectOf(n).String()
	}
	return out
}

// numberOfProject is the reverse of projectOf for the ids a test numbered.
func numberOfProject(id objectids.ProjectID) int {
	n, err := strconv.Atoi(strings.TrimLeft(id.String()[24:], "0"))
	if err != nil {
		return 0
	}
	return n
}

// schemaOfProject is the tenant schema of the project a fixture numbers n.
func schemaOfProject(n int) string {
	return "p_" + strings.ReplaceAll(projectOf(n).String(), "-", "")
}
