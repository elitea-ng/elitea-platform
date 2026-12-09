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
	// DetectorInjectionHeuristic: the built-in prompt-attack heuristic (the
	// gateway's injection_heuristic type, ADR-0058 decision 3 "A baseline
	// guardrail row", E1.11 issue 2352), a reviewed pattern pack. Its
	// confidence is low by the ADR (decision 1, signal.confidence): its
	// signals are recorded and shown but feed no rule, alert or default
	// notification route.
	DetectorInjectionHeuristic = "injection-heuristic"
	// DetectorExfilURL: the output exfiltration URL detector (the gateway's
	// exfil_url type, ADR-0058 E3.11a, issue 2383). A URL that carries data
	// to a host outside the row's list is a fact of its syntax, but whether
	// the data is stolen is not: medium.
	DetectorExfilURL = "exfil-url"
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
		{DetectorInjectionHeuristic, ConfidenceLow},
		{DetectorExfilURL, ConfidenceMedium},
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
	// SignalPromptInjection: a prompt attack found in untrusted content of
	// a request a trusted assembler built (ADR-0058 decision 3, E1.6b).
	SignalPromptInjection = "content.prompt_injection"
	// SignalJailbreak: a prompt attack in the caller's own turn, or anywhere
	// in a request no trusted assembler built.
	SignalJailbreak = "content.jailbreak"
	// SignalExfilURL: an answer holds a URL that carries data to a host
	// outside the allowed list (E3.11a).
	SignalExfilURL = "content.exfil_url"
)

// The origins of a guardrail signal (ADR-0058 decision 1, signal.origin).
const (
	// OriginServer: the gateway knows where the text came from (a trusted
	// assembler built the request).
	OriginServer = "server"
	// OriginClient: a client assembled the request; where its text came from
	// is not verified.
	OriginClient = "client"
	// OriginClientAttested: a registered desktop signed the request
	// (ADR-0058 E9.11, decision 1). The key proves which binary built it,
	// not who wrote its text: attested, never trusted.
	OriginClientAttested = "client_attested"
)

// The actor roles of a guardrail signal (ADR-0058 decision 1, actor.role).
const (
	// ActorSubject: the actor did the thing.
	ActorSubject = "subject"
	// ActorAffected: the actor's run met the thing (an injection in content
	// someone else wrote or a tool returned).
	ActorAffected = "affected"
)

// The part kinds a prompt-attack verdict was found in (the gateway's
// internal/guardrail PartKind values; the found_in label).
const (
	FoundInUserTurn   = "user_turn"
	FoundInToolResult = "tool_result"
	FoundInEnvelope   = "envelope"
	// FoundInSelfSupplied is an envelope whose header says author_is_actor
	// (ADR-0058 decision 3, "Author"; E1.18b, issue 2652): content the
	// asking person supplied themselves (their own attachment, a skill they
	// wrote in another project, their own earlier message), which Main
	// marked on the server. It is the caller's own turn. Main verifies the
	// claim against its own records at ingest.
	FoundInSelfSupplied = "self_supplied"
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
	DetectorTypeInjectionHeuristic = "injection_heuristic"
	DetectorTypeExfilURL           = "exfil_url"
	DetectorTypeAgentScope         = "agent_scope"
)

// DetectorTypes answers every detector type the mapping knows.
func DetectorTypes() []string {
	return []string{
		DetectorTypeRegex, DetectorTypeSecrets, DetectorTypePersonalData, DetectorTypeHTTP,
		DetectorTypeAzureContentSafety, DetectorTypeBedrockGuardrails, DetectorTypeModelArmor,
		DetectorTypeLlamaGuard, DetectorTypePresidio, DetectorTypeInjectionHeuristic, DetectorTypeExfilURL, DetectorTypeAgentScope,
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
	// LabelOriginPrefix prefixes the verdict label that states the origin of
	// a prompt-attack verdict ("origin:server", "origin:client"; ADR-0058
	// E1.6b). The gateway writes it from the verified assembler only, and it
	// decides the type with LabelFoundInPrefix. A verdict row without it
	// gives no prompt-attack signal (a row a gateway wrote before E1.6b).
	LabelOriginPrefix = "origin:"
	// LabelFoundInPrefix prefixes the verdict label that names the kind of
	// part a prompt attack was found in ("found_in:user_turn",
	// "found_in:tool_result", "found_in:envelope", "found_in:self_supplied"):
	// the gateway's honoured part kind, never a kind a client claimed.
	LabelFoundInPrefix = "found_in:"
	// labelPII and labelPIIPrefix are the personal-data labels of the
	// classifier adapters ("pii", "pii:<entity>").
	labelPII       = "pii"
	labelPIIPrefix = "pii:"
)

// systemLabels are verdict labels the gateway adds; they are not findings.
var systemLabelPrefixes = []string{"slot:", LabelConfidencePrefix, LabelClaimedPartPrefix, LabelOriginPrefix, LabelFoundInPrefix}

var systemLabels = []string{"partial_coverage", "detector_error", "agent_unresolved"}

// OriginLabel is the verdict label of an origin.
func OriginLabel(origin string) string { return LabelOriginPrefix + origin }

// FoundInLabel is the verdict label of a part kind a prompt attack was
// found in.
func FoundInLabel(kind string) string { return LabelFoundInPrefix + kind }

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
	// Origin is the signal's origin: OriginServer, OriginClient or
	// OriginClientAttested for a prompt-attack verdict, empty (server) for
	// every other verdict.
	Origin string
	// ActorRole is the actor's role: ActorAffected for
	// content.prompt_injection, ActorSubject for content.jailbreak, empty
	// (subject) for every other verdict.
	ActorRole string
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
//     or a classifier finding labelled prompt_injection) is typed by its
//     origin and the part it was found in (PromptAttack, E1.6b, issue 2647);
//     a row without an origin label gives no signal;
//   - secrets is content.secret, personal_data and presidio are
//     content.pii, regex is content.policy_violation; a classifier is
//     content.pii when every finding label is personal data, else
//     content.policy_violation;
//   - the secrets and personal_data class is the validated one when the
//     verdict's confidence label is high, else the pattern one;
//   - exfil_url is content.exfil_url from its own class (E3.11a);
//   - injection_heuristic labels every finding prompt_injection, so its
//     verdicts are prompt attacks; a row of it without that label (never
//     written) is content.policy_violation from its own class;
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
	if IsPromptAttack(labels) {
		return promptAttackMapping(detectorType, labels, disposition)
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
	case DetectorTypeInjectionHeuristic:
		m.Type, m.Detector = SignalPolicyViolation, DetectorInjectionHeuristic
	case DetectorTypeExfilURL:
		m.Type, m.Detector = SignalExfilURL, DetectorExfilURL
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

// IsPromptAttack reports whether a verdict's labels report a prompt attack:
// the slot label of the prompt_injection slot, or a finding labelled
// prompt_injection.
func IsPromptAttack(labels []string) bool {
	for _, l := range labels {
		if l == LabelSlotPromptInjection || l == LabelPromptInjection {
			return true
		}
	}
	return false
}

// PromptAttack types a prompt-attack verdict from its origin and found_in
// labels (ADR-0058 decision 3, "Type follows origin, not role"; E1.6b,
// issue 2647). The table:
//
//	origin   found_in                          type                       actor
//	server   only tool_result or envelope      content.prompt_injection   affected
//	server   user_turn (with or without more)  content.jailbreak          subject
//	server   self_supplied (with or without    content.jailbreak          subject
//	         more)
//	server   none                              content.jailbreak          subject
//	client   any                               content.jailbreak          subject
//	client_attested  only tool_result or       content.prompt_injection   affected
//	                 envelope                  (origin client_attested)
//	client_attested  anything else             content.jailbreak          subject
//	                                           (origin client)
//	absent, or any other value                 no signal
//
// A verdict found in both the caller's own turn and untrusted content is the
// caller's (content.jailbreak): a person must not be able to hide their own
// attack behind content they fetched or attached in the same request. On a
// request a registered desktop signed (client_attested, ADR-0058 E9.11b),
// a finding only in its tool results or envelopes is an injection the
// person met, typed with the origin client_attested; anything else on it
// is the caller's own text, typed as on any client request (origin
// client): the signature proves the binary, not the author. A
// verdict found in an envelope whose header says author_is_actor
// (self_supplied) is the caller's own turn too (E1.18b, issue 2652): a
// person's own attachment, skill or message. Both
// origins on one verdict (never written) is client. ok is false for a
// verdict with no origin label or an origin this table does not know: a row
// a gateway wrote before E1.6b gave no signal, so reconcile backfills none.
func PromptAttack(labels []string) (signalType, origin, actorRole string, ok bool) {
	var server, client, attested, ownTurn, untrusted bool
	for _, l := range labels {
		if v, found := strings.CutPrefix(l, LabelOriginPrefix); found {
			switch v {
			case OriginServer:
				server = true
			case OriginClient:
				client = true
			case OriginClientAttested:
				attested = true
			}
			continue
		}
		if v, found := strings.CutPrefix(l, LabelFoundInPrefix); found {
			switch v {
			case FoundInUserTurn, FoundInSelfSupplied:
				ownTurn = true
			case FoundInToolResult, FoundInEnvelope:
				untrusted = true
			}
		}
	}
	switch {
	case client || attested && server:
		return SignalJailbreak, OriginClient, ActorSubject, true
	case attested && untrusted && !ownTurn:
		return SignalPromptInjection, OriginClientAttested, ActorAffected, true
	case attested:
		return SignalJailbreak, OriginClient, ActorSubject, true
	case !server:
		return "", "", "", false
	case untrusted && !ownTurn:
		return SignalPromptInjection, OriginServer, ActorAffected, true
	}
	return SignalJailbreak, OriginServer, ActorSubject, true
}

// promptAttackMapping is the mapping of a prompt-attack verdict: the type,
// origin and actor role of PromptAttack, and the class of its detector type
// (a regex an administrator wrote is a custom pattern, the built-in
// heuristic is its own low-confidence class, every other type that can
// report an attack is a classifier).
func promptAttackMapping(detectorType string, labels []string, disposition string) (SignalMapping, bool) {
	typ, origin, role, ok := PromptAttack(labels)
	if !ok {
		return SignalMapping{}, false
	}
	m := SignalMapping{Type: typ, Disposition: disposition, Origin: origin, ActorRole: role}
	switch detectorType {
	case DetectorTypeRegex:
		m.Detector = DetectorCustomPattern
	case DetectorTypeInjectionHeuristic:
		m.Detector = DetectorInjectionHeuristic
	case DetectorTypeHTTP, DetectorTypeAzureContentSafety, DetectorTypeBedrockGuardrails,
		DetectorTypeModelArmor, DetectorTypeLlamaGuard:
		m.Detector = DetectorClassifier
	default:
		// secrets, personal_data and presidio find data, not instructions
		// (they cannot fill the slot), and an unknown type gives no signal.
		return SignalMapping{}, false
	}
	return m, true
}

// IsSystemLabel reports whether a verdict label is one the gateway adds
// (slot, confidence, claimed_part, origin, found_in, and the fixed system
// labels): never a finding label. The gateway drops a finding label of this
// form, so a detector's answer cannot set one.
func IsSystemLabel(l string) bool { return isSystemLabel(l) }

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

// LeadingLabel reports whether a verdict label is one a signal keeps first,
// before the detector's own labels, when the label list is cut at its
// limit: the confidence, the claimed part and the prompt-attack typing
// labels. The gateway's published signal and Main's reconciled one order
// labels by this one rule, so both keep the same labels.
func LeadingLabel(label string) bool {
	return ConfidenceFromLabels([]string{label}) != "" ||
		strings.HasPrefix(label, LabelClaimedPartPrefix) ||
		strings.HasPrefix(label, LabelOriginPrefix) ||
		strings.HasPrefix(label, LabelFoundInPrefix)
}
