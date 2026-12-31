package encstore

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The refusals that the limit holds back are counted and told with the next
// signal, so a reader of the ledger sees that there were more.
func TestTheSignalLimitCountsWhatItHoldsBack(t *testing.T) {
	limit := newSignalLimit()
	project := objectids.ProjectIDFromTestNumber(1)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	if ok, n := limit.allow(project, objcrypt.ClassArtifacts, "object_key_mismatch", now); !ok || n != 0 {
		t.Fatalf("first: ok=%v suppressed=%d, want true 0", ok, n)
	}
	for i := 1; i <= 7; i++ {
		if ok, _ := limit.allow(project, objcrypt.ClassArtifacts, "object_key_mismatch", now.Add(time.Duration(i)*time.Second)); ok {
			t.Fatalf("a signal went inside the minute (%d)", i)
		}
	}
	if ok, n := limit.allow(project, objcrypt.ClassArtifacts, "object_key_mismatch", now.Add(2*time.Minute)); !ok || n != 7 {
		t.Fatalf("after the minute: ok=%v suppressed=%d, want true 7", ok, n)
	}
	if ok, n := limit.allow(project, objcrypt.ClassArtifacts, "object_key_mismatch", now.Add(4*time.Minute)); !ok || n != 0 {
		t.Fatalf("the count restarts: ok=%v suppressed=%d, want true 0", ok, n)
	}
}
