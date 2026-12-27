package drafts

// pipeline_run.go — the part of a pipeline draft click that talks to the model:
// at most two gateway completions, billed to the project, one failure type for
// the one-shot and the streaming route.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialscan"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/ssewriter"
)

// maxPipelineCompletions is the bound of one click: the draft and one repair
// (ADR-0037 amendment 1, decision 9). It is a bound of the code, not a setting.
const maxPipelineCompletions = 2

// pipelineFailure is a click that did not give a draft, as both routes report it.
type pipelineFailure struct {
	status          int
	code            string
	message         string
	issues          []PipelineDraftIssue
	currentRevision string
	cause           error
	// gone is a client that left: there is no one to tell.
	gone bool
}

func (f *pipelineFailure) log(ctx context.Context, route string) {
	if f.gone {
		return
	}
	// The message and the cause are sentences of the server, never the text of a
	// prompt or of an answer.
	slog.WarnContext(ctx, "pipeline draft refused", "route", route, "code", f.code, "status", f.status, "issues", len(f.issues), "err", f.cause)
}

func (f *pipelineFailure) refusal() pipelineRefusal {
	return pipelineRefusal{Error: f.message, Code: f.code, Issues: f.issues, CurrentRevision: f.currentRevision}
}

// pipelineRun is one click: it counts the completions and attributes them.
type pipelineRun struct {
	h         *Handler
	projectID string
	userID    string
	// attribution names the click in the gateway's request log, so the
	// completions of one click are countable: pipeline-draft:<build|edit>:<random>.
	attribution string
	// stream relays the model text of a completion as it comes; nil for a
	// blocking route.
	stream func(delta string) error
	used   int
	// maxTokens bounds the output of each completion.
	maxTokens int
}

func newPipelineRun(h *Handler, projectID, userID, purpose string, stream func(string) error) *pipelineRun {
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	maxTokens := pipelineBuildMaxTokens
	if purpose == "edit" {
		maxTokens = pipelineEditMaxTokens
	}
	return &pipelineRun{h: h, projectID: projectID, userID: userID, maxTokens: maxTokens,
		attribution: "pipeline-draft:" + purpose + ":" + hex.EncodeToString(random), stream: stream}
}

// complete makes one completion with the project's default model and no tools.
// A third call is refused here, whatever the caller does; a call that failed
// still counts, so there is no automatic retry.
func (p *pipelineRun) complete(ctx context.Context, messages []predict.Message) (string, *pipelineFailure) {
	if p.used >= maxPipelineCompletions {
		return "", &pipelineFailure{status: http.StatusInternalServerError, code: PipelineInvalidCode,
			message: "the draft would need more completions than one click may make", cause: errors.New("completion bound")}
	}
	if err := ctx.Err(); err != nil {
		return "", &pipelineFailure{gone: true, cause: err}
	}
	p.used++
	request := predict.CompletionRequest{
		ProjectID: p.projectID, UserID: p.userID, Messages: messages, AttributionID: p.attribution,
	}
	if p.maxTokens > 0 {
		limit := p.maxTokens
		request.MaxTokens = &limit
	}
	var content string
	var err error
	if p.stream != nil {
		content, err = predict.Stream(ctx, p.h.completer, request, p.stream)
	} else {
		content, err = p.h.completer.Complete(ctx, request)
	}
	if err == nil {
		return content, nil
	}
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
		return "", &pipelineFailure{gone: true, cause: err}
	}
	var gateway *predict.GatewayStatusError
	switch {
	case errors.As(err, &gateway) && gateway.BudgetRefused():
		return "", &pipelineFailure{status: http.StatusPaymentRequired, code: PipelineBudgetCode,
			message: "the budget of this project for the billing period is used up", cause: err}
	case errors.Is(err, context.DeadlineExceeded):
		return "", &pipelineFailure{status: http.StatusBadGateway, code: GatewayFailedCode,
			message: "the LLM gateway did not finish the draft in time", cause: err}
	}
	return "", &pipelineFailure{status: http.StatusBadGateway, code: GatewayFailedCode,
		message: "the LLM gateway could not complete this request", cause: fmt.Errorf("completion %d: %w", p.used, err)}
}

// credentialScanText reports whether free text holds credential material.
func credentialScanText(text string) (string, bool) {
	return credentialscan.ContainsCredentialMaterial(text)
}

// openDraftStream opens the event stream of a pipeline draft: the headers are
// flushed at once, so a model that thinks for long still has an open
// connection, and the keepalive holds it. frame writes one event; stop ends
// the keepalive.
func openDraftStream(w http.ResponseWriter) (frame func(event string, data any) error, stop func(), ok bool) {
	if _, err := ssewriter.New(w); err != nil {
		writeError(w, http.StatusInternalServerError, "streaming is not supported on this connection")
		return nil, nil, false
	}
	w.WriteHeader(http.StatusOK)
	if err := http.NewResponseController(w).Flush(); err != nil {
		return nil, nil, false
	}
	keepalive := ssewriter.StartKeepalive(w, draftKeepalive)
	frame = func(event string, data any) error {
		encoded, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(keepalive, "event: %s\ndata: %s\n\n", event, encoded)
		return err
	}
	return frame, keepalive.Stop, true
}
