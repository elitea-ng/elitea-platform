package guardrail

// What a verdict carries for its security signal (ADR-0058 section 3, story
// E1.4b, issue 2646): the declared confidence of its findings and the
// content-free locator of its first finding. The conversion of a verdict to
// a signal is internal/llmproxy/guardrail_signal.go; the mapping of a verdict
// to a signal type is libs/go/guardrailoutcome (MapVerdict).
//
// # Confidence
//
// Every finding has a confidence: the secrets and personal_data detectors
// set it per finding (secrets_confidence.go, personalDataConfidence), every
// other detector type declares one (typeConfidence). A verdict carries the
// highest confidence of its findings, kept as the maximum over every merged
// run (Collector.add), and writes it as the bounded label
// "confidence:<level>", so that elitea-main can rebuild it from the stored
// row (reconcile, E1.9a, issue 2350). A failed detector has no finding and
// no confidence label; its signal's class (detector-failure) declares one.
//
// # Locator
//
// The locator of a verdict is the part index and the byte range, in that
// part, of its first finding: the lowest part, then the lowest start. The
// part index is the index in the ordered list of text parts that the gateway
// scanned for the request's dialect at that stage (the input parts of
// chatRequestTexts and its siblings in internal/llmproxy, the answer parts
// on the output stage). A whole-content finding has the range of the whole
// part, or, for a part that a detector's size limit split into pieces, the
// range of the piece it read; the offsets are always offsets in the part
// (view.spans adds the piece's start). A streamed output
// verdict is evaluated per window, whose offsets are not offsets in a part,
// so it carries no locator. Integers only; never the text.

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// Locator is the content-free position of a verdict's first finding.
type Locator struct {
	Part, Start, End int
}

// before orders locators: the lowest part, then the lowest start.
func (l Locator) before(o Locator) bool {
	if l.Part != o.Part {
		return l.Part < o.Part
	}
	return l.Start < o.Start
}

// typeConfidence is the declared confidence of a detector type whose
// findings do not set their own: a custom pattern and the injection
// heuristic are low, a classifier adapter is medium.
func typeConfidence(detectorType string) string {
	switch detectorType {
	case TypeRegex:
		return guardrailoutcome.ConfidenceLow
	case TypeSecrets, TypePersonalData:
		// Set per finding; a finding that did not is a bare pattern.
		return guardrailoutcome.ConfidenceLow
	case TypeInjectionHeuristic:
		// Declared once, in the class table both modules read (ADR-0058
		// decision 1: the injection heuristic is low).
		c, _ := guardrailoutcome.DetectorConfidence(guardrailoutcome.DetectorInjectionHeuristic)
		return c
	}
	return guardrailoutcome.ConfidenceMedium
}

// personalDataConfidence is the confidence of a personal_data rule: a
// checksum-validated number is high, a shape check is low.
func personalDataConfidence(rule string) string {
	switch rule {
	case PersonalDataCard, PersonalDataIBAN:
		return guardrailoutcome.ConfidenceHigh
	}
	return guardrailoutcome.ConfidenceLow
}

// findingConfidence is the confidence of one finding of detector type t.
func findingConfidence(t string, f Finding) string {
	if guardrailoutcome.ConfidenceRank(f.Confidence) > 0 {
		return f.Confidence
	}
	return typeConfidence(t)
}

// firstLocator is the locator of the first of spans, nil for none.
func firstLocator(spans []partSpan) *Locator {
	var out *Locator
	for _, s := range spans {
		l := Locator{Part: s.part, Start: s.start, End: s.end}
		if out == nil || l.before(*out) {
			out = &l
		}
	}
	return out
}

// isReservedLabel reports whether a verdict label must survive the label
// bound: the slot, confidence, origin and found_in labels decide the
// signal, and the claimed_part labels (at most three) say what a client
// claimed.
func isReservedLabel(l string) bool {
	return l == SlotLabel(SlotPromptInjection) || l == guardrailoutcome.LabelPromptInjection ||
		strings.HasPrefix(l, guardrailoutcome.LabelClaimedPartPrefix) ||
		strings.HasPrefix(l, guardrailoutcome.LabelOriginPrefix) || strings.HasPrefix(l, guardrailoutcome.LabelFoundInPrefix) ||
		(len(l) > len(guardrailoutcome.LabelConfidencePrefix) && l[:len(guardrailoutcome.LabelConfidencePrefix)] == guardrailoutcome.LabelConfidencePrefix)
}
