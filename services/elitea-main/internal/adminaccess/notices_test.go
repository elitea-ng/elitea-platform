package adminaccess_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

func TestNoticeRetryDelayDoublesUpToAnHour(t *testing.T) {
	for attempt, want := range map[int]time.Duration{
		0: time.Minute, 1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute,
		7: 60 * time.Minute, 8: time.Hour, 1000: time.Hour,
	} {
		if got := adminaccess.NoticeRetryDelay(attempt); got != want {
			t.Errorf("NoticeRetryDelay(%d) = %s, want %s", attempt, got, want)
		}
	}
}

func TestNoticeNoApprover(t *testing.T) {
	for path, want := range map[string]bool{
		adminaccess.ElevationPathSelf: true, adminaccess.ElevationPathSealed: true, adminaccess.ElevationPathApproved: false,
	} {
		if got := (adminaccess.Notice{Path: path}).NoApprover(); got != want {
			t.Errorf("%s: NoApprover = %v", path, got)
		}
	}
}

func TestElevationApprovalPath(t *testing.T) {
	id := uuid.MustParse("0b5a1c8e-2f41-4c55-9a7e-2d1f3e4a5b6c")
	if got := adminaccess.ElevationApprovalPath(id); got != "/admin/app/break-glass/requests/"+id.String() {
		t.Fatalf("path = %q", got)
	}
}
