package assistantproject_test

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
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

// guarded says whether a query carries the admin assistant's hidden-project
// fragment (assistantproject.NotHidden or Hidden), or reads the marker table.
func guarded(text string) bool {
	return strings.Contains(text, "assistantproject.") || strings.Contains(text, "admin_assistant_project")
}

// summary is the first words of a statement, whitespace collapsed: what names
// a reviewed query in testdata/reviewed_project_queries.txt.
func summary(text string) string {
	text = strings.Trim(strings.TrimSpace(text), "`\"")
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 70 {
		text = text[:70]
	}
	// A cut that lands on a space leaves no trailing space: the list file is read trimmed.
	return strings.TrimSpace(text)
}

// goQueries lists the statements of a Go file that name the project table, as
// the file and the first words of the statement: a statement is the string
// literal that names the table together with the expression it is part of (the
// concatenation, the call that takes it as an argument), because the fragment
// is concatenated next to it or passed beside it.
func goQueries(t *testing.T, path, rel string, raw []byte) (unguarded []string) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, raw, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var parents []ast.Node
	seen := map[token.Pos]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		if literal, ok := n.(*ast.BasicLit); ok && literal.Kind == token.STRING && projectTable.MatchString(literal.Value) {
			top := ast.Node(literal)
			for i := len(parents) - 1; i >= 0; i-- {
				switch parent := parents[i].(type) {
				case *ast.BinaryExpr, *ast.CallExpr, *ast.ParenExpr:
					top = parent
					continue
				}
				break
			}
			if !seen[top.Pos()] {
				seen[top.Pos()] = true
				text := string(raw[fset.Position(top.Pos()).Offset:fset.Position(top.End()).Offset])
				if !guarded(text) {
					unguarded = append(unguarded, rel+" :: "+summary(literal.Value))
				}
			}
		}
		parents = append(parents, n)
		return true
	})
	return unguarded
}

// sqlQueries lists the named queries of a .sql file that name the project table.
func sqlQueries(rel string, raw []byte) (unguarded []string) {
	blocks := regexp.MustCompile(`(?m)^-- name:`).Split(string(raw), -1)
	for i, block := range blocks {
		if !projectTable.MatchString(block) || guarded(block) {
			continue
		}
		name := "(file)"
		if i > 0 {
			name = summary(strings.SplitN(block, "\n", 2)[0])
		}
		unguarded = append(unguarded, rel+" :: "+name)
	}
	return unguarded
}

// TestEveryQueryOfTheProjectTableIsGuardedOrReviewed pins the rule of the hidden
// project, query by query: a query that ENUMERATES projects leaves it out (the
// statement then names assistantproject), and any other statement that names the
// project table is listed in testdata/reviewed_project_queries.txt as a lookup by
// an id the caller already holds, a member-scoped read, the provisioning pipeline
// or a maintenance pass. A file that holds one reviewed query and one new
// enumeration fails on the new one. A new statement cannot arrive unreviewed.
func TestEveryQueryOfTheProjectTableIsGuardedOrReviewed(t *testing.T) {
	reviewed := map[string]int{}
	for _, entry := range readList(t, "testdata/reviewed_project_queries.txt") {
		reviewed[entry]++
	}
	root := filepath.Join("..", "..", "..", "..", "internal")
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := d.Name()
		sep := string(filepath.Separator)
		if strings.HasSuffix(name, "_test.go") || strings.Contains(path, sep+"sqlcgen"+sep) ||
			strings.Contains(path, sep+"schema"+sep) || strings.Contains(path, sep+"migrations"+sep) ||
			(!strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".sql")) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(name, ".sql") {
			found = append(found, sqlQueries(rel, raw)...)
		} else {
			found = append(found, goQueries(t, path, rel, raw)...)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	for _, query := range found {
		if reviewed[query] == 0 {
			t.Errorf("a query of the project table is not reviewed: %s\n"+
				"leave the console assistant's hidden project out of it (assistantproject.NotHidden) if it enumerates "+
				"projects, or list the line above in testdata/reviewed_project_queries.txt", query)
			continue
		}
		reviewed[query]--
	}
	stale := []string{}
	for query, left := range reviewed {
		if left > 0 {
			stale = append(stale, query)
		}
	}
	sort.Strings(stale)
	for _, query := range stale {
		t.Errorf("listed as reviewed but no longer a query of the project table without the fragment: remove the line %s", query)
	}
}

func readList(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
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
