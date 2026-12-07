package guardrail

// The content scope of a detector and the prompt_injection slot (ADR-0043
// decision 4, ADR-0058 decision 3).
//
// # content: all | untrusted | tool_results
//
// A detector of an input row reads every text part of the request by
// default (`content: all`). The two narrower scopes depend on who built the
// request (parts.go):
//
//   - On a request that a trusted assembler built (the worker, or a
//     first-party engine; llmproxy.AssemblerFromContext), `untrusted` reads
//     the tool results and every untrusted envelope, and `tool_results` is
//     an alias of `untrusted`.
//   - On any other request nothing is honoured as untrusted, and both
//     scopes read what `tool_results` has always read: the tool-role parts
//     of the request (a Chat `tool` message, a Responses
//     function_call_output, custom_tool_call_output or shell call output,
//     and an Anthropic tool_result; internal/llmproxy/guardrail_slot.go).
//
// An output row refuses both: an answer has no tool results and no
// envelopes.
//
// # slot: prompt_injection
//
// A detector with `slot: prompt_injection` fills the prompt-injection slot.
// The slot needs an input row and any content scope: `untrusted` (or
// `tool_results`) for the untrusted data of decision 4, `all` to also read
// the caller's own turn (a finding there is the caller's own attempt; the
// signal typing is E1.6b). Every finding of the detector gets the label
// `prompt_injection`, whatever label the classifier gave. The action must be
// block or flag: a mask replaces a span, and an injection is not a span to
// remove. The secrets and presidio detectors cannot fill the slot: they find
// data, not instructions.
//
// Every verdict of a slot detector names the slot: Verdict.Slot is set and
// the labels hold `slot:prompt_injection`, also on a pass. The labels are the
// part of the verdict that gateway.guardrail_verdicts stores.
//
// # One run, in row order
//
// CheckInput runs the rows in order, and the detectors of a row in order. A
// detector reads the parts in its scope. The detectors of a row share ONE
// row deadline. A block in an earlier row stops the run before a later row
// sends content anywhere. Every detector reads the original parts. The mask
// spans are merged and applied once. A request without a part in a narrow
// scope does not run the detectors of that scope and writes no verdict for
// them.

import (
	"context"
	"fmt"
)

// Content scopes of a detector.
const (
	ContentAll         = "all"
	ContentUntrusted   = "untrusted"
	ContentToolResults = "tool_results"
)

// SlotPromptInjection is the prompt-injection slot, the label of its
// findings, and the label of every adapter finding that reports a prompt
// attack or a jailbreak.
const SlotPromptInjection = "prompt_injection"

// SlotLabel is the verdict label that names a slot.
func SlotLabel(slot string) string { return "slot:" + slot }

// parseDetectorScope reads the content and slot options of a detector.
func parseDetectorScope(d *Detector, obj map[string]any) error {
	d.Content = ContentAll
	if v, present := obj["content"]; present && v != nil {
		s, _ := v.(string)
		switch s {
		case ContentAll, ContentUntrusted, ContentToolResults:
			d.Content = s
		default:
			return fmt.Errorf("content must be %q, %q or %q", ContentAll, ContentUntrusted, ContentToolResults)
		}
	}
	v, present := obj["slot"]
	if !present || v == nil || v == "" {
		return nil
	}
	if s, _ := v.(string); s != SlotPromptInjection {
		return fmt.Errorf("slot must be %q", SlotPromptInjection)
	}
	if d.Action == ActionMask {
		return fmt.Errorf("slot %q allows the actions block and flag; mask cannot remove an injection", SlotPromptInjection)
	}
	if d.Type == TypeSecrets || d.Type == TypePresidio || d.Type == TypePersonalData || d.Type == TypeExfilURL {
		return fmt.Errorf("a %s detector cannot fill slot %q: it finds data, not instructions", d.Type, SlotPromptInjection)
	}
	d.Slot = SlotPromptInjection
	return nil
}

// checkRowScopes refuses a narrow content scope and the slot on an output
// row.
func checkRowScopes(row *Row) error {
	if row.Stage == StageInput {
		return nil
	}
	for i, d := range row.Detectors {
		if d.Content != ContentAll {
			return fmt.Errorf("guardrail.detectors[%d]: content %q applies to input rows only: an answer has no tool results or untrusted content", i, d.Content)
		}
		if d.Slot != "" {
			return fmt.Errorf("guardrail.detectors[%d]: slot %q applies to input rows only", i, d.Slot)
		}
	}
	return nil
}

// narrowScope reports whether d reads only the untrusted parts.
func narrowScope(d *Detector) bool {
	return d.Content == ContentUntrusted || d.Content == ContentToolResults
}

// slotFindings gives every finding of a slot detector the slot label.
func slotFindings(d *Detector, findings []Finding) []Finding {
	if d.Slot == "" {
		return findings
	}
	for i := range findings {
		findings[i].Label = d.Slot
	}
	return findings
}

// withSlotLabel returns the labels of v with the slot label added.
func withSlotLabel(v Verdict) []string {
	if v.Slot == "" {
		return v.Labels
	}
	return append(append([]string(nil), v.Labels...), SlotLabel(v.Slot))
}

// CheckInput is CheckAll for the input stage with part kinds and content
// scopes (parts.go). The `all` detectors read every part; the `untrusted`
// and `tool_results` detectors read the parts Part.InUntrustedScope names.
// It returns the text of each part masked, or the refusing verdict.
func (p *Pipeline) CheckInput(ctx context.Context, parts []Part) ([]string, *Verdict) {
	texts := make([]string, len(parts))
	for i, part := range parts {
		texts[i] = part.Text
	}
	return p.checkParts(ctx, texts, parts)
}
