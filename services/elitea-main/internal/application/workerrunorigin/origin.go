// Package workerrunorigin assembles the run origin an agent execution command
// carries (ADR-0069 decision 14.3, #4558; WorkerCommandV1.run_origin, field
// 74).
//
// The worker raises the "read untrusted" flag before the first call of a run
// that an inbound webhook started, because the payload of a webhook may have
// been written by an outsider. The flag must come from Main's own record of
// how the run started. This resolver reads that record, the stored trigger
// origin of the execution, and nothing a sender controls: not the payload, not
// a header, not the body of the delivery.
//
// The field is present only for a webhook run. Every other command is
// unchanged byte for byte, so a worker of an earlier release still accepts it.
// A retry reads the same record and signs the same field. A saved child, a
// pipeline node and a continuation have the run's root execution in their
// command, and the root's record counts, so the flag follows the run.
package workerrunorigin

import (
	"context"
	"errors"
	"fmt"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// OriginWebhook is the one value a command carries today.
const OriginWebhook = "webhook"

// Reader answers whether the stored record says that a webhook started the
// run of the execution.
type Reader interface {
	WebhookRun(ctx context.Context, executionID, rootExecutionID string) (bool, error)
}

// Resolver answers the run origin of an agent execution command.
type Resolver struct {
	reader Reader
}

// NewResolver builds the resolver.
func NewResolver(reader Reader) (*Resolver, error) {
	if reader == nil {
		return nil, errors.New("workerrunorigin: a reader is required")
	}
	return &Resolver{reader: reader}, nil
}

// WorkerRunOrigin answers field 74: nil for a command that is not an agent
// execution and for a run that no webhook started. An error refuses the
// command, which is never signed without the origin it should carry.
func (r *Resolver) WorkerRunOrigin(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerRunOriginV1, error) {
	if command.GetAgentExecution() == nil || command.GetExecutionId() == "" {
		return nil, nil
	}
	webhook, err := r.reader.WebhookRun(ctx, command.GetExecutionId(), command.GetRootExecutionId())
	if err != nil {
		return nil, fmt.Errorf("workerrunorigin: %w", err)
	}
	if !webhook {
		return nil, nil
	}
	return &runtimev1.WorkerRunOriginV1{TriggerOrigin: OriginWebhook}, nil
}
