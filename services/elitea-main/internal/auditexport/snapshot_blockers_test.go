package auditexport

import (
	"strings"
	"testing"
	"time"
)

// The text of a timed-out visibility wait names each blocking backend: pid,
// application, state, transaction age and the query cut to 200 characters,
// with its white space folded.
func TestDescribeBlockersNamesTheBackend(t *testing.T) {
	long := "SELECT 1 FROM t\n  WHERE " + strings.Repeat("x", 300)
	got := describeBlockers([]snapshotBlocker{
		{PID: 4242, Application: "auditexport.test", State: "idle in transaction", XactAge: 12345 * time.Millisecond, Query: long},
		{PID: 7, Application: "", State: "active", XactAge: time.Second, Query: "SELECT pg_sleep(30)"},
	})
	for _, want := range []string{
		`pid 4242 application "auditexport.test" state "idle in transaction" transaction open 12.345s`,
		`query "SELECT 1 FROM t WHERE xxx`,
		`pid 7 application "" state "active" transaction open 1s query "SELECT pg_sleep(30)"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q does not contain %q", got, want)
		}
	}
	first := got[strings.Index(got, `query "`)+len(`query "`):]
	first = first[:strings.Index(first, `"`)]
	if r := []rune(first); len(r) != blockerQueryLimit+3 || !strings.HasSuffix(first, "...") {
		t.Fatalf("the query is not cut to %d characters: %d %q", blockerQueryLimit, len(r), first)
	}
	if got := describeBlockers(nil); !strings.Contains(got, "no other backend") {
		t.Fatalf("no blocker: %q", got)
	}
}
