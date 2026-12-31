package main

// model_resolution.go — the model catalogue's question to the gateway: which of
// the listed model rows does the gateway never use, because another row carries
// the same name and wins it (issue 4905)?
//
// The catalogue route is composed before the gateway client exists, so the
// adapter is built first and bound to the client later. Until then, and when
// the install has no gateway, it says nothing about any row.

import (
	"context"
	"sync/atomic"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
)

// modelResolutionSource implements configurationapi.ModelResolutionReader.
type modelResolutionSource struct {
	gateway atomic.Pointer[llmproxy.GatewayClient]
}

// bind sets the gateway client. A nil client leaves the source silent.
func (s *modelResolutionSource) bind(client *llmproxy.GatewayClient) {
	s.gateway.Store(client)
}

// ModelRowResolution answers a losing row id for each row the gateway never
// uses, with the id of the row that wins. A gateway that does not answer, or
// is not configured, yields a nil map and no error.
func (s *modelResolutionSource) ModelRowResolution(
	ctx context.Context, projectID objectids.ProjectID, rows []objectids.ConfigurationID,
) (map[objectids.ConfigurationID]objectids.ConfigurationID, error) {
	client := s.gateway.Load()
	if client == nil || len(rows) == 0 {
		return nil, nil
	}
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.String()
	}
	answer, err := client.ResolveModelRows(ctx, projectID.String(), ids)
	if err != nil || len(answer) == 0 {
		return nil, err
	}
	shadowed := make(map[objectids.ConfigurationID]objectids.ConfigurationID, len(answer))
	for loser, winner := range answer {
		loserID, err := objectids.ParseConfigurationID(loser)
		if err != nil {
			continue
		}
		winnerID, err := objectids.ParseConfigurationID(winner)
		if err != nil {
			continue
		}
		shadowed[loserID] = winnerID
	}
	return shadowed, nil
}
