package admin

// The report to read before the platform setting `toolkit_target_scope` is
// turned on (ADR-0044 amendment 2, A2.3): the toolkits of a family that can
// write which have no list of allowed targets, with what the records of the
// last 30 days say they reached, and the scope in force now.
//
// It sits beside the toolkit type catalogue and takes the same permission,
// toolkit_catalogue.type.manage, resolved in the `administration` mode: the
// person who decides what the platform offers is the person who reads what
// the setting would refuse. It reads only. A deployment that did not wire the
// sources answers 503, never an empty report: "no toolkit is affected" must
// not be what an unwired route says.

import (
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkittargetreport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// WithToolkitTargetReport supplies the gate that holds the setting and the
// source of the recorded data.
func WithToolkitTargetReport(gate *connectorapproval.Gate, source toolkittargetreport.Source) Option {
	return func(h *Handler) {
		if gate == nil || source == nil {
			return
		}
		h.targetReportGate, h.targetReportSource = gate, source
	}
}

type toolkitTargetReportBody struct {
	// StoredScope is the platform setting; EffectiveScope adds the governed
	// credential profile, which forces required.
	StoredScope    platformconfig.ToolkitTargetScope `json:"stored_scope"`
	EffectiveScope platformconfig.ToolkitTargetScope `json:"effective_scope"`
	Governed       bool                              `json:"governed_profile"`
	toolkittargetreport.Report
}

// ToolkitTargetReport answers GET /admin/toolkit_target_report.
func (h *Handler) ToolkitTargetReport(w http.ResponseWriter, r *http.Request) {
	if h.targetReportGate == nil || h.targetReportSource == nil {
		writeJSON(w, http.StatusServiceUnavailable,
			map[string]any{"error": "the toolkit target report is not available"})
		return
	}
	settings, err := h.targetReportGate.Settings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable,
			map[string]any{"error": "the platform setting could not be read"})
		return
	}
	report, err := toolkittargetreport.Build(r.Context(), h.targetReportSource, time.Now())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable,
			map[string]any{"error": "the report could not be made"})
		return
	}
	governed := h.targetReportGate.Governed()
	writeJSON(w, http.StatusOK, toolkitTargetReportBody{
		StoredScope:    settings.ToolkitTargetScope,
		EffectiveScope: connectorapproval.EffectiveTargetScope(settings, governed),
		Governed:       governed,
		Report:         report,
	})
}
