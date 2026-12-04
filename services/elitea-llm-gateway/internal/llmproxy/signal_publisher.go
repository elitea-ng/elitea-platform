package llmproxy

import "github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"

// WithSignalPublisher wires the asynchronous security signal publisher
// (ADR-0058 E1.4a, #2345). A nil publisher is a working no-op: the gateway
// without NATS publishes nothing. Turning a verdict or a refusal into a
// signal is E1.4b (#2646) and E1.5 (#2346); they call
// SignalPublisher().Publish, which never blocks the request.
func WithSignalPublisher(p *signalpub.Publisher) HandlerOption {
	return func(h *Handler) { h.signals = p }
}

// SignalPublisher is the wired publisher, or nil.
func (h *Handler) SignalPublisher() *signalpub.Publisher { return h.signals }
