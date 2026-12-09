package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// supportRefBodyField finds a support_ref that is a field of an encoded body:
// a JSON struct tag or a map literal key. A log attribute
// (slog.String("support_ref", ...)) or a switch case on an attribute key is
// a log line, not a body, and is not matched.
var supportRefBodyField = regexp.MustCompile(`json:"support_ref[,"]|(?m)(^|[{,])\s*"support_ref"\s*:`)

// traceIDBodyField is the same shape for trace_id.
var traceIDBodyField = regexp.MustCompile(`json:"trace_id[,"]|(?m)(^|[{,])\s*"trace_id"\s*:`)

// knownSupportRefWriters are the Go files of Main's error writers that put
// support_ref in a body. A new one must also carry trace_id (ADR-0058 E8.20)
// and be added here, so the review sees it.
var knownSupportRefWriters = []string{
	"libs/go/faults/httperr/write.go",
	"services/elitea-main/internal/api/generated/api.gen.go",
}

// TestEveryErrorBodyWithASupportRefAlsoCarriesTheTraceID is the guard of
// ADR-0058 E8.20: every Main error writer that answers support_ref also
// answers trace_id, so a client error can be joined to its trace whenever
// the client shows the reference.
func TestEveryErrorBodyWithASupportRefAlsoCarriesTheTraceID(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, dir := range []string{"services/elitea-main", "libs/go/faults"} {
		walkErr := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "node_modules" || entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !supportRefBodyField.Match(data) {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			found = append(found, rel)
			if !traceIDBodyField.Match(data) {
				t.Errorf("%s writes support_ref in a body but no trace_id beside it (ADR-0058 E8.20)", rel)
			}
			return nil
		})
		if walkErr != nil {
			t.Fatal(walkErr)
		}
	}
	sort.Strings(found)
	want := append([]string(nil), knownSupportRefWriters...)
	sort.Strings(want)
	if strings.Join(found, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the error writers that answer support_ref changed:\n got: %v\nwant: %v\nadd trace_id to a new writer and list it in knownSupportRefWriters", found, want)
	}
}
