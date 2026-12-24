package repos

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Test ids of the delegation, nesting and child-scope tests: the number only
// tells the ids apart, it is not an identifier.

func nv(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

func na(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

func pn(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }

func tn(n uint64) objectids.ToolkitID { return objectids.ToolkitIDFromTestNumber(n) }

func skn(n uint64) objectids.SkillID { return objectids.SkillIDFromTestNumber(n) }

func svn(n uint64) objectids.SkillVersionID { return objectids.SkillVersionIDFromTestNumber(n) }

func cn(n uint64) objectids.ConversationID { return objectids.ConversationIDFromTestNumber(n) }

func on(n uint64) objectids.ObjectID { return objectids.ObjectIDFromTestNumber(n) }

// tq writes the tenant schema of project 1 (the schema the shared PostgreSQL
// template migrates) into a statement that spells it `p_1.`.
func tq(statement string) string {
	quoted, err := tenantschema.Quote(pn(1).String())
	if err != nil {
		panic(err)
	}
	return strings.ReplaceAll(statement, "p_1.", quoted+".")
}

// toolkitKey is the key a grant set gives a toolkit: "toolkit:<GUID>".
func toolkitKey(n uint64) string { return "toolkit:" + tn(n).String() }

// guidText is the canonical text of test number n, for statements that cannot
// bind a typed id (multi-statement fixtures).
func guidText(n uint64) string { return objectids.ObjectIDFromTestNumber(n).String() }

// mustVersionID reads the GUID text a version carries on the wire.
func mustVersionID(t *testing.T, text string) objectids.ApplicationVersionID {
	t.Helper()
	id, err := objectids.ParseApplicationVersionID(text)
	if err != nil {
		t.Fatalf("not a version GUID %q: %v", text, err)
	}
	return id
}

// mustAppID reads the GUID text an application carries on the wire.
func mustAppID(t *testing.T, text string) objectids.ApplicationID {
	t.Helper()
	id, err := objectids.ParseApplicationID(text)
	if err != nil {
		t.Fatalf("not an application GUID %q: %v", text, err)
	}
	return id
}
