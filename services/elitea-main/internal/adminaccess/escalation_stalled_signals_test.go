package adminaccess_test

// A role escalation refusal never waits for its signal (ADR-0058 E2, exit
// criterion 9 of #2356, #3445): with an ingest that never returns, 1 000
// refusals of the role policy each keep their 403 and answer inside the
// deadline.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestAnEscalationRefusalFloodNeverWaitsForTheSignalBuffer(t *testing.T) {
	refusal := func() *adminaccess.Refusal {
		return adminaccess.NotHeld("refused", "editor", []string{"admin.auth.users"})
	}
	// The refusal is a signalled one.
	if probe, rec := writeWithSink(t, refusal()); rec.Code != http.StatusForbidden || len(probe.got) != 1 {
		t.Fatalf("status %d signals %+v, want 403 and one", rec.Code, probe.got)
	}

	sink, stalled := signaltest.StalledRefusalSink(t)
	signaltest.RequireRefusalsNeverWait(t, stalled, 1000, 2*time.Second, func(ctx context.Context, _ int) int {
		ctx = auth.ContextWithUser(accesssignal.WithSink(ctx, sink), auth.User{ID: objectids.UserIDFromTestNumber(5).String(), UserID: objectids.UserIDFromTestNumber(5).String()})
		request := httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/v2/admin/permissions/administration/administration", nil)
		recorder := httptest.NewRecorder()
		adminaccess.Write(recorder, request, refusal())
		return recorder.Code
	}, signaltest.StatusIs(http.StatusForbidden))
}
