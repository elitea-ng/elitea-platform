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
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
)

// resolveChunk is how many row ids one gateway call carries. The gateway
// refuses a call of more than 1000; half of that leaves room.
const resolveChunk = 500

// resolutionPause is how long the source asks the gateway nothing after a
// failed call, per replica. Every model list would otherwise wait out its
// deadline against a gateway that is down.
const resolutionPause = 10 * time.Second

// rowResolver is the gateway call the source makes.
type rowResolver interface {
	ResolveModelRows(ctx context.Context, projectID string, rowIDs []string) (map[string]string, error)
}

// modelResolutionSource implements configurationapi.ModelResolutionReader.
type modelResolutionSource struct {
	gateway atomic.Pointer[llmproxy.GatewayClient]
	// resolver, when set, is asked in place of the gateway client (tests).
	resolver rowResolver
	// now is the clock; nil means time.Now.
	now func() time.Time
	// pausedUntil is the unix-nano time before which no call is made.
	pausedUntil atomic.Int64
}

// bind sets the gateway client. A nil client leaves the source silent.
func (s *modelResolutionSource) bind(client *llmproxy.GatewayClient) {
	s.gateway.Store(client)
}

func (s *modelResolutionSource) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// target is what the source asks: nil when there is nothing to ask.
func (s *modelResolutionSource) target() rowResolver {
	if s.resolver != nil {
		return s.resolver
	}
	if client := s.gateway.Load(); client != nil {
		return client
	}
	return nil
}

// failed starts the pause. Only the call that moves the end of the pause
// writes the warning, so a period of failures logs once.
func (s *modelResolutionSource) failed(ctx context.Context, err error) {
	now := s.clock()
	previous := s.pausedUntil.Load()
	if previous > now.UnixNano() {
		return
	}
	if s.pausedUntil.CompareAndSwap(previous, now.Add(resolutionPause).UnixNano()) {
		slog.WarnContext(ctx, "the gateway did not answer which model rows it never uses; the model list is served unmarked for a while",
			"pause", resolutionPause, "error", err)
	}
}

// ModelRowResolution answers a losing row id for each row the gateway never
// uses, with the id of the row that wins. A gateway that does not answer, or
// is not configured, yields a nil map and no error. The rows go in calls of
// resolveChunk under the one deadline of ctx. After a failed call nothing is
// asked for resolutionPause, and the answer is nil with no error.
func (s *modelResolutionSource) ModelRowResolution(
	ctx context.Context, projectID objectids.ProjectID, rows []objectids.ConfigurationID,
) (map[objectids.ConfigurationID]objectids.ConfigurationID, error) {
	resolver := s.target()
	if resolver == nil || len(rows) == 0 {
		return nil, nil
	}
	if s.clock().UnixNano() < s.pausedUntil.Load() {
		return nil, nil
	}
	answer := map[string]string{}
	for start := 0; start < len(rows); start += resolveChunk {
		end := min(start+resolveChunk, len(rows))
		ids := make([]string, 0, end-start)
		for _, row := range rows[start:end] {
			ids = append(ids, row.String())
		}
		part, err := resolver.ResolveModelRows(ctx, projectID.String(), ids)
		if err != nil {
			// A caller that went away says nothing about the gateway.
			if !errors.Is(err, context.Canceled) {
				s.failed(ctx, err)
			}
			return nil, nil
		}
		for loser, winner := range part {
			answer[loser] = winner
		}
	}
	if len(answer) == 0 {
		return nil, nil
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
