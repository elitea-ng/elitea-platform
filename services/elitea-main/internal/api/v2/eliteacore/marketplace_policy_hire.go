package eliteacore

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

var _ repos.ListingHirer = (*Handler)(nil)

// HireListingTx is the workforce policy's hire of a Marketplace listing
// (ADR-0051 decision 6, issue 1632). It is the hire of the wizard, run in the
// caller's transaction: there is one hire, with the same checks, whoever asks
// for it. The avatar files are copied as the person the policy acts for, as a
// person's own hire copies them, and a hire that would need a person's approval is refused with
// repos.ErrListingHireRefused, leaving the proposal to a person.
func (h *Handler) HireListingTx(ctx context.Context, tx pgx.Tx, request repos.ListingHireRequest) (repos.ListingHireResult, error) {
	if h == nil || h.pool == nil {
		return repos.ListingHireResult{}, fmt.Errorf("marketplace hire: the handler has no database")
	}
	bindings := make([]hireBindingBody, 0, len(request.Bindings))
	for _, binding := range request.Bindings {
		toolkit := ""
		if !binding.ToolkitID.IsZero() {
			toolkit = binding.ToolkitID.String()
		}
		bindings = append(bindings, hireBindingBody{RequirementKey: binding.RequirementKey, ToolkitID: toolkit})
	}
	result, failure := h.performHire(ctx, tx, hireInput{
		ProjectIDText: request.ProjectID.String(), ListingID: request.ListingID, VersionID: objectids.ApplicationVersionID(request.VersionID),
		Mode: request.Mode, Bindings: bindings, ActorID: request.ActorUserID, Automatic: true,
	})
	if failure != nil {
		if failure.status >= http.StatusInternalServerError {
			return repos.ListingHireResult{}, fmt.Errorf("marketplace hire: the policy's hire failed with status %d", failure.status)
		}
		slog.InfoContext(ctx, "marketplace hire: the policy leaves the hire to a person",
			"project_id", request.ProjectID, "listing_id", request.ListingID, "status", failure.status)
		return repos.ListingHireResult{}, repos.ErrListingHireRefused
	}
	applicationID, ok := objectids.Param[objectids.ApplicationID](fmt.Sprint(result["application_id"]))
	if !ok {
		return repos.ListingHireResult{}, fmt.Errorf("marketplace hire: the hire answered no agent id")
	}
	return repos.ListingHireResult{ApplicationID: applicationID}, nil
}
