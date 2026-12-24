package middleware

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// withEgressProject records the project a gate just authorised the caller
// for, so a refusal of Main's egress guard made while serving the request is
// a signal in that project's partition (ADR-0058 E3.5a, issue 2373). A value
// that is not a positive project id leaves ctx unchanged: the refusal is then
// in the platform partition.
func withEgressProject(ctx context.Context, projectID string) context.Context {
	id, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil {
		return ctx
	}
	return egress.WithProject(ctx, objectids.ProjectIDFromInt64(id))
}
