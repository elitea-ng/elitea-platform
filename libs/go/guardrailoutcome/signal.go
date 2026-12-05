package guardrailoutcome

// The mapping of a guardrail verdict to its security signal (ADR-0058
// section 3, story E1.4b, issue 2646): which signal type and disposition a
// verdict row gives, and the declared confidence of each detector class.
//
// One table for two modules. The gateway converts each non-pass verdict
// into a signal with MapVerdict when the request ends; elitea-main's
// reconcile routine (E1.9a, issue 2350) rebuilds the same signal from the
// stored verdict ROW (detector type, labels, outcome) with the same
// function, so the two can never disagree. elitea-main's registry declares
// the detectors of DetectorClasses, so the confidence a gateway signal
// states and the one the registry holds are one value. The case file
// services/elitea-llm-gateway/internal/guardrail/testdata/signal_types.json
// is read by a test in each module.
//
// # Detector classes, not configured names
//
// ADR-0058 decision 1 declares confidence per detector. A guardrail's
// governance entry and detector names are typed by an administrator, so no
// registry can declare them in advance. A signal therefore names the
// detector by a class declared here (component SignalComponent, name one of
// the Detector* constants) and by its detector type; the verdict row with
// the same event id holds the entry and the detector names.

import "strings"

// SignalComponent is the detector component of every guardrail signal.
const SignalComponent = "gateway-guardrail"

// The confidences of ADR-0058 decision 1.
const (
	ConfidenceLow    = "low"
	ConfidenceMedium = "medium"
	ConfidenceHigh   = "high"
)

// The detector classes of a guardrail signal.
const (
	// DetectorSecretValidated: a credential format with a vendor prefix whose
	// match passed its checksum or entropy check, or a PEM private key block.
	DetectorSecretValidated = "secret-validated"
	// DetectorSecretPattern: a credential pattern with no validation.
	DetectorSecretPattern = "secret-pattern"
	// DetectorPersonalDataValidated: a payment card number that passed the
	// Luhn check, an IBAN that passed the mod-97 check.
	DetectorPersonalDataValidated = "personal-data-validated"
	// DetectorPersonalDataPattern: an e-mail address or a phone number, a
	// shape check only.
	DetectorPersonalDataPattern = "personal-data-pattern"
	// DetectorCustomPattern: a regex or term list an administrator wrote.
	DetectorCustomPattern = "custom-pattern"
	// DetectorClassifier: a classifier adapter (the generic http adapter,
	// Azure AI Content Safety, Bedrock Guardrails, Model Armor, Llama Guard,
	// Presidio).
	DetectorClassifier = "classifier"
	// DetectorFailure: a detector failed, or an agent-scoped entry could not
	// be evaluated. The failure itself is a deterministic fact.
	DetectorFailure = "detector-failure"
)

// DetectorClass is one declared detector class and its confidence.
type DetectorClass struct {
	Name       string
	Confidence string
}

// DetectorClasses is the declared confidence of every detector class: the
// one data table that the gateway producer and elitea-main's registry use.
func DetectorClasses() []DetectorClass {
	return []DetectorClass{
		{DetectorSecretValidated, ConfidenceHigh},
		{DetectorSecretPattern, ConfidenceLow},
		{DetectorPersonalDataValidated, ConfidenceHigh},
		{DetectorPersonalDataPattern, ConfidenceLow},
		{DetectorCustomPattern, ConfidenceLow},
		{DetectorClassifier, ConfidenceMedium},
		{DetectorFailure, ConfidenceHigh},
	}
}

// DetectorConfidence is the declared confidence of a detector class.
func DetectorConfidence(name string) (string, bool) {
	for _, c := range DetectorClasses() {
		if c.Name == name {
			return c.Confidence, true
		}
	}
	return "", false
}

// The signal types a verdict maps to.
const (
	SignalSecret               = "content.secret"
	SignalPII                  = "content.pii"
	SignalPolicyViolation      = "content.policy_violation"
	SignalGuardrailUnavailable = "content.guardrail_unavailable"
)

// The detector types of the gateway's guardrail (elitea-llm-gateway
// internal/guardrail, DetectorTypes, and the agent_scope verdict). A test of
// the gateway fails when it runs a type this list does not hold.
const (
	DetectorTypeRegex              = "regex"
	DetectorTypeSecrets            = "secrets"
	DetectorTypePersonalData       = "personal_data"
	DetectorTypeHTTP               = "http"
	DetectorTypeAzureContentSafety = "azure_content_safety"
	DetectorTypeBedrockGuardrails  = "bedrock_guardrails"
	DetectorTypeModelArmor         = "model_armor"
	DetectorTypeLlamaGuard         = "llama_guard"
	DetectorTypePresidio           = "presidio"
	DetectorTypeAgentScope         = "agent_scope"
)

// DetectorTypes answers every detector type the mapping knows.
func DetectorTypes() []string {
	return []string{
		DetectorTypeRegex, DetectorTypeSecrets, DetectorTypePersonalData, DetectorTypeHTTP,
		DetectorTypeAzureContentSafety, DetectorTypeBedrockGuardrails, DetectorTypeModelArmor,
		DetectorTypeLlamaGuard, DetectorTypePresidio, DetectorTypeAgentScope,
	}
}

// Labels the mapping reads.
const (
	// LabelPromptInjection is the label of a finding that reports a prompt
	// attack or a jailbreak (the gateway's SlotPromptInjection).
	LabelPromptInjection = "prompt_injection"
	// LabelSlotPromptInjection is the verdict label of a detector that fills
	// the prompt_injection slot.
	LabelSlotPromptInjection = "slot:prompt_injection"
	// LabelConfidencePrefix prefixes the verdict label that states the
	// verdict's confidence: "confidence:<level>".
	LabelConfidencePrefix = "confidence:"
	// LabelClaimedPartPrefix prefixes the verdict label that records the
	// part kind a client claimed on a request no trusted assembler built
	// ("claimed_part:tool_result", "claimed_part:envelope",
	// "claimed_part:user_turn"; ADR-0058 decision 3, E1.6a). It is a system
	// label: it never changes the type or the disposition.
	LabelClaimedPartPrefix = "claimed_part:"
	// labelPII and labelPIIPrefix are the personal-data labels of the
	// classifier adapters ("pii", "pii:<entity>").
	labelPII       = "pii"
	labelPIIPrefix = "pii:"
)

// systemLabels are verdict labels the gateway adds; they are not findings.
var systemLabelPrefixes = []string{"slot:", LabelConfidencePrefix, LabelClaimedPartPrefix}

var systemLabels = []string{"partial_coverage", "detector_error", "agent_unresolved"}

// ConfidenceLabel is the verdict label of a confidence.
func ConfidenceLabel(confidence string) string { return LabelConfidencePrefix + confidence }

// ConfidenceRank orders confidences: low 1, medium 2, high 3, 0 for none.
func ConfidenceRank(confidence string) int {
	switch confidence {
	case ConfidenceLow:
		return 1
	case ConfidenceMedium:
		return 2
	case ConfidenceHigh:
		return 3
	}
	return 0
}

// MaxConfidence is the higher of two confidences ("" is lowest).
func MaxConfidence(a, b string) string {
	if ConfidenceRank(b) > ConfidenceRank(a) {
		return b
	}
	return a
}

// ConfidenceFromLabels is the highest confidence a verdict's labels state,
// "" when none does.
func ConfidenceFromLabels(labels []string) string {
	out := ""
	for _, l := range labels {
		if c, ok := strings.CutPrefix(l, LabelConfidencePrefix); ok && ConfidenceRank(c) > 0 {
			out = MaxConfidence(out, c)
		}
	}
	return out
}

// SignalMapping is the signal a verdict gives.
type SignalMapping struct {
	// Type is the signal type.
	Type string
	// Disposition is the signal disposition (Disposition of the outcome).
	Disposition string
	// Detector is the detector class (DetectorClasses).
	Detector string
}

// IsErrorOutcome reports whether outcome is a detector failure.
func IsErrorOutcome(outcome string) bool { return outcome == ErrorOpen || outcome == ErrorClosed }

// MapVerdict answers the signal of one verdict row from its detector type,
// its labels and its outcome, and false when the verdict gives no signal
// here:
//   - a pass is never a signal;
//   - a failure (error_open, error_closed, an agent_scope verdict) is
//     content.guardrail_unavailable from the detector-failure class, for
//     every detector type;
//   - a finding of a prompt attack (a detector of the prompt_injection slot,
//     or a classifier finding labelled prompt_injection) gives no signal:
//     its type depends on the origin of the text (content.prompt_injection
//     or content.jailbreak) and is decided by story E1.6b, issue 2647;
//   - secrets is content.secret, personal_data and presidio are
//     content.pii, regex is content.policy_violation; a classifier is
//     content.pii when every finding label is personal data, else
//     content.policy_violation;
//   - the secrets and personal_data class is the validated one when the
//     verdict's confidence label is high, else the pattern one;
//   - a detector type the mapping does not know gives no signal (a test of
//     the gateway fails first).
func MapVerdict(detectorType string, labels []string, outcome string) (SignalMapping, bool) {
	disposition, ok := Disposition(outcome)
	if !ok {
		return SignalMapping{}, false
	}
	if IsErrorOutcome(outcome) {
		return SignalMapping{Type: SignalGuardrailUnavailable, Disposition: disposition, Detector: DetectorFailure}, true
	}
	for _, l := range labels {
		if l == LabelSlotPromptInjection || l == LabelPromptInjection {
			return SignalMapping{}, false
		}
	}
	m := SignalMapping{Disposition: disposition}
	validated := ConfidenceFromLabels(labels) == ConfidenceHigh
	switch detectorType {
	case DetectorTypeSecrets:
		m.Type, m.Detector = SignalSecret, DetectorSecretPattern
		if validated {
			m.Detector = DetectorSecretValidated
		}
	case DetectorTypePersonalData:
		m.Type, m.Detector = SignalPII, DetectorPersonalDataPattern
		if validated {
			m.Detector = DetectorPersonalDataValidated
		}
	case DetectorTypeRegex:
		m.Type, m.Detector = SignalPolicyViolation, DetectorCustomPattern
	case DetectorTypePresidio:
		m.Type, m.Detector = SignalPII, DetectorClassifier
	case DetectorTypeHTTP, DetectorTypeAzureContentSafety, DetectorTypeBedrockGuardrails,
		DetectorTypeModelArmor, DetectorTypeLlamaGuard:
		m.Type, m.Detector = SignalPolicyViolation, DetectorClassifier
		if onlyPersonalData(labels) {
			m.Type = SignalPII
		}
	default:
		return SignalMapping{}, false
	}
	return m, true
}

// onlyPersonalData reports whether a verdict has at least one finding label
// and every finding label is a personal-data label.
// IsPersonalDataLabel reports whether a classifier label names personal
// data ("pii" or "pii:<entity>"): the labels that make a classifier verdict
// content.pii rather than content.policy_violation.
func IsPersonalDataLabel(l string) bool {
	return l == labelPII || strings.HasPrefix(l, labelPIIPrefix)
}

func onlyPersonalData(labels []string) bool {
	found := false
	for _, l := range labels {
		if isSystemLabel(l) {
			continue
		}
		if !IsPersonalDataLabel(l) {
			return false
		}
		found = true
	}
	return found
}

func isSystemLabel(l string) bool {
	for _, p := range systemLabelPrefixes {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	for _, s := range systemLabels {
		if l == s {
			return true
		}
	}
	return false
}
