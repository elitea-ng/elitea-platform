package skilltrust

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestForeign(t *testing.T) {
	t.Parallel()
	project := func(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }
	cases := []struct {
		name          string
		parent        string
		project       objectids.ProjectID
		wantPublisher objectids.ProjectID
		wantForeign   bool
	}{
		{"no lineage", "", project(7), objectids.ProjectID{}, false},
		{"null lineage", "null", project(7), objectids.ProjectID{}, false},
		{"forked from another project", project(1).String(), project(7), project(1), true},
		{"parent is this project", project(7).String(), project(7), objectids.ProjectID{}, false},
		{"malformed lineage reads as foreign", "abc", project(7), objectids.ProjectID{}, true},
		{"a number reads as foreign", "1", project(7), objectids.ProjectID{}, true},
		{"nil GUID reads as foreign", "00000000-0000-0000-0000-000000000000", project(7), objectids.ProjectID{}, true},
		{"upper case reads as foreign", "00000000-0000-0000-0000-00000000001A", project(7), objectids.ProjectID{}, true},
		{"whitespace", " " + project(1).String() + " ", project(7), project(1), true},
	}
	for _, tc := range cases {
		publisher, foreign := Foreign(tc.parent, tc.project)
		if publisher != tc.wantPublisher || foreign != tc.wantForeign {
			t.Errorf("%s: Foreign(%q, %s) = (%s, %v), want (%s, %v)",
				tc.name, tc.parent, tc.project, publisher, foreign, tc.wantPublisher, tc.wantForeign)
		}
	}
}

func TestTrustedIsPerRevision(t *testing.T) {
	t.Parallel()
	const text = "Review the diff."
	trusted := []string{Revision(text)}

	if Trusted(text, nil) {
		t.Fatal("a foreign skill with no trust record is not trusted")
	}
	if !Trusted(text, trusted) {
		t.Fatal("a foreign skill whose current revision is trusted is trusted")
	}
	if Trusted(text+" Then merge it.", trusted) {
		t.Fatal("a changed text is a new revision and is untrusted again")
	}
}

// The digest is the value the worker freezes; a drift would make every trust
// record miss.
func TestRevisionIsTheHexSHA256(t *testing.T) {
	t.Parallel()
	const want = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" // sha256("")
	if got := Revision(""); got != want {
		t.Fatalf("Revision(\"\") = %s, want %s", got, want)
	}
}
