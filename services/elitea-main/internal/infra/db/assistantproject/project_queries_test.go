package assistantproject_test

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// projectTable matches a query that names the project table.
var projectTable = regexp.MustCompile(`(?i)\b(FROM|JOIN)\s+(centry\.)?project\b`)

// TestEveryFileThatQueriesProjectsIsReviewed pins the rule of the hidden
// project: a query that ENUMERATES projects leaves it out (the file then names
// assistantproject), and any other file that names the project table is listed
// in testdata/reviewed_project_queries.txt as a lookup by an id the caller
// already holds, a member-scoped read, the provisioning pipeline or a
// maintenance pass. A new file cannot arrive unreviewed.
func TestEveryFileThatQueriesProjectsIsReviewed(t *testing.T) {
	reviewed := readList(t, "testdata/reviewed_project_queries.txt")
	root := filepath.Join("..", "..", "..", "..", "internal")
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := d.Name()
		if strings.HasSuffix(name, "_test.go") || strings.Contains(path, string(filepath.Separator)+"sqlcgen"+string(filepath.Separator)) ||
			strings.Contains(path, string(filepath.Separator)+"schema"+string(filepath.Separator)) ||
			strings.Contains(path, string(filepath.Separator)+"migrations"+string(filepath.Separator)) ||
			(!strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".sql")) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !projectTable.Match(raw) || strings.Contains(string(raw), "assistantproject.") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		found = append(found, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	listed := map[string]bool{}
	for _, f := range reviewed {
		listed[f] = true
	}
	for _, f := range found {
		if !listed[f] {
			t.Errorf("%s queries the project table and is not reviewed: leave the admin assistant's hidden project out "+
				"(assistantproject.NotHidden) if it enumerates projects, or list it in testdata/reviewed_project_queries.txt", f)
		}
		delete(listed, f)
	}
	for f := range listed {
		t.Errorf("%s is listed as reviewed but no longer queries the project table without the fragment: remove the line", f)
	}
}

func readList(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var out []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}
