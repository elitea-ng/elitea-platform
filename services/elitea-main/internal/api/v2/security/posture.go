package security

// The security signal posture route (ADR-0058 decision 9, story E5.18,
// issue 2678):
//
//	GET /api/v2/console/security_signals/posture   security.signals.view
//
// It answers the conditions under which the platform detects, records or
// alerts less than it should (package posture), for the console's posture
// card (E5.3). It is a read on the gate the page already needs: no audit
// row, no elevation action entry. It never answers an error for a source
// that cannot be read: that source gives no entry (the reader logs it), and
// the route answers 200.

import (
	"context"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/posture"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// AdminPosturePath is the route pattern, relative to /api/v2/console.
const AdminPosturePath = "/security_signals/posture"

// PostureReader reads the posture entries (posture.Reader).
type PostureReader interface {
	Read(ctx context.Context) []posture.Entry
}

// PostureList is the wire shape (v2.yaml SecuritySignalPosture).
type PostureList struct {
	Entries []PostureEntryView `json:"entries"`
}

// PostureEntryView is one entry (v2.yaml SecuritySignalPostureEntry).
type PostureEntryView struct {
	ID         string   `json:"id"`
	Source     string   `json:"source"`
	Reason     string   `json:"reason"`
	Severity   string   `json:"severity"`
	MessageKey string   `json:"message_key"`
	Message    string   `json:"message"`
	Labels     []string `json:"labels"`
}

// PostureHandler serves the posture route.
type PostureHandler struct{ reader PostureReader }

// NewPostureHandler builds the handler. A nil reader answers 503.
func NewPostureHandler(reader PostureReader) *PostureHandler {
	if r, ok := reader.(*posture.Reader); ok && r == nil {
		reader = nil
	}
	return &PostureHandler{reader: reader}
}

// AdminPosture answers GET /console/security_signals/posture.
func (h *PostureHandler) AdminPosture(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.reader == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal posture is not available")
		return
	}
	entries := h.reader.Read(r.Context())
	out := PostureList{Entries: make([]PostureEntryView, 0, len(entries))}
	for _, e := range entries {
		labels := e.Labels
		if labels == nil {
			labels = []string{}
		}
		out.Entries = append(out.Entries, PostureEntryView{
			ID: e.ID(), Source: e.Source, Reason: e.Reason, Severity: string(e.Severity),
			MessageKey: e.MessageKey(), Message: e.Message, Labels: labels,
		})
	}
	writeJSON(w, http.StatusOK, out)
}
