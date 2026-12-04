package guardrailoutcome

// The detectors of the gateway's refusal signals (ADR-0058 section 3,
// stories E1.5, issue 2346, and E1.13, issue 2354), and the gateway routes
// a refusal signal may name in signal.api.
//
// One table for two modules, as for DetectorClasses: the gateway names
// these detectors on its signals and elitea-main's registry declares them,
// so the confidence the gateway states and the one the registry holds are
// one value (ADR-0058 decision 1: "A deterministic refusal ... is high. A
// classifier verdict is medium.").

// AdmissionComponent is the detector component of the gateway's admission
// refusals: resource.rate_limited and resource.budget_exceeded.
const AdmissionComponent = "gateway-admission"

// The admission detectors.
const (
	// AdmissionRateLimit: a rate limit or throttle refused the call (the
	// loop breaker, an authored rate limit or agent or user throttle, the
	// realtime session pool). A deterministic refusal.
	AdmissionRateLimit = "rate_limit"
	// AdmissionBudget: the project or member ceiling refused the call. A
	// deterministic refusal.
	AdmissionBudget = "budget"
)

// ProviderFilterComponent is the detector component of
// content.provider_refusal: the model provider's own safety filter.
const ProviderFilterComponent = "gateway-provider-filter"

// The provider filter detectors, one per provider dialect. The provider ran
// its own classifier, so a refusal is a classifier verdict: medium.
const (
	ProviderFilterOpenAI    = "openai"    // OpenAI and Azure OpenAI
	ProviderFilterAnthropic = "anthropic" // Anthropic, also through Bedrock or Vertex
	ProviderFilterGemini    = "gemini"    // Gemini and Vertex AI
	ProviderFilterBedrock   = "bedrock"   // Bedrock Guardrails and Converse
	ProviderFilterOther     = "other"     // any other provider that reports a filter stop
)

// RefusalDetector is one declared refusal detector and its confidence.
type RefusalDetector struct {
	Component  string
	Name       string
	Confidence string
}

// RefusalDetectors is the declared confidence of every refusal detector.
func RefusalDetectors() []RefusalDetector {
	return []RefusalDetector{
		{AdmissionComponent, AdmissionRateLimit, ConfidenceHigh},
		{AdmissionComponent, AdmissionBudget, ConfidenceHigh},
		{ProviderFilterComponent, ProviderFilterOpenAI, ConfidenceMedium},
		{ProviderFilterComponent, ProviderFilterAnthropic, ConfidenceMedium},
		{ProviderFilterComponent, ProviderFilterGemini, ConfidenceMedium},
		{ProviderFilterComponent, ProviderFilterBedrock, ConfidenceMedium},
		{ProviderFilterComponent, ProviderFilterOther, ConfidenceMedium},
	}
}

// RefusalConfidence is the declared confidence of a refusal detector.
func RefusalConfidence(component, name string) (string, bool) {
	for _, d := range RefusalDetectors() {
		if d.Component == component && d.Name == name {
			return d.Confidence, true
		}
	}
	return "", false
}

// GatewayRoutes are the route templates of the gateway's router
// (elitea-llm-gateway internal/api.NewRouter), in chi's pattern form. A
// gateway refusal signal names its route in signal.api, and elitea-main
// keeps the value only when it is one of these: the gateway router's own
// table (ADR-0058 decision 7). A test of the gateway walks its real router
// and fails when the two differ.
func GatewayRoutes() []string {
	return []string{
		"/llm/v1/messages",
		"/llm/v1/messages/count_tokens",
		"/llm/v1/messages/*",
		"/llm/v1/images/edits",
		"/llm/v1/images/variations",
		"/llm/v1/images/generations",
		"/llm/v1/audio/speech",
		"/llm/v1/audio/transcriptions",
		"/llm/v1/audio/translations",
		"/llm/v1/chat/completions",
		"/llm/v1/completions",
		"/llm/v1/embeddings",
		"/llm/v1/responses",
		"/llm/v1/realtime",
		"/llm/v1/models",
		"/llm/v1/models/*",
		"/llm/v1/check_connection",
		"/llm/v1/list_provider_models",
		"/llm/v1/list_provider_voices",
		"/llm/v1/metered/admit",
		"/llm/v1/metered/settle",
	}
}

// IsGatewayRoute reports whether route is one of GatewayRoutes.
func IsGatewayRoute(route string) bool {
	for _, r := range GatewayRoutes() {
		if r == route {
			return true
		}
	}
	return false
}
