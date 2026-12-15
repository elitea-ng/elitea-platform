package admin

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
)

// A backfill or test send refused because another delivery holds the sink
// is a retryable 503 that says so; any other failure keeps the fixed text
// and no Retry-After.
func TestAuditSinkBusyIsARetryableRefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		retry bool
		text  string
	}{
		"sink busy":     {fmt.Errorf("sink lock: timeout: %w", auditexport.ErrSinkBusy), true, "another delivery to this export sink is in progress"},
		"store failure": {errors.New("password=hunter2"), false, "the export sink store is unavailable"},
	} {
		rec := httptest.NewRecorder()
		writeAuditSinkError(rec, httptest.NewRequest(http.MethodPost, "/audit_export/sinks/x/backfill", nil), tc.err)
		body := rec.Body.String()
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, SinkErrStoreUnavailable) ||
			!strings.Contains(body, tc.text) || strings.Contains(body, "hunter2") {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
		if got := rec.Header().Get("Retry-After") != ""; got != tc.retry {
			t.Errorf("%s: Retry-After %q", name, rec.Header().Get("Retry-After"))
		}
	}
}
