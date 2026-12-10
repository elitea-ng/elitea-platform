package llmproxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/hop"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/ssewriter"
)

// Config configures the browser-facing /llm proxy.
type Config struct {
	// Gateway is the elitea-llm-gateway client (NewGatewayClient). Required.
	Gateway Gateway

	// Logger receives proxy error events. Defaults to slog.Default().
	Logger *slog.Logger

	// ExecutionVerifier checks an inbound X-Elitea-Execution-Id against a
	// live execution of the caller before the edge signs it. Nil keeps the
	// shape check only. Production composition always sets it: the analytics
	// reads decide active users and run spend from this id.
	ExecutionVerifier ExecutionVerifier

	// Audit records one row per metered tool call (#1238, metered_audit.go).
	// Nil records nothing.
	Audit audit.Recorder

	// DesktopKeys reads a native desktop caller's registered assembler key
	// (desktop_assembler.go, ADR-0058 E9.11a). Nil marks no request as a
	// desktop's: every desktop call is caller text, as before.
	DesktopKeys *DesktopKeys
}

// Proxy is elitea-main's /llm surface: it resolves who the request is for and
// hands it to the Gateway. The browser sees the gateway's answer unchanged —
// status, headers and body bytes, SSE framing included — and the realtime
// WebSocket ends here and continues as a Realtime session (proxy_realtime.go).
type Proxy struct {
	gateway  Gateway
	logger   *slog.Logger
	verifier ExecutionVerifier
	audit    audit.Recorder
	desktop  *DesktopKeys
	// noDesktopRun logs once that a signed desktop request came without a
	// run id (desktopAttestation's errNoDesktopRun).
	noDesktopRun sync.Once
	// audio caps the /llm/v1/audio requests one principal has in flight
	// (audio_limits.go).
	audio *audioInFlight
	// streamKeepalive overrides ssewriter.KeepaliveInterval in tests. Zero
	// means the default.
	streamKeepalive time.Duration
}

// New builds the proxy.
func New(cfg Config) (*Proxy, error) {
	if cfg.Gateway == nil {
		return nil, errors.New("llmproxy: a Gateway is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Proxy{
		gateway:  cfg.Gateway,
		logger:   logger,
		verifier: cfg.ExecutionVerifier,
		audit:    cfg.Audit,
		desktop:  cfg.DesktopKeys,
		audio:    newAudioInFlight(maxAudioInFlightPerPrincipal),
	}, nil
}

// ServeHTTP serves one /llm request. It clears the per-connection write
// deadline before streaming so the http.Server's global WriteTimeout does not
// hard-kill a long-lived SSE response on the /llm path (design §9.5).
//
// The /llm/v1/audio routes are not streams. They get a body ceiling and a
// deadline here (audio_limits.go) before the request leaves the edge.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rpc := routeOf(r.Method, r.URL.Path)
	if rpc == rpcNone {
		w.Header().Set("X-Accel-Buffering", "no")
		writeGatewayRouteMiss(w, r)
		return
	}
	r, release, ok := limitAudioRequest(w, r, p.audio)
	if !ok {
		return
	}
	defer release()
	hop.ClearWriteDeadline(w, p.logger)

	// Resolved before the body is taken: a desktop's signature check reads
	// the body and puts it back on r (desktopAttestation).
	identity := p.identity(r, rpc)
	req := &Request{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawQuery: r.URL.RawQuery,
		Header:   r.Header,
		Body:     r.Body,
		Identity: identity,
	}
	// Once ExecutionVerifier admits an execution id, bind it as the support_ref
	// so Gateway logs correlate with Worker and browser FailureReference.
	if ref := safeSupportRefMetadata(req.Identity.ExecutionID); ref != "" {
		r = r.WithContext(faults.WithSupportRef(r.Context(), ref))
	}
	// A model call whose execution id does not verify keeps going without it
	// (the id is dropped, the call is not attributed). A metered tool call
	// may not: its spend exists only to land on a run, and a worker that
	// names a run the edge does not admit is either misconfigured or forging
	// attribution (#1238). So the id is required here, and must survive
	// verification unchanged.
	var meteredEntry *meteredAudit
	started := time.Now()
	if rpc.metered() {
		if raw := executionIDFromHeader(r.Header); raw == "" || req.Identity.ExecutionID != raw {
			writeExecutionNotAttributable(w)
			return
		}
		body, entry, ok := readMeteredBody(r)
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"error":{"message":"the metered call body is too large","type":"invalid_request_error","code":"request_too_large"}}`))
			return
		}
		req.Body, meteredEntry = meteredRequestBody(body), entry
	}
	if rpc == rpcRealtime {
		p.serveRealtime(w, r, req)
		return
	}
	resp, err := rpc.call(p.gateway)(r.Context(), req)
	if err != nil {
		p.writeHopError(w, r, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if rpc.metered() {
		duplicate := false
		if rpc == rpcMeteredSettle {
			duplicate = settleWasDuplicate(resp)
		}
		p.recordMeteredAudit(r.Context(), rpc, req.Identity, meteredEntry, resp.StatusCode, started, duplicate)
	}
	p.writeResponse(w, r, resp)
}

// identity resolves who r is for: the edge-resolved project, user and tenant,
// and the inbound execution id when the verifier admits it
// (executionIDFromHeader, verifiedExecutionID).
func (p *Proxy) identity(r *http.Request, rpc gatewayRPC) Identity {
	id := resolveIdentity(r.Context(), r.Header, p.verifier)
	out := Identity{ProjectID: id.projectID, UserID: id.userID, TenantID: id.tenantID, ExecutionID: id.executionID, Assembler: id.assembler}
	// A native desktop's signed local turn (ADR-0058 E9.11a): the device
	// and key come from this edge's key store, never from the request.
	desktop, err := desktopAttestation(r.Context(), p.desktop, r, rpc, id)
	if desktop != nil {
		out.Assembler, out.Desktop = AssemblerDesktopPrefix+desktop.DeviceID, desktop
	}
	if errors.Is(err, errNoDesktopRun) {
		p.noDesktopRun.Do(func() {
			p.logger.Warn("a signed desktop request arrived without a run id, so no desktop request is attested; an edge in front of elitea-main may remove X-Elitea-Execution-Id")
		})
	}
	return out
}

// writeResponse copies the gateway's answer to the browser. Every body write
// is flushed at once, so an SSE stream is not re-buffered on this hop
// (design §6.3).
func (p *Proxy) writeResponse(w http.ResponseWriter, r *http.Request, resp *Response) {
	copyResponseHeader(w.Header(), resp.Header)
	if resp.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	// No downstream proxy (nginx) may buffer the stream; the gateway sets
	// this too, and the edge re-asserts it (design §6.3).
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(resp.StatusCode)
	// An event stream can go quiet for minutes while a model reasons before
	// its first token, and a proxy in front of elitea-main (a Cloudflare-style
	// proxy idles out at 100 seconds) then drops a call that is still alive.
	// ssewriter.Keepalive writes an SSE comment into an idle stream, only
	// between events, which every OpenAI-compatible client ignores. Any other
	// body is copied as it was, and so is an event stream whose length the
	// gateway declared: a comment would overrun that Content-Length.
	var out io.Writer = w
	flush := http.NewResponseController(w).Flush
	if isEventStream(resp.Header.Get("Content-Type")) && resp.ContentLength < 0 {
		keepalive := ssewriter.StartKeepalive(w, p.streamKeepalive)
		defer keepalive.Stop()
		out = keepalive
		flush = func() error { return nil } // Keepalive.Write flushes
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return
			}
			_ = flush()
		}
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			faults.Log(r.Context(), p.logger, slog.LevelError,
				faults.New(faults.LlmproxyStreamBroken, err, slog.String("path", r.URL.Path)))
			// As httputil.ReverseProxy does: the head is sent, so the only
			// honest signal left is to abort the response, not end it cleanly.
			panic(http.ErrAbortHandler)
		}
	}
}

// isEventStream reports whether a Content-Type names an SSE body.
func isEventStream(contentType string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "text/event-stream")
}

// writeExecutionNotAttributable refuses a metered call whose execution id is
// absent or was not admitted by the execution verifier.
func writeExecutionNotAttributable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"error":{"message":"the execution id does not name a run this caller may bill","type":"permission_error","code":"execution_not_attributable"}}`))
}

// writeHopError answers a request whose gateway call failed.
func (p *Proxy) writeHopError(w http.ResponseWriter, r *http.Request, err error) {
	// An audio request the edge stopped (body ceiling, deadline) gets its own
	// named refusal, not "gateway unavailable".
	if writeAudioRefusal(w, r, err) {
		faults.Log(r.Context(), p.logger, slog.LevelWarn,
			faults.New(faults.LlmproxyAudioLimitExceeded, err, slog.String("path", r.URL.Path)))
		return
	}
	if errors.Is(r.Context().Err(), context.Canceled) {
		return
	}
	faults.Log(r.Context(), p.logger, slog.LevelError,
		faults.New(faults.LlmproxyGatewayUnavailable, err, slog.String("path", r.URL.Path)))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write([]byte(`{"error":{"message":"llm gateway unavailable","type":"service_unavailable","code":"upstream_unavailable"}}`))
}

// copyResponseHeader copies the end-to-end headers of src to dst.
func copyResponseHeader(dst, src http.Header) {
	for name, values := range src {
		dst[name] = append([]string(nil), values...)
	}
	for _, name := range hopByHopHeaders {
		dst.Del(name)
	}
	dst.Del("Content-Length")
}
